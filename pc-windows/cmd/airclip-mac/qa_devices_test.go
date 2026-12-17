package main

import (
	"path/filepath"
	"testing"

	"airclip/pc-windows/internal/protocol"
)

const qaPairLink = "airclip://pair?target_id=win-00000003&token=qa-group-two"

func qaPhones() (protocol.DeviceInfo, protocol.DeviceInfo) {
	return protocol.DeviceInfo{DeviceID: "and-00000001", Name: "手机", LANCertFP: "first"},
		protocol.DeviceInfo{DeviceID: "and-00000002", Name: "手机", LANCertFP: "second"}
}

func qaImport(t *testing.T, a *engine, out events) event {
	t.Helper()
	previous := a.groupEpoch
	changed := a.store.Get().Token != "qa-group-two"
	if err := a.configure(command{Op: "pair", URI: qaPairLink}); err != nil {
		t.Fatal(err)
	}
	paired := out.next(t, "paired")
	if paired["groupChanged"] != changed || paired["groupEpoch"] != float64(previous+1) {
		t.Fatalf("unexpected import event: %v", paired)
	}
	v := out.next(t, "devices")
	out.next(t, "status")
	return v
}

func TestQAOfflineSwitchHideRestore(t *testing.T) {
	a, out := testEngine(t)
	p, q := qaPhones()
	a.updatePeers([]protocol.DeviceInfo{p, q})
	out.next(t, "devices")
	deviceEdit(t, a, out, "default", p.DeviceID, "")
	a.updatePeers([]protocol.DeviceInfo{q})
	out.next(t, "devices")
	a.send(command{Op: "send", Target: p.DeviceID, Kind: "text", Text: "fixture"})
	wait := out.next(t, "waiting")
	defer a.cancelWait(wait["id"].(string))
	v := deviceEdit(t, a, out, "default", q.DeviceID, "")
	if v["target"] != q.DeviceID || a.waiting == nil || a.waiting.req.Target != p.DeviceID || a.sending {
		t.Fatal("changing the default changed an existing offline send")
	}
	if err := a.deviceCommand(command{Op: "hide", ID: p.DeviceID}); err != nil {
		t.Fatal(err)
	}
	if out.next(t, "waiting")["id"] != "" {
		t.Fatal("hidden destination still waiting")
	}
	out.next(t, "status")
	out.next(t, "devices")
	a.updatePeers([]protocol.DeviceInfo{p, q})
	out.next(t, "devices")
	if _, ok := a.peers[p.DeviceID]; ok || a.waiting != nil || a.sending {
		t.Fatal("hidden phone became routable on rediscovery")
	}
	v = deviceEdit(t, a, out, "restore", p.DeviceID, "")
	if v["target"] != q.DeviceID || a.sending || a.waiting != nil || len(a.peers) != 2 {
		t.Fatal("restoring a phone revived the old destination or send")
	}
}

func TestQAReimportResetsTarget(t *testing.T) {
	a, out := testEngine(t)
	qaImport(t, a, out)
	p, q := qaPhones()
	a.updatePeers([]protocol.DeviceInfo{p, q})
	out.next(t, "devices")
	deviceEdit(t, a, out, "default", p.DeviceID, "")
	deviceEdit(t, a, out, "hide", q.DeviceID, "")
	// The import prompt explicitly promises to reset the destination.
	v := qaImport(t, a, out)
	c := a.store.Get()
	if !c.Hidden(q.DeviceID) || len(a.peers) != 0 {
		t.Fatal("same-group reimport lost hidden state or kept live routes")
	}
	if v["target"] != "" || c.DefaultTargetID != "" {
		t.Errorf("same link reimport: published target=%q, persisted target=%q", v["target"], c.DefaultTargetID)
	}
}

func TestGroupChangeBlocksQueuedUploadToReusedID(t *testing.T) {
	q := qaSetup(t)
	old := q.p
	old.LANCertFP = "old-group"
	q.a.updatePeers([]protocol.DeviceInfo{old})
	q.out.next(t, "devices")
	path := qaFile(t, filepath.Join(t.TempDir(), "sample.txt"), "synthetic payload")
	req := command{Op: "send", Kind: "files", Target: old.DeviceID, Paths: []string{path}, GroupEpoch: q.a.groupEpoch}
	qaImport(t, q.a, q.out)
	q.online()
	q.out.next(t, "devices")
	q.a.send(req)
	q.out.next(t, "error")
	if len(q.phases()) != 0 || len(q.bodies) != 0 || q.a.waiting != nil {
		t.Fatal("old selection delivered or retained after group change")
	}
	// A fresh selection must still reach the new peer over the same local TLS fixture.
	req.GroupEpoch = q.a.groupEpoch
	q.a.send(req)
	if q.phases()["success"] != 1 || len(q.bodies) != 1 || string(<-q.bodies) != "synthetic payload" {
		t.Fatal("fresh selection was not delivered exactly once")
	}
}

func TestQAOldSelectionAfterGroupChange(t *testing.T) {
	a, out := testEngine(t)
	p, _ := qaPhones()
	oldEpoch, oldToken := a.discoveryEpoch, a.store.Get().Token
	a.acceptDiscoveryLocked(oldEpoch, oldToken, []protocol.DeviceInfo{p})
	out.next(t, "devices")
	deviceEdit(t, a, out, "default", p.DeviceID, "")
	// Simulate a command queued before the UI processes the paired event.
	req := command{Op: "send", Kind: "text", Target: p.DeviceID, Text: "old selection", GroupEpoch: a.groupEpoch}
	if v := qaImport(t, a, out); v["target"] != "" || len(v["devices"].([]any)) != 0 {
		t.Fatal("different group retained old targets")
	}
	a.acceptDiscoveryLocked(oldEpoch, oldToken, []protocol.DeviceInfo{p})
	if len(out) != 0 || len(a.peers) != 0 {
		t.Fatal("accepted old discovery response")
	}
	checkRejected := func() {
		t.Helper()
		a.send(req)
		out.next(t, "error")
		if a.waiting != nil || a.sending || len(out) != 0 {
			t.Fatal("old command crossed the pairing boundary")
		}
	}
	checkRejected()
	p.Name, p.LANCertFP = "新组手机", "replacement"
	a.acceptDiscoveryLocked(a.discoveryEpoch, a.store.Get().Token, []protocol.DeviceInfo{p})
	out.next(t, "devices")
	checkRejected()
	if err := a.deviceCommand(command{Op: "hide", ID: p.DeviceID, GroupEpoch: req.GroupEpoch}); err == nil {
		t.Fatal("old hide command affected a different device group")
	}
	a.updatePeers(nil)
	out.next(t, "devices")
	req.GroupEpoch = a.groupEpoch
	a.send(req)
	a.cancelWait(out.next(t, "waiting")["id"].(string))
}
