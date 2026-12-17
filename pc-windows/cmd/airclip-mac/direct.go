package main

import (
	"context"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

const directFailure = "P2P 直连未完成，未上传服务器。请检查双方通道和网络"

func (a *engine) directAvailableLocked(c config.Config, id string) bool {
	n := &a.netState
	peer := n.devices[id]
	return n.connected && n.ctx != nil && n.ctx.Err() == nil && peer.DeviceID == id && peer.Online && otherDevice(&c, id) && !c.Hidden(id) && c.Token != "" && c.Allowed(id)&config.Direct != 0 && c.Routes[id].Conflict == 0
}

func (a *engine) signalingClient(ctx context.Context, opts relay.Options) *relay.Client {
	if a.receiver == nil {
		return relay.NewControlClient(opts)
	}
	opts.Store = a.store
	opts.Ingestor = &sessionReceiver{macReceiver: a.receiver, ctx: ctx}
	opts.P2PSTUNServers = a.stunServers
	opts.P2PIncludeLoopback = a.includeLoopback
	opts.OnClipboardPull = func(request context.Context, peer string, auth config.Config, pending func() bool) protocol.ClipboardSnapshot {
		return a.readSnapshot(request, ctx, peer, auth, pending)
	}
	opts.OnClipboardSent = func(peer, kind string, n int, err error) { a.remoteResponse(ctx, peer, kind, n, err) }
	opts.OnRelayCommitted = func(m protocol.TransferMeta) { a.acceptReceipt(ctx, m) }
	return relay.NewSessionClient(opts, func(auth config.Config, peer string) bool {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		c := a.store.Network()
		return ctx == a.netState.ctx && auth.Token == c.Token && auth.GroupGeneration == c.GroupGeneration && auth.ServerURL == c.ServerURL && auth.DeviceID == c.DeviceID && a.directAvailableLocked(c, peer)
	}, func(auth config.Config, m protocol.TransferMeta) bool {
		return ctx.Err() == nil && relayAllowed(a.store.Network(), auth, m)
	}, func(m protocol.TransferMeta) { a.inviteRelay(ctx, m) })
}

// A transport owns its wire ID and authorization snapshot. Only a fresh
// local handle is exposed to the aggregator and the native control pipe.
type sessionReceiver struct {
	*macReceiver
	ctx context.Context
}

func (r *sessionReceiver) BeginIncoming(meta protocol.TransferMeta, group string) (protocol.TransferMeta, *transfer.Task) {
	r.peerMu.Lock()
	defer r.peerMu.Unlock()
	c := r.store.Network()
	allowed := meta.Mode == protocol.ModeP2P && r.directAvailableLocked(c, meta.FromDeviceID)
	if meta.Mode == protocol.ModeStream || meta.Mode == protocol.ModeOffline {
		allowed = relayAllowed(c, c, meta)
	}
	if r.ctx != r.netState.ctx || r.ctx.Err() != nil || !allowed {
		return protocol.TransferMeta{}, nil
	}
	return r.beginIncomingLocked(meta, group)
}

func (a *engine) startDirectLocked(req command, c config.Config, deadline time.Time) {
	peer := a.netState.devices[req.Target]
	if alias := c.Aliases[req.Target]; alias != "" {
		peer.Name = alias
	}
	s := sender.NewDirectSender(a.store, c, req.Target, a.stunServers, a.includeLoopback)
	s.SetDirectSetupDeadline(deadline)
	session := a.netState.ctx
	if req.Op == "send" && canStore(c, req.Target) {
		s.OnDirectUnavailable = func(ctx context.Context) *sender.Sender {
			return a.awaitStorage(ctx, session, req, deadline)
		}
	}
	a.dispatchSendLocked(session, req, peer, s, protocol.ModeP2P)
}

// The original sender owns the prepared files and task instances. The choice
// can supply only a new grant, never new data, extra time or a second send.
func (a *engine) awaitStorage(ctx, session context.Context, req command, deadline time.Time) *sender.Sender {
	a.peerMu.Lock()
	w := &pendingSend{id: transferID(), req: req, deadline: deadline, continuation: make(chan *sender.Sender, 1)}
	if ctx.Err() != nil || session != a.netState.ctx || session.Err() != nil || a.waiting != nil || !time.Now().Before(deadline) || a.offerFor(w, a.store.Network()).server == "" {
		a.peerMu.Unlock()
		return nil
	}
	a.waiting = w
	a.armWaitLocked(w)
	a.peerMu.Unlock()
	select {
	case next := <-w.continuation:
		return next
	case <-ctx.Done():
		a.peerMu.Lock()
		if a.waiting == w {
			a.endWaitLocked()
		}
		a.peerMu.Unlock()
		return nil
	}
}
