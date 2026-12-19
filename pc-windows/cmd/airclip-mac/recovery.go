package main

import (
	"context"
	"net/netip"
	"slices"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// A hint lives only in this process and network, for at most one minute
// from the last authenticated contact. Failures and refreshes never extend it.
const recoveryTTL = time.Minute

func (a *engine) rememberHintLocked(c config.Config, entry seenPeer, now time.Time) {
	id := entry.peer.DeviceID
	if now.Sub(entry.seen) >= recoveryTTL || !otherDevice(&c, id) || c.Hidden(id) ||
		c.Routes[id].Address != "" || len(entry.peer.LANAddrs) == 0 || entry.peer.LANCertFP == "" {
		return
	}
	if a.recovery == nil {
		a.recovery = make(map[string]seenPeer)
	}
	a.recovery[id] = entry
}

func (a *engine) recoveryHintsLocked(c config.Config) []protocol.DeviceInfo {
	var hints []protocol.DeviceInfo
	for id, entry := range a.recovery {
		if time.Since(entry.seen) >= recoveryTTL || c.Hidden(id) || c.Routes[id].Address != "" {
			delete(a.recovery, id)
			continue
		}
		hints = append(hints, entry.peer)
	}
	return hints
}

// Piggyback on the existing route sync. No policy writes, file sends or
// new polling timer. Only the verified address can replace an expired hint.
func (a *engine) recheckHints(ctx context.Context, s *sender.Sender, hints []protocol.DeviceInfo) []protocol.DeviceInfo {
	if len(hints) == 0 {
		return nil
	}
	onLink := lan.LocalHintIPs(hints)
	results := make(chan protocol.DeviceInfo, len(hints))
	pending := 0
	for _, p := range hints {
		var addrs []string
		for _, raw := range p.LANAddrs {
			ap, err := netip.ParseAddrPort(raw)
			if err == nil && ap.Port() != 0 && (onLink[ap.Addr().String()] || (a.includeLoopback && ap.Addr().IsLoopback())) {
				addrs = append(addrs, raw)
			}
		}
		if len(addrs) == 0 {
			continue
		}
		p.LANAddrs, p.LANOnly = addrs, true
		pending++
		go func() {
			addr := s.RecheckLAN(ctx, p)
			if addr == "" {
				results <- protocol.DeviceInfo{}
				return
			}
			p.LANAddrs = []string{addr}
			results <- p
		}()
	}
	var verified []protocol.DeviceInfo
	for range pending {
		if p := <-results; p.DeviceID != "" {
			verified = append(verified, p)
		}
	}
	return verified
}

func (a *engine) recoverLocked(epoch uint64, cfg config.Config, verified []protocol.DeviceInfo) {
	if epoch != a.discoveryEpoch || len(verified) == 0 {
		return
	}
	current := a.store.Network()
	var fresh []protocol.DeviceInfo
	for _, p := range verified {
		id := p.DeviceID
		entry, ok := a.recovery[id]
		if ok && time.Since(entry.seen) < recoveryTTL && current.SameRoutePeer(cfg, id) && !current.Hidden(id) &&
			entry.peer.LANCertFP == p.LANCertFP && len(p.LANAddrs) == 1 && slices.Contains(entry.peer.LANAddrs, p.LANAddrs[0]) {
			fresh = append(fresh, p)
		}
	}
	if len(fresh) > 0 {
		a.acceptDiscoveryLocked(epoch, cfg.Token, fresh)
	}
}
