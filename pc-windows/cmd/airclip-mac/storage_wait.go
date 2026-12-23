package main

import (
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

const storageFailure = "公网暂存未完成，请检查服务器是否支持逐批授权、通道设置及暂存限额"

// The offer stays in this process and AppKit. It is neither a server permit
// nor an authorization to forward a peer's clipboard request.
type storageOffer struct {
	key, server, device string
	generation, session uint64
}

func canStore(c config.Config, target string) bool {
	return otherDevice(&c, target) && !c.Hidden(target) && c.Token != "" && c.Allowed(target)&config.Relay != 0 && c.Routes[target].Conflict == 0
}

func (a *engine) offerFor(w *pendingSend, c config.Config) storageOffer {
	if w.req.Op != "send" || w.req.GroupEpoch != a.groupEpoch || !canStore(c, w.req.Target) {
		return storageOffer{}
	}
	if _, known := a.knownDevices(&c)[w.req.Target]; !known {
		return storageOffer{}
	}
	return storageOffer{server: c.ServerURL, device: c.DeviceID, generation: c.GroupGeneration, session: a.netState.session}
}

func (a *engine) refreshOfferLocked(w *pendingSend, c config.Config, selectionChanged bool) {
	next := a.offerFor(w, c)
	old := w.offer
	old.key = ""
	if !selectionChanged && next == old {
		return
	}
	if next.server != "" {
		next.key = transferID()
	}
	w.offer = next
	e := event{"event": "waiting", "id": w.id, "target": w.req.Target}
	if w.req.isDrop() || next.key != "" {
		e["deadlineMs"], e["total"] = w.deadline.UnixMilli(), max(1, len(w.req.Paths))
	}
	if next.key != "" {
		e["storageOffer"] = next.key
	}
	_ = a.emit(e)
}

// Consume the exact displayed selection under the same lock as LAN handoff,
// timeout, append and cancellation. Never take new content from the click.
func (a *engine) storeWait(choice command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	w := a.waiting
	if w == nil || choice.ID != w.id || choice.Target != w.req.Target || choice.StorageOffer == "" || choice.StorageOffer != w.offer.key {
		return
	}
	if a.ctx.Err() != nil || !time.Now().Before(w.deadline) {
		a.resolveWaitLocked()
		return
	}
	c := a.store.Get()
	offer := w.offer
	offer.key = ""
	if a.sending != (w.continuation != nil) || offer != a.offerFor(w, c) {
		a.refreshOfferLocked(w, c, false)
		return
	}
	peer := a.knownDevices(&c)[w.req.Target]
	if peer.DeviceID != w.req.Target {
		return
	}
	if alias := c.Aliases[peer.DeviceID]; alias != "" {
		peer.Name = alias
	}
	peer.LANOnly = false
	ctx := a.netState.ctx
	if ctx == nil {
		ctx = a.ctx
	}
	if ctx.Err() != nil {
		return
	}
	peer.Online = a.netState.devices[peer.DeviceID].Online
	s := sender.NewStorageSender(a.store.Network, c, peer.DeviceID)
	if peer.Online {
		s.EnableOnlineRelay()
	}
	if w.continuation != nil {
		w.continuation <- s
		a.endWaitLocked()
		return
	}
	// This click covers only the displayed selection. Settle an unfinished
	// append separately in history before the sender can report success.
	if check := a.checking; check != nil && check.wait == w {
		a.stopDropCheckLocked()
		a.rejected(check.req, w.req.Target, appendNotStored)
	}
	a.dispatchSendLocked(ctx, a.endWaitLocked(), peer, s, protocol.ModeOffline)
}
