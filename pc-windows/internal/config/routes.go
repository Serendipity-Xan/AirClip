package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	Local  = 1
	Direct = 2
	Relay  = 4
)

type Route struct {
	Revision    int64  `json:"rev"`
	Mask        int    `json:"mask"`
	Edit        int    `json:"edit,omitempty"`
	Waiting     string `json:"waiting,omitempty"`
	Address     string `json:"address,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Name        string `json:"name,omitempty"`
	A           int64  `json:"a,omitempty"`
	B           int64  `json:"b,omitempty"`
	At          int64  `json:"at,omitempty"`
	Source      string `json:"source,omitempty"`
	Conflict    int    `json:"conflict,omitempty"`
	OtherA      int64  `json:"other_a,omitempty"`
	OtherB      int64  `json:"other_b,omitempty"`
}

func (r Route) Pending() bool { return r.Edit != 0 || r.Waiting != "" }
func (c Config) Allowed(peer string) int {
	r := c.Routes[peer]
	m := r.Effective()
	if m == 0 {
		m = 7
		if c.SendLANOnly {
			m = Local
		}
	}
	if c.Disconnect || c.ServerURL == "" {
		m &= Local
	}
	return m
}

// Remember the admitted transport for the rest of a multi-file batch.
type batchKey struct {
	device, peer, batch string
	via                 int
}

var incoming = struct {
	sync.Mutex
	accepted map[batchKey]time.Time
}{accepted: map[batchKey]time.Time{}}

func (c Config) Accept(peer, batch string, total, via int) bool {
	if c.Disconnect && via != Local {
		return false
	}
	m := c.Routes[peer].Effective()
	ok := m == 0 || m&via != 0
	if batch == "" || total <= 1 {
		return ok
	}
	key := batchKey{c.DeviceID, peer, batch, via}
	incoming.Lock()
	defer incoming.Unlock()
	now := time.Now()
	for k, t := range incoming.accepted {
		if now.Sub(t) > 24*time.Hour {
			delete(incoming.accepted, k)
		}
	}
	if _, exists := incoming.accepted[key]; exists {
		return true
	}
	if ok {
		incoming.accepted[key] = now
	}
	return ok
}
func (s *Store) Network() Config {
	c := s.Get()
	if c.Disconnect {
		c.ServerURL = ""
	}
	return c
}
func (s *Store) SyncRoutes(ctx context.Context) error {
	c := s.Network()
	if c.ServerURL == "" || c.Token == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	changes := map[string]map[string]int64{}
	policies := make(map[string]Policy)
	for id, r := range c.Routes {
		edit := r.Edit
		if r.Revision == 0 && r.Source != "" {
			edit = r.Effective()
		}
		changes[id] = map[string]int64{"rev": r.Revision, "edit": int64(edit)}
		if p := r.policy(c.DeviceID, id); p.valid(c.DeviceID, id) {
			policies[id] = p
		}
	}
	body, _ := json.Marshal(map[string]any{"device": c.DeviceID, "changes": changes, "version": 2, "policies": policies})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.ServerURL, "/")+"/api/v1/routes", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var answer struct {
		Version  int               `json:"version"`
		Policies map[string]Policy `json:"policies"`
		Routes   map[string]Route  `json:"routes"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer) != nil || answer.Routes == nil {
		return errors.New("通道同步不可用，请检查服务端版本")
	}
	next := maps.Clone(c.Routes)
	if next == nil {
		next = map[string]Route{}
	}
	if answer.Version >= 2 {
		now := time.Now().UnixMilli()
		for id, p := range answer.Policies {
			if !p.valid(c.DeviceID, id) {
				continue
			}
			r := merge(next[id], c.DeviceID, id, p, now)
			meta := answer.Routes[id]
			r.Revision = meta.Revision
			if r.Effective() == p.Mask && meta.Waiting == id {
				r.Waiting = id
			}
			next[id] = r
		}
	}
	for id, p := range answer.Routes {
		if answer.Version >= 2 && answer.Policies[id].Mask != 0 {
			continue
		}
		r := next[id]
		if p.Mask < 1 || p.Mask > 7 || p.Revision < 0 || id == c.DeviceID || id == "" {
			continue
		}
		// Legacy servers may lose their revision history. Rebase dirty edits
		// without overwriting what was selected on this computer.
		stale := p.Revision < r.Revision || p.Revision == r.Revision && r.Source != "" && r.Effective() != p.Mask
		if r.Edit != 0 && r.Edit != p.Mask || stale {
			r.Edit = r.Effective()
		} else {
			if r.Effective() != p.Mask {
				// A legacy peer edited a newer server revision. Attribute it to
				// that peer and preserve the direct-sync edit history.
				q := r.policy(c.DeviceID, id)
				if id < c.DeviceID {
					q.A++
				} else {
					q.B++
				}
				q.Source, q.At, q.Mask = id, time.Now().UnixMilli(), p.Mask
				r.apply(q)
			}
			r.Mask = p.Mask
			r.Edit = 0
		}
		r.Revision = p.Revision
		r.Waiting = p.Waiting
		next[id] = r
	}
	if answer.Version < 2 {
		for id, r := range next {
			if _, ok := answer.Routes[id]; !ok && r.Revision > 0 {
				r.Revision = 0
				r.Edit = r.Effective()
				next[id] = r
			}
		}
	}
	if maps.Equal(c.Routes, next) {
		return nil
	}
	_, err = s.Update(func(v *Config) {
		if v.Token == c.Token && v.ServerURL == c.ServerURL && !v.Disconnect && maps.Equal(v.Routes, c.Routes) {
			v.Routes = next
		}
	})
	return err
}
