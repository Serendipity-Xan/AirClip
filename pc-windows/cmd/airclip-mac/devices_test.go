package main

import (
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
)

func TestDeviceListUsesExactIdentity(t *testing.T) {
	a, out := testEngine(t)
	phone := protocol.DeviceInfo{DeviceID: "and-00000001", Name: "同名手机", Platform: "android", LANCertFP: "a"}
	other := phone
	other.DeviceID, other.LANCertFP = "and-00000002", "b"
	a.updatePeers([]protocol.DeviceInfo{other, phone, phone, {DeviceID: a.store.Get().DeviceID, LANCertFP: "c"}, {DeviceID: "no-cert"}, {LANCertFP: "d"}})
	list := out.next(t, "devices")["devices"].([]any)
	if len(list) != 2 || len(a.peers) != 2 {
		t.Fatalf("got %d rows and %d send targets, expected one per unique remote ID", len(list), len(a.peers))
	}
	for i, p := range []protocol.DeviceInfo{phone, other} {
		row := list[i].(map[string]any)
		if row["id"] != p.DeviceID || row["name"] != p.Name || row["online"] != true || !a.peers[p.DeviceID].LANOnly {
			t.Fatal("reordered, relabeled or misrouted same-name peers")
		}
	}
}

func deviceEdit(t *testing.T, a *engine, out events, op, id, text string) event {
	t.Helper()
	if err := a.deviceCommand(command{Op: op, ID: id, Text: text, GroupEpoch: a.groupEpoch}); err != nil {
		t.Fatalf("%s failed: %v", op, err)
	}
	return out.next(t, "devices")
}

func TestDevicePreferencesSurviveOfflineAndRestart(t *testing.T) {
	a, out := testEngine(t)
	const first, second = "and-00000001", "and-00000002"
	phone := protocol.DeviceInfo{DeviceID: first, Name: "同名手机", Platform: "android", LANCertFP: "fp"}
	other := phone
	other.DeviceID = second
	a.updatePeers([]protocol.DeviceInfo{phone, other})
	out.next(t, "devices")
	deviceEdit(t, a, out, "alias", first, "  家用  ")
	deviceEdit(t, a, out, "alias", second, "工作")
	deviceEdit(t, a, out, "pin", first, "")
	deviceEdit(t, a, out, "default", first, "")
	if a.peers[first].Name != "家用" || a.peers[second].Name != "工作" || a.discovered[first].Name != phone.Name {
		t.Fatal("aliases crossed identities or modified discovery")
	}
	store, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b, restarted := testEngine(t)
	b.store = store
	b.updatePeers([]protocol.DeviceInfo{other})
	v := restarted.next(t, "devices")
	rows := v["devices"].([]any)
	if v["target"] != first || len(rows) != 2 || len(b.peers) != 1 || b.peers[second].Name != "工作" {
		t.Fatal("default changed or offline device became routable")
	}
	old := rows[0].(map[string]any)
	if old["name"] != phone.Name || old["alias"] != "家用" || old["online"] != false || old["keep"] != true || old["platform"] != "android" {
		t.Fatal("offline display preferences lost")
	}
	v = deviceEdit(t, b, restarted, "unpin", first, "")
	if v["target"] != first || b.store.Get().Pinned[first] {
		t.Fatal("unpin and default must be independent")
	}
	v = deviceEdit(t, b, restarted, "default", "", "")
	if v["target"] != "" {
		t.Fatal("cannot clear default")
	}
	deviceEdit(t, b, restarted, "alias", first, " ")
	phone.Name = "改名手机"
	b.updatePeers([]protocol.DeviceInfo{phone, other})
	restarted.next(t, "devices")
	if b.peers[first].Name != phone.Name || b.store.Get().Routes[first].Name != phone.Name || b.peers[second].Name != "工作" {
		t.Fatal("cleared alias did not follow remote rename")
	}
}

