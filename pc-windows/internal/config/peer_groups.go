package config

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
)

// Only the active group is exposed through the usual preference fields. Keep
// pins, policy counters and removals together when leaving and rejoining it.
// Never archive a token, a pull authorization or an online status.
type peerGroup struct {
	Peers   map[string]PeerState `json:"peers,omitempty"`
	Hidden  []string             `json:"hidden,omitempty"`
	Aliases map[string]string    `json:"aliases,omitempty"`
	Pinned  map[string]bool      `json:"pinned,omitempty"`
	Routes  map[string]Route     `json:"routes,omitempty"`
	Target  string               `json:"target,omitempty"`
	Confirm uint64               `json:"confirm,omitempty"`
}

func (g peerGroup) clone() peerGroup {
	g.Peers = maps.Clone(g.Peers)
	g.Hidden = slices.Clone(g.Hidden)
	g.Aliases = maps.Clone(g.Aliases)
	g.Pinned = maps.Clone(g.Pinned)
	g.Routes = maps.Clone(g.Routes)
	return g
}

func (c Config) WindowsGroupKey() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(c.DeviceID+"\x00"+c.Token)))
}

func (c *Config) bindWindowsGroup() {
	key := c.WindowsGroupKey()
	if c.WindowsGroup != "" && c.WindowsGroup != key {
		if c.WindowsGroups == nil {
			c.WindowsGroups = make(map[string]peerGroup)
		}
		c.WindowsGroups[c.WindowsGroup] = peerGroup{c.WindowsPeers, c.HiddenDeviceIDs, c.Aliases, c.Pinned, c.Routes, c.DefaultTargetID, c.WindowsConfirm}
		g := c.WindowsGroups[key]
		delete(c.WindowsGroups, key)
		c.WindowsPeers, c.HiddenDeviceIDs, c.Aliases, c.Pinned = g.Peers, g.Hidden, g.Aliases, g.Pinned
		c.Routes, c.DefaultTargetID, c.WindowsConfirm = g.Routes, g.Target, g.Confirm
		c.SetPullSource("", "")
	}
	// Legacy preferences belong to the group present on upgrade. A brand new
	// empty store can still be initialized with identity and peers in one write.
	if c.WindowsGroup != "" || len(c.WindowsPeers)+len(c.HiddenDeviceIDs)+len(c.Aliases)+len(c.Pinned)+len(c.Routes) != 0 || c.DefaultTargetID != "" || c.DefaultPullID != "" || c.WindowsConfirm != 0 {
		c.WindowsGroup = key
	}
}

// WindowsListed accepts explicit local choices from older versions, never a
// route policy, device name, server last_seen or an old picker slot alone.
func (c Config) WindowsListed(id string) bool {
	return validRoutePeer(c.DeviceID, id) && !c.WindowsRemoved(id) && (c.WindowsPeers[id].Added || c.Pinned[id] || c.DefaultTargetID == id || c.DefaultPullID == id || c.Routes[id].Address != "" || c.Aliases[id] != "")
}

func (c *Config) AddWindowsPeer(id, name, platform string) {
	if !validRoutePeer(c.DeviceID, id) {
		return
	}
	if c.WindowsPeers == nil {
		c.WindowsPeers = make(map[string]PeerState)
	}
	s := c.WindowsPeers[id]
	s.Removed, s.Added = false, true
	if name != "" {
		s.Name = name
	}
	if platform != "" {
		s.Platform = platform
	}
	c.WindowsPeers[id] = s
}
