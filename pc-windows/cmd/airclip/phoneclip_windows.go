package main

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

const pullSentMessage = "拉取请求已发出，请查看手机"

func pullProgressMessage(state string) string {
	switch state {
	case "sent":
		return pullSentMessage
	case "locked":
		return "请先解锁手机，再确认拉取"
	case "open":
		return "请打开手机 AirClip 确认"
	case "confirm":
		return "请在手机弹窗中确认拉取"
	default:
		return "请在手机上确认拉取"
	}
}

// Only the ticket and a local status message cross the WebView bridge.
// The clipboard bytes stay in the tray process.
type phonePullStatus struct {
	Progress string `json:",omitempty"`
	ID       int64
	Message  string
	Choice   *pullChoice `json:",omitempty"`
	Silent   bool        `json:",omitempty"`
}

type desktopPhonePull struct {
	mu           sync.Mutex
	state        phonePullStatus
	nextTicket   int64
	hot          *pullShortcut
	trace        *phoneclip.Trace
	book         *peerBook
	pick         func(string, []pickerRow, bool) (string, bool)
	discover     func(context.Context, config.Config) []protocol.DeviceInfo
	lan          *windowsLANCache
	noOnline     func()
	serverOnline func() bool
	cancel       context.CancelFunc
	valid        func(config.Config) bool
	guard        *clipboard.EchoGuard
	root, cache  string
	history      *journal
	unsupported  map[string]pullCapability
	revision     uint32
	writer       interface {
		Sequence() uint32
		WriteTextIfCurrent(string, uint32) error
		WriteImageIfCurrent([]byte, uint32) error
	}
}

func (p *desktopPhonePull) status() phonePullStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hot != nil {
		return p.hot.previous
	}
	return p.state
}

func explicitPhone(c config.Config, peers []protocol.DeviceInfo, id string) (protocol.DeviceInfo, bool) {
	if id != "" && len(id) <= 160 && !strings.ContainsRune(id, 0) && strings.TrimSpace(id) == id && id != c.DeviceID && !c.Hidden(id) && !c.WindowsRemoved(id) {
		var found protocol.DeviceInfo
		for _, d := range peers {
			if d.DeviceID != id {
				continue
			}
			if found.DeviceID != "" {
				return protocol.DeviceInfo{}, false
			}
			switch strings.ToLower(d.Platform) {
			case protocol.PlatformWindows, protocol.PlatformMacOS:
				d.LANOnly = true
			case "android":
				d.LANOnly = d.LANOnly || !d.Online
			default:
				return protocol.DeviceInfo{}, false
			}
			found = d
		}
		return found, found.DeviceID != ""
	}
	return protocol.DeviceInfo{}, false
}

func (p *desktopPhonePull) start(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, q command) (int64, error) {
	return p.startOwned(ctx, store, peers, q, nil)
}

