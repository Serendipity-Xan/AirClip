package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func removalFixture(t *testing.T, ids ...string) (*windowsSends, []protocol.DeviceInfo, func(command) (any, error)) {
	t.Helper()
	root := t.TempDir()
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Update(func(v *config.Config) {
		v.DefaultTargetID = "b"
		v.Aliases = map[string]string{"b": "custom"}
		v.Pinned = map[string]bool{"b": true}
		v.Routes = map[string]config.Route{"b": {Mask: config.Local, Name: "stale", Fingerprint: "pin", Address: "192.0.2.1:9999", A: 3, Source: "b"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	var peers []protocol.DeviceInfo
	for _, id := range ids {
		peers = append(peers, protocol.DeviceInfo{DeviceID: id, Name: "Same", Online: true, LANCertFP: "pin"})
	}
	q := &windowsSends{store: store, book: openPeerBook(filepath.Join(root, "order.json"), c), status: func() relay.Status { return relay.Status{Connected: true, Devices: peers} }}
	store.OnChange(q.book.changed)
	store.OnChange(q.changed)
	h := desktopHandler(t.Context(), &desktop{sends: q}, store, root, root, &journal{}, func() []protocol.DeviceInfo { return peers }, nil, nil, nil, nil, nil, func() bool { return true }, nil, nil)
	return q, peers, h
}

func TestRemovalPickerAndRestart(t *testing.T) {
	q, peers, h := removalFixture(t, "a", "b", "c", "d")
	before := q.store.Network()
	var frozen pickerSnapshot
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
		frozen = newPickerSnapshot(rows, true)
		if _, err := h(command{Action: "removeDevice", ID: "b"}); err != nil {
			t.Fatal(err)
		}
		if frozen.shortcut('2', 0, true, false) != -1 || !strings.Contains(frozen.line(1), "已失效") {
			t.Fatal("old number still enabled")
		}
		if id, _ := frozen.result(1, true); id != "" {
			t.Fatal("old click still enabled")
		}
		if id, _ := frozen.result(frozen.shortcut('3', 0, true, false), false); id != "c" {
			t.Fatal("third slot moved")
		}
		return "b", true // delayed native result
	}
	if _, err := q.selectPeer(t.Context(), before, true); !errors.Is(err, errSendChanged) {
		t.Fatal("delayed picker accepted")
	}
	c := q.store.Network()
	if !c.WindowsRemoved("b") || c.Hidden("b") || c.Pinned["b"] || c.Aliases["b"] != "" || c.DefaultTargetID != "" || c.WindowsConfirm == 0 {
		t.Fatal("removal preferences lost")
	}
	if r := c.Routes["b"]; r.Mask != config.Local || r.A != 3 || r.Fingerprint != "pin" || r.Address != "" || r.Name != "" || !c.Accept("b", "", 1, config.Local) {
		t.Fatal("transport policy changed")
	}
	if before.WindowsRemoved("b") || c.SameRoutePeer(before, "b") || !c.SameRoutePeer(before, "c") {
		t.Fatal("wrong scope revoked")
	}
	if got, _ := q.book.list(before, peers); len(got) != 0 {
		t.Fatal("older poll accepted")
	}
	for _, p := range [][]protocol.DeviceInfo{peers, nil, peers} {
		if len(desktopDevices(c, peerList(c, p, peers, true))) != 3 {
			t.Fatal("cached or late response revived removed peer")
		}
	}
	v, err := h(command{Action: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if rows := v.(objectMap)["devices"].([]objectMap); len(rows) != 3 || rows[1]["id"] != "c" || rows[1]["number"] != 2 {
		t.Fatal("desktop not compacted")
	}
	s, err := config.NewStore(q.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	c = s.Network()
	book := openPeerBook(q.book.path, c)
	if rows, confirm := book.list(c, peers); len(rows) != 3 || rows[2].DeviceID != "d" || rows[2].Number != 3 || !confirm {
		t.Fatal("restart revived old device")
	}
	stale := command{Action: "repairDevice", ID: "b", Value: "pin", PeerVersion: c.WindowsPeerVersion("b")}
	probe := func(context.Context, config.Config) []protocol.DeviceInfo { return peers }
	peers[1].LANCertFP = "other"
	if _, err = repairDesktopPeer(t.Context(), s, stale, probe); err == nil {
		t.Fatal("wrong pin accepted")
	}
	peers[1].LANCertFP = "pin"
	if _, err = repairDesktopPeer(t.Context(), s, command{Action: "findRemoved"}, probe); err != nil || !s.Get().WindowsRemoved("b") {
		t.Fatal("probe alone restored device")
	}
	if _, err = repairDesktopPeer(t.Context(), s, stale, probe); err != nil {
		t.Fatal(err)
	}
	c = s.Network()
	if rows, _ := book.list(c, peers); len(rows) != 4 || rows[3].DeviceID != "b" || rows[3].Number != 4 || c.Aliases["b"] != "" || c.DefaultTargetID != "" || c.Allowed("b") != config.Local {
		t.Fatal("re-pair did not append without preferences")
	}
	if currentPeerChoice(c, 0, 0, "b") || currentPeerChoice(c, 0, stale.PeerVersion, "b") || c.SameRoutePeer(before, "b") {
		t.Fatal("ABA restored old selection")
	}
}

func TestRemovalOfflineDefaultConfirmation(t *testing.T) {
	q, peers, h := removalFixture(t, "a", "b")
	peers[1].Online = false
	q.candidates(q.store.Network(), nil)
	if _, err := h(command{Action: "removeDevice", ID: "b"}); err != nil {
		t.Fatal(err)
	}
	peers[1].Online = true
	q.pick = func(string, []pickerRow, bool) (string, bool) { return "", false }
	if _, err := q.selectPeer(t.Context(), q.store.Network(), false); !errors.Is(err, context.Canceled) || q.store.Get().WindowsConfirm == 0 {
		t.Fatal("cancel consumed confirmation")
	}
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
		if len(rows) != 1 {
			t.Fatal("late online list accepted")
		}
		return rows[0].ID, false
	}
	for range 2 {
		if id, err := q.selectPeer(t.Context(), q.store.Network(), false); err != nil || id != "a" || q.store.Get().DefaultTargetID != "" {
			t.Fatal("wrong target after confirmation")
		}
		q.pick = nil
	}
	for _, action := range []string{"default", "hide", "removeDevice", "push"} {
		if _, err := h(command{Action: action, ID: "b"}); err == nil {
			t.Fatal("obsolete desktop command accepted")
		}
	}
}

func TestRemovalRevokesUnpinnedPending(t *testing.T) {
	q, peers, h := removalFixture(t, "a", "b", "c")
	c := q.store.Network()
	q.candidates(c, nil)
	stopped := false
	w := &sendSelection{auth: c, peer: "a", stop: func() { stopped = true }}
	q.pending = w
	if !w.valid(c) {
		t.Fatal("invalid test setup")
	}
	if _, err := h(command{Action: "removeDevice", ID: "a"}); err != nil {
		t.Fatal(err)
	}
	if !stopped || q.pending != nil || w.valid(q.store.Network()) {
		t.Fatal("old pending authorization survived")
	}
	cmd := command{Action: "repairDevice", ID: "a", Value: "pin", PeerVersion: q.store.Network().WindowsPeerVersion("a")}
	_, err := repairDesktopPeer(t.Context(), q.store, cmd, func(context.Context, config.Config) []protocol.DeviceInfo {
		if _, err := q.store.Update(func(v *config.Config) { v.Token = "new-group" }); err != nil {
			t.Fatal(err)
		}
		return peers
	})
	if !errors.Is(err, errSendChanged) || q.store.Network().WindowsRemoved("a") {
		t.Fatal("late re-pair or removal crossed groups")
	}
	if _, err = q.store.Update(func(v *config.Config) { v.Token = c.Token }); err != nil || !q.store.Network().WindowsRemoved("a") {
		t.Fatal("late re-pair restored the original group's removed peer")
	}
}

func TestRemovalHiddenSnapshot(t *testing.T) {
	q, _, h := removalFixture(t, "a", "b", "c")
	c := q.store.Network()
	q.candidates(c, nil)
	for _, flag := range []bool{true, false} {
		if _, err := h(command{Action: "hide", ID: "b", Flag: flag, PeerVersion: q.store.Get().WindowsPeerVersion("b")}); err != nil {
			t.Fatal(err)
		}
		rows, _ := q.candidates(q.store.Network(), nil)
		if rows[len(rows)-1].Number != 3 {
			t.Fatal("hide compacted numbers")
		}
	}
	if q.store.Get().SameRoutePeer(c, "b") {
		t.Fatal("hidden and restored still selectable by old snapshot")
	}
}
