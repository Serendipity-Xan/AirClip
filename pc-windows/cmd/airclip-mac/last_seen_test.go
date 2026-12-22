package main

import (
	"bytes"
	"os"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestMacLastSeenRequiresEvidence(t *testing.T) {
	a, out := testEngine(t)
	c, err := a.store.Update(func(c *config.Config) { c.ServerURL = "https://relay.invalid" })
	if err != nil {
		t.Fatal(err)
	}
	a.openObservations(c)
	const id = "and-history"
	p := protocol.DeviceInfo{DeviceID: id, Name: "Phone"}
	check := func(rows []any, want int64, online bool) {
		t.Helper()
		if len(rows) != 1 {
			t.Fatal("unexpected roster length", len(rows))
		}
		row := rows[0].(map[string]any)
		if row["lastSeen"] != float64(want) || row["online"] != online {
			t.Fatalf("lastSeen=%v online=%v, want %d/%t", row["lastSeen"], row["online"], want, online)
		}
	}
	now := time.Now()
	for _, invalid := range []int64{0, 123, -1, now.UnixMilli(), now.Add(time.Hour).Unix()} {
		p.LastSeen = invalid
		check(removedDeviceSnapshot(t, a, out, p), 0, false)
	}
	last := now.Add(-time.Hour).Unix()
	p.LastSeen = last
	check(removedDeviceSnapshot(t, a, out, p), last, false)
	p.LastSeen = last - 300
	check(removedDeviceSnapshot(t, a, out, p), last, false)
	a.refreshDiscovery()
	out.next(t, "network")
	a.acceptDiscoveryLocked(a.discoveryEpoch, c.Token, nil)
	check(out.next(t, "devices")["devices"].([]any), last, false)
	a.acceptDiscoveryLocked(a.discoveryEpoch-1, c.Token, []protocol.DeviceInfo{{DeviceID: id, LANCertFP: "stale"}})
	if a.observations.Seen[id] != last {
		t.Fatal("stale epoch refreshed history")
	}
	a.acceptDiscoveryLocked(a.discoveryEpoch, c.Token, []protocol.DeviceInfo{{DeviceID: id, LastSeen: now.Unix()}})
	check(out.next(t, "devices")["devices"].([]any), last, false)
	p.LANCertFP = "new-pin"
	a.acceptDiscoveryLocked(a.discoveryEpoch, c.Token, []protocol.DeviceInfo{p})
	live := a.recent[id].seen.Unix()
	if live <= last {
		t.Fatal("local observation not recorded")
	}
	check(out.next(t, "devices")["devices"].([]any), live, true)
	a.networkChanged()
	check(out.next(t, "devices")["devices"].([]any), live, false)
	b, again := testEngine(t)
	b.store, err = config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.openObservations(b.store.Get())
	b.publishDevices(b.store.Get())
	check(again.next(t, "devices")["devices"].([]any), live, false)
	if _, ok := b.livePeerLocked(id); ok {
		t.Fatal("display metadata resurrected device")
	}
	data, err := os.ReadFile(b.observations.path)
	if err != nil || bytes.Contains(data, []byte(c.Token)) || bytes.Contains(data, []byte(p.LANCertFP)) {
		t.Fatal("unexpected observation cache")
	}
	other := c
	other.Token = config.GenerateToken()
	b.openObservations(other)
	if len(b.observations.Seen) != 0 {
		t.Fatal("observations crossed groups")
	}
	b.openObservations(c)
	deviceEdit(t, b, again, "remove", id, "")
	b.openObservations(c) // even a later re-pair must not recover the removed timestamp
	if b.observations.Seen[id] != 0 {
		t.Fatal("removal retained observation")
	}
}

func TestMacLastSeenRenewal(t *testing.T) {
	a, _ := testEngine(t)
	c := a.store.Get()
	p := protocol.DeviceInfo{DeviceID: "and-safe", LANCertFP: "pin", LANAddrs: []string{"192.0.2.12:1234"}}
	a.recent = map[string]seenPeer{p.DeviceID: {peer: p, seen: time.Now().Add(-10 * time.Second)}}
	wrong := p
	wrong.LANCertFP = "mismatch"
	a.renewPresenceLocked(0, c, []protocol.DeviceInfo{wrong})
	if a.observations.Seen[p.DeviceID] != 0 {
		t.Fatal("mismatched pin updated last seen")
	}
	a.renewPresenceLocked(0, c, []protocol.DeviceInfo{p})
	if a.observations.Seen[p.DeviceID] != a.recent[p.DeviceID].seen.Unix() {
		t.Fatal("authenticated renewal not recorded")
	}
}
