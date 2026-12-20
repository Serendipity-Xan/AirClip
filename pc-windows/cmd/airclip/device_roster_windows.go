package main

import (
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Keep management-only records outside the slice used by home, pull and send.
// An old slot supplies a display label, never an endpoint or presence proof.
type desktopRoster struct {
	visible []protocol.DeviceInfo
	numbers map[string]int
	other   []protocol.DeviceInfo
	removed []protocol.DeviceInfo
	confirm bool
}

// A blank destination requests normal selection. Explicit tray and shell
// commands must refer to a visible peer, including between observations.
func (b *peerBook) selectable(c config.Config, id string) bool {
	if id == "" {
		return true
	}
	if !validDesktopID(c, id) || c.Hidden(id) || c.WindowsRemoved(id) {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.syncConfig(c) && (c.WindowsListed(id) || slices.ContainsFunc(b.order.Known, func(p peerIdentity) bool { return p.ID == id }))
}

func (b *peerBook) roster(c config.Config, raw []protocol.DeviceInfo) desktopRoster {
	b.mu.Lock()
	defer b.mu.Unlock()
	rows, confirm := b.listLocked(c, raw)
	r := desktopRoster{numbers: make(map[string]int), confirm: confirm}
	for _, n := range rows {
		if !n.Online && !n.LANFound {
			n.LastSeen = b.order.Seen[n.DeviceID]
		}
		r.visible = append(r.visible, n.DeviceInfo)
		r.numbers[n.DeviceID] = n.Number
	}
	if b.generation != c.GroupGeneration || b.order.Group != groupKey(c) || b.order.ListVersion != c.WindowsListVersion {
		return desktopRoster{confirm: true}
	}
	other := make(map[string]protocol.DeviceInfo)
	remember := func(id, name, platform string) {
		if !validDesktopID(c, id) || c.Hidden(id) || c.WindowsRemoved(id) || r.numbers[id] != 0 {
			return
		}
		d := other[id]
		d.DeviceID = id
		if name != "" && name != id {
			d.Name = name
		}
		if platform != "" {
			d.Platform = platform
		}
		other[id] = d
	}
	for id, route := range c.Routes {
		remember(id, route.Name, "")
	}
	for _, p := range b.order.Other {
		remember(p.ID, p.Name, p.Platform)
	}
	for _, d := range other {
		d.LastSeen = b.order.Seen[d.DeviceID]
		r.other = append(r.other, d)
	}
	for id, p := range c.WindowsPeers {
		if p.Removed && validDesktopID(c, id) {
			r.removed = append(r.removed, protocol.DeviceInfo{DeviceID: id, Name: p.Name, Platform: p.Platform})
		}
	}
	byID := func(a, b protocol.DeviceInfo) int { return strings.Compare(a.DeviceID, b.DeviceID) }
	slices.SortFunc(r.other, byID)
	slices.SortFunc(r.removed, byID)
	return r
}

func validDesktopSeen(unix int64, now time.Time) bool {
	// Reject absent timestamps, epoch placeholders, milliseconds and clock errors.
	return unix >= 946684800 && unix <= now.Add(5*time.Minute).Unix()
}

func desktopPresence(d protocol.DeviceInfo, now time.Time) string {
	if d.Online || d.LANChecking {
		return d.Presence()
	}
	if d.LANFound {
		return "局域网在线"
	}
	if !validDesktopSeen(d.LastSeen, now) {
		return "离线 · 时间未知"
	}
	seen := time.Unix(d.LastSeen, 0).In(now.Location())
	layout := "1 月 2 日 15:04"
	if seen.Year() != now.Year() {
		layout = "2006 年 " + layout
	}
	return "最后在线 " + seen.Format(layout)
}

func managementDevices(c config.Config, devices []protocol.DeviceInfo) []objectMap {
	rows := make([]objectMap, 0, len(devices))
	for _, d := range devices {
		rows = append(rows, objectMap{
			"id": d.DeviceID, "name": d.DisplayName(), "platform": d.Platform,
			"presence": desktopPresence(d, time.Now()),
			"group":    c.GroupGeneration, "peerVersion": c.WindowsPeerVersion(d.DeviceID),
		})
	}
	return rows
}

func (r desktopRoster) add(store *config.Store, q command) error {
	choices := r.other
	if q.Action == "restoreDevice" {
		choices = r.removed
	}
	for _, d := range choices {
		if q.ID == d.DeviceID {
			return updateDesktopPeer(store, q, func(v *config.Config) {
				v.AddWindowsPeer(q.ID, d.Name, d.Platform)
			})
		}
	}
	return errSendChanged
}
