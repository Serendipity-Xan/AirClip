package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestDev20RosterAdmissionAndLegacy(t *testing.T) {
	c := config.Config{DeviceID: "self", Token: "synthetic", Routes: map[string]config.Route{"old-1-abcdef": {Name: "Phone", Mask: 7}}}
	path := filepath.Join(t.TempDir(), "order.json")
	const id = "live-abcdef"
	peers := []protocol.DeviceInfo{{DeviceID: id, Name: "Phone", Online: true, Platform: "android"}}
	legacy := peerOrder{Group: groupKey(c)}
	for _, other := range []string{"old-1-abcdef", "old-2-abcdef", "old-3-abcdef", "old-4-abcdef"} {
		peers = append(peers, protocol.DeviceInfo{DeviceID: other, Name: "Phone", Platform: "android", LastSeen: 123})
		legacy.Known = append(legacy.Known, peerIdentity{other, "Phone", "android"})
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	b := openPeerBook(path, c)
	q := &windowsSends{book: b, status: func() relay.Status { return relay.Status{Connected: true, Devices: peers} }}
	r := b.roster(c, peers)
	if len(r.visible) != 1 || r.numbers[id] != 1 || len(r.other) != 4 || r.confirm {
		t.Fatal("offline registrations affected the sole target", r)
	}
	if !b.selectable(c, id) || b.selectable(c, "old-1-abcdef") || b.selectable(c, "abcdef") {
		t.Fatal("tray or shell accepted an unlisted ID")
	}
	if got, err := q.selectPeer(t.Context(), c, false); err != nil || got != id {
		t.Fatal("incorrect auto selection", got, err)
	}
	r = openPeerBook(path, c).roster(c, nil)
	if len(r.visible) != 1 || r.visible[0].Online || r.visible[0].DeviceID != id || len(r.other) != 4 {
		t.Fatal("migration invented or lost evidence", r)
	}
	if rows, _ := (&peerBook{}).list(c, rosterPeers(c, relay.Status{Devices: peers}, nil)); len(rows) != 0 {
		t.Fatal("disconnected status promoted stale online flag")
	}
	if rows, _ := (&peerBook{}).list(c, peerList(c, append(peers, peers[0]), nil, true)); len(rows) != 0 {
		t.Fatal("duplicate registration promoted a device")
	}
}

func TestDev20RosterBookGroupRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "order.json")
	c := config.Config{DeviceID: "self", Token: "synthetic-a"}
	b := openPeerBook(path, c)
	p := protocol.DeviceInfo{DeviceID: "same-id", Name: "A", Platform: "android"}
	b.list(c, peerList(c, nil, []protocol.DeviceInfo{p}, true))
	other := c
	other.Token, other.GroupGeneration = "synthetic-b", 1
	p.Name = "B"
	r := b.roster(other, []protocol.DeviceInfo{p})
	if len(r.visible) != 0 || len(r.other) != 1 || b.selectable(other, p.DeviceID) || b.selectable(c, p.DeviceID) {
		t.Fatal("cached or stale group admitted a peer")
	}
	other.GroupGeneration = 0
	b = openPeerBook(path, other)
	if r := b.roster(other, nil); len(r.other) != 1 || r.other[0].Name != "B" || len(r.visible) != 0 {
		t.Fatal("offline-only label lost or promoted on restart")
	}
	c.GroupGeneration = 1
	if r := b.roster(c, nil); len(r.visible) != 1 || r.visible[0].Name != "A" || r.visible[0].LANFound || r.visible[0].Online || len(r.other) != 0 {
		t.Fatal("wrong group label or cached presence")
	}
}

