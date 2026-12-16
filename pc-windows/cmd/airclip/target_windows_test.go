package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"strings"
	"testing"
)

func TestUSBPresenceRequiresLocalDiscovery(t *testing.T) {
	peers := []protocol.DeviceInfo{
		{DeviceID: "phone", LANFound: true, LANAddrs: []string{"wifi", "usb"}},
		{DeviceID: "other", Online: true, LANAddrs: []string{"usb"}},
	}
	rows := desktopDevices(config.Config{}, peers)
	markUSBDevices(rows, peers, func(addr string) bool { return addr == "usb" })
	if rows[0]["presence"] != "已发现 USB 地址" || rows[1]["presence"] == "已发现 USB 地址" {
		t.Fatal(rows)
	}
}

func TestPeerPresenceAndStrictRouting(t *testing.T) {
	cfg := config.Config{DeviceID: "pc", Token: "test", ServerURL: "https://example.test"}
	remote := []protocol.DeviceInfo{{DeviceID: "pc", Online: true}, {DeviceID: "old", Name: "Phone"}, {DeviceID: "new", Name: "Phone"}}
	local := []protocol.DeviceInfo{{DeviceID: "pc", Online: true}, {DeviceID: "new", Name: "Phone", Online: true}}
	peers := peerList(cfg, remote, local, false)
	if len(peers) != 1 || peers[0].DeviceID != "new" || peers[0].Online || !peers[0].LANFound {
		t.Fatal(peers)
	}
	for _, connected := range []bool{false, true} {
		_, status := trayStatus(cfg, relay.Status{Connected: connected}, peers)
		if !strings.Contains(status, "发现 1 台") || strings.Contains(status, "公网已连接") != connected {
			t.Fatal(status)
		}
	}
	if d, ok := chooseTarget(cfg, remote, local, ""); !ok || d.DeviceID != "new" || !d.LANOnly {
		t.Fatal(d)
	}
	if _, ok := chooseTarget(cfg, remote, nil, ""); ok {
		t.Fatal("automatic send to ambiguous history")
	}
	cfg.DefaultTargetID = "missing"
	if _, ok := chooseTarget(cfg, remote, local, ""); ok {
		t.Fatal("changed missing target")
	}
	if d, ok := chooseTarget(cfg, remote, local, "new"); !ok || d.DeviceID != "new" {
		t.Fatal("manual selection lost")
	}
	cfg.DefaultTargetID = "old"
	cfg.SendLANOnly = true
	if _, ok := chooseTarget(cfg, remote, local, ""); ok {
		t.Fatal("stale default should not be routed")
	}
	remote[2].Online = true
	if d, ok := chooseTarget(cfg, remote, local, "new"); !ok || !d.LANOnly {
		t.Fatal("stale online flag overrode LAN policy")
	}
	cfg.HiddenDeviceIDs = []string{"new"}
	if _, ok := chooseTarget(cfg, remote, local, "new"); ok {
		t.Fatal("hidden device selectable")
	}
	if len(peerList(cfg, remote, local, true)) != 2 || len(peerList(cfg, remote, local, false)) != 1 {
		t.Fatal("hidden device not restorable")
	}
}

func TestExplicitRelayOverridesDefaultLAN(t *testing.T) {
	c := config.Config{DeviceID: "pc", DefaultTargetID: "phone", SendLANOnly: true, ServerURL: "https://example.invalid", Routes: map[string]config.Route{"phone": {Edit: config.Relay, Address: "10.0.0.1:18443", Fingerprint: "pin"}}}
	if !serverAllowed(c, "") || serverAllowed(c, "other") {
		t.Fatal("ignored pair-specific override")
	}
	d, ok := chooseTarget(c, nil, []protocol.DeviceInfo{{DeviceID: "phone"}}, "")
	if !ok || d.LANOnly {
		t.Fatal(d)
	}
	if peers := routePeers(c, nil); len(peers) != 1 || peers[0].LANCertFP != "pin" {
		t.Fatal(peers)
	}
	c.Disconnect = true
	if serverAllowed(c, "") {
		t.Fatal("disconnect ignored")
	}
}

func TestForegroundPhoneWithoutVPS(t *testing.T) {
	stale := []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: "old", LANAddrs: []string{"old:18443"}}}
	fresh := []protocol.DeviceInfo{{DeviceID: "pc", Online: true}, {DeviceID: "phone", Online: true, LANCertFP: "new", LANAddrs: []string{"new:18444"}}}
	cfg := config.Config{DeviceID: "pc", ServerURL: "https://example.test"}
	d, ok := chooseTarget(cfg, stale, fresh, "phone")
	if !ok || !d.LANOnly || d.LANCertFP != "new" || d.LANAddrs[0] != "new:18444" {
		t.Fatal(d)
	}
	if _, ok := chooseTarget(cfg, stale, fresh, "other"); ok {
		t.Fatal("wrong target")
	}
	stale[0].Online = true
	if d, ok := chooseTarget(cfg, stale, fresh, "phone"); !ok || d.LANOnly {
		t.Fatal("relay fallback lost")
	}
}