func (p *desktopPhonePull) startOwned(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, q command, owner *pullShortcut) (int64, error) {
	trace := newPullTrace(q.ID)
	started := false
	defer func() {
		if !started {
			trace.Step("selection", "rejected", time.Time{}, true)
		}
	}()
	auth := store.Network()
	if !currentPeerChoice(auth, uint64(q.Version), q.PeerVersion, q.ID) || q.Value != auth.ServerURL {
		return 0, errors.New("配对或服务器已更改，请重新选择来源设备")
	}
	if owner != nil && q.State != "chosen" && (!auth.SameRoutePeer(owner.auth, q.ID) || auth.Allowed(q.ID) != owner.auth.Allowed(q.ID) || owner.auth.Disconnect != auth.Disconnect) {
		return 0, errSendChanged
	}
	all := peers()
	if q.State == "sole" {
		if auth.DefaultPullID != "" || auth.WindowsListVersion != q.ListVersion {
			return 0, errSendChanged
		}
		for _, other := range all {
			id := other.DeviceID
			if id != "" && id != q.ID && id != auth.DeviceID && !auth.Hidden(id) && !auth.WindowsRemoved(id) {
				return 0, errSendChanged
			}
		}
	}
	phone, ok := explicitPhone(auth, all, q.ID)
	if !ok || auth.Routes[q.ID].Conflict != 0 {
		return 0, errors.New("来源设备不可用，请重新探测或检查通道设置")
	}
	if q.State == "default" && auth.DefaultPullID != q.ID {
		return 0, errSendChanged
	}
	if auth.DefaultPullID == q.ID && phone.LANCertFP == "" && !phone.Online {
		phone.LANCertFP = auth.PullFingerprint
	}
	if reason := p.sourceBlocked(auth, phone); reason != "" {
		return 0, errors.New(reason)
	}
	// Check actual relay eligibility above, then restrict this attempt to
	// LAN until the user has explicitly authorized the selected source.
	phone.LANOnly = phone.LANOnly || !q.Flag || p.serverOnline != nil && !p.serverOnline()
	if phone.LANOnly && auth.Allowed(q.ID)&config.Local == 0 && owner == nil {
		return 0, errors.New("请先启用局域网直连或确认本次公网获取")
	}
	if p.discover == nil && !strings.EqualFold(phone.Platform, "android") && len(phone.LANAddrs) == 0 && auth.Routes[q.ID].Address == "" {
		return 0, errors.New("未发现来源设备的局域网地址，请检查连接和通道设置")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hot != owner {
		return 0, errors.New("正在拉取剪贴板，请稍候")
	}
	var relayOnly bool
	if q.State == "chosen" {
		choice := p.state.Choice
		if choice != nil && phone.LANCertFP == "" {
			phone.LANCertFP = choice.peer.LANCertFP
		}
		// The selected list is the frozen native picker, identified by its ticket.
		if choice == nil || q.ListVersion != uint64(p.state.ID) || !choice.valid(auth) || choice.ID != q.ID || !samePullPeer(choice.peer, phone) {
			return 0, errSendChanged
		}
		relayOnly = choice.RelayOnly
		if relayOnly && (!q.Flag || phone.LANOnly || !phone.Online || auth.Allowed(q.ID)&config.Relay == 0) {
			return 0, errors.New("在线中转不可用，请重新拉取")
		}
	}
	if ctx.Err() != nil || p.writer == nil {
		return 0, errors.New("当前会话不可用")
	}
	if p.cancel != nil {
		return 0, errors.New("正在拉取剪贴板，请稍候或取消本次拉取")
	}
	revision := p.writer.Sequence()
	if q.State == "chosen" && revision != p.revision || owner != nil && revision != owner.revision {
		return 0, clipboard.ErrClipboardChanged
	}
	ctx, cancel := context.WithCancel(ctx)
	p.nextTicket++
	id := p.nextTicket
	p.state = phonePullStatus{ID: id}
	p.trace, started = trace, true
	p.revision = revision
	p.cancel = cancel
	p.valid = func(c config.Config) bool {
		c = c.NetworkConfig()
		return !p.lan.conflicted(c, phone.DeviceID) && (q.State != "default" || c.DefaultPullID == phone.DeviceID) && c.SameRoutePeer(auth, phone.DeviceID) && c.ServerURL == auth.ServerURL &&
			c.Disconnect == auth.Disconnect && c.Routes[phone.DeviceID].Conflict == 0 &&
			c.Allowed(phone.DeviceID)&(config.Local|config.Relay) == auth.Allowed(phone.DeviceID)&(config.Local|config.Relay)
	}
	rev := p.revision
	go func() {
		files := &pullFiles{root: p.root, cache: p.cache, dir: receiveDir(p.root, auth)}
		defer files.cleanup()
		until := time.Now().Add(time.Second)
		trace.Step("selection", "bound", until, false)
		selected := phone
		hadEndpoint := phone.LANFound && len(phone.LANAddrs) != 0
		var err error
		if !relayOnly {
			selected, err = p.refreshSource(ctx, auth, phone, until)
		}
		if err != nil {
			trace.Step("discovery", "rejected", until, true)
			p.finish(ctx, id, store, peers, phone, phoneclip.Result{}, err, files)
			return
		}
		phone := selected
		options := phoneclip.LiveOptions{
			Trace: trace,
			ProgressState: func(state string) {
				p.mu.Lock()
				defer p.mu.Unlock()
				if ctx.Err() != nil || p.state.ID != id || p.cancel == nil || p.hot != owner {
					return
				}
				p.state.Progress = pullProgressMessage(state)
				if owner != nil {
					select {
					case owner.progress <- struct{}{}:
					default:
					}
				}
			},
			ProbeDeadline: until,
			RelayOnly:     relayOnly,
			Stage:         files.stage,
			Waiting: func() error {
				if p.writer.Sequence() != rev {
					trace.Step("waiting", "clipboard_changed", time.Time{}, true)
					return clipboard.ErrClipboardChanged
				}
				return nil
			},
			BeforeRead: func() error {
				now := store.Network()
				peer, ok := explicitPhone(now, peers(), phone.DeviceID)
				if ok && phone.LANOnly && phone.LANFound && peer.LANCertFP == "" && !peer.LANFound && !peer.Online {
					// The visible book keeps identity but drops volatile LAN hints.
					// Keep the already verified pin, never a replacement address.
					peer.LANCertFP = phone.LANCertFP
				}
				if !ok || !samePullPeer(peer, phone) || ctx.Err() != nil || !now.SameRoutePeer(auth, phone.DeviceID) || !pullPinMatches(now, phone) ||
					relayOnly && (peer.LANOnly || p.serverOnline == nil || !p.serverOnline()) {
					return errSendChanged
				}
				p.mu.Lock()
				defer p.mu.Unlock()
				if ctx.Err() != nil || p.state.ID != id || p.cancel == nil || p.valid == nil || !p.valid(now) {
					return context.Canceled
				}
				if p.writer.Sequence() != rev {
					return clipboard.ErrClipboardChanged
				}
				return nil
			},
		}
		trace.Step("discovery", "ready", until, false)
		result, err := phoneclip.PullLive(ctx, store.Network, auth, phone, options)
		// Only a failed ping can trigger rediscovery. No GET, confirmation or
		// relay request is ever repeated, and the original probe deadline holds.
		if errors.Is(err, phoneclip.ErrUnreachable) && !relayOnly && hadEndpoint &&
			p.discover != nil && auth.Routes[phone.DeviceID].Address == "" && auth.Allowed(phone.DeviceID)&config.Local != 0 &&
			ctx.Err() == nil && time.Until(until) > 650*time.Millisecond {
			stale := phone
			stale.LANFound, stale.LANAddrs = false, nil
			fresh, failure := p.refreshSource(ctx, auth, stale, until)
			if failure != nil {
				err = failure
			} else if fresh.LANFound && len(fresh.LANAddrs) != 0 && samePullPeer(phone, fresh) {
				trace.Step("rediscovery", "same_peer", until, false)
				phone = fresh
				result, err = phoneclip.PullLive(ctx, store.Network, auth, phone, options)
			}
		}
		if errors.Is(err, phoneclip.ErrUnreachable) && ctx.Err() == nil {
			if p.writer.Sequence() != rev {
				err = clipboard.ErrClipboardChanged
			} else if (owner != nil || q.State == "default" || q.State == "sole") && !q.Flag && p.offerPullRelay(ctx, id, store, auth, phone, peers) {
				return
			} else if p.unreachable(ctx, id, store, auth, peers, phone, q.State == "default") {
				return
			}
		}
		p.finish(ctx, id, store, peers, phone, result, err, files)
	}()
	return id, nil
}

// Invalidate an outstanding request even if the user restores the setting
// before its response arrives. Edits to other peers leave the request alone.
func (p *desktopPhonePull) changed(c config.Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if choice := p.state.Choice; choice != nil && !choice.valid(c) {
		p.state.Choice = nil
		p.state.Message = "设备或会话已变化，请重新拉取"
	}
	if p.valid != nil && !p.valid(c) {
		p.cancel()
		p.cancel, p.valid = nil, nil
		p.state.Message = "设备或会话已变化，请重新拉取"
		p.trace.Step("session", "revoked", time.Time{}, true)
		p.signalShortcut()
	}
}

// The pipe owns only the WebView session. A tray request survives EOF.
func (p *desktopPhonePull) closeWindow() { p.stop(0) }

func (p *desktopPhonePull) stop(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hot != nil && id == 0 {
		return
	}
	if p.state.Choice != nil && (id == 0 || id == p.state.ID) {
		p.state.Choice = nil
		p.state.Message = "已取消拉取"
	}
	if p.cancel != nil && (id == 0 || id == p.state.ID) {
		p.trace.Step("session", "cancelled", time.Time{}, true)
		p.cancel()
		p.cancel, p.valid = nil, nil
		p.state.Message = "已取消拉取"
		p.signalShortcut()
	}
}

func (p *desktopPhonePull) complete(ctx context.Context, id int64, store *config.Store, peers func() []protocol.DeviceInfo, phone protocol.DeviceInfo, result phoneclip.Result, err error) {
	p.finish(ctx, id, store, peers, phone, result, err, nil)
}

func (p *desktopPhonePull) finish(ctx context.Context, id int64, store *config.Store, peers func() []protocol.DeviceInfo, phone protocol.DeviceInfo, result phoneclip.Result, err error, files *pullFiles) {
	// Image hashing decodes the PNG. Do this before taking the publication locks.
	var hash string
	if err == nil && ctx.Err() == nil {
		switch result.Kind {
		case protocol.KindText:
			hash = clipboard.HashText(string(result.Body))
		case protocol.KindImage:
			hash = clipboard.HashImageBytes(result.Body)
		case "files", "queued":
		default:
			err = errors.New("来源设备没有可拉取的内容")
		}
	}
	store.GroupLock.RLock()
	defer store.GroupLock.RUnlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel == nil || id != p.state.ID {
		return
	}
	defer p.signalShortcut()
	defer p.cancel()
	current := store.Network()
	active := p.valid != nil && p.valid(current) && ctx.Err() == nil
	p.cancel, p.valid = nil, nil
	visible := peers()
	peer, ok := explicitPhone(current, visible, phone.DeviceID)
	if err != nil {
		if errors.Is(err, phoneclip.ErrUnsupported) && ok && samePullPeer(peer, phone) && active {
			p.markUnsupported(current, phone)
		}
		p.trace.Step("receive", "failed", time.Time{}, true)
		p.state.Message = err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			p.state.Message = "拉取超时，请检查来源设备和传输记录"
		}
		return
	}
	if ok && active && result.Via == config.Local && phone.LANFound && peer.LANCertFP == "" && !peer.LANFound && !peer.Online {
		peer.LANCertFP = phone.LANCertFP
	}
	// LAN discovery drops its row after 15 seconds. A completed pinned file
	// response survives an expired hint, but never a new identity or revocation.
	if result.Kind == "files" && result.Via == config.Local && active && phone.LANFound {
		ok = true
		seen := false
		for _, d := range visible {
			if d.DeviceID != phone.DeviceID {
				continue
			}
			if seen || d.LANCertFP != "" && !strings.EqualFold(d.LANCertFP, phone.LANCertFP) || d.Platform != "" && !strings.EqualFold(d.Platform, phone.Platform) {
				ok = false
				break
			}
			seen = true
		}
		peer = phone
	}
	if !ok || !samePullPeer(peer, phone) || (result.Via == config.Relay && peer.LANOnly) || !result.Valid(current) || !active {
		p.trace.Step("publish", "identity_changed", time.Time{}, true)
		p.state.Message = "设备或会话已变化，请重新拉取"
		return
	}
	delete(p.unsupported, phone.DeviceID)
	if result.Kind == "queued" {
		p.state.Message = "已请求对方回传，请在传输记录中确认收件"
		return
	}
	if result.Kind == "files" {
		p.state.Message = files.publish(p, current, phone)
		return
	}
	if p.writer.Sequence() != p.revision {
		p.trace.Step("write", "clipboard_changed", time.Time{}, true)
		p.state.Message = clipboard.ErrClipboardChanged.Error()
		return
	}
	p.guard.Suppress(hash)
	if result.Kind == protocol.KindText {
		err = p.writer.WriteTextIfCurrent(string(result.Body), p.revision)
		p.state.Message = "已将文本写入本机剪贴板"
	} else {
		err = p.writer.WriteImageIfCurrent(result.Body, p.revision)
		p.state.Message = "已将图片写入本机剪贴板"
	}
	if errors.Is(err, clipboard.ErrClipboardChanged) {
		p.state.Message = clipboard.ErrClipboardChanged.Error()
	} else if err != nil {
		p.state.Message = "写入本机剪贴板失败，请重试"
	}
	if err != nil {
		p.trace.Step("write", "failed", time.Time{}, true)
	} else {
		p.trace.Step("write", "ok", time.Time{}, false)
	}
}

func newPullTrace(peer string) *phoneclip.Trace {
	return phoneclip.NewTrace(time.Now().UnixNano(), peer, func(line string) { log.Print(line) })
}
