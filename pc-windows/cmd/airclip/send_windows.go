package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

const sendWait = 15 * time.Second

var (
	errSendMerged  = errors.New("已合并到新的发送选择")
	errSendChanged = errors.New("设备组、服务器或通道已更改，请重新发送")
)

// Only this summary goes to the desktop. The paths and captured clipboard
// stay in the tray. Every replacement selection gets a new decision ID.
type sendOffer struct {
	ID, Target, Summary string
	CanStore            bool
	Seconds             int
}

type windowsSends struct {
	store    *config.Store
	status   func() relay.Status
	local    func() []protocol.DeviceInfo
	discover func(context.Context, config.Config) []protocol.DeviceInfo
	show     func()
	stun     []string
	loopback bool
	mu       sync.Mutex
	seq      uint64
	pending  *sendSelection
	active   map[*sendSelection]context.CancelCauseFunc
}

type sendSelection struct {
	auth     config.Config
	peer     string
	content  clipboard.Content
	approved []os.FileInfo
	deadline time.Time
	// Protected by windowsSends.mu. Direct handoff owns an immutable batch.
	offer   sendOffer
	handoff bool
	stop    context.CancelFunc
	choice  chan bool
}

func (w *sendSelection) valid(c config.Config) bool {
	return c.Token != "" && c.Token == w.auth.Token && c.DeviceID == w.auth.DeviceID && c.GroupGeneration == w.auth.GroupGeneration &&
		c.ServerURL == w.auth.ServerURL && c.Disconnect == w.auth.Disconnect && !c.Hidden(w.peer) && c.Routes[w.peer].Conflict == 0 &&
		c.Allowed(w.peer) != 0 && c.Allowed(w.peer) == w.auth.Allowed(w.peer)
}

func (w *sendSelection) summary() string {
	switch w.content.Kind {
	case clipboard.ContentFiles:
		return fmt.Sprintf("%d 个文件 · %s", len(w.approved), filepath.Base(w.content.Files[0]))
	case clipboard.ContentImage:
		return "剪贴板截图"
	default:
		return "剪贴板文本"
	}
}

func (q *windowsSends) waiting() *sendOffer {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	w := q.pending
	if w == nil || w.offer.ID == "" || !time.Now().Before(w.deadline) {
		return nil
	}
	o := w.offer
	o.Seconds = int((time.Until(w.deadline) + time.Second - 1) / time.Second)
	return &o
}