func TestDev20RosterLifecycle(t *testing.T) {
	q, raw, handle := removalFixture(t, "b", "other")
	raw[1].Online, raw[1].Platform = false, "android"
	snapshot := func(visible, other, removed int) {
		t.Helper()
		v, err := handle(command{Action: "snapshot"})
		if err != nil {
			t.Fatal(err)
		}
		for k, n := range map[string]int{"devices": visible, "otherDevices": other, "removedDevices": removed} {
			if got := len(v.(objectMap)[k].([]objectMap)); got != n {
				t.Fatalf("%s got %d, want %d", k, got, n)
			}
		}
		if rows, _ := q.candidates(q.store.Network(), nil); len(rows) != visible {
			t.Fatal("candidate count differs from home")
		}
	}
	apply := func(action string, ok bool) {
		t.Helper()
		c := q.store.Get()
		_, err := handle(command{Action: action, ID: "other", Version: int64(c.GroupGeneration), PeerVersion: c.WindowsPeerVersion("other"), Flag: true})
		if (err == nil) != ok {
			t.Fatalf("%s unexpected result: %v", action, err)
		}
	}
	snapshot(1, 1, 0)
	apply("default", false)
	apply("defaultPull", false)
	apply("addDevice", true)
	snapshot(2, 0, 0)
	apply("default", true)
	apply("defaultPull", true)
	apply("removeDevice", true)
	raw[1].Online = true
	snapshot(1, 0, 1)
	c := q.store.Get()
	if c.DefaultPullID != "" || c.DefaultTargetID != "" || c.WindowsConfirm == 0 {
		t.Fatal("removal did not invalidate both defaults")
	}
	apply("addDevice", false)
	apply("restoreDevice", true)
	apply("restoreDevice", false)
	raw[1].Online = false
	snapshot(2, 0, 0)
	if currentPeerChoice(q.store.Get(), c.GroupGeneration, c.WindowsPeerVersion("other"), "other") {
		t.Fatal("obsolete picker revived")
	}
	if s, err := config.NewStore(q.store.Path(), ""); err != nil || !s.Get().WindowsListed("other") || s.Get().DefaultPullID != "" || s.Get().DefaultTargetID != "" {
		t.Fatal("restore did not survive restart or revived a default", err)
	}
}

func TestDev20RosterTemporaryChoice(t *testing.T) {
	q, raw, handle := removalFixture(t, "b", "c", "other")
	raw[0].Online, raw[2].Online = false, false
	c, err := q.store.Update(func(c *config.Config) { c.SetPullSource("b", "pin") })
	if err != nil {
		t.Fatal(err)
	}
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
		if len(rows) != 2 || rows[0].ID != "b" || rows[0].Online || rows[1].ID != "c" {
			t.Fatal("unverified peer entered picker or default disappeared")
		}
		raw[0].Online = true
		return "c", false
	}
	if id, err := q.selectPeer(t.Context(), c, true); id != "c" || err != nil {
		t.Fatal("recovered default took over temporary choice", err)
	}
	if now := q.store.Get(); now.DefaultTargetID != "b" || now.DefaultPullID != "b" {
		t.Fatal("temporary choice changed defaults")
	}
	if _, err := handle(command{Action: "default", ID: "c", State: "check", Value: "old"}); !errors.Is(err, errSendChanged) {
		t.Fatal("stale default dialog accepted")
	}
}

func TestDev20RosterOfflineAndRepair(t *testing.T) {
	q, raw, h := removalFixture(t, "b", "c")
	if _, err := h(command{Action: "removeDevice", ID: "b"}); err != nil {
		t.Fatal(err)
	}
	c := q.store.Get()
	cmd := command{Action: "repairDevice", ID: "b", Value: "pin", PeerVersion: c.WindowsPeerVersion("b")}
	discover := func(context.Context, config.Config) []protocol.DeviceInfo { return raw }
	if _, err := repairDesktopPeer(t.Context(), q.store, cmd, discover); err != nil {
		t.Fatal(err)
	}
	if _, err := repairDesktopPeer(t.Context(), q.store, cmd, discover); !errors.Is(err, errSendChanged) {
		t.Fatal("repeated repair accepted")
	}
	for i := range raw {
		raw[i].Online = false
	}
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
		if len(rows) != 2 || rows[0].Online || rows[1].Online || rows[0].ID != "c" {
			t.Fatal("offline picker was not preserved")
		}
		return "c", false
	}
	if id, err := q.selectPeer(t.Context(), q.store.Network(), false); id != "" || err == nil {
		t.Fatal("all-offline list opened automatically")
	}
	if id, err := q.selectPeer(t.Context(), q.store.Network(), true); id != "c" || err != nil {
		t.Fatal("offline choice unavailable", err)
	}
}
