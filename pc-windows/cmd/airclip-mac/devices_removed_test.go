package main

import (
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

func TestPermanentDeletionRejectsLiveReplay(t *testing.T) {
	a, out := testEngine(t)
	const id = "and-deleted"
	p := protocol.DeviceInfo{DeviceID: id, Name: "test phone", LANCertFP: "pin", Online: true}
	if _, err := a.store.Update(func(c *config.Config) { c.ServerURL = "https://relay.invalid" }); err != nil {
		t.Fatal(err)
	}
	removedDeviceSnapshot(t, a, out, p)
	a.updatePeers(a.recentPeers([]protocol.DeviceInfo{p}))
	out.next(t, "devices")
	deviceEdit(t, a, out, "default", id, "")
	deviceEdit(t, a, out, "hide", id, "")
	v := deviceEdit(t, a, out, "deleteDevice", id, "")
	c := a.store.Get()
	if len(v["devices"].([]any)) != 0 || c.DefaultTargetID != "" || !c.Hidden(id) || !c.MacDeletedDeviceIDs[id] {
		t.Fatal("deletion did not block and remove hidden/live device")
	}
	b, events := testEngine(t)
	store, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.store = store
	if len(removedDeviceSnapshot(t, b, events, p)) != 0 {
		t.Fatal("online relay replay restored deleted device")
	}
	b.updatePeers(b.recentPeers([]protocol.DeviceInfo{p}))
	if len(events.next(t, "devices")["devices"].([]any)) != 0 || len(b.recent) != 0 {
		t.Fatal("authenticated LAN replay restored deleted device")
	}
	if err := b.deviceCommand(command{Op: "restore", ID: id}); err == nil {
		t.Fatal("normal restore revived deleted device")
	}
}