// The click, expiry, append and route selection compete for the same slot.
// Cancel the probe only. The transfer itself keeps the caller's context.
func (q *windowsSends) decide(id string, store bool) error {
	if q == nil {
		return errSendChanged
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	w := q.pending
	if w == nil || id == "" || w.offer.ID != id || !time.Now().Before(w.deadline) || store && !w.offer.CanStore {
		return errSendChanged
	}
	if store && (!w.valid(q.store.Network()) || !knownSendPeer(q.status(), w.peer)) {
		q.pending = nil
		w.stop()
		return errSendChanged
	}
	q.pending = nil
	w.choice <- store
	w.stop()
	return nil
}

func knownSendPeer(st relay.Status, id string) bool {
	return st.Connected && slices.ContainsFunc(st.Devices, func(d protocol.DeviceInfo) bool { return d.DeviceID == id })
}

// Revocation is permanent, including a server or route change followed by
// restoration before a probe or permit request returns.
func (q *windowsSends) changed(c config.Config) {
	if c.Disconnect {
		c.ServerURL = ""
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for w, cancel := range q.active {
		if !w.valid(c) {
			cancel(errSendChanged)
		}
	}
	if w := q.pending; w != nil && !w.valid(c) {
		q.pending = nil
		w.stop()
	}
}

func (q *windowsSends) begin(w *sendSelection) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	c := q.store.Network()
	if !w.valid(c) {
		return errSendChanged
	}
	// Expansion may finish after a newer selection has already started waiting.
	now := time.Now()
	if !now.Before(w.deadline) {
		return context.DeadlineExceeded
	}
	if old := q.pending; old != nil && now.Before(old.deadline) && old.valid(c) {
		if old.peer != w.peer || old.handoff || w.handoff || old.content.Kind != clipboard.ContentFiles || w.content.Kind != clipboard.ContentFiles {
			return errors.New("请先完成或取消当前发送等待")
		}
		files := slices.Clone(old.content.Files)
		approved := slices.Clone(old.approved)
		seen := make(map[string]bool, len(files))
		for _, p := range files {
			seen[p] = true
		}
		for i, p := range w.content.Files {
			if !seen[p] {
				files = append(files, p)
				approved = append(approved, w.approved[i])
				seen[p] = true
			}
		}
		if len(files) == len(old.content.Files) {
			return errSendMerged
		}
		if !time.Now().Before(w.deadline) {
			return context.DeadlineExceeded
		}
		w.content.Files, w.approved = files, approved
		old.stop()
	}
	q.pending = w
	return nil
}

func (q *windowsSends) publish(w *sendSelection, p protocol.DeviceInfo, canStore bool) {
	q.mu.Lock()
	if q.pending != w {
		q.mu.Unlock()
		return
	}
	first := w.offer.ID == ""
	target := p.DisplayName() + " · " + protocol.IDHint(w.peer)
	if first || w.offer.CanStore != canStore || w.offer.Target != target {
		q.seq++
		w.offer = sendOffer{ID: strconv.FormatUint(q.seq, 10), Target: target, Summary: w.summary(), CanStore: canStore}
	}
	q.mu.Unlock()
	if first && q.show != nil {
		q.show()
	}
}

// A stale signed discovery entry is only a probe hint. Never hand a failed
// LAN upload back to the route selector, even if another path is available.
func (q *windowsSends) probe(ctx context.Context, w *sendSelection) (protocol.DeviceInfo, int) {
	c := q.store.Network()
	if !w.valid(c) {
		return protocol.DeviceInfo{}, 0
	}
	mask := c.Allowed(w.peer)
	var local []protocol.DeviceInfo
	if mask&config.Local != 0 {
		if q.discover != nil {
			local = q.discover(ctx, c)
		}
		if q.local != nil && !slices.ContainsFunc(local, func(d protocol.DeviceInfo) bool { return d.DeviceID == w.peer }) {
			local = q.local()
		}
	}
	st := q.status()
	p := protocol.DeviceInfo{DeviceID: w.peer, Name: c.Routes[w.peer].Name}
	for _, d := range peerList(c, st.Devices, local, true) {
		if d.DeviceID == w.peer {
			p = d
			break
		}
	}
	if alias := c.Aliases[w.peer]; alias != "" {
		p.Name = alias
	}
	p.Online = p.Online && st.Connected
	p.LANOnly = false
	if mask&config.Local != 0 {
		r := c.Routes[w.peer]
		if r.Address != "" {
			p.LANAddrs = append(slices.Clone(p.LANAddrs), r.Address)
			p.LANCertFP = r.Fingerprint
		}
		if ctx.Err() != nil || !w.valid(q.store.Network()) {
			return p, 0
		}
		if sender.New(func() config.Config { return c }).LANReachable(ctx, p) {
			return p, config.Local
		}
	}
	if p.Online && mask&config.Direct != 0 {
		return p, config.Direct
	}
	// An online-only permit is reserved for an explicit reverse pull.
	// Active sends wait for direct connectivity or the user's batch choice.
	q.publish(w, p, knownSendPeer(st, w.peer) && mask&config.Relay != 0)
	return p, 0
}

const explicitStorage = 8

func (q *windowsSends) waitRoute(ctx context.Context, w *sendSelection, p protocol.DeviceInfo) (protocol.DeviceInfo, int, error) {
	probe, stop := context.WithDeadline(ctx, w.deadline)
	defer stop()
	w.stop = stop
	w.choice = make(chan bool, 1)
	if err := q.begin(w); err != nil {
		return p, 0, err
	}
	var route int
	for probe.Err() == nil && w.valid(q.store.Network()) {
		if w.handoff {
			if !knownSendPeer(q.status(), w.peer) {
				break
			}
			q.publish(w, p, true)
		} else {
			p, route = q.probe(probe, w)
			if route != 0 {
				break
			}
		}
		select {
		case <-probe.Done():
		case <-time.After(350 * time.Millisecond):
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == w {
		q.pending = nil
	}
	if ctx.Err() != nil {
		return p, 0, context.Cause(ctx)
	}
	if !time.Now().Before(w.deadline) {
		return p, 0, context.DeadlineExceeded
	}
	if !w.valid(q.store.Network()) {
		return p, 0, errSendChanged
	}
	select {
	case allow := <-w.choice:
		if !allow {
			return p, 0, context.Canceled
		}
		if !knownSendPeer(q.status(), w.peer) {
			return p, 0, errSendChanged
		}
		// A concurrent discovery may have been cancelled halfway through.
		p.DeviceID = w.peer
		p.LANOnly = false
		return p, explicitStorage, nil
	default:
		if probe.Err() != nil {
			return p, 0, errSendMerged
		}
		if route == 0 {
			return p, 0, errSendChanged
		}
		return p, route, nil
	}
}

func (q *windowsSends) send(ctx context.Context, c config.Config, id string, content clipboard.Content, deadline time.Time) (sender.PushResult, error) {
	if id == "" {
		id = c.DefaultTargetID
	}
	if id == "" {
		var local []protocol.DeviceInfo
		if q.local != nil {
			local = q.local()
		}
		if len(local) == 0 && q.discover != nil {
			local = q.discover(ctx, c)
		}
		peer, ok := chooseTarget(c, q.status().Devices, local, "")
		if !ok {
			return sender.PushResult{}, errors.New(targetHint(c, ""))
		}
		id = peer.DeviceID
	}
	if id == c.DeviceID || strings.TrimSpace(id) != id || id == "" {
		return sender.PushResult{}, errSendChanged
	}
	w := &sendSelection{auth: c, peer: id, content: content, deadline: deadline}
	switch content.Kind {
	case clipboard.ContentFiles:
		files, err := sender.ExpandFilePaths(content.Files)
		if err != nil {
			return sender.PushResult{}, err
		}
		w.approved, err = clipboard.ApproveFiles(files)
		if err != nil {
			return sender.PushResult{}, err
		}
		w.content.Files = files
	case clipboard.ContentText, clipboard.ContentImage:
	default:
		return sender.PushResult{}, errors.New("剪贴板中没有可发送的内容")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	q.mu.Lock()
	if q.active == nil {
		q.active = make(map[*sendSelection]context.CancelCauseFunc)
	}
	q.active[w] = cancel
	q.mu.Unlock()
	defer func() {
		cancel(nil)
		q.mu.Lock()
		delete(q.active, w)
		q.mu.Unlock()
	}()
	p, route, err := q.waitRoute(ctx, w, protocol.DeviceInfo{DeviceID: id})
	if err != nil {
		return sender.PushResult{}, err
	}
	current := func() config.Config {
		now := q.store.Network()
		if ctx.Err() != nil || !w.valid(now) || !knownSendPeer(q.status(), id) {
			return config.Config{}
		}
		return now
	}
	storage := func() *sender.Sender {
		s := sender.NewStorageSender(current, c, id)
		s.EnableOnlineRelay()
		return s
	}
	var client *sender.Sender
	switch route {
	case config.Local:
		client = lanSendOnly(func() config.Config {
			now := q.store.Network()
			if !w.valid(now) {
				return config.Config{}
			}
			return now
		})
	case config.Direct:
		if !q.status().Connected {
			return sender.PushResult{}, errSendChanged
		}
		client = sender.NewDirectSender(q.store, c, id, q.stun, q.loopback)
		client.SetDirectSetupDeadline(deadline)
		if c.Allowed(id)&config.Relay != 0 {
			// Only the sender can prove that signalling failed before FILE_START.
			// Its continuation reuses the original tasks, files and deadline.
			client.OnDirectUnavailable = func(prompt context.Context) *sender.Sender {
				next := &sendSelection{auth: c, peer: id, content: w.content, approved: w.approved, deadline: deadline, handoff: true}
				if _, via, e := q.waitRoute(prompt, next, p); e == nil && via == explicitStorage {
					return storage()
				}
				return nil
			}
		}
	case explicitStorage:
		client = storage()
	default:
		return sender.PushResult{}, errSendChanged
	}
	switch w.content.Kind {
	case clipboard.ContentFiles:
		return client.SendSelectedFiles(ctx, p, w.content.Files, protocol.SyncSourceShare, w.approved)
	case clipboard.ContentText:
		return client.SendText(ctx, p, w.content.Text, protocol.SyncSourceClipboard)
	default:
		return client.SendImageBytes(ctx, p, "", w.content.PNGBytes, protocol.SyncSourceClipboard)
	}
}

// A per-device route can override SendLANOnly. Removing the server from the
// sender's view also prevents legacy fallback on an interrupted LAN upload.
func lanSendOnly(get func() config.Config) *sender.Sender {
	return sender.New(func() config.Config { c := get(); c.ServerURL = ""; return c })
}

func sendNotice(notify func(string, string), res sender.PushResult, err error) {
	switch {
	case errors.Is(err, errSendMerged), errors.Is(err, context.Canceled):
		return
	case errors.Is(err, context.DeadlineExceeded):
		notify("AirClip 等待超时", "15 秒内未建立直连，未自动上传")
	case err != nil:
		notify("AirClip 发送失败", sender.FriendlyError(err))
	case res.Mode == protocol.ModeOffline:
		notify("AirClip 已暂存", fmt.Sprintf("本批含公网暂存内容，等待 %s 领取", res.TargetName))
	case res.Mode == protocol.ModeStream:
		notify("AirClip 在线转发", fmt.Sprintf("已向 %s 在线转发 %d 项，请在接收端确认", res.TargetName, res.Count))
	default:
		notify("AirClip 已发送", fmt.Sprintf("已向 %s 发送 %d 项（%s）", res.TargetName, res.Count, sender.RouteLabel(res.Mode)))
	}
}