func TestDeviceHiddenAndRemovedAreNotSendTargets(t *testing.T) {
	a, out := testEngine(t)
	p := protocol.DeviceInfo{DeviceID: "and-00112233", Name: "A", LANCertFP: "fp"}
	id := p.DeviceID
	a.updatePeers(a.recentPeers([]protocol.DeviceInfo{p}))
	out.next(t, "devices")
	deviceEdit(t, a, out, "alias", id, "备注")
	deviceEdit(t, a, out, "pin", id, "")
	deviceEdit(t, a, out, "default", id, "")
	v := deviceEdit(t, a, out, "hide", id, "")
	if len(a.peers) != 0 || v["target"] != "" || !a.store.Get().Hidden(id) || v["devices"].([]any)[0].(map[string]any)["hidden"] != true {
		t.Fatal("hidden peer remains selectable or missing from management")
	}
	a.send(command{Kind: "text", Target: id, Text: "test"})
	out.next(t, "error")
	hidden := a.store.Get()
	meta := protocol.TransferMeta{FromDeviceID: id, Mode: protocol.ModeLAN, TransferID: transferID(), GroupGeneration: &hidden.GroupGeneration}
	if a.waiting != nil || a.sending || a.snapshot(id, true).Kind != "error" || a.OnIncoming(meta, hidden.Token) != nil {
		t.Fatal("hidden device can send, receive, wait, or pull")
	}
	if err := a.deviceCommand(command{Op: "default", ID: id}); err == nil {
		t.Fatal("accepted hidden default")
	}
	a.updatePeers(nil)
	out.next(t, "devices")
	v = deviceEdit(t, a, out, "restore", id, "")
	if v["target"] != "" || len(a.peers) != 0 || a.store.Get().Hidden(id) {
		t.Fatal("restore selected an offline peer")
	}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	if a.peers[id].Name != "备注" {
		t.Fatal("restore discarded alias")
	}
	deviceEdit(t, a, out, "default", id, "")
	if err := a.deviceCommand(command{Op: "remove", ID: id}); err == nil {
		t.Fatal("stale remove command deleted a now-online peer")
	}
	a.updatePeers(nil)
	out.next(t, "devices")
	v = deviceEdit(t, a, out, "remove", id, "")
	c := a.store.Get()
	if len(a.peers)+len(a.discovered)+len(a.recent)+len(c.Routes)+len(c.Pinned)+len(c.Aliases)+len(c.HiddenDeviceIDs) != 0 || v["target"] != "" || len(v["devices"].([]any)) != 0 {
		t.Fatal("removed record or target retained")
	}
	a.updatePeers([]protocol.DeviceInfo{p})
	if out.next(t, "devices")["target"] != "" || a.peers[id].Name != p.Name {
		t.Fatal("rediscovery resurrected preference")
	}
}

func TestDeviceForgetCancelsWait(t *testing.T) {
	for _, op := range []string{"hide", "remove"} {
		t.Run(op, func(t *testing.T) {
			a, out := testEngine(t)
			p := protocol.DeviceInfo{DeviceID: "A", Name: "A", LANCertFP: "fp"}
			a.updatePeers([]protocol.DeviceInfo{p})
			out.next(t, "devices")
			a.updatePeers(nil)
			out.next(t, "devices")
			a.send(command{Target: p.DeviceID, Kind: "text", Text: "test"})
			out.next(t, "waiting")
			if err := a.deviceCommand(command{Op: op, ID: p.DeviceID}); err != nil {
				t.Fatal(err)
			}
			if out.next(t, "waiting")["id"] != "" {
				t.Fatal("waiting not cancelled")
			}
			out.next(t, "status")
			out.next(t, "devices")
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			a.updatePeers([]protocol.DeviceInfo{p})
			if a.waiting != nil || a.sending {
				t.Fatal("sent after cancellation")
			}
		})
	}
}

func TestDeviceRenameAndPrivatePairCopy(t *testing.T) {
	a, out := testEngine(t)
	listen(t, a)
	state := out.next(t, "state")
	before, fp := a.store.Get(), a.server.CertFingerprint()
	if state["uri"] != nil || state["token"] != nil || state["qr"] != nil {
		t.Fatal("state exposes pairing link")
	}
	if err := a.deviceCommand(command{Op: "rename", Text: "  研发 Mac  "}); err != nil {
		t.Fatal(err)
	}
	store, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	c := store.Get()
	if c.DeviceName != "研发 Mac" || c.DeviceID != before.DeviceID || c.Token != before.Token || fp != a.server.CertFingerprint() {
		t.Fatal("rename changed identity or was not persisted")
	}
	a.state()
	renamed := out.next(t, "state")
	if renamed["name"] != c.DeviceName || renamed["qr"] != nil || renamed["uri"] != nil || len(out) != 0 {
		t.Fatal("stale QR or unsolicited copy")
	}
	if err := a.deviceCommand(command{Op: "pairURI"}); err != nil {
		t.Fatal(err)
	}
	uri := out.next(t, "pairURI")["uri"].(string)
	u, err := url.Parse(uri)
	if err != nil || u.Query().Get("target_name") != c.DeviceName || u.Query().Get("target_id") != c.DeviceID || u.Query().Get("fp") != fp || u.Query().Get("platform") != protocol.PlatformMacOS {
		t.Fatal("pairing link and local identity disagree")
	}
	beacon := lan.BuildDiscoveryReply(a.store.Get(), a.server.Port(), fp, "test")
	if beacon.Name != c.DeviceName || beacon.DeviceID != c.DeviceID || beacon.LANCertFP != fp {
		t.Fatal("discovery reply stale after rename")
	}
	png, err := qr.EncodePNG(uri, 512)
	if err := a.deviceCommand(command{Op: "pairQR"}); err != nil {
		t.Fatal(err)
	}
	if err != nil || out.next(t, "pairQR")["qr"] != base64.StdEncoding.EncodeToString(png) {
		t.Fatal("QR differs from copied pairing link")
	}
	b, _ := testEngine(t)
	beforeB := b.store.Get()
	if err := b.configure(command{Op: "pair", URI: uri}); err != nil || b.store.Get().Token != c.Token || b.store.Get().DeviceID != beforeB.DeviceID {
		t.Fatal("second machine failed to join independently")
	}
}

