package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"airclip/pc-windows/internal/config"
)

// Display-only metadata. Never use it to discover peers, authorize a route or
// revive a removed device. Access is serialized by peerMu, like recent.
type observationBook struct {
	Group string           `json:"group"`
	Seen  map[string]int64 `json:"seen"`
	path  string
	dirty bool
}

func validSeen(seconds int64, now time.Time) bool {
	// Match the Windows desktop's rejection of placeholders and unit errors.
	return seconds >= 946684800 && seconds <= now.Add(5*time.Minute).Unix()
}

func (a *engine) openObservations(c config.Config) {
	path := filepath.Join(filepath.Dir(a.store.Path()), "mac-last-seen.json")
	group := fmt.Sprintf("%x", sha256.Sum256([]byte(c.DeviceID+"\x00"+c.Token)))
	book := observationBook{Group: group, Seen: make(map[string]int64), path: path}
	var saved observationBook
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &saved) == nil && saved.Group == group {
		now := time.Now()
		for id, t := range saved.Seen {
			if otherDevice(&c, id) && !c.MacRemovedDeviceIDs[id] && validSeen(t, now) {
				book.Seen[id] = t
			}
		}
	}
	a.observations = book
}

func (b *observationBook) observe(id string, seconds int64, now time.Time) {
	old := b.Seen[id]
	if !validSeen(seconds, now) || (validSeen(old, now) && seconds <= old) {
		return
	}
	if b.Seen == nil {
		b.Seen = make(map[string]int64)
	}
	b.Seen[id] = seconds
	// The UI displays minutes. Do not rewrite the cache on each LAN scan.
	b.dirty = b.dirty || old/60 != seconds/60
}

func (b *observationBook) forget(id string) {
	if _, ok := b.Seen[id]; ok {
		delete(b.Seen, id)
		b.dirty = true
	}
}

// Cache loss only makes the time unknown; it must never block a preference
// change or turn a successful delivery into an error. Retry on the next update.
func (b *observationBook) flush() {
	if !b.dirty || b.path == "" {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(b.path), ".mac-last-seen-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(b)
	if closeErr := f.Close(); err == nil && closeErr == nil && os.Rename(f.Name(), b.path) == nil {
		b.dirty = false
	}
}
