package config

import (
	"maps"
	"runtime"
	"slices"
)

// Local Windows selection state, never part of the wire policy. A tombstone
// suppresses discovery, not group membership or inbound transfers. Keep its
// revision even after re-pair so pre-removal actions cannot become valid again.
type PeerState struct {
	Version     uint64 `json:"version"`
	LastRemoval uint64 `json:"last_removal,omitempty"`
	Removed     bool   `json:"removed,omitempty"`
	Added       bool   `json:"added,omitempty"`
	Name        string `json:"name,omitempty"`
	Platform    string `json:"platform,omitempty"`
}

// LANPeerVersion fences work across identity and visibility changes, not IP
// changes. Presentation-only removal invalidates old work without blocking
// a new authenticated incoming transfer.
func (c Config) LANPeerVersion(id string) uint64 {
	if runtime.GOOS == "darwin" {
		return c.MacLANPeerVersions[id]
	}
	return c.WindowsPeerVersion(id)
}

func (c Config) WindowsPeerVersion(id string) uint64 {
	if runtime.GOOS != "windows" {
		return 0
	}
	return c.WindowsPeers[id].Version
}
func (c Config) WindowsRemoved(id string) bool {
	return runtime.GOOS == "windows" && c.WindowsPeers[id].Removed
}

// Called under the desktop store lock, before saving. Changes are durable in
// the same commit as the preferences, even if send-peers.json lags or fails.
func (c *Config) updatePeerVersions(old Config) {
	changed := map[string]bool{}
	for _, id := range old.HiddenDeviceIDs {
		if !c.Hidden(id) {
			changed[id] = true
		}
	}
	for _, id := range c.HiddenDeviceIDs {
		if !old.Hidden(id) {
			changed[id] = true
		}
	}
	for id, r := range old.Routes {
		if r.Fingerprint != "" && r.Fingerprint != c.Routes[id].Fingerprint {
			changed[id] = true
		}
	}
	if runtime.GOOS == "darwin" {
		for id, removed := range c.MacRemovedDeviceIDs {
			if removed && !old.MacRemovedDeviceIDs[id] {
				changed[id] = true
			}
		}
		for id, removed := range old.MacRemovedDeviceIDs {
			if removed && !c.MacRemovedDeviceIDs[id] {
				changed[id] = true
			}
		}
		c.MacLANPeerVersions = maps.Clone(old.MacLANPeerVersions)
		if len(changed) != 0 && c.MacLANPeerVersions == nil {
			c.MacLANPeerVersions = make(map[string]uint64)
		}
		for id := range changed {
			c.MacLANPeerVersions[id]++
		}
		return
	}
	for id, state := range c.WindowsPeers {
		if state.Removed != old.WindowsRemoved(id) || state.Added != old.WindowsPeers[id].Added {
			changed[id] = true
		}
	}
	if len(changed) > 0 {
		c.WindowsListVersion++
		if c.WindowsPeers == nil {
			c.WindowsPeers = make(map[string]PeerState)
		}
		for id := range changed {
			s := c.WindowsPeers[id]
			s.Version = c.WindowsListVersion
			if s.Removed {
				s.LastRemoval = s.Version
			}
			c.WindowsPeers[id] = s
		}
	}
	if c.DefaultTargetID != "" || c.DeviceID != old.DeviceID || c.Token != old.Token {
		c.WindowsConfirm = 0
	} else if id := old.DefaultTargetID; id != "" && (c.WindowsRemoved(id) || c.Hidden(id)) {
		c.WindowsConfirm = c.WindowsListVersion
	}
}

// Remove only the presentation and endpoint data. The pin and all channel
// policy fields, including unsynced restrictions and conflicts, must survive.
func (c *Config) RemoveWindowsPeer(id string) {
	if runtime.GOOS != "windows" || !validRoutePeer(c.DeviceID, id) || c.WindowsRemoved(id) {
		return
	}
	if c.WindowsPeers == nil {
		c.WindowsPeers = make(map[string]PeerState)
	}
	state := c.WindowsPeers[id]
	state.Removed, state.Added = true, false
	state.Name, state.Platform = "", ""
	c.WindowsPeers[id] = state
	delete(c.Aliases, id)
	delete(c.Pinned, id)
	c.HiddenDeviceIDs = slices.DeleteFunc(c.HiddenDeviceIDs, func(v string) bool { return v == id })
	if r, ok := c.Routes[id]; ok {
		r.Name, r.Address = "", ""
		c.Routes[id] = r
	}
	if c.DefaultPullID == id {
		c.SetPullSource("", "")
	}
	if c.DefaultTargetID == id {
		c.DefaultTargetID = ""
	}
}