func TestDeviceSaveFailureLeavesSelectionIntact(t *testing.T) {
	a, out := testEngine(t)
	p := protocol.DeviceInfo{DeviceID: "A", Name: "手机", LANCertFP: "fp"}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	deviceEdit(t, a, out, "default", p.DeviceID, "")
	// Block only this temporary test store's atomic write.
	if err := os.Mkdir(a.store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices") // Unchanged discovery should not attempt a write.
	for _, op := range []string{"hide", "remove", "alias", "rename"} {
		if err := a.deviceCommand(command{Op: op, ID: p.DeviceID, Text: "新名"}); err == nil || strings.Contains(err.Error(), a.store.Path()) {
			t.Fatalf("unreported or unsanitized %s failure", op)
		}
	}
	c := a.store.Get()
	if c.DefaultTargetID != p.DeviceID || c.Hidden(p.DeviceID) || a.peers[p.DeviceID].Name != p.Name || len(out) != 0 {
		t.Fatal("failed update changed live selection or emitted a false success")
	}
}

func TestDeviceMigrationAndValidation(t *testing.T) {
	a, out := testEngine(t)
	before := a.store.Get()
	legacy := command{LegacyTarget: "A", LegacyDevices: []legacyDevice{{ID: "A", Name: "旧名"}, {ID: "A", Name: "重复"}, {ID: "B", Name: "旧名"}, {ID: before.DeviceID}, {ID: ""}, {ID: "invalid\n"}}}
	_, err := a.store.Update(func(c *config.Config) {
		c.Routes = map[string]config.Route{"B": {Name: "新名", Mask: config.Local, Revision: 3}}
		migrateLegacyDevices(c, legacy)
	})
	if err != nil {
		t.Fatal(err)
	}
	a.updatePeers(nil)
	if v := out.next(t, "devices"); len(v["devices"].([]any)) != 2 || v["target"] != "A" || len(a.peers) != 0 {
		t.Fatal("legacy migration lost or selected invalid devices")
	}
	for _, bad := range []command{
		{Op: "rename", Text: "  "}, {Op: "rename", Text: strings.Repeat("名", 49)}, {Op: "rename", Text: "坏\n名"},
		{Op: "alias", ID: "A", Text: "AirClip://pair?test"},
		{Op: "alias", ID: "A", Text: strings.Repeat("名", 49)}, {Op: "alias", ID: "A", Text: "bad\x00"},
		{Op: "default", ID: before.DeviceID}, {Op: "remove", ID: "unknown"}, {Op: "hide"}, {Op: "invalid", ID: "A"},
	} {
		if err := a.deviceCommand(bad); err == nil {
			t.Fatalf("accepted invalid %s", bad.Op)
		}
	}
	c := a.store.Get()
	if len(out) != 0 || c.DeviceName != before.DeviceName || c.Routes["A"].Name != "旧名" || c.Routes["B"].Name != "新名" || c.Routes["B"].Revision != 3 || c.DefaultTargetID != "A" {
		t.Fatal("invalid operation mutated preferences or route")
	}
	deviceEdit(t, a, out, "pin", "A", "")
	deviceEdit(t, a, out, "alias", "A", "备注")
	deviceEdit(t, a, out, "hide", "B", "")
	if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=other&token=test-group"}); err != nil {
		t.Fatal(err)
	}
	out.next(t, "paired")
	if v := out.next(t, "devices"); len(v["devices"].([]any)) != 0 || v["target"] != "" {
		t.Fatal("previous group leaked preferences")
	}
}
