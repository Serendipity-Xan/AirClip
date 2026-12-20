package main

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

const (
	lanRefreshSeconds = 10
	lanCheckSeconds   = 8
	lanLiveSeconds    = 15
	lanHintSeconds    = 60
)

// Each authenticated observation replaces the entire entry. Pointer equality
// therefore guards against both a newer UDP reply and eviction during HTTPS.
type windowsLANEntry struct {
	peer       protocol.DeviceInfo
	retryAfter int64
	checking   bool
}

type windowsLANCache struct {
	mu         sync.Mutex
	generation uint64
	flight     *lanRefresh
	conflicts  map[string]int64
	peers      map[string]*windowsLANEntry
	current    func() config.Config
	udp        func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string)
	onLink     func([]protocol.DeviceInfo) map[string]bool
	now        func() time.Time
	onVisible  func()
}

func newWindowsLANCache(current func() config.Config) *windowsLANCache {
	return &windowsLANCache{
		conflicts: make(map[string]int64), generation: current().GroupGeneration, peers: make(map[string]*windowsLANEntry),
		current: current, udp: lan.DiscoverPeersForCache, onLink: lan.LocalHintIPs, now: time.Now,
	}
}

func canRecoverLAN(c config.Config, p protocol.DeviceInfo) bool {
	id := p.DeviceID
	r := c.Routes[id]
	return id != "" && id != c.DeviceID && !c.Hidden(id) && !c.WindowsRemoved(id) && c.Allowed(id)&config.Local != 0 &&
		r.Conflict == 0 && r.Address == "" && (r.Fingerprint == "" || strings.EqualFold(r.Fingerprint, p.LANCertFP)) &&
		p.LANCertFP != "" && len(p.LANAddrs) != 0
}

func (l *windowsLANCache) changed(c config.Config) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c.GroupGeneration > l.generation {
		clear(l.peers)
		clear(l.conflicts)
		l.generation = c.GroupGeneration
	} else if c.GroupGeneration == l.generation {
		for id, e := range l.peers {
			if !canRecoverLAN(c, e.peer) {
				delete(l.peers, id)
			}
		}
	}
}

// A collision invalidates the identity, including addresses retained outside
// this cache (server registrations and selections made before discovery).
func (l *windowsLANCache) conflicted(c config.Config, id string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return c.GroupGeneration == l.generation && l.conflicts[id] > l.now().Unix()
}

func (l *windowsLANCache) snapshot() []protocol.DeviceInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.current() // A commit can be visible before its listener runs.
	if c.GroupGeneration != l.generation {
		return nil
	}
	now := l.now().Unix()
	var live []protocol.DeviceInfo
	for id, e := range l.peers {
		age := now - e.peer.LastSeen
		if age < 0 || age >= lanHintSeconds || !canRecoverLAN(c, e.peer) {
			delete(l.peers, id)
		} else if age <= lanLiveSeconds {
			p := e.peer
			p.LANChecking = e.checking
			p.LANAddrs = slices.Clone(p.LANAddrs)
			live = append(live, p)
		}
	}
	return live
}

// Only hints for the already selected peer. A failed or superseded probe
// must never change the batch destination, certificate, or network policy.
func (q *windowsSends) recoveryCandidates(auth config.Config, d delivery) func(context.Context) []protocol.DeviceInfo {
	return func(ctx context.Context) []protocol.DeviceInfo {
		id := d.Scope.Peer
		valid := func() bool {
			c := q.store.Network()
			return ctx.Err() == nil && d.valid(c) && c.SameRoutePeer(auth, id) && c.Routes[id].Address == ""
		}
		if !valid() {
			return nil
		}
		var found []protocol.DeviceInfo
		if q.discover != nil {
			found = q.discover(ctx, auth)
		}
		if !valid() {
			return nil
		}
		if len(found) == 0 && q.local != nil {
			found = q.local()
		}
		var out []protocol.DeviceInfo
		for _, p := range found {
			if p.DeviceID == id && strings.EqualFold(p.LANCertFP, d.Certificate) && canRecoverLAN(auth, p) {
				p.LANAddrs = slices.Clone(p.LANAddrs)
				p.LANOnly = true
				out = append(out, p)
			}
		}
		if !valid() {
			return nil
		}
		return out
	}
}

func sameLANGroup(a, b config.Config) bool {
	return a.GroupGeneration == b.GroupGeneration && a.Token == b.Token && a.DeviceID == b.DeviceID
}

type lanRefresh struct {
	generation uint64
	periodic   bool
	done       chan struct{}
}

