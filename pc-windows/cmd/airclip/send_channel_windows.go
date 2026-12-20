package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

var (
	errSendOffline     = errors.New("无在线设备")
	errSendUnknown     = errors.New("暂时查不到对方状态，本次未发送")
	errSendServer      = errors.New("无法连接服务器，本次未发送")
	errSendSync        = errors.New("通道权限同步失败，本次未发送")
	errSendIdentity    = errors.New("目标设备身份冲突，本次未发送")
	errSendWentOffline = errors.New("设备已离线，本次未发送，请重新发送")
	errSendQuota       = errors.New("无法核实服务器暂存额度，本次未发送")
	errSendLocal       = errors.New("目标在线，局域网连接失败，本次未发送")
	errSendTarget      = errors.New("指定设备不可达，本次未发送")
	errSendPermission  = errors.New("没有双方允许的可用通道，本次未发送")
	errSendLimit       = errors.New("服务器暂存额度不足或文件过大，本次未发送")
	errSendDialog      = errors.New("无法打开通道确认窗口，本次未发送")
)

type sendProbe struct {
	peer  protocol.DeviceInfo
	route int
}

func (q *windowsSends) noSendTarget(c config.Config, peers []numberedPeer) error {
	if c.ServerURL != "" && !c.Disconnect {
		st := q.status()
		if !st.Connected {
			return errSendServer
		}
		for _, p := range peers {
			if !knownSendPeer(st, p.DeviceID) || onlinePeer(st, p.DeviceID) {
				return errSendUnknown
			}
		}
	}
	return errSendOffline
}

func (w *sendSelection) sizes() (int, int64, int64) {
	switch w.content.Kind {
	case clipboard.ContentFiles:
		var total, largest int64
		for _, f := range w.approved {
			if f == nil || f.Size() < 0 || f.Size() > math.MaxInt64-total {
				return 0, 0, 0
			}
			total += f.Size()
			largest = max(largest, f.Size())
		}
		return len(w.approved), total, largest
	case clipboard.ContentImage:
		n := int64(len(w.content.PNGBytes))
		return 1, n, n
	default:
		n := int64(len(w.content.Text))
		return 1, n, n
	}
}

func (w *sendSelection) detail() string {
	count, total, _ := w.sizes()
	size := fmt.Sprintf("%d B", total)
	for i, unit := range []string{"KB", "MB", "GB", "TB"} {
		factor := int64(1) << (10 * (i + 1))
		if total < factor {
			break
		}
		size = fmt.Sprintf("%.1f %s", float64(total)/float64(factor), unit)
	}
	return fmt.Sprintf("%d 件 · %s", count, size)
}

func (w *sendSelection) checkContent() error {
	count, total, _ := w.sizes()
	if count == 0 || total == 0 && w.content.Kind != clipboard.ContentFiles {
		return errDraftSource
	}
	if w.content.Kind != clipboard.ContentFiles {
		return nil
	}
	files, err := clipboard.ApproveFiles(w.content.Files)
	if err != nil || len(files) != count {
		return errDraftSource
	}
	for i, f := range files {
		before := w.approved[i]
		if !os.SameFile(before, f) || before.Size() != f.Size() || !before.ModTime().Equal(f.ModTime()) {
			return errDraftSource
		}
	}
	return nil
}

// A roster is a hint only. A missing row is never proof of offline status.
func (w *sendSelection) presence(st relay.Status) (bool, error) {
	if !st.Connected {
		return false, errSendServer
	}
	found, online := false, false
	for _, d := range st.Devices {
		if d.DeviceID != w.peer {
			continue
		}
		if found || !w.matchesPin(d.LANCertFP) {
			return false, errSendIdentity
		}
		found, online = true, d.Online
	}
	if !found {
		return false, errSendUnknown
	}
	return online, nil
}

func (q *windowsSends) checkPublic(ctx context.Context, w *sendSelection, online bool) error {
	choice := explicitStorage
	if online {
		choice = explicitWAN
	}
	actual, err := q.publicState(ctx, w, choice)
	if err == nil && online != actual {
		return errSendUnknown
	}
	return err
}

