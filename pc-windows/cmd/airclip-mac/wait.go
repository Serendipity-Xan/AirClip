package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

const presenceTTL = 15 * time.Second
const offlineWait = 15 * time.Second

type seenPeer struct {
	peer         protocol.DeviceInfo
	seen         time.Time
	platformSeen time.Time // Last explicit platform, never refreshed by a bare ping.
}

// Explicit refresh discards old presence while retaining unicast hints for
// one signed discovery round. Background scans still tolerate short misses.
func (a *engine) refreshDiscovery() {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.discoveryEpoch++
	c, now := a.store.Get(), time.Now()
	for id, p := range a.peers {
		a.refreshHints = append(a.refreshHints, p)
		if entry, ok := a.recent[id]; ok {
			a.rememberHintLocked(c, entry, now)
		}
	}
	a.recent, a.discovered, a.peers = nil, nil, nil
	a.emitNetworkLocked(command{})
	a.requestSyncLocked()
	a.wake()
}

func (a *engine) networkChanged() {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.discoveryEpoch++
	a.recent, a.refreshHints, a.recovery = nil, nil, nil
	if a.netState.cancel != nil {
		a.restartNetworkLocked(command{})
	}
	a.updatePeers(nil)
	a.wake()
}

func (a *engine) acceptDiscoveryLocked(epoch uint64, token string, peers []protocol.DeviceInfo) {
	if a.ctx.Err() == nil && epoch == a.discoveryEpoch && token == a.store.Get().Token {
		previous := a.peers
		a.updatePeers(a.recentPeers(peers))
		for id := range a.peers {
			if _, ok := previous[id]; !ok {
				a.requestSyncLocked()
				break
			}
		}
	}
}

