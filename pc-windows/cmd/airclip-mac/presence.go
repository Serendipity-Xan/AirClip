package main

import (
	"context"
	"maps"
	"slices"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

func (a *engine) startNetwork() {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.restartNetworkLocked(command{})
}

// Each registration owns its immutable credentials, callbacks, route worker
// and limit requests. Closing a client can wait on a callback needing peerMu,
// so the worker owns Close and cancellation never waits under the mutex.
func (a *engine) restartNetworkLocked(req command) {
	// Never carry a Finder selection or its outstanding probe into the
	// next session, even if the same device ID is rediscovered there.
	a.cancelDropCheckLocked()
	if w := a.waiting; w != nil && w.req.isDrop() {
		a.cancelWaitLocked(w.id)
	}
	n := &a.netState
	a.clearInvitesLocked()
	if n.cancel != nil {
		n.cancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	wake := make(chan struct{}, 1)
	*n = networkState{ctx: ctx, cancel: cancel, session: n.session + 1, sync: wake, closed: n.closed}
	c := a.store.Network()
	a.emitNetworkLocked(req)
	if c.ServerURL != "" {
		port := a.server.Port()
		opts := relay.Options{
			Platform: protocol.PlatformMacOS, CertFP: a.server.CertFingerprint(),
			GetConfig:      func() config.Config { return c },
			GetLANAddrs:    func() []string { return lan.LocalLANAddrs(port) },
			OnStatusChange: func(st relay.Status) { a.acceptStatus(ctx, st) },
		}
		client := a.signalingClient(ctx, opts)
		n.client = client
		previous, closed := n.closed, make(chan struct{})
		n.closed = closed
		a.workers.Go(func() {
			defer close(closed)
			if previous != nil {
				<-previous
			}
			if ctx.Err() != nil {
				return
			}
			client.Start(ctx)
			<-ctx.Done()
			client.Close()
		})
	}
	a.workers.Add(1)
	go a.syncLoop(ctx, wake)
	a.requestSyncLocked()
}

func (a *engine) acceptStatus(ctx context.Context, st relay.Status) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	n := &a.netState
	if ctx.Err() != nil || ctx != n.ctx {
		return
	}
	c := a.store.Network()
	if c.ServerURL == "" {
		return
	}
	wasConnected := n.connected
	if !st.Connected {
		a.clearInvitesLocked()
	}
	n.connected, n.failed = st.Connected, st.LastError != ""
	n.devices = make(map[string]protocol.DeviceInfo)
	if st.Connected {
		now := time.Now()
		for _, p := range st.Devices {
			if !otherDevice(&c, p.DeviceID) || containsPairLink(p.Name) {
				continue
			}
			// A full directory snapshot repeats offline registrations even
			// after local removal. Only live presence can undo that removal.
			if !p.Online && c.MacRemovedDeviceIDs[p.DeviceID] {
				continue
			}
			n.devices[p.DeviceID] = p
			// Never substitute the time of this roster refresh for a missing observation.
			a.observations.observe(p.DeviceID, p.LastSeen, now)
		}
		// Persist names only. A server registration never becomes a live LAN target.
		for id, p := range n.devices {
			if _, local := a.discovered[id]; local || (!c.MacRemovedDeviceIDs[id] && c.Routes[id].Name == p.DisplayName()) {
				continue
			}
			var err error
			c, err = a.store.Update(func(next *config.Config) {
				for key, d := range n.devices {
					if _, local := a.discovered[key]; !local {
						rememberDevice(next, d)
					}
				}
			})
			if err != nil {
				a.notice("error", "无法保存服务器设备列表")
			}
			break
		}
		if !wasConnected {
			a.requestSyncLocked()
			a.wake()
		}
	}
	a.emitNetworkLocked(command{})
	a.publishDevices(c)
	a.resolveWaitLocked()
}

func (a *engine) extraHintsLocked(c config.Config) []protocol.DeviceInfo {
	hints := a.recoveryHintsLocked(c)
	for id, p := range a.netState.devices {
		if p.Online && !c.Hidden(id) {
			hints = append(hints, p)
		}
	}
	for id, r := range c.Routes {
		if r.Address != "" && r.Fingerprint != "" && !c.Hidden(id) && otherDevice(&c, id) {
			hints = append(hints, manualPeer(id, r))
		}
	}
	return hints
}

func manualPeer(id string, r config.Route) protocol.DeviceInfo {
	return protocol.DeviceInfo{DeviceID: id, Name: r.Name, LANOnly: true, LANAddrs: []string{r.Address}, LANCertFP: r.Fingerprint}
}

func (a *engine) requestSyncLocked() {
	select {
	case a.netState.sync <- struct{}{}:
	default:
	}
}

// UDP can be silent on a hotspot while the existing HTTPS route exchange
// still succeeds. Renew only the matching live entry; never import addresses,
// revive a removed peer, or replace a newer discovery with a stale snapshot.
func (a *engine) renewPresenceLocked(epoch uint64, cfg config.Config, confirmed []protocol.DeviceInfo) {
	if epoch != a.discoveryEpoch || len(confirmed) == 0 {
		return
	}
	current := a.store.Network()
	now := time.Now()
	for _, p := range confirmed {
		id := p.DeviceID
		entry, ok := a.recent[id]
		if !ok || now.Sub(entry.seen) >= presenceTTL || current.MacRemovedDeviceIDs[id] ||
			current.Hidden(id) || !current.SameRoutePeer(cfg, id) ||
			entry.peer.LANCertFP != p.LANCertFP || len(p.LANAddrs) != 1 ||
			!slices.Contains(entry.peer.LANAddrs, p.LANAddrs[0]) {
			continue
		}
		entry.seen = now
		a.recent[id] = entry
		a.observations.observe(id, now.Unix(), now)
	}
}

func (a *engine) syncLoop(ctx context.Context, wake <-chan struct{}) {
	defer a.workers.Done()
	ticker := time.NewTicker(6 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
		a.peerMu.Lock()
		if ctx.Err() != nil {
			a.peerMu.Unlock()
			return
		}
		c := a.store.Network()
		peers := slices.Collect(maps.Values(a.peers))
		hints := a.recoveryHintsLocked(c)
		epoch := a.discoveryEpoch
		a.peerMu.Unlock()

		// A virtual LAN may not support broadcast. Only promote a manual endpoint
		// after HTTPS ping proves both the saved certificate and the exact ID.
		s := sender.New(func() config.Config { return c }, a.store)
		local, stop := context.WithTimeout(ctx, 2*time.Second)
		// A slow expired endpoint must not consume the live peers' sync budget.
		var recovered []protocol.DeviceInfo
		var recoveryDone chan struct{}
		if len(hints) != 0 {
			recoveryDone = make(chan struct{})
			go func() {
				defer close(recoveryDone)
				recovered = a.recheckHints(local, s, hints)
			}()
		}
		var found []protocol.DeviceInfo
		results := make(chan protocol.DeviceInfo, len(c.Routes))
		pending := 0
		for id, r := range c.Routes {
			if r.Address == "" || r.Fingerprint == "" || c.Hidden(id) || !otherDevice(&c, id) {
				continue
			}
			pending++
			go func() {
				p := manualPeer(id, r)
				if s.RecheckLAN(local, p) == "" {
					p = protocol.DeviceInfo{}
				}
				results <- p
			}()
		}
		for range pending {
			if p := <-results; p.DeviceID != "" {
				found = append(found, p)
				if !slices.ContainsFunc(peers, func(d protocol.DeviceInfo) bool { return d.DeviceID == p.DeviceID }) {
					peers = append(peers, p)
				}
			}
		}
		if len(found) > 0 {
			a.peerMu.Lock()
			if local.Err() == nil && epoch == a.discoveryEpoch {
				current := a.store.Network()
				found = slices.DeleteFunc(found, func(p protocol.DeviceInfo) bool {
					return !current.SameRoutePeer(c, p.DeviceID) || current.MacRemovedDeviceIDs[p.DeviceID]
				})
				a.acceptDiscoveryLocked(epoch, c.Token, found)
			}
			a.peerMu.Unlock()
		}
		confirmed := s.SyncLANRoutes(local, peers)
		if len(confirmed) > 0 {
			a.peerMu.Lock()
			if local.Err() == nil {
				a.renewPresenceLocked(epoch, c, confirmed)
			}
			a.peerMu.Unlock()
		}
		if recoveryDone != nil {
			<-recoveryDone
			a.peerMu.Lock()
			if ctx.Err() == nil {
				a.recoverLocked(epoch, c, recovered)
			}
			a.peerMu.Unlock()
		}
		stop()
		if ctx.Err() != nil {
			return
		}
		err := a.store.SyncRoutesFor(ctx, c)
		a.peerMu.Lock()
		if ctx.Err() == nil {
			if a.netState.syncFailed != (err != nil) {
				a.netState.syncFailed = err != nil
				a.emitNetworkLocked(command{})
			}
			if next := a.store.Get(); !maps.Equal(c.Routes, next.Routes) {
				a.publishDevices(next)
			}
		}
		a.peerMu.Unlock()
	}
}
