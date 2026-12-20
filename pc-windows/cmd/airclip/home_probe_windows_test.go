package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestDev21HomeProbeFreshness(t *testing.T) {
	var p homeProbe
	c := config.Config{ServerURL: "https://example.invalid", GroupGeneration: 8}
	expect := func(timed, unreachable bool) {
		t.Helper()
		ms, failed := p.snapshot(c, time.Now())
		if (ms >= 0) != timed || failed != unreachable {
			t.Fatalf("ms=%d failed=%t", ms, failed)
		}
	}
	expect(false, false)
	old := p.begin(c)
	p.begin(c)(nil)
	old(context.DeadlineExceeded)
	expect(true, false)
	if ms, _ := p.snapshot(c, time.Now().Add(time.Minute)); ms != -1 {
		t.Fatal("expired sample")
	}
	p.begin(c)(config.ErrRouteNetwork)
	expect(false, true)
	p.begin(c)(errors.New("invalid policy"))
	expect(false, false)
	p.begin(c)(nil)
	late := p.begin(c)
	c.Disconnect = true
	p.invalidate(c)
	late(nil)
	c.Disconnect = false
	expect(false, false)
	p.begin(c)(nil)
	c.GroupGeneration++
	expect(false, false)
}

func TestDev21HomeLocalAndPublicEvidence(t *testing.T) {
	c := config.Config{DeviceID: "pc", ServerURL: "https://example.invalid"}
	d := protocol.DeviceInfo{DeviceID: "phone", PublicKnown: true}
	st := relay.Status{Connected: true, Devices: []protocol.DeviceInfo{d}}
	local := []protocol.DeviceInfo{{DeviceID: "phone", LANDiscovery: 1400 * time.Microsecond}}
	row := desktopDevices(c, rosterPeers(c, st, local))[0]
	if row["lanMs"] != int64(1) || row["publicKnown"] != true || row["online"] != false {
		t.Fatal(row)
	}
	st.Connected = false
	local[0].LANChecking = true
	row = desktopDevices(c, rosterPeers(c, st, local))[0]
	if row["lanMs"] != nil || row["publicKnown"] != false {
		t.Fatal(row)
	}
	st.Connected = true
	st.Devices = append(st.Devices, d)
	row = desktopDevices(c, rosterPeers(c, st, local))[0]
	if row["publicKnown"] != false {
		t.Fatal("duplicate ID treated as offline")
	}
}

func TestDev21HomeLANLeaseDoesNotRenewLatency(t *testing.T) {
	cache, c, phone, _ := testWindowsLAN(t, "phone", func() {})
	phone.LANDiscovery = 12 * time.Millisecond
	cache.peers[phone.DeviceID] = &windowsLANEntry{peer: *phone}
	cache.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) { return nil, nil }
	cache.refresh(t.Context(), *c)
	if live := cache.snapshot(); len(live) != 1 || live[0].LANDiscovery != 0 {
		t.Fatal("retained stale LAN measurement or evicted valid lease")
	}
}