// Only local discovery time extends presence. Never trust a peer's wall clock.
// Called with peerMu held. Group changes discard this map unconditionally.
func (a *engine) recentPeers(fresh []protocol.DeviceInfo) []protocol.DeviceInfo {
	now := time.Now()
	if a.recent == nil {
		a.recent = make(map[string]seenPeer)
	}
	c := a.store.Get()
	for _, p := range fresh {
		// A rejected reply must not displace a verified peer before its TTL.
		if validLANPeer(&c, p) {
			delete(a.recovery, p.DeviceID)
			entry := seenPeer{peer: p, seen: now}
			if p.Platform != "" {
				entry.platformSeen = now
			} else if old, ok := a.recent[p.DeviceID]; ok && p.LANOnly && !c.Hidden(p.DeviceID) &&
				!c.MacRemovedDeviceIDs[p.DeviceID] && old.peer.DeviceID == p.DeviceID &&
				now.Sub(old.seen) < presenceTTL && now.Sub(old.platformSeen) < presenceTTL &&
				strings.EqualFold(old.peer.LANCertFP, p.LANCertFP) && len(p.LANAddrs) == 1 &&
				c.Routes[p.DeviceID].Address == p.LANAddrs[0] && slices.Contains(old.peer.LANAddrs, p.LANAddrs[0]) {
				// The manual endpoint proves reachability but reports no platform.
				// Preserve only the still-fresh platform, never the old addresses.
				entry.peer.Platform, entry.platformSeen = old.peer.Platform, old.platformSeen
			}
			a.recent[p.DeviceID] = entry
			a.observations.observe(p.DeviceID, now.Unix(), now)
		}
	}
	list := make([]protocol.DeviceInfo, 0, len(a.recent))
	for id, entry := range a.recent {
		if now.Sub(entry.seen) >= presenceTTL {
			a.rememberHintLocked(c, entry, now)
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
	continuation chan *sender.Sender // non-nil after direct negotiation, immutable batch
	offer        storageOffer
	id           string
	req          command
	deadline     time.Time
	timer        *time.Timer
	cancelProbe  context.CancelFunc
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

func (req command) isDrop() bool {
	return req.Op == "send" && req.Kind == "files" && req.ID == "" && req.StartedAtMs > 0
}

// Preserve the first selection's order and spelling. Do not follow links or
// collapse distinct files on case-sensitive volumes.
func (req *command) mergeDrop(add command) {
	seen := make(map[string]bool, len(req.Paths)+len(add.Paths))
	for _, path := range req.Paths {
		seen[filepath.Clean(path)] = true
	}
	for i, path := range add.Paths {
		key := filepath.Clean(path)
		if !seen[key] {
			seen[key] = true
			req.Paths = append(req.Paths, path)
			req.approved = append(req.approved, add.approved[i])
		}
	}
}

func (a *engine) send(req command) {
	if req.isDrop() {
		a.queueDrop(req, (*command).captureSelection)
		return
	}
	// File metadata on a network volume can block. Keep it outside peerMu.
	if req.Kind == "files" {
		req.captureSelection(a.ctx)
	}
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.sendLocked(req, time.Now().Add(offlineWait))
}

func (a *engine) validSendLocked(req command) bool {
	c := a.store.Get()
	if req.GroupEpoch != a.groupEpoch {
		// Do not turn a stale command into a retryable record in the new group.
		if req.ID != "" {
			_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		}
		a.notice("error", "设备组已重新导入，请重新选择接收设备")
		return false
	}
	if req.isDrop() && (req.Session != a.netState.session || a.netState.ctx != nil && a.netState.ctx.Err() != nil || c.MacRemovedDeviceIDs[req.Target]) {
		a.notice("error", "连接或设备已更改，请重新选择接收设备")
		return false
	}
	if req.Target == "" || req.Target == c.DeviceID || c.Hidden(req.Target) || a.ctx.Err() != nil {
		a.rejected(req, req.Target, "请选择可用的目标设备")
		return false
	}
	return true
}

func (a *engine) sendLocked(req command, deadline time.Time) {
	if !a.validSendLocked(req) {
		return
	}
	now := time.Now()
	if w := a.waiting; w != nil && !now.Before(w.deadline) {
		a.resolveWaitLocked()
	}
	if req.isDrop() && !now.Before(deadline) {
		a.rejected(req, req.Target, waitTimeout)
		return
	}
	if req.Kind == "files" && len(req.approved) == 0 {
		a.rejected(req, req.Target, "无法读取所选文件或文件夹，请重新选择")
		return
	}
	if a.sending || a.waiting != nil || a.checking != nil {
		if req.ID != "" {
			_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		}
		a.notice("error", sendBusy)
		return
	}
	// A continuation is not a new send. Never offer another route, even if
	// the selected device is currently reachable only through the server.
	if req.LANResume != "" {
		p, ok := a.livePeerLocked(req.Target)
		if !ok || req.ID == "" || req.Op != "send" || req.Kind != "files" || len(req.approved) != 1 || !req.approved[0].Mode().IsRegular() || req.RetryFolder {
			a.rejected(req, req.Target, "请确认原设备在局域网在线并选择原文件")
			return
		}
		a.startSendLocked(req, p)
		return
	}
	c := a.store.Get()
	// A cached LAN endpoint can outlive the phone's connection. Probe it
	// before giving up the wait for P2P or an explicit storage choice.
	if p, ok := a.livePeerLocked(req.Target); ok && !req.isDrop() && !canStore(c, req.Target) && !canWaitForDirect(c, req.Target) {
		a.startSendLocked(req, p)
		return
	}
	w := &pendingSend{id: transferID(), req: req, deadline: deadline}
	a.waiting = w
	a.armWaitLocked(w)
	a.resolveWaitLocked()
	a.wake()
}

const waitTimeout = "等待目标设备上线超时（15 秒），未发送"

func (a *engine) armWaitLocked(w *pendingSend) {
	a.refreshOfferLocked(w, a.store.Get(), true)
	w.timer = time.AfterFunc(time.Until(w.deadline), func() {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.waiting == w {
			a.resolveWaitLocked()
		}
	})
}
func (a *engine) endWaitLocked() command {
	w := a.waiting
	// Any in-flight append belongs exclusively to this wait.
	a.cancelDropCheckLocked()
	a.waiting = nil
	w.timer.Stop()
	if w.continuation != nil {
		close(w.continuation)
	}
	if w.cancelProbe != nil {
		w.cancelProbe()
	}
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
	if id == "" {
		a.cancelDropCheckLocked()
	}
	if a.waiting == nil || (id != "" && a.waiting.id != id) {
		return
	}
	if a.waiting.continuation != nil {
		a.taskMu.Lock()
		for _, row := range a.active {
			if row.last.Sending && row.target == a.waiting.req.Target {
				row.task.Control(transfer.Cancelled)
			}
		}
		a.taskMu.Unlock()
		a.endWaitLocked()
		return
	}
	req := a.endWaitLocked()
	if a.ctx.Err() == nil {
		if req.ID != "" {
			_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		}
		if req.isDrop() {
			a.notice("status", "已取消等待，本批及追加的文件均未发送")
		} else {
			a.notice("status", "已取消等待，未发送")
		}
	}
}

// Discovery can keep a silent phone visible for the whole wait. Only retry
// read-only pings on discovery ticks. Once handed to the sender, never replay.
func (a *engine) probeWaitingPeerLocked(w *pendingSend, p protocol.DeviceInfo) {
	ctx, cancel := context.WithCancel(a.ctx)
	w.cancelProbe = cancel
	epoch := a.discoveryEpoch
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		defer cancel()
		ready := sender.New(a.lanConfig, a.store).LANReachable(ctx, p)
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.waiting != w {
			return
		}
		w.cancelProbe = nil
		if a.ctx.Err() != nil || !time.Now().Before(w.deadline) || a.store.Get().Hidden(w.req.Target) {
			a.resolveWaitLocked()
			return
		}
		// The append may have arrived while this ping was in flight.
		if a.checking != nil && a.checking.wait == w {
			return
		}
		current, live := a.livePeerLocked(p.DeviceID)
		if ready && live && a.store.Get().Allowed(w.req.Target)&config.Local != 0 && epoch == a.discoveryEpoch && current.LANCertFP == p.LANCertFP && slices.Equal(current.LANAddrs, p.LANAddrs) {
			a.startSendLocked(a.endWaitLocked(), current)
		} else if epoch == a.discoveryEpoch {
			c := a.store.Get()
			if a.directAvailableLocked(c, w.req.Target) {
				a.startDirectLocked(a.endWaitLocked(), c, w.deadline)
			}
		}
	}()
}

// Signaling and peer presence can recover before the original deadline.
func canWaitForDirect(c config.Config, id string) bool {
	return otherDevice(&c, id) && !c.Hidden(id) && c.Token != "" && c.Allowed(id)&config.Direct != 0 && c.Routes[id].Conflict == 0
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
	if w.continuation != nil {
		if !time.Now().Before(w.deadline) || w.offer.key == "" {
			a.endWaitLocked()
		}
		return
	}
	if !time.Now().Before(w.deadline) {
		check := a.checking
		a.rejected(a.endWaitLocked(), w.req.Target, waitTimeout)
		if check != nil && check.wait == w {
			a.rejected(check.req, w.req.Target, waitTimeout)
		}
		return
	}
	if a.checking != nil && a.checking.wait == w {
		return // finishDropLocked will re-evaluate both LAN and direct.
	}
	c := a.store.Get()
	if p, ok := a.livePeerLocked(w.req.Target); ok && c.Allowed(w.req.Target)&config.Local != 0 {
		if !w.req.isDrop() && w.offer.key == "" && !canWaitForDirect(c, w.req.Target) {
			a.startSendLocked(a.endWaitLocked(), p)
		} else if w.cancelProbe == nil {
			a.probeWaitingPeerLocked(w, p)
		}
	} else if a.directAvailableLocked(c, w.req.Target) {
		a.startDirectLocked(a.endWaitLocked(), c, w.deadline)
	}
}