// Synchronize policy first so a revoked selection never queries a new group.
// Each request gets its own budget. Only offline storage needs a quota read.
func (q *windowsSends) publicState(ctx context.Context, w *sendSelection, choice int) (bool, error) {
	c := q.store.Network()
	if !w.valid(c) {
		return false, errSendChanged
	}
	mask := c.Allowed(w.peer) & (config.Direct | config.Relay)
	if c.Disconnect || c.ServerURL == "" || mask == 0 || choice == explicitStorage && mask&config.Relay == 0 {
		return false, errSendPermission
	}
	if _, err := q.rosterHint(w); err != nil {
		w.trace.record("preflight", "push", time.Now(), err)
		return false, err
	}
	if q.verifyServer == nil {
		start := time.Now()
		syncCtx, stop := context.WithTimeout(ctx, sendQueryBudget)
		syncCtx, observed := directhttp.Capture(syncCtx)
		err := q.store.SyncRoutesFor(syncCtx, c)
		if syncCtx.Err() != nil {
			err = syncCtx.Err()
		}
		stop()
		if errors.Is(err, config.ErrRouteNetwork) {
			err = errSendServer
		}
		w.trace.record("policy", observed.Source(), start, err)
		if err == errSendServer {
			return false, err
		}
		if err != nil {
			return false, errSendSync
		}
		c = q.store.Network()
	}
	return q.resolvePublic(ctx, w, c, choice)
}

func (q *windowsSends) channelOption(ctx context.Context, w *sendSelection, p *protocol.DeviceInfo) error {
	c := q.store.Network()
	if !w.valid(c) {
		return errSendChanged
	}
	if c.Allowed(w.peer)&(config.Direct|config.Relay) == 0 {
		if p.Online || p.LANFound {
			return errSendLocal
		}
		peers, _ := q.candidates(c, w.discovered)
		if hasSendPeer(peers, w.peer) {
			return errSendTarget
		}
		return q.noSendTarget(c, peers)
	}
	online, err := q.publicState(ctx, w, 0)
	if err == nil {
		p.Online = online
	}
	return err
}

func (w *sendSelection) closePrompt() {
	if w.promptDone != nil {
		w.closeOnce.Do(func() { close(w.promptDone) })
	}
}

// Only a visible, actionable choice starts the ongoing LAN recovery loop.
// No probe context or UI lifetime is inherited by the sender.
func (q *windowsSends) checkSend(ctx context.Context, w *sendSelection) (protocol.DeviceInfo, int, error) {
	var p protocol.DeviceInfo
	var route int
	shown := false
	var nextDiscovery, nextServer time.Time
	var verifiedOnline, unknown bool
	for ctx.Err() == nil && w.valid(q.store.Network()) && !w.expired() {
		if w.first != nil {
			p, route = w.first.peer, w.first.route
			w.first = nil
		} else {
			// Reuse the live LAN snapshot between discovery sweeps. Even a
			// long-lived, obscured dialog should not broadcast every tick.
			if shown {
				if time.Now().Before(nextDiscovery) {
					w.discovered = []protocol.DeviceInfo{}
				} else {
					nextDiscovery = time.Now().Add(6 * time.Second)
				}
			}
			attempt, cancel := context.WithTimeout(ctx, time.Second)
			p, route = q.probe(attempt, w)
			cancel()
		}
		if ctx.Err() != nil || route == config.Local {
			return p, route, nil
		}
		if p.DeviceID != w.peer {
			return p, 0, errSendIdentity
		}
		var optionErr error
		refresh := !shown || !time.Now().Before(nextServer)
		if !refresh {
			hint, err := q.rosterHint(w)
			if err != nil {
				w.trace.record("offer", "push_refresh", time.Now(), err)
				return p, 0, err
			}
			// Display only. A click never reuses this snapshot as authority.
			refresh = hint != w.proof.hint
			p.Online = verifiedOnline
			if unknown {
				optionErr = errSendUnknown
			}
		}
		if refresh {
			optionErr = q.channelOption(ctx, w, &p)
			verifiedOnline, nextServer = p.Online, time.Now().Add(6*time.Second)
		}
		// Unknown presence can solicit intent only. Never pass this hint to
		// a sender. A consumed click must get a new, affirmative result.
		unknown = optionErr == errSendUnknown && w.auth.Allowed(w.peer)&config.Relay != 0
		if unknown {
			p.Online = false
		} else if optionErr != nil {
			return p, 0, optionErr
		}
		if !shown {
			if err := w.checkContent(); err != nil {
				return p, 0, err
			}
		}
		if ctx.Err() != nil || !w.valid(q.store.Network()) || w.expired() {
			return p, 0, errSendChanged
		}
		q.publishOption(w, p, !p.Online, unknown)
		if !shown && ctx.Err() == nil {
			open := q.prompt
			if open == nil {
				open = showSendChannel
			}
			if err := open(q, w); err != nil {
				return p, 0, err
			}
			shown = true
		}
		w.discovered = nil
		select {
		case <-ctx.Done():
		case <-time.After(1200 * time.Millisecond):
		}
	}
	return p, 0, errSendChanged
}
