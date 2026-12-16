package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Keep the original revision/ack fields for older clients. Version 2 also
// carries an edit clock per endpoint, independent of the server's lifetime.
type pairRoute struct {
	A        string      `json:"a"`
	B        string      `json:"b"`
	Revision int64       `json:"rev"`
	Mask     int         `json:"mask"`
	Waiting  string      `json:"waiting"`
	Policy   routePolicy `json:"policy"`
	Other    routePolicy `json:"other"`
}
type routeRequest struct {
	Device   string                 `json:"device"`
	Version  int                    `json:"version"`
	Policies map[string]routePolicy `json:"policies"`
	Changes  map[string]struct {
		Revision int64 `json:"rev"`
		Mask     int   `json:"edit"`
	} `json:"changes"`
}

func routeID(id string) bool {
	return len(id) > 0 && len(id) <= 160 && !strings.ContainsRune(id, 0) && strings.TrimSpace(id) == id
}
func (s *Server) syncRoutes(w http.ResponseWriter, r *http.Request) {
	var req routeRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req) != nil || !routeID(req.Device) {
		http.Error(w, "invalid device", 400)
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	path := filepath.Join(s.cfg.DataDir, "routes.json")
	rows := map[string]pairRoute{}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &rows)
	}
	if (err != nil && !os.IsNotExist(err)) || rows == nil {
		http.Error(w, "route store unavailable", 500)
		return
	}
	dirty := false
	if req.Version >= 2 {
		for peer, policy := range req.Policies {
			if policy.Mask == 0 {
				continue
			}
			if !routeID(peer) || peer == req.Device || !policy.valid(req.Device, peer) {
				http.Error(w, "invalid policy", 400)
				return
			}
			a, b := min(req.Device, peer), max(req.Device, peer)
			key := a + "\x00" + b
			prev := rows[key]
			p := prev
			p.A, p.B = a, b
			p.receive(req.Device, peer, policy)
			if p != prev {
				rows[key] = p
				dirty = true
			}
		}
	}
	for peer, c := range req.Changes {
		if req.Version >= 2 && req.Policies[peer].Mask != 0 {
			continue
		}
		if !routeID(peer) || peer == req.Device || c.Mask < 0 || c.Mask > 7 || c.Revision < 0 {
			http.Error(w, "invalid route", 400)
			return
		}
		a, b := req.Device, peer
		if a > b {
			a, b = b, a
		}
		key := a + "\x00" + b
		p := rows[key]
		if p.Revision != c.Revision {
			continue
		}
		if c.Mask != 0 && c.Mask != p.Mask {
			p.A, p.B, p.Revision, p.Mask, p.Waiting = a, b, p.Revision+1, c.Mask, peer
			if p.Policy.Mask != 0 {
				p.legacyEdit(req.Device, c.Mask)
			}
		} else if p.Waiting == req.Device {
			p.Waiting = ""
		} else {
			continue
		}
		rows[key] = p
		dirty = true
	}
	if dirty {
		data, err = json.Marshal(rows)
		if err == nil {
			err = os.WriteFile(path+".tmp", data, 0600)
		}
		if err == nil {
			err = os.Rename(path+".tmp", path)
		}
		if err != nil {
			http.Error(w, "cannot persist routes", 500)
			return
		}
	}
	// Endpoint IDs belong to storage only. Some desktop clients interpret
	// a/b as numeric counters, which are carried separately in policies.
	type routeMeta struct {
		Revision int64  `json:"rev"`
		Mask     int    `json:"mask"`
		Waiting  string `json:"waiting"`
	}
	out := map[string]routeMeta{}
	policies := map[string]routePolicy{}
	for _, p := range rows {
		peer := p.A
		if p.A == req.Device {
			peer = p.B
		} else if p.B != req.Device {
			continue
		}
		if p.Policy.Mask != 0 {
			if req.Version >= 2 {
				policy := p.Policy
				if p.Other.Mask != 0 && req.Policies[peer] == p.Policy {
					policy = p.Other
				}
				policies[peer] = policy
			} else {
				p.Waiting = ""
			}
		}
		out[peer] = routeMeta{Revision: p.Revision, Mask: p.Mask, Waiting: p.Waiting}
	}
	writeJSON(w, http.StatusOK, map[string]any{"routes": out, "version": 2, "policies": policies})
}
