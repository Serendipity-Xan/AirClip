package api

import (
	"airclip/server/internal/protocol"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type pairState struct {
	group         string
	send, receive string
	seen          time.Time
}
type controlStore struct {
	sync.Mutex
	byKey map[string]pairState
}

func taskKey(m protocol.TransferMeta) string { return fmt.Sprintf("%s:%d", m.BatchID, m.BatchIndex) }
func (c *controlStore) exchange(key, side, state string) string {
	c.Lock()
	defer c.Unlock()
	if c.byKey == nil {
		c.byKey = make(map[string]pairState)
	}
	now := time.Now()
	for k, p := range c.byKey {
		if now.Sub(p.seen) > 2*time.Minute {
			delete(c.byKey, k)
		}
	}
	p := c.byKey[key]
	p.seen = now
	if p.send != "cancelled" && p.receive != "cancelled" {
		if side == "send" {
			p.send = state
		} else {
			p.receive = state
		}
	}
	c.byKey[key] = p
	if p.send == "cancelled" || p.receive == "cancelled" {
		return "cancelled"
	}
	if (side == "send" && p.receive == "paused") || (side == "receive" && p.send == "paused") {
		return "paused"
	}
	return "running"
}
func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	key, side, state := r.Header.Get("X-AirClip-Task"), r.Header.Get("X-AirClip-Side"), r.Header.Get("X-AirClip-State")
	if key == "" || len(key) > 200 || (side != "send" && side != "receive") || (state != "running" && state != "paused" && state != "cancelled") {
		w.WriteHeader(400)
		return
	}
	if side == "receive" && state == "paused" {
		if b, i, ok := strings.Cut(key, ":"); ok {
			if index, err := strconv.Atoi(i); err == nil && s.offline.ExpiredPull(b, index) {
				state = "cancelled"
			}
		}
	}
	reply := s.controls.exchange(key, side, state)
	s.controls.Lock()
	current := s.controls.byKey[key]
	if group := r.Header.Get("X-AirClip-Group"); side == "receive" && len(group) > 0 && len(group) < 64 {
		current.group = group
		s.controls.byKey[key] = current
	}
	s.controls.Unlock()
	if reply == "cancelled" {
		s.relayV2.cancelTask(key)
	}
	var abort *multipartSession
	s.multipartMu.Lock()
	for id, m := range s.multipart {
		if taskKey(m.meta) == key {
			m.mu.Lock()
			m.lastActivity = time.Now()
			if reply == "cancelled" && !m.completing {
				delete(s.multipart, id)
				abort = m
			}
			m.mu.Unlock()
			break
		}
	}
	s.multipartMu.Unlock()
	if abort != nil {
		if abort.stream != nil {
			s.hub.CancelStream(abort.meta.TransferID, errMultipartExpired)
			abort.stream.Finish(errMultipartExpired)
		}
		abort.abort(errMultipartExpired)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"state": reply, "group": current.group})
}
