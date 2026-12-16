package main

import (
	"time"

	"airclip/pc-windows/internal/protocol"
)

const presenceTTL = 15 * time.Second
const offlineWait = 15 * time.Second

type seenPeer struct {
	peer protocol.DeviceInfo
	seen time.Time
}

func (a *engine) networkChanged() {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.discoveryEpoch++
	a.recent = nil
	a.updatePeers(nil)
	a.wake()
}

func (a *engine) acceptDiscoveryLocked(epoch uint64, token string, peers []protocol.DeviceInfo) {
	if a.ctx.Err() == nil && epoch == a.discoveryEpoch && token == a.store.Get().Token {
		a.updatePeers(a.recentPeers(peers))
	}
}

// Only local discovery time extends presence. Never trust a peer's wall clock.
// Called with peerMu held. Group changes discard this map unconditionally.
func (a *engine) recentPeers(fresh []protocol.DeviceInfo) []protocol.DeviceInfo {
	now := time.Now()
	if a.recent == nil {
		a.recent = make(map[string]seenPeer)
	}
	self := a.store.Get().DeviceID
	for _, p := range fresh {
		if p.DeviceID != "" && p.DeviceID != self && p.LANCertFP != "" {
			a.recent[p.DeviceID] = seenPeer{p, now}
		}
	}
	list := make([]protocol.DeviceInfo, 0, len(a.recent))
	for id, entry := range a.recent {
		if now.Sub(entry.seen) >= presenceTTL {
			delete(a.recent, id)
			continue
		}
		list = append(list, entry.peer)
	}
	return list
}

// One slot shares the existing discovery loop. No idle timer or queue of
// clipboard contents. Resolution and cancellation linearize under peerMu.
type pendingSend struct {
	id       string
	req      command
	deadline time.Time
	timer    *time.Timer
}

func (a *engine) expiredLocked(id string) bool {
	entry, tracked := a.recent[id]
	return tracked && time.Since(entry.seen) >= presenceTTL
}
func (a *engine) livePeerLocked(id string) (protocol.DeviceInfo, bool) {
	p, ok := a.peers[id]
	if !ok || a.expiredLocked(id) {
		return protocol.DeviceInfo{}, false
	}
	return p, true
}

func (a *engine) send(req command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	c := a.store.Get()
	if req.Target == "" || req.Target == c.DeviceID || c.Hidden(req.Target) || a.ctx.Err() != nil {
		a.rejected(req, req.Target, "请选择可用的目标设备")
		return
	}
	if a.sending || a.waiting != nil {
		if req.ID != "" {
			_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		}
		a.notice("error", "请等待当前发送完成或先取消等待")
		return
	}
	if p, ok := a.livePeerLocked(req.Target); ok {
		a.startSendLocked(req, p)
		return
	}
	w := &pendingSend{id: transferID(), req: req, deadline: time.Now().Add(offlineWait)}
	a.waiting = w
	_ = a.emit(event{"event": "waiting", "id": w.id, "target": req.Target})
	w.timer = time.AfterFunc(time.Until(w.deadline), func() {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.waiting == w {
			a.resolveWaitLocked()
		}
	})
	a.wake()
}
func (a *engine) endWaitLocked() command {
	w := a.waiting
	a.waiting = nil
	w.timer.Stop()
	if a.ctx.Err() == nil {
		_ = a.emit(event{"event": "waiting", "id": ""})
	}
	return w.req
}
func (a *engine) cancelWait(id string) {
	if id == "" {
		return
	}
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.cancelWaitLocked(id)
}
func (a *engine) cancelWaitLocked(id string) {
	if a.waiting == nil || (id != "" && a.waiting.id != id) {
		return
	}
	req := a.endWaitLocked()
	if a.ctx.Err() == nil {
		if req.ID != "" {
			_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		}
		a.notice("status", "已取消等待，未发送")
	}
}
func (a *engine) resolveWaitLocked() {
	w := a.waiting
	if w == nil {
		return
	}
	if a.ctx.Err() != nil || a.store.Get().Hidden(w.req.Target) {
		a.cancelWaitLocked("")
		return
	}
	if !time.Now().Before(w.deadline) {
		a.rejected(a.endWaitLocked(), w.req.Target, "等待目标设备上线超时（15 秒），未发送")
		return
	}
	if p, ok := a.livePeerLocked(w.req.Target); ok {
		a.startSendLocked(a.endWaitLocked(), p)
	}
}
