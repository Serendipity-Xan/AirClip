package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func validDesktopID(c config.Config, id string) bool {
	return id != "" && id != c.DeviceID && len(id) <= 160 && strings.TrimSpace(id) == id && !strings.ContainsRune(id, 0)
}

func currentPeerChoice(c config.Config, group, version uint64, id string) bool {
	return c.GroupGeneration == group && c.WindowsPeerVersion(id) == version && !c.Hidden(id) && !c.WindowsRemoved(id) && id != c.DeviceID
}

// A modal or a drag can outlive its row. Validate the full ID and its original
// incarnation under the store lock, not just against the latest rendered list.
func updateDesktopPeer(store *config.Store, q command, change func(*config.Config)) error {
	ok := false
	_, err := store.Update(func(c *config.Config) {
		if q.Version < 0 || uint64(q.Version) != c.GroupGeneration || q.PeerVersion != c.WindowsPeerVersion(q.ID) || c.WindowsRemoved(q.ID) != (q.Action == "restoreDevice") ||
			(q.ID != "" && !validDesktopID(*c, q.ID)) || (q.Action == "default" && q.State == "check" && q.Value != c.DefaultTargetID) ||
			(q.ID == "" && q.Action != "default") || (c.Hidden(q.ID) && q.Action != "hide" && q.Action != "removeDevice") {
			return
		}
		change(c)
		ok = true
	})
	if err == nil && !ok {
		return errSendChanged
	}
	return err
}

func removeDesktopPeer(store *config.Store, c config.Config, visible []protocol.DeviceInfo, q command) error {
	for _, d := range desktopPeers(c, visible) {
		if d.DeviceID != q.ID {
			continue
		}
		return updateDesktopPeer(store, q, func(v *config.Config) {
			v.RemoveWindowsPeer(q.ID)
			state := v.WindowsPeers[q.ID]
			state.Platform = d.Platform
			if c.Aliases[q.ID] == "" {
				state.Name = d.Name
			}
			v.WindowsPeers[q.ID] = state
		})
	}
	return errSendChanged
}

func hasRemovedPeers(c config.Config) bool {
	for _, peer := range c.WindowsPeers {
		if peer.Removed {
			return true
		}
	}
	return false
}

// Relay snapshots have no monotonic membership revision. Neither those, a
// missed UDP response nor a restart proves a new session. Only a deliberate
// re-pair uses a fresh nonce-bound discovery, independent of the normal cache.
func discoverForRepair(ctx context.Context, c config.Config) []protocol.DeviceInfo {
	return lan.DiscoverPeers(ctx, c.Token, lan.DefaultDiscoveryPort, time.Second)
}

func repairDesktopPeer(ctx context.Context, store *config.Store, q command, discover func(context.Context, config.Config) []protocol.DeviceInfo) (any, error) {
	c := store.Network()
	if c.Token == "" || uint64(q.Version) != c.GroupGeneration || !hasRemovedPeers(c) {
		return nil, errSendChanged
	}
	var rows []objectMap
	found := discover(ctx, c)
	if ctx.Err() != nil || !sameLANGroup(c, store.Network()) {
		return nil, errSendChanged
	}
	counts := make(map[string]int)
	for _, p := range found {
		counts[p.DeviceID]++
	}
	for _, p := range found {
		id, fp := p.DeviceID, p.LANCertFP
		if !c.WindowsRemoved(id) || !validDesktopID(c, id) || fp == "" || counts[id] != 1 {
			continue
		}
		if pin := c.Routes[id].Fingerprint; pin != "" && !strings.EqualFold(pin, fp) {
			continue
		}
		if q.Action == "findRemoved" {
			rows = append(rows, objectMap{"id": id, "name": p.DisplayName(), "platform": p.Platform, "peerVersion": c.WindowsPeerVersion(id), "fingerprint": fp})
			continue
		}
		if id != q.ID || !strings.EqualFold(q.Value, fp) {
			continue
		}
		saved := false
		_, err := store.Update(func(v *config.Config) {
			if ctx.Err() != nil || !v.SameRoutePeer(c, id) || !v.WindowsRemoved(id) || v.WindowsPeerVersion(id) != q.PeerVersion {
				return
			}
			v.AddWindowsPeer(id, p.Name, p.Platform)
			if v.Routes == nil {
				v.Routes = make(map[string]config.Route)
			}
			r := v.Routes[id]
			r.Name, r.Fingerprint = p.Name, fp
			v.Routes[id] = r
			saved = true
		})
		if err == nil && !saved {
			err = errSendChanged
		}
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("未核实设备身份，请在同一局域网打开对方的 AirClip 后重试")
	}
	return rows, nil
}
