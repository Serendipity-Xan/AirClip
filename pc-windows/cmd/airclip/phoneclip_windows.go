package main

import (
	"context"
	"errors"
	"strings"
	"sync"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

// Only the ticket and a local status message cross the WebView bridge.
// The clipboard bytes stay in the tray process.
type phonePullStatus struct {
	ID      int64
	Message string
}

type desktopPhonePull struct {
	mu       sync.Mutex
	state    phonePullStatus
	cancel   context.CancelFunc
	valid    func(config.Config) bool
	guard    *clipboard.EchoGuard
	revision uint32
	writer   interface {
		Sequence() uint32
		WriteTextIfCurrent(string, uint32) error
		WriteImageIfCurrent([]byte, uint32) error
	}
}

func (p *desktopPhonePull) status() phonePullStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

func explicitPhone(c config.Config, peers []protocol.DeviceInfo, id string) (protocol.DeviceInfo, bool) {
	if id != "" && strings.TrimSpace(id) == id && id != c.DeviceID && !c.Hidden(id) {
		for _, d := range peers {
			if d.DeviceID == id && strings.EqualFold(d.Platform, "android") {
				d.LANOnly = d.LANOnly || !d.Online
				return d, true
			}
		}
	}
	return protocol.DeviceInfo{}, false
}

func (p *desktopPhonePull) start(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, q command) (int64, error) {
	auth := store.Network()
	if uint64(q.Version) != auth.GroupGeneration || q.Value != auth.ServerURL {
		return 0, errors.New("配对或服务器已更改，请重新选择手机")
	}
	phone, ok := explicitPhone(auth, peers(), q.ID)
	if !ok {
		return 0, errors.New("请选择当前可见的 Android 手机")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil || p.writer == nil {
		return 0, errors.New("当前会话不可用")
	}
	if p.cancel != nil {
		return 0, errors.New("正在拉取剪贴板，请稍候或取消本次拉取")
	}
	ctx, cancel := context.WithCancel(ctx)
	id := p.state.ID + 1
	p.state = phonePullStatus{ID: id}
	p.revision = p.writer.Sequence()
	p.cancel = cancel
	p.valid = func(c config.Config) bool {
		if c.Disconnect {
			c.ServerURL = ""
		}
		return c.SameRoutePeer(auth, phone.DeviceID) && c.ServerURL == auth.ServerURL &&
			c.Disconnect == auth.Disconnect && c.Routes[phone.DeviceID].Conflict == 0 &&
			c.Allowed(phone.DeviceID)&(config.Local|config.Relay) == auth.Allowed(phone.DeviceID)&(config.Local|config.Relay)
	}
	go func() {
		result, err := phoneclip.Pull(ctx, store.Network, auth, phone)
		p.complete(ctx, id, store, peers, phone, result, err)
	}()
	return id, nil
}

// Invalidate an outstanding request even if the user restores the setting
// before its response arrives. Edits to other peers leave the request alone.
func (p *desktopPhonePull) changed(c config.Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.valid != nil && !p.valid(c) {
		p.cancel()
		p.cancel, p.valid = nil, nil
		p.state.Message = "设备或会话已变化，请重新拉取"
	}
}

// Zero is reserved for the host closing the window. An old UI cancellation
// must not cancel a subsequent request, even if it targets the same phone.
func (p *desktopPhonePull) stop(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil && (id == 0 || id == p.state.ID) {
		p.cancel()
		p.cancel, p.valid = nil, nil
		p.state.Message = "已取消拉取"
	}
}

func (p *desktopPhonePull) complete(ctx context.Context, id int64, store *config.Store, peers func() []protocol.DeviceInfo, phone protocol.DeviceInfo, result phoneclip.Result, err error) {
	// Image hashing decodes the PNG. Do this before taking the publication locks.
	var hash string
	if err == nil && ctx.Err() == nil {
		switch result.Kind {
		case protocol.KindText:
			hash = clipboard.HashText(string(result.Body))
		case protocol.KindImage:
			hash = clipboard.HashImageBytes(result.Body)
		default:
			err = errors.New("手机剪贴板没有可拉取的文本或图片")
		}
	}
	store.GroupLock.RLock()
	defer store.GroupLock.RUnlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel == nil || id != p.state.ID {
		return
	}
	defer p.cancel()
	p.cancel, p.valid = nil, nil
	if err != nil {
		p.state.Message = err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			p.state.Message = "拉取超时，请保持手机 AirClip 在前台"
		}
		return
	}
	current := store.Network()
	peer, ok := explicitPhone(current, peers(), phone.DeviceID)
	if !ok || (result.Via == config.Relay && peer.LANOnly) || (result.Via == config.Local && !strings.EqualFold(peer.LANCertFP, phone.LANCertFP)) || !result.Valid(current) || ctx.Err() != nil {
		p.state.Message = "设备或会话已变化，请重新拉取"
		return
	}
	if p.writer.Sequence() != p.revision {
		p.state.Message = clipboard.ErrClipboardChanged.Error()
		return
	}
	p.guard.Suppress(hash)
	if result.Kind == protocol.KindText {
		err = p.writer.WriteTextIfCurrent(string(result.Body), p.revision)
		p.state.Message = "已将手机文本写入本机剪贴板"
	} else {
		err = p.writer.WriteImageIfCurrent(result.Body, p.revision)
		p.state.Message = "已将手机图片写入本机剪贴板"
	}
	if errors.Is(err, clipboard.ErrClipboardChanged) {
		p.state.Message = clipboard.ErrClipboardChanged.Error()
	} else if err != nil {
		p.state.Message = "写入本机剪贴板失败，请重试"
	}
}
