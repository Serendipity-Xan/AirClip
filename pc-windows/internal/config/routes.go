package config

import (
	"airclip/pc-windows/internal/directhttp"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime"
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
	if c.NetworkConfig().ServerURL == "" {
		m &= Local
	}
	return m
}

// Remember the admitted transport for the rest of a multi-file batch.
type batchKey struct {
	device, peer, batch string
	generation          uint64
	via                 int
}

var incoming = struct {
	sync.Mutex
	accepted map[batchKey]time.Time
}{accepted: map[batchKey]time.Time{}}

func (c Config) Accept(peer, batch string, total, via int) bool {
	// An old Windows session must not keep admitting a public batch after
	// its server was cleared. The saved policy can still be synced over LAN.
	if via != Local && (c.Disconnect || runtime.GOOS == "windows" && !ValidServerURL(c.ServerURL)) {
		return false
	}
	m := c.Routes[peer].Effective()
	ok := m == 0 || m&via != 0
	if batch == "" || total <= 1 {
		return ok
	}
	key := batchKey{device: c.DeviceID, peer: peer, batch: batch, generation: c.GroupGeneration, via: via}
	incoming.Lock()
	defer incoming.Unlock()
	now := time.Now()
	for k, t := range incoming.accepted {
		if now.Sub(t) > 24*time.Hour {
			delete(incoming.accepted, k)
			continue
		}
		// A new group can start with a more permissive default policy. It
		// still cannot resume a batch admitted by an earlier generation.
		if k.device == key.device && k.peer == key.peer && k.batch == key.batch && k.generation != key.generation {
			return false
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
	return s.Get().NetworkConfig()
}

// The server's original routes.a/b are string device IDs. Only policies.a/b
// are counters. Never decode server metadata into the local Route struct.
type routeMeta struct {
	Revision int64  `json:"rev"`
	Mask     int    `json:"mask"`
	Waiting  string `json:"waiting"`
}

var ErrRouteNetwork = errors.New("无法连接通道同步服务，请检查网络和服务器地址")

func (s *Store) SyncRoutes(ctx context.Context) error {
	return s.syncRoutes(ctx, s.Network())
}

// SyncRoutesFor includes any LAN edits completed during this poll, but never
// starts a request for a different group or server on behalf of the old poll.
func (s *Store) SyncRoutesFor(ctx context.Context, snapshot Config) error {
	c := s.Network()
	if !c.sameGroup(snapshot) || c.ServerURL != snapshot.ServerURL || snapshot.Disconnect {
		return nil
	}
	return s.syncRoutes(ctx, c)
}

func (s *Store) syncRoutes(ctx context.Context, c Config) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ServerURL == "" || c.Token == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	changes := map[string]map[string]int64{}
	policies := make(map[string]Policy)
	for id, r := range c.Routes {
		if !validRoutePeer(c.DeviceID, id) {
			continue
		}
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
		return errors.New("通道同步服务器地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := directhttp.Client.Do(req)
	directhttp.Observe(ctx, resp, err)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A URL error can include the full configured endpoint.
		return ErrRouteNetwork
	}
	defer resp.Body.Close()
	var answer struct {
		Version  int                  `json:"version"`
		Policies map[string]Policy    `json:"policies"`
		Routes   map[string]routeMeta `json:"routes"`
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("通道同步失败，服务器返回 HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer); err != nil {
		return fmt.Errorf("通道同步响应解析失败: %w", err)
	}
	if answer.Routes == nil || answer.Version >= 2 && answer.Policies == nil {
		return errors.New("通道同步响应缺少策略数据，请检查服务端版本")
	}
	next := maps.Clone(c.Routes)
	if next == nil {
		next = map[string]Route{}
	}
	if answer.Version >= 2 {
		now := time.Now().UnixMilli()
		for id, p := range answer.Policies {
			meta := answer.Routes[id]
			if !p.valid(c.DeviceID, id) || meta.Revision < 0 {
				return errors.New("通道同步响应中的策略无效")
			}
			r := merge(next[id], c.DeviceID, id, p, now)
			r.Revision = meta.Revision
			if r.policy(c.DeviceID, id) == p && meta.Waiting == id {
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
		if p.Mask < 1 || p.Mask > 7 || p.Revision < 0 || !validRoutePeer(c.DeviceID, id) {
			return errors.New("通道同步响应中的通道记录无效")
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
		r.Waiting = ""
		if p.Waiting == id {
			r.Waiting = id
		}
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
	_, err = s.updateIf(func(v *Config) bool {
		if ctx.Err() != nil || !v.sameGroup(c) || v.ServerURL != c.ServerURL || v.Disconnect {
			return false
		}
		// LAN handshakes, other polls and local edits may finish during the POST.
		// Only defer the affected peer to the next poll, never roll it back.
		changed := false
		for id, row := range next {
			if before := c.Routes[id]; row != before && v.Routes[id] == before {
				v.put(id, row)
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}
