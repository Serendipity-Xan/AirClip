package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev24RoutePreferenceAcrossNetworkChanges(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	const id = "phone"
	const server = "https://synthetic.invalid"
	original := config.Route{Name: "Test phone", Mask: config.Direct, Edit: config.Direct, Conflict: 3, A: 2, OtherB: 3, Source: id}
	update := func(fn func(*config.Config)) config.Config {
		t.Helper()
		c, err := store.Update(fn)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	update(func(c *config.Config) {
		c.AddWindowsPeer(id, original.Name, "android")
		c.Routes = map[string]config.Route{id: original}
		c.ServerURL = server
	})
	edit := func(allowed int) command {
		t.Helper()
		result, err := handle(command{Action: "snapshot"})
		if err != nil {
			t.Fatal(err)
		}
		row := result.(objectMap)["devices"].([]objectMap)[0]
		if row["allowed"] != allowed || row["mask"] != config.Direct || row["conflict"] != 3 {
			t.Fatal("mask or preference changed", row)
		}
		return command{Action: "device", ID: id, State: "local", Alias: "Phone", Version: int64(row["group"].(uint64)), PeerVersion: row["peerVersion"].(uint64), Value: row["routeRevision"].(string)}
	}
	stale := edit(config.Direct)
	update(func(c *config.Config) { c.ServerURL = "" })
	if _, err := handle(stale); err == nil || store.Get().Aliases[id] != "" {
		t.Fatal("saved a stale draft after clearing the address")
	}
	local := edit(0)
	if _, err := handle(local); err != nil {
		t.Fatal(err)
	}
	restored, err := config.LoadFromPath(store.Path(), "")
	if err != nil || restored.Aliases[id] != "Phone" || restored.Routes[id] != original || restored.Allowed(id) != 0 || restored.Accept(id, "", 1, config.Direct) || restored.Accept(id, "", 1, config.Local) {
		t.Fatal("alias-only save changed suspended preference or conflict", err)
	}
	update(func(c *config.Config) { c.ServerURL, c.Disconnect = server, true })
	q := edit(0)
	q.State, q.Mask = "sync", config.Local|config.Direct
	if _, err := handle(q); err == nil || store.Get().Routes[id] != original {
		t.Fatal("accepted a mixed preset while disconnected")
	}
	update(func(c *config.Config) { c.Disconnect = false })
	if _, err := handle(q); err == nil {
		t.Fatal("accepted a draft from before reconnect")
	}
	q = edit(config.Direct)
	q.State, q.Mask = "sync", config.Direct
	if err := validateDeviceEdit(store.Get(), q); err != nil {
		t.Fatal("configured preference rejected", err)
	}
	update(func(c *config.Config) {
		r := c.Routes[id]
		r.OtherB++
		c.Routes[id] = r
	})
	if _, err := handle(q); err == nil {
		t.Fatal("overwrote concurrent proposal with the same mask")
	}
	local = edit(config.Direct)
	update(func(c *config.Config) { c.Token = "other-synthetic-group" })
	if _, err := handle(local); err == nil {
		t.Fatal("stale editor survived group change")
	}
}

func TestDev24RouteAdmission(t *testing.T) {
	c := config.Config{DeviceID: "pc", ServerURL: "https://synthetic.invalid"}
	for _, via := range []int{config.Direct, config.Relay} {
		if !c.Accept("phone", t.Name(), 2, via) {
			t.Fatal("expected configured route")
		}
		cleared := c
		cleared.ServerURL = ""
		if cleared.Accept("phone", t.Name(), 2, via) || !cleared.Accept("phone", "", 1, config.Local) {
			t.Fatal("incorrect admission after clearing address")
		}
	}
}

func TestDev24InvalidServerKeepsDraftButBlocksWAN(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	const legacy = "https://clip.invalid:65536/proxy/"
	const id = "phone"
	c, err := store.Update(func(c *config.Config) {
		c.ServerURL = legacy
		c.AddWindowsPeer(id, "Phone", "android")
		c.SetRoute(id, config.Direct, "")
	})
	if err != nil || c.ServerURL != legacy || store.Network().ServerURL != "" || c.Allowed(id) != 0 || c.Allowed("other") != config.Local ||
		c.Accept(id, "", 1, config.Direct) || c.Accept("other", "", 1, config.Relay) || !c.Accept("other", "", 1, config.Local) {
		t.Fatal("legacy URL was changed or the network gate was bypassed", err)
	}
	value, err := handle(command{Action: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := value.(objectMap)
	if snapshot["serverInvalid"] != true || snapshot["server"] != legacy || snapshot["online"] != false {
		t.Fatal("invalid address not marked in editor")
	}
	edit := command{Action: "device", ID: id, State: "sync", Mask: 3, PeerVersion: c.WindowsPeerVersion(id), Value: desktopRouteRevision(c, id)}
	if _, err := handle(edit); err == nil {
		t.Fatal("enabled mixed preset with invalid server")
	}
	for _, bad := range []string{" ", "https://", "example.invalid", "ftp://clip.invalid", "https://:443", "https://host:", "http://host:0", "http://host:65536", "http://host:-1", "https://host:abc", "https://user@host", "https://host?", "https://host#", "https://host/path?q=x", "https://host/path#x", "http://[bad]", "https://::1", "https://host name", "https://host/ path", "http://host..invalid", "https://999.0.0.1"} {
		if _, err := handle(command{Action: "settings", State: "connection", Address: legacy, Value: bad}); err == nil || store.Get().ServerURL != legacy {
			t.Fatalf("invalid address accepted or saved value changed: %q", bad)
		}
	}
	restored, err := config.LoadFromPath(store.Path(), "")
	if err != nil || restored.ServerURL != legacy || restored.Allowed(id) != 0 {
		t.Fatal("legacy URL lost or activated on restart", err)
	}
	for _, good := range []string{"http://localhost:1", "https://example.invalid/reverse/proxy", "http://[::1]", "https://[2001:db8::1]:65535/path", "http://127.0.0.1:8080"} {
		if _, err := handle(command{Action: "settings", State: "connection", Address: store.Get().ServerURL, Value: good}); err != nil || store.Network().ServerURL != good || store.Get().Allowed(id) != config.Direct {
			t.Fatalf("failed to restore valid address %q: %v", good, err)
		}
	}
}

func TestDev24DesktopLastSeen(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.FixedZone("test", 8*3600))
	for _, ts := range []int64{-1, 0, 123, now.UnixMilli(), now.Add(time.Hour).Unix()} {
		if got := desktopPresence(protocol.DeviceInfo{LastSeen: ts}, now); !strings.Contains(got, "时间未知") {
			t.Fatal("invalid time displayed", got)
		}
	}
	last := now.Add(-20 * time.Minute).Unix()
	if got := desktopPresence(protocol.DeviceInfo{LastSeen: last}, now); got != "最后在线 2025 年 12 月 31 日 23:50" {
		t.Fatal(got)
	}
	if got := desktopPresence(protocol.DeviceInfo{LastSeen: now.Unix()}, now); got != "最后在线 1 月 1 日 00:10" {
		t.Fatal(got)
	}
	c := config.Config{DeviceID: "self", Token: "synthetic"}
	path := filepath.Join(t.TempDir(), "order.json")
	book := openPeerBook(path, c)
	last = time.Now().Add(-time.Hour).Unix()
	book.roster(c, []protocol.DeviceInfo{{DeviceID: "one", LANFound: true, LastSeen: last}, {DeviceID: "two", LastSeen: last - 10}})
	book = openPeerBook(path, c)
	r := book.roster(c, []protocol.DeviceInfo{{DeviceID: "one", LastSeen: last - 60}})
	if len(r.visible) != 1 || len(r.other) != 1 || r.visible[0].LastSeen != last || r.visible[0].LANFound || r.other[0].LastSeen != last-10 {
		t.Fatal("stale list or restart changed last observation", r)
	}
	c.Token, c.GroupGeneration = "another", 1
	r = book.roster(c, []protocol.DeviceInfo{{DeviceID: "one"}})
	if len(r.other) != 1 || r.other[0].LastSeen != 0 {
		t.Fatal("observation crossed group boundary", r)
	}
}
