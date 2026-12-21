package main

import (
	"bytes"
	"os"
	"reflect"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

// Drive just the registration callback, without starting a connection or worker.
func removedDeviceSnapshot(t *testing.T, a *engine, out events, devices ...protocol.DeviceInfo) []any {
	t.Helper()
	a.netState.ctx = a.ctx
	a.acceptStatus(a.ctx, relay.Status{Connected: true, Devices: devices})
	out.next(t, "network")
	return out.next(t, "devices")["devices"].([]any)
}

func TestDeviceRemovalRejectsOfflineReplayAcrossRestart(t *testing.T) {
	a, out := testEngine(t)
	old := protocol.DeviceInfo{DeviceID: "and-old", Name: "same"}
	keep := protocol.DeviceInfo{DeviceID: "and-new", Name: "same"}
	id := old.DeviceID
	if _, err := a.store.Update(func(c *config.Config) { c.ServerURL = "https://relay.invalid" }); err != nil {
		t.Fatal(err)
	}
	if rows := removedDeviceSnapshot(t, a, out, old, keep); len(rows) != 2 {
		t.Fatal("new offline registrations were suppressed")
	}
	deviceEdit(t, a, out, "alias", id, "old alias")
	deviceEdit(t, a, out, "default", id, "")
	deviceEdit(t, a, out, "pin", keep.DeviceID, "")
	deviceEdit(t, a, out, "remove", id, "")
	if rows := removedDeviceSnapshot(t, a, out, old, keep); len(rows) != 1 || rows[0].(map[string]any)["id"] != keep.DeviceID {
		t.Fatal("same snapshot restored removed ID or dropped same-name peer")
	}
	if _, ok := a.store.Get().Routes[id]; ok {
		t.Fatal("offline snapshot persisted removed name")
	}
	b, events := testEngine(t)
	store, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.store = store
	// A policy may arrive independently of the device directory.
	policy := config.Route{Mask: config.Local, Revision: 7, Conflict: config.Direct}
	if _, err := store.Update(func(c *config.Config) {
		c.Routes[id] = policy
		migrateLegacyDevices(c, command{LegacyTarget: id, LegacyDevices: []legacyDevice{{ID: id, Name: "cached"}}})
	}); err != nil {
		t.Fatal(err)
	}
	keep.Name = "renamed"
	rows := removedDeviceSnapshot(t, b, events, old, keep)
	c := store.Get()
	if len(rows) != 1 || !c.Pinned[keep.DeviceID] || c.Routes[keep.DeviceID].Name != keep.Name || c.Routes[id] != policy || !c.MacRemovedDeviceIDs[id] || c.DefaultTargetID != "" {
		t.Fatal("policy, migration or sibling name write defeated removal")
	}
	if _, ok := b.netState.devices[id]; ok || b.deviceCommand(command{Op: "default", ID: id}) == nil {
		t.Fatal("removed registration still selectable")
	}
	old.Online = true
	rows = removedDeviceSnapshot(t, b, events, old, keep)
	c = store.Get()
	policy.Name = old.Name
	if len(rows) != 2 || c.MacRemovedDeviceIDs[id] || c.Routes[id] != policy || c.Aliases[id] != "" || c.DefaultTargetID != "" || len(b.peers) != 0 {
		t.Fatal("server return lost policy, became LAN, or revived preferences")
	}
	if err := b.deviceCommand(command{Op: "remove", ID: id}); err == nil {
		t.Fatal("removed live server peer")
	}
	old.Online = false
	if len(removedDeviceSnapshot(t, b, events, old, keep)) != 2 {
		t.Fatal("live return was not remembered")
	}
}

func TestDeviceRemovalPairAndGroupScope(t *testing.T) {
	a, out := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) {
		c.Token, c.ServerURL = "group-a", "https://relay.invalid"
		c.MacRemovedDeviceIDs = map[string]bool{"win-a": true, "win-b": true}
	}); err != nil {
		t.Fatal(err)
	}
	pair := func(group string) {
		t.Helper()
		if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=win-a&token=" + group}); err != nil {
			t.Fatal(err)
		}
		out.next(t, "paired")
		out.next(t, "devices")
		out.next(t, "status")
	}
	pair("group-a")
	p, q := protocol.DeviceInfo{DeviceID: "win-a"}, protocol.DeviceInfo{DeviceID: "win-b"}
	rows := removedDeviceSnapshot(t, a, out, p, q)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != p.DeviceID || a.store.Get().DefaultTargetID != "" || len(a.peers) != 0 {
		t.Fatal("explicit re-pair did not lift exactly one removal")
	}
	pair("group-b")
	if c := a.store.Get(); len(c.MacRemovedDeviceIDs) != 0 || len(c.Routes) != 0 {
		t.Fatal("previous group leaked removal or route")
	}
}

