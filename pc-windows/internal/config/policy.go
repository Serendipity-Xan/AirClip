package config

import (
	"context"
	"strings"
	"time"
)

// Policy is the entire wire representation. Addresses, certificate pins and
// aliases stay local. A and B are edit counters ordered by device ID, not by
// who initiated the connection. A later causal edit wins even with clock skew.
type Policy struct {
	Mask   int    `json:"mask"`
	A      int64  `json:"a"`
	B      int64  `json:"b"`
	At     int64  `json:"at"`
	Source string `json:"source"`
}

func (r Route) Effective() int {
	if r.Edit != 0 {
		return r.Edit
	}
	return r.Mask
}
func (c Config) defaultMask() int {
	if c.SendLANOnly {
		return Local
	}
	return Local | Direct | Relay
}
func validRoutePeer(me, peer string) bool {
	return peer != "" && me != peer && len(peer) <= 160 && strings.TrimSpace(peer) == peer && !strings.ContainsRune(peer, 0)
}
func (p Policy) valid(me, peer string) bool {
	return validRoutePeer(me, peer) && p.Mask >= 1 && p.Mask <= 7 && p.A >= 0 && p.B >= 0 && p.A < 1<<60 && p.B < 1<<60 && p.At >= 0 && (p.Source == me || p.Source == peer)
}
func (r Route) policy(me, peer string) Policy {
	p := Policy{r.Effective(), r.A, r.B, r.At, r.Source}
	if p.Mask != 0 && p.Source == "" {
		// Upgrade a pre-v2 explicit policy. A fresh default has zero counters.
		p.Source = me
		if me < peer {
			p.A = 1
		} else {
			p.B = 1
		}
	}
	return p
}
func (r *Route) apply(p Policy) {
	r.Mask, r.A, r.B, r.At, r.Source = p.Mask, p.A, p.B, p.At, p.Source
	r.Edit, r.Waiting, r.Conflict, r.OtherA, r.OtherB = 0, "", 0, 0, 0
}
func (c *Config) put(peer string, r Route) {
	if c.Routes == nil {
		c.Routes = make(map[string]Route)
	}
	c.Routes[peer] = r
}
func (c *Config) SetRoute(peer string, mask int, address string) {
	if !validRoutePeer(c.DeviceID, peer) || mask < 1 || mask > 7 {
		return
	}
	r := c.Routes[peer]
	r.Address = address
	p := r.policy(c.DeviceID, peer)
	// An explicit first save counts even if it matches the default. Only
	// automatic discovery below may initialize a pair with zero counters.
	if mask != p.Mask || r.Conflict != 0 {
		p.A = max(p.A, r.OtherA)
		p.B = max(p.B, r.OtherB)
		if c.DeviceID < peer {
			p.A++
		} else {
			p.B++
		}
		p.At = time.Now().UnixMilli()
		p.Source = c.DeviceID
		p.Mask = mask
		r.apply(p)
		r.Edit = mask
	}
	c.put(peer, r)
}
func (s *Store) PeerPolicy(peer string) Policy {
	p, _ := s.ExchangePolicy(context.Background(), s.Get(), peer, Policy{})
	return p
}
func (p Policy) dominates(q Policy) bool { return p.A >= q.A && p.B >= q.B && (p.A > q.A || p.B > q.B) }
func merge(r Route, me, peer string, p Policy, now int64) Route {
	if !p.valid(me, peer) {
		return r
	}
	local := r.policy(me, peer)
	switch {
	case local.Mask == 0 || p.dominates(local):
		r.apply(p)
	case local.dominates(p):
		return r
	case local == p:
		// Preserve any concurrent proposal until a user edit resolves both.
		r.Mask, r.A, r.B, r.At, r.Source = p.Mask, p.A, p.B, p.At, p.Source
		r.Edit = 0
		r.Waiting = ""
	case p.Mask != local.Mask && (p.At == 0 || local.At == 0 || p.At > now+300000 || local.At > now+300000 || max(p.At, local.At)-min(p.At, local.At) <= 2000):
		r.Conflict = p.Mask
		r.OtherA = p.A
		r.OtherB = p.B
	case p.At > local.At || p.At == local.At && p.Source > local.Source:
		r.apply(p)
	}
	return r
}
func (s *Store) MergePolicy(peer string, p Policy) error {
	c := s.Get()
	if !p.valid(c.DeviceID, peer) {
		return nil
	}
	_, err := s.ExchangePolicy(context.Background(), c, peer, p)
	return err
}

func (c Config) sameGroup(other Config) bool {
	return c.DeviceID == other.DeviceID && c.Token == other.Token && c.GroupGeneration == other.GroupGeneration
}

// SameRoutePeer checks the identity used for a LAN exchange. Concurrent edits
// to the policy itself are merged using the two counters.
func (c Config) SameRoutePeer(other Config, peer string) bool {
	a, b := c.Routes[peer], other.Routes[peer]
	return c.sameGroup(other) && c.WindowsPeerVersion(peer) == other.WindowsPeerVersion(peer) && a.Address == b.Address && a.Fingerprint == b.Fingerprint && c.Hidden(peer) == other.Hidden(peer)
}

// ExchangePolicy merges and returns a policy under the original authentication
// snapshot. An empty policy requests the local default (including Android's
// first exchange). Never re-read a new group's policy to build the response.
func (s *Store) ExchangePolicy(ctx context.Context, auth Config, peer string, p Policy) (Policy, error) {
	if !validRoutePeer(auth.DeviceID, peer) || p != (Policy{}) && !p.valid(auth.DeviceID, peer) {
		return Policy{}, nil
	}
	if err := ctx.Err(); err != nil {
		return Policy{}, err
	}
	// Most polls return an unchanged policy. Keep this path read-only, even
	// while an admitted delivery holds GroupLock for publication.
	current := s.Get()
	if !current.SameRoutePeer(auth, peer) {
		return Policy{}, context.Canceled
	}
	now := time.Now().UnixMilli()
	if r := current.Routes[peer]; r.Effective() != 0 && merge(r, current.DeviceID, peer, p, now) == r {
		return r.policy(current.DeviceID, peer), ctx.Err()
	}
	c, err := s.updateIf(func(v *Config) bool {
		if ctx.Err() != nil || !v.SameRoutePeer(auth, peer) {
			return false
		}
		old := v.Routes[peer]
		next := merge(old, v.DeviceID, peer, p, now)
		if next.Effective() == 0 {
			next.apply(Policy{Mask: v.defaultMask(), Source: v.DeviceID})
		}
		if next == old {
			return false
		}
		v.put(peer, next)
		return true
	})
	if err != nil {
		return Policy{}, err
	}
	if err := ctx.Err(); err != nil {
		return Policy{}, err
	}
	// A listener can change groups after updateIf releases its locks.
	if !c.SameRoutePeer(auth, peer) || !s.Get().SameRoutePeer(auth, peer) {
		return Policy{}, context.Canceled
	}
	return c.Routes[peer].policy(c.DeviceID, peer), nil
}
