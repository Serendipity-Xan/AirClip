package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDev20RosterGroupIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.json")
	store, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	update := func(edit func(*Config)) Config {
		t.Helper()
		c, err := store.Update(edit)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	const a, b = "phone-alpha-123456", "phone-beta-123456"
	original := update(func(c *Config) {
		c.AddWindowsPeer(a, "Phone", "android")
		c.AddWindowsPeer(b, "Phone", "android")
		c.DefaultTargetID = b
		c.Routes = map[string]Route{a: {Fingerprint: "pin", Mask: Local, Conflict: Relay}, b: {Name: "Phone"}}
		c.Aliases = map[string]string{b: "Desk"}
	})
	removed := update(func(c *Config) { c.RemoveWindowsPeer(a) })
	if !removed.WindowsRemoved(a) || removed.WindowsListed(a) || !removed.WindowsListed(b) || removed.WindowsPeerVersion(a) == original.WindowsPeerVersion(a) {
		t.Fatal("wrong peer removed or stale version")
	}
	other := update(func(c *Config) { c.Token = "synthetic-other" })
	if other.WindowsRemoved(a) || other.WindowsListed(b) || other.DefaultTargetID != "" || len(other.Aliases)+len(other.Routes) != 0 {
		t.Fatal("group inherited device preferences")
	}
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte(original.Token)) {
		t.Fatal("prior token archived", err)
	}
	update(func(c *Config) { c.AddWindowsPeer(a, "Phone", "android") })
	store, err = NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	back := update(func(c *Config) { c.Token = original.Token })
	if !back.WindowsRemoved(a) || !back.WindowsListed(b) || back.DefaultTargetID != b || back.Aliases[b] != "Desk" || back.Routes[a].Fingerprint != "pin" || back.Routes[a].Conflict != Relay {
		t.Fatal("original group state lost after restart")
	}
	if other := update(func(c *Config) { c.Token = "synthetic-other" }); !other.WindowsListed(a) || other.WindowsRemoved(a) {
		t.Fatal("second group's added peer lost")
	}
}

func TestDev20RosterUpgrade(t *testing.T) {
	c, _, err := unmarshalConfigWithDefaults([]byte(`{"token":"synthetic","device_id":"pc","windows_peers":{"a":{"version":3,"last_removal":3,"removed":true}},"windows_list_version":3,"routes":{"b":{"name":"Phone","mask":7}},"pinned_devices":{"c":true},"default_target_id":"a"}`))
	if err != nil || c.WindowsListed("a") || !c.WindowsRemoved("a") || c.DefaultTargetID != "" || c.WindowsListed("b") || !c.WindowsListed("c") {
		t.Fatal("upgrade restored removed or unverified device, or dropped explicit pin", err)
	}
}
