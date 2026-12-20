package main

import (
	"context"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// The tray owns one action across selection, probing and optional consent.
// Only WebView tickets cross the pipe. A previous UI result stays readable
// until the UI consumes it, but its unconfirmed choice cannot be replayed.
type pullShortcut struct {
	progress chan struct{} // coalesced wake-up, read the latest hint under p.mu
	previous phonePullStatus
	revision uint32
	done     chan phonePullStatus
	auth     config.Config
}

// Called under p.mu exactly once per completed step, including revocation.
func (p *desktopPhonePull) signalShortcut() {
	if p.hot != nil {
		p.hot.done <- p.state
	}
}

func (p *desktopPhonePull) shortcut(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, confirm func(protocol.DeviceInfo) bool, notify func(string)) {
	p.mu.Lock()
	if p.hot != nil || p.cancel != nil || p.writer == nil || ctx.Err() != nil {
		p.mu.Unlock()
		if ctx.Err() == nil {
			notify("正在拉取剪贴板，请稍候")
		}
		return
	}
	if p.state.Choice != nil {
		p.state.Choice = nil
		p.state.Message = "已取消拉取"
	}
	h := &pullShortcut{progress: make(chan struct{}, 1), previous: p.state, revision: p.writer.Sequence(), done: make(chan phonePullStatus, 1), auth: store.Network()}
	p.hot = h
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.cancel != nil {
			p.cancel()
		}
		p.cancel, p.valid, p.hot, p.state = nil, nil, nil, h.previous
		p.mu.Unlock()
	}()

	c := h.auth
	q := command{State: "multi", Version: int64(c.GroupGeneration), ListVersion: c.WindowsListVersion, Value: c.ServerURL}
	if c.DefaultPullID != "" {
		q.State = "pick"
	}
	var visible []string
	for _, d := range peers() {
		id := d.DeviceID
		if id == "" || id == c.DeviceID || c.Hidden(id) || c.WindowsRemoved(id) {
			continue
		}
		visible = append(visible, id)
		if id == c.DefaultPullID {
			q.ID, q.State = id, "default"
		}
	}
	if len(visible) == 0 {
		notify("未发现其他设备，请配对或重新探测")
		return
	}
	if c.DefaultPullID == "" && len(visible) == 1 {
		q.ID, q.State = visible[0], "sole"
	}
	q.PeerVersion = c.WindowsPeerVersion(q.ID)
	for ctx.Err() == nil {
		if p.writer.Sequence() != h.revision {
			notify(clipboard.ErrClipboardChanged.Error())
			return
		}
		var err error
		if q.ID == "" {
			_, err = p.selectOwned(ctx, store, peers, q, h)
		} else {
			_, err = p.startOwned(ctx, store, peers, q, h)
		}
		if err != nil {
			notify(err.Error())
			return
		}
		var st phonePullStatus
		var sent <-chan time.Time
		var previous string
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case st = <-h.done:
				break wait
			case <-h.progress:
				p.mu.Lock()
				progress := p.state.Progress
				p.mu.Unlock()
				if progress == previous {
					continue
				}
				previous = progress
				if progress == pullSentMessage {
					sent = time.After(time.Second)
					continue
				}
				sent = nil
				if ctx.Err() == nil && len(h.done) == 0 {
					notify(progress)
				}
			case <-sent:
				sent = nil
				if ctx.Err() == nil && len(h.done) == 0 && len(h.progress) == 0 {
					notify(pullSentMessage)
				}
			}
		}
		ch := st.Choice
		if ch == nil {
			if !st.Silent && ctx.Err() == nil {
				notify(st.Message)
			}
			return
		}
		if ch.RelayOnly {
			if p.writer.Sequence() != h.revision {
				notify(clipboard.ErrClipboardChanged.Error())
				return
			}
			if ctx.Err() != nil || confirm == nil || !confirm(ch.peer) {
				return
			}
		}
		// startOwned rechecks the frozen ticket, pin, route and clipboard
		// after the dialog closes. A manual choice never retries the default.
		q = command{State: "chosen", ID: ch.ID, Flag: ch.RelayOnly, Value: ch.Server,
			Version: int64(ch.Group), PeerVersion: ch.PeerVersion, ListVersion: uint64(st.ID)}
	}
}

func confirmPullRelay(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo) func(protocol.DeviceInfo) bool {
	return func(peer protocol.DeviceInfo) bool {
		if ctx.Err() != nil || peer.DeviceID == "" {
			return false
		}
		d := channelDialog{pull: pullChannelModelWithHint(peer, confirmationHint(peer, peers(), nil)), settings: store.Get, done: ctx.Done()}
		d.run(nil)
		return d.approved && ctx.Err() == nil
	}
}
