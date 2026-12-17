package main

import (
	"context"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Only a verified phone pull can queue this reverse transfer. Never wait for
// another device, create an offline grant or expand a Finder folder.
func (a *engine) queueRemoteLocked(req command) protocol.ClipboardSnapshot {
	if a.sending || a.waiting != nil {
		return protocol.ClipboardSnapshot{Kind: "error", Message: "正在发送其他内容，请稍后再试"}
	}
	c := a.store.Network()
	p := a.netState.devices[req.Target]
	if p.Online && a.directAvailableLocked(c, req.Target) {
		s := sender.NewDirectSender(a.store, c, p.DeviceID, a.stunServers, a.includeLoopback)
		a.dispatchSendLocked(a.netState.ctx, req, p, s, protocol.ModeP2P)
	} else if p.Online && p.DeviceID == req.Target && canStore(c, p.DeviceID) && req.Kind == "files" {
		p.LANOnly = false
		s := sender.NewOnlineSender(a.store.Network, c, p.DeviceID)
		a.dispatchSendLocked(a.netState.ctx, req, p, s, protocol.ModeStream)
	} else {
		return protocol.ClipboardSnapshot{Kind: "error", Message: "请求设备未连接或未启用所需通道"}
	}
	return protocol.ClipboardSnapshot{Kind: "queued", Message: "已接纳请求，等待传输完成"}
}

// The live clipboard endpoint has no phone-side commit. Its acknowledgement
// proves only a response to the pending request, never a pasteboard write.
func (a *engine) remoteResponse(session context.Context, peer, kind string, n int, err error) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	if session != a.netState.ctx || session.Err() != nil {
		return
	}
	v := transfer.View{Sending: true, Peer: a.netState.devices[peer].DisplayName(), Route: protocol.ModeStream, Size: int64(n), Bytes: int64(n), State: "responded"}
	if err != nil {
		v.State = transfer.Failed
		v.Note = sender.ErrDeliveryUnconfirmed.Error()
		v.Bytes = 0
	}
	a.emitTransfer(transferID(), &tracking{target: peer, kind: kind}, v)
}