func (l *windowsLANCache) refresh(ctx context.Context, cfg config.Config) []protocol.DeviceInfo {
	return l.scan(ctx, cfg, false)
}

// Share an in-flight scan across tray, desktop and send callers. A waiter
// sees the current validated cache, never a result superseded while it slept.
func (l *windowsLANCache) scan(ctx context.Context, cfg config.Config, periodic bool) []protocol.DeviceInfo {
	if ctx.Err() != nil || !sameLANGroup(l.current(), cfg) {
		return nil
	}
	l.mu.Lock()
	if f := l.flight; f != nil && f.generation == cfg.GroupGeneration {
		f.periodic = f.periodic || periodic
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-f.done:
		}
		peers := l.snapshot()
		current := l.current()
		return slices.DeleteFunc(peers, func(p protocol.DeviceInfo) bool {
			return !current.SameRoutePeer(cfg, p.DeviceID) || !canRecoverLAN(cfg, p) || !canRecoverLAN(current, p)
		})
	}
	f := &lanRefresh{generation: cfg.GroupGeneration, periodic: periodic, done: make(chan struct{})}
	l.flight = f
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if l.flight == f {
			l.flight = nil
		}
		close(f.done)
		l.mu.Unlock()
	}()
	return l.discover(ctx, cfg)
}

// Capture the exact entry before TLS starts. A late result must not resurrect
// an evicted peer or displace a new address, even when both use the same ID.
func (l *windowsLANCache) observe(cfg config.Config, p protocol.DeviceInfo) func(string) {
	id := p.DeviceID
	l.mu.Lock()
	entry := l.peers[id]
	skip := entry != nil && !strings.EqualFold(entry.peer.LANCertFP, p.LANCertFP)
	l.mu.Unlock()
	if skip || !canRecoverLAN(cfg, p) {
		return nil
	}
	return func(addr string) {
		if !slices.Contains(p.LANAddrs, addr) {
			return
		}
		if entry == nil || !slices.Contains(entry.peer.LANAddrs, addr) {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil || ap.Port() == 0 || !l.onLink([]protocol.DeviceInfo{p})[ap.Addr().String()] {
				return
			}
		}
		var notify func()
		l.mu.Lock()
		defer func() {
			l.mu.Unlock()
			if notify != nil {
				notify()
			}
		}()
		now := l.now().Unix()
		current := l.current()
		if l.generation != cfg.GroupGeneration || l.peers[id] != entry || l.conflicts[id] > now || !current.SameRoutePeer(cfg, id) || !canRecoverLAN(current, p) {
			return
		}
		if entry != nil && entry.peer.LastSeen > now {
			return
		}
		p.LANDiscovery = 0 // A TLS renewal is not a new UDP measurement.
		p.LastSeen, p.LANAddrs = now, []string{addr}
		if entry == nil || now-entry.peer.LastSeen > lanLiveSeconds {
			notify = l.onVisible
		}
		p.LANChecking, p.Online, p.LANOnly, p.LANFound = false, false, false, false
		l.peers[id] = &windowsLANEntry{peer: p}
	}
}

