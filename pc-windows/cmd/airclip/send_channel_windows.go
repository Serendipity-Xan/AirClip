package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

var (
	errSendOffline    = errors.New("无在线设备")
	errSendUnknown    = errors.New("无法确认设备状态，本次未发送")
	errSendLocal      = errors.New("目标在线，局域网连接失败，本次未发送")
	errSendTarget     = errors.New("指定设备不可达，本次未发送")
	errSendPermission = errors.New("没有双方允许的可用通道，本次未发送")
	errSendLimit      = errors.New("本批超过服务器暂存限制，本次未发送")
	errSendDialog     = errors.New("无法打开通道确认窗口，本次未发送")
)

type sendProbe struct {
	peer  protocol.DeviceInfo
	route int
}

func (q *windowsSends) noSendTarget(c config.Config, peers []numberedPeer) error {
	if c.ServerURL != "" && !c.Disconnect {
		st := q.status()
		if !st.Connected {
			return errSendUnknown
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

// A missing row is unknown. Re-read the server before displaying a grant
// and again after the click. A storage permit is still needed per item.
func verifySendServer(ctx context.Context, c config.Config, id string, online bool) (protocol.ServerConfigResponse, error) {
	client := sender.New(func() config.Config { return c })
	present, err := client.CheckPresence(ctx, id)
	if err != nil || present != online {
		return protocol.ServerConfigResponse{}, errSendUnknown
	}
	if online {
		return protocol.ServerConfigResponse{}, nil
	}
	limits, err := client.GetServerConfig(ctx)
	if err != nil || limits.OfflineTTLSeconds <= 0 {
		return protocol.ServerConfigResponse{}, errSendUnknown
	}
	return limits, nil
}

func (q *windowsSends) checkPublic(ctx context.Context, w *sendSelection, online bool) error {
	c := q.store.Network()
	if !w.valid(c) {
		return errSendChanged
	}
	mask := c.Allowed(w.peer) & (config.Direct | config.Relay)
	if c.Disconnect || c.ServerURL == "" || mask == 0 || !online && mask&config.Relay == 0 {
		return errSendPermission
	}
	matches := func() bool {
		st := q.status()
		return knownSendPeer(st, w.peer) && onlinePeer(st, w.peer) == online
	}
	if !matches() {
		return errSendUnknown
	}
	check, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	verify := q.verifyServer
	if verify == nil {
		// Refresh the shared route policy before showing an offer and before
		// consuming it. Cached server presence alone grants no transport.
		if err := q.store.SyncRoutesFor(check, c); err != nil {
			return errSendUnknown
		}
		c = q.store.Network()
		if !w.valid(c) {
			return errSendChanged
		}
		verify = verifySendServer
	}
	if c.Routes[w.peer].Pending() {
		return errSendPermission
	}
	limits, err := verify(check, c, w.peer, online)
	if err != nil || check.Err() != nil || !matches() {
		return errSendUnknown
	}
	current := q.store.Network()
	if !w.valid(current) || current.Routes[w.peer].Pending() {
		return errSendChanged
	}
	if !online {
		count, total, largest := w.sizes()
		if !limits.OK || limits.MaxOfflineFileBytes <= 0 || limits.MaxOfflineTotalBytes <= 0 {
			return errSendUnknown
		}
		if count == 0 || largest > limits.MaxOfflineFileBytes || total > limits.MaxOfflineTotalBytes {
			return errSendLimit
		}
	}
	return nil
}

func (q *windowsSends) channelOption(ctx context.Context, w *sendSelection, p protocol.DeviceInfo) error {
	c := q.store.Network()
	if !w.valid(c) {
		return errSendChanged
	}
	st := q.status()
	if c.ServerURL != "" && !c.Disconnect && (!knownSendPeer(st, w.peer) || onlinePeer(st, w.peer) != p.Online) {
		return errSendUnknown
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
	return q.checkPublic(ctx, w, p.Online)
}

func (q *windowsSends) disableOfferLocked(w *sendSelection, err error) {
	if w.offer.ID == "" || w.offer.Reason == err.Error() {
		return
	}
	q.seq++
	w.offer.ID = strconv.FormatUint(q.seq, 10)
	w.offer.CanStore, w.offer.CanWAN = false, false
	w.offer.Reason = err.Error()
}

func (w *sendSelection) closePrompt() {
	w.closeOnce.Do(func() { close(w.promptDone) })
}

// Only a visible, actionable choice starts the ongoing LAN recovery loop.
// No probe context or UI lifetime is inherited by the sender.
func (q *windowsSends) checkSend(ctx context.Context, w *sendSelection) (protocol.DeviceInfo, int, error) {
	var p protocol.DeviceInfo
	var route int
	shown := false
	var nextDiscovery, nextServer time.Time
	var verifiedOnline bool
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
			return p, 0, errSendChanged
		}
		var optionErr error
		if shown && p.Online == verifiedOnline && time.Now().Before(nextServer) {
			// Do not republish an old grant after a transient loss of presence.
			st := q.status()
			if !knownSendPeer(st, w.peer) || onlinePeer(st, w.peer) != p.Online {
				optionErr = errSendUnknown
			} else if o := q.waiting(); o == nil || o.Reason != "" {
				nextServer = time.Time{}
			}
		}
		if optionErr == nil && (!shown || p.Online != verifiedOnline || !time.Now().Before(nextServer)) {
			optionErr = q.channelOption(ctx, w, p)
			if optionErr == nil {
				verifiedOnline, nextServer = p.Online, time.Now().Add(6*time.Second)
			}
		}
		if err := optionErr; err != nil {
			nextServer = time.Time{}
			if !shown || errors.Is(err, errSendChanged) {
				return p, 0, err
			}
			q.mu.Lock()
			if q.pending == w {
				q.disableOfferLocked(w, err)
			}
			q.mu.Unlock()
		} else {
			if !shown {
				if err := w.checkContent(); err != nil {
					return p, 0, err
				}
			}
			if ctx.Err() != nil || !w.valid(q.store.Network()) || w.expired() {
				return p, 0, errSendChanged
			}
			q.publish(w, p, !p.Online)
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
		}
		w.discovered = nil
		select {
		case <-ctx.Done():
		case <-time.After(1200 * time.Millisecond):
		}
	}
	return p, 0, errSendChanged
}
