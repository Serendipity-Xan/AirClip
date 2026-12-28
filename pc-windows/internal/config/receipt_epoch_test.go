//go:build windows || darwin

package config

import (
	"path/filepath"
	"testing"
)

func TestWindowsReceiptEpoch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	start := store.Get()
	for i, token := range []string{start.Token, "synthetic-other-group", start.Token} {
		if _, err = store.Update(func(c *Config) { c.Token = token; c.ReceiptEpoch = 999 }); err != nil {
			t.Fatal(err)
		}
		store, err = NewStore(path, "")
		if err != nil {
			t.Fatal(err)
		}
		if store.Get().ReceiptEpoch != start.ReceiptEpoch+uint64(i) || store.Get().GroupGeneration != 0 {
			t.Fatal("receipt namespace lost on restart")
		}
	}
}

func TestLANPeerVersionSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	const peer = "fixture-phone"
	update := func(change func(*Config)) Config {
		t.Helper()
		v, err := store.Update(change)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	setPin := func(c *Config) {
		c.Routes = map[string]Route{peer: {Address: "127.0.0.1:1", Fingerprint: "first"}}
	}
	start := update(setPin)
	moved := update(func(c *Config) {
		c.SetRoute(peer, Local, "127.0.0.1:2")
	})
	if start.LANPeerVersion(peer) != moved.LANPeerVersion(peer) {
		t.Fatal("address change invalidated the peer")
	}
	update(func(c *Config) {
		c.Routes = map[string]Route{peer: {Fingerprint: "replacement"}}
	})
	changed := update(setPin)
	if start.SameRoutePeer(changed, peer) || start.LANPeerVersion(peer) == changed.LANPeerVersion(peer) {
		t.Fatal("old peer revived after a pin change")
	}
	update(func(c *Config) { c.HiddenDeviceIDs = []string{peer} })
	visible := update(func(c *Config) { c.HiddenDeviceIDs = nil })
	if visible.LANPeerVersion(peer) == changed.LANPeerVersion(peer) {
		t.Fatal("visibility change did not fence old peer work")
	}
	store, err = NewStore(path, "")
	if err != nil || store.Get().LANPeerVersion(peer) != visible.LANPeerVersion(peer) {
		t.Fatal("peer version lost on restart", err)
	}
}