func (l *windowsLANCache) discover(ctx context.Context, cfg config.Config) []protocol.DeviceInfo {
	if ctx.Err() != nil || strings.TrimSpace(cfg.Token) == "" || !sameLANGroup(l.current(), cfg) {
		return nil
	}
	found, conflicts := l.udp(ctx, cfg.Token, lan.DefaultDiscoveryPort, 500*time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.current()
	if ctx.Err() != nil || cfg.GroupGeneration != l.generation || !sameLANGroup(current, cfg) {
		return nil
	}
	// A conflicting observation must invalidate even a hint currently being
	// rechecked. The entry identity check below will drop its late response.
	now := l.now().Unix()
	for id, until := range l.conflicts {
		if now >= until {
			delete(l.conflicts, id)
		}
	}
	for _, id := range conflicts {
		delete(l.peers, id)
		l.conflicts[id] = now + lanHintSeconds
	}
	// A missed reply can retain the short LAN lease but not a previous measurement.
	for _, entry := range l.peers {
		entry.peer.LANDiscovery = 0
	}
	var out []protocol.DeviceInfo
	for _, p := range found {
		id := p.DeviceID
		if id == "" || id == cfg.DeviceID || current.Hidden(id) || current.WindowsRemoved(id) || !current.SameRoutePeer(cfg, id) {
			continue
		}
		if l.conflicts[id] > now {
			continue
		}
		if old := l.peers[id]; old != nil {
			if now-old.peer.LastSeen < lanHintSeconds && now-p.LastSeen < lanHintSeconds && !strings.EqualFold(old.peer.LANCertFP, p.LANCertFP) {
				delete(l.peers, id)
				l.conflicts[id] = now + lanHintSeconds
				continue
			}
			if old.peer.LastSeen > p.LastSeen {
				continue
			}
		}
		if pin := current.Routes[id].Fingerprint; pin != "" && !strings.EqualFold(pin, p.LANCertFP) {
			continue
		}
		// Keep authenticated UDP available for policy sync even when LAN
		// transfer is disabled. Never retain such an endpoint as a hint.
		out = append(out, p)
		delete(l.peers, id)
		if canRecoverLAN(current, p) && canRecoverLAN(cfg, p) {
			l.peers[id] = &windowsLANEntry{peer: p}
		}
	}

	// A missed UDP response is inconclusive. Probe a bounded number of
	// aging hints, without extending their leases on failure.
	minAge := int64(lanCheckSeconds)
	if f := l.flight; f != nil && f.periodic && f.generation == cfg.GroupGeneration {
		// A direct observation may fall between ticks. Renew now if the
		// lease won't cover the next tick plus its one-second TLS check.
		minAge = lanLiveSeconds - lanRefreshSeconds - 1
	}
	var entries []*windowsLANEntry
	var hints []protocol.DeviceInfo
	for id, e := range l.peers {
		age := now - e.peer.LastSeen
		if age < 0 || age >= lanHintSeconds || !canRecoverLAN(current, e.peer) {
			delete(l.peers, id)
			continue
		}
		if age < minAge || e.checking || now < e.retryAfter || len(hints) >= 4 || !current.SameRoutePeer(cfg, id) || !canRecoverLAN(cfg, e.peer) {
			continue
		}
		e.checking = true
		e.retryAfter = now + 3
		entries = append(entries, e)
		hints = append(hints, e.peer)
	}
	if len(hints) == 0 {
		return out
	}
	// A parallel discovery can also replace a UDP hit while we wait
	// for another device. Don't return that superseded address either.
	observed := make(map[string]*windowsLANEntry, len(out))
	for _, p := range out {
		observed[p.DeviceID] = l.peers[p.DeviceID]
	}
	l.mu.Unlock()
	verified := l.recheck(ctx, cfg, hints)
	l.mu.Lock()
	for _, e := range entries {
		e.checking = false
	}
	current = l.current()
	if ctx.Err() != nil || cfg.GroupGeneration != l.generation || !sameLANGroup(current, cfg) {
		return nil
	}
	out = slices.DeleteFunc(out, func(p protocol.DeviceInfo) bool {
		return observed[p.DeviceID] != l.peers[p.DeviceID] || !current.SameRoutePeer(cfg, p.DeviceID)
	})
	now = l.now().Unix()
	for i, addr := range verified {
		p := entries[i].peer
		id := p.DeviceID
		if addr == "" || l.peers[id] != entries[i] || !current.SameRoutePeer(cfg, id) || !canRecoverLAN(current, p) ||
			now-p.LastSeen >= lanHintSeconds || now-p.LastSeen < minAge || !slices.Contains(p.LANAddrs, addr) {
			continue
		}
		p.LANDiscovery = 0 // A TLS renewal is not a new UDP measurement.
		p.LastSeen, p.LANAddrs = now, []string{addr}
		l.peers[id] = &windowsLANEntry{peer: p}
		out = append(out, p)
	}
	return out
}

func (l *windowsLANCache) recheck(ctx context.Context, cfg config.Config, hints []protocol.DeviceInfo) []string {
	// Only discover commits renewal results, after checking the original entry.
	// Independent transfers must still be able to renew it while this runs.
	ctx = sender.WithLANObservation(ctx, nil)
	onLink := l.onLink(hints)
	// Bind the probe to the original group, never a newly switched token.
	s := sender.New(func() config.Config { return cfg })
	verified := make([]string, len(hints))
	var wg sync.WaitGroup
	for i, p := range hints {
		p.LANAddrs = slices.DeleteFunc(slices.Clone(p.LANAddrs), func(raw string) bool {
			ap, err := netip.ParseAddrPort(raw)
			return err != nil || ap.Port() == 0 || !onLink[ap.Addr().String()]
		})
		if len(p.LANAddrs) == 0 {
			continue
		}
		p.LANOnly = true
		wg.Go(func() { verified[i] = s.RecheckLAN(ctx, p) })
	}
	wg.Wait()
	return verified
}