func TestDeviceRemovalCommitAndLANReturn(t *testing.T) {
	a, out := testEngine(t)
	const id = "and-old"
	policy := config.Route{Mask: config.Relay, Edit: config.Direct, Revision: 4}
	if _, err := a.store.Update(func(c *config.Config) {
		r := policy
		r.Name, r.Address, r.Fingerprint = "old", "192.0.2.1:1234", "pin"
		c.Routes = map[string]config.Route{id: r}
		c.DefaultTargetID = id
		c.Aliases = map[string]string{id: "alias"}
		c.Pinned = map[string]bool{id: true}
		c.MacRemovedDeviceIDs = map[string]bool{"other": true}
	}); err != nil {
		t.Fatal(err)
	}
	a.recovery = map[string]seenPeer{id: {}, "keep": {}}
	a.refreshHints = []protocol.DeviceInfo{{DeviceID: id}, {DeviceID: "keep"}, {DeviceID: id}}
	before := a.store.Get()
	disk, err := os.ReadFile(a.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	blocked := a.store.Path() + ".tmp"
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.deviceCommand(command{Op: "remove", ID: id}); err == nil {
		t.Fatal("removal succeeded with a blocked config write")
	}
	if !reflect.DeepEqual(a.store.Get(), before) || len(a.refreshHints) != 3 || len(a.recovery) != 2 || len(out) != 0 {
		t.Fatal("failed save partially removed peer or published a change")
	}
	if after, err := os.ReadFile(a.store.Path()); err != nil || !bytes.Equal(after, disk) {
		t.Fatalf("failed removal changed the persisted config (read error: %v)", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	v := deviceEdit(t, a, out, "remove", id, "")
	if _, ok := a.recovery[id]; ok || len(a.recovery) != 1 || len(a.refreshHints) != 1 || a.refreshHints[0].DeviceID != "keep" || len(v["devices"].([]any)) != 0 || a.store.Get().Routes[id] != policy {
		t.Fatal("removal retained local metadata or damaged policy or other hints")
	}
	saved, err := config.LoadFromPath(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !saved.MacRemovedDeviceIDs[id] || saved.DefaultTargetID != "" || saved.Pinned[id] || saved.Aliases[id] != "" || saved.Routes[id] != policy {
		t.Fatal("retry did not persist removal and policy together")
	}
	p := protocol.DeviceInfo{DeviceID: id, Name: "returned"}
	a.updatePeers([]protocol.DeviceInfo{p})
	if len(out.next(t, "devices")["devices"].([]any)) != 0 || !a.store.Get().MacRemovedDeviceIDs[id] {
		t.Fatal("unverified reply lifted removal")
	}
	p.LANCertFP = "new"
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	a.updatePeers(nil)
	policy.Name = p.Name
	if c := a.store.Get(); len(out.next(t, "devices")["devices"].([]any)) != 1 || c.MacRemovedDeviceIDs[id] || !c.MacRemovedDeviceIDs["other"] || c.Routes[id] != policy {
		t.Fatal("LAN return did not restore exactly the verified peer with its policy")
	}
}

// The Mac UI currently exposes only the send default, but a saved config
// can also carry an independent pull binding for the removed ID.
func TestDeviceRemovalClearsOnlyMatchingPullBinding(t *testing.T) {
	const removed = "and-old"
	for _, source := range []string{removed, "and-keep"} {
		t.Run(source, func(t *testing.T) {
			a, out := testEngine(t)
			before, err := a.store.Update(func(c *config.Config) {
				c.Routes = map[string]config.Route{removed: {Name: "old"}, "and-keep": {Name: "keep"}}
				c.SetPullSource(source, "pin")
			})
			if err != nil || before.DefaultPullID != source || before.PullBinding == "" {
				t.Fatalf("could not seed pull source: %v", err)
			}
			deviceEdit(t, a, out, "remove", removed, "")
			saved, err := config.LoadFromPath(a.store.Path(), "")
			if err != nil {
				t.Fatal(err)
			}
			if source == removed {
				before.SetPullSource("", "")
			}
			for where, c := range map[string]config.Config{"memory": a.store.Get(), "disk": saved} {
				if c.DefaultPullID != before.DefaultPullID || c.PullBinding != before.PullBinding || c.PullFingerprint != before.PullFingerprint {
					t.Errorf("wrong pull binding in %s after removal: source=%q, want %q", where, c.DefaultPullID, before.DefaultPullID)
				}
			}
		})
	}
}
