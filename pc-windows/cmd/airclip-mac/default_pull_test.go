package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func pullRow(t *testing.T, devices event, id string) event {
	t.Helper()
	for _, row := range devices["devices"].([]any) {
		r := row.(map[string]any)
		if r["id"] == id {
			return r
		}
	}
	t.Fatalf("missing device %q", id)
	return nil
}

func setPull(t *testing.T, a *engine, out events, id, previous string) event {
	t.Helper()
	cmd := command{Op: "defaultPull", Session: a.netState.session, GroupEpoch: a.groupEpoch, ID: id, ExpectedPull: previous, PullKey: a.pullChoices[id].key}
	if err := a.deviceCommand(cmd); err != nil {
		t.Fatal(err)
	}
	e := out.next(t, "devices")
	if e["defaultPull"] != id {
		t.Fatal("wrong default pull in devices event")
	}
	return e
}

func TestMacDefaultPullRestart(t *testing.T) {
	a, out := testEngine(t)
	p := protocol.DeviceInfo{DeviceID: "and-phone", Platform: "android", LANCertFP: strings.Repeat("a", 64)}
	const pc = "win-send"
	a.updatePeers([]protocol.DeviceInfo{p, {DeviceID: pc, Platform: "windows", LANCertFP: "pc-pin"}})
	initial := out.next(t, "devices")
	key := pullRow(t, initial, p.DeviceID)["pullKey"].(string)
	if initial["defaultPull"] != "" || pullRow(t, initial, p.DeviceID)["canDefaultPull"] != true || key == "" || pullRow(t, initial, pc)["pullKey"] != "" {
		t.Fatal("missing pull key or wrong eligibility")
	}
	deviceEdit(t, a, out, "default", pc, "")
	saved := setPull(t, a, out, p.DeviceID, "")
	c := a.store.Get()
	wire, _ := json.Marshal(saved)
	if saved["target"] != pc || c.PullFingerprint != p.LANCertFP || c.PullBinding == "" || strings.Contains(string(wire), c.PullFingerprint) || strings.Contains(string(wire), c.PullBinding) {
		t.Fatal("send target changed, missing binding or private pin leaked")
	}
	b, events := testEngine(t)
	var err error
	b.store, err = config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.updatePeers(nil)
	offline := events.next(t, "devices")
	row := pullRow(t, offline, p.DeviceID)
	if offline["target"] != pc || offline["defaultPull"] != p.DeviceID || row["canPull"] != false || row["pullKey"] != "" || row["pullChanged"] != false {
		t.Fatal("lost durable selection or offered offline read")
	}
	p.LANCertFP = strings.ToUpper(p.LANCertFP)
	b.updatePeers([]protocol.DeviceInfo{p})
	row = pullRow(t, events.next(t, "devices"), p.DeviceID)
	if row["pullChanged"] != false || row["canPull"] != true || row["pullKey"] == key {
		t.Fatal("same phone not recognized or previous process key reused")
	}
	if setPull(t, b, events, "", p.DeviceID)["target"] != pc {
		t.Fatal("clear reset send target")
	}
}

func TestMacDefaultPullReset(t *testing.T) {
	for _, action := range []string{"hide", "remove", "reimport", "new group"} {
		t.Run(action, func(t *testing.T) {
			a, out := testEngine(t)
			if action == "reimport" {
				qaImport(t, a, out)
			}
			p := protocol.DeviceInfo{DeviceID: "and-test", Platform: "android", LANCertFP: "pin"}
			a.updatePeers([]protocol.DeviceInfo{p})
			out.next(t, "devices")
			setPull(t, a, out, p.DeviceID, "")
			key := a.pullChoices[p.DeviceID].key
			switch action {
			case "hide":
				deviceEdit(t, a, out, "hide", p.DeviceID, "")
				deviceEdit(t, a, out, "restore", p.DeviceID, "")
			case "remove":
				a.updatePeers(nil)
				out.next(t, "devices")
				deviceEdit(t, a, out, "remove", p.DeviceID, "")
			default:
				qaImport(t, a, out)
			}
			a.updatePeers([]protocol.DeviceInfo{p})
			e := out.next(t, "devices")
			c, err := config.LoadFromPath(a.store.Path(), "")
			if err != nil || e["defaultPull"] != "" || c.DefaultPullID != "" || c.PullBinding != "" || c.PullFingerprint != "" || a.pullChoices[p.DeviceID].key == key {
				t.Fatal("selection or old key revived after reset")
			}
		})
	}
}

func TestMacDefaultPullStaleAndRollback(t *testing.T) {
	a, out := testEngine(t)
	p, q := qaPhones()
	p.Platform, q.Platform = "android", "android"
	a.updatePeers([]protocol.DeviceInfo{p, q})
	out.next(t, "devices")
	setPull(t, a, out, p.DeviceID, "")
	change := command{Op: "defaultPull", ID: q.DeviceID, ExpectedPull: p.DeviceID, PullKey: a.pullChoices[q.DeviceID].key}
	for _, field := range []string{"session", "epoch", "expected", "key", "clear", "missing"} {
		bad := change
		switch field {
		case "session":
			bad.Session++
		case "epoch":
			bad.GroupEpoch++
		case "expected":
			bad.ExpectedPull = ""
		case "key":
			bad.PullKey = a.pullChoices[p.DeviceID].key
		case "clear":
			bad.ID, bad.PullKey, bad.ExpectedPull = "", "", q.DeviceID
		case "missing":
			bad.PullKey = ""
		}
		if a.deviceCommand(bad) == nil {
			t.Fatalf("accepted stale %s", field)
		}
	}
	if err := os.Mkdir(a.store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []command{change, {Op: "defaultPull", ExpectedPull: p.DeviceID}, {Op: "hide", ID: p.DeviceID}} {
		if a.deviceCommand(cmd) == nil {
			t.Fatal("write unexpectedly succeeded")
		}
		c, err := config.LoadFromPath(a.store.Path(), "")
		if err != nil || c.DefaultPullID != p.DeviceID || c.PullFingerprint != p.LANCertFP || c.PullBinding == "" || a.store.Get().PullBinding != c.PullBinding || len(out) != 0 {
			t.Fatal("failed save changed selection")
		}
	}
}

func TestMacDefaultPullIdentity(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); phoneText(w, "fixture") }))
	defer srv.Close()
	a, out, req := phoneFixture(t, srv.URL)
	id := req.Target
	a.publishDevices(a.store.Get())
	oneOff := pullRow(t, out.next(t, "devices"), id)
	if oneOff["canPull"] != true || oneOff["canDefaultPull"] != false {
		t.Fatal("unbound relay should be offered for one-off pulls only")
	}
	if a.deviceCommand(command{Op: "defaultPull", ID: id, PullKey: req.PullKey, Session: req.Session}) == nil {
		t.Fatal("persisted an unpinned relay")
	}
	p := a.netState.devices[id]
	p.LANCertFP = "original"
	a.netState.devices[id] = p
	a.publishDevices(a.store.Get())
	out.next(t, "devices")
	req.PullKey = a.pullChoices[id].key
	req.UseDefault = true
	setPull(t, a, out, id, "")
	a.pullPhone(req)
	if out.next(t, "phoneClipboard")["kind"] != "text" {
		t.Fatal("saved phone not usable")
	}
	a.workers.Wait()
	for _, mode := range []string{"conflict", "replacement", "lost pin", "platform"} {
		q := p
		q.LANCertFP = "replacement"
		a.discovered = nil
		switch mode {
		case "conflict":
			a.discovered = map[string]protocol.DeviceInfo{id: p}
		case "lost pin":
			q.LANCertFP = ""
		case "platform":
			q.Platform = "windows"
		}
		a.netState.devices[id] = q
		a.publishDevices(a.store.Get())
		e := out.next(t, "devices")
		row := pullRow(t, e, id)
		if e["defaultPull"] != id || row["pullChanged"] != true || row["canPull"] != false || row["pullKey"] != "" {
			t.Fatalf("unsafe %s row", mode)
		}
		a.pullPhone(req)
		if out.next(t, "phoneClipboard")["kind"] != "error" || calls.Load() != 1 {
			t.Fatalf("read from %s", mode)
		}
	}
	// A deliberate one-off choice may still use a different, eligible row.
	a.netState.devices[id] = p
	a.publishDevices(a.store.Get())
	out.next(t, "devices")
	other := a.netState.devices["and-default"]
	other.LANCertFP = "other-pin"
	a.netState.devices[other.DeviceID] = other
	a.publishDevices(a.store.Get())
	out.next(t, "devices")
	setPull(t, a, out, other.DeviceID, id)
	req.PullKey = a.pullChoices[id].key
	a.pullPhone(req)
	if out.next(t, "phoneClipboard")["kind"] != "error" || calls.Load() != 1 {
		t.Fatal("default fell back to a different phone")
	}
	req.UseDefault = false
	a.pullPhone(req)
	if out.next(t, "phoneClipboard")["kind"] != "text" || calls.Load() != 2 || a.store.Get().DefaultPullID != other.DeviceID {
		t.Fatal("one-off read changed preference")
	}
	a.workers.Wait()
}

func TestMacDefaultPullRecheckAfterProbe(t *testing.T) {
	a, out, req := phoneFixture(t, "")
	var reads, probes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/lan/ping" {
			probes.Add(1)
			a.peerMu.Lock()
			peer := a.discovered[req.Target]
			peer.LANCertFP = "changed"
			a.discovered[req.Target] = peer
			a.peerMu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"device_id":"and-chosen"}`))
			return
		}
		reads.Add(1)
		phoneText(w, "unexpected")
	}))
	defer srv.Close()
	a.updatePeers([]protocol.DeviceInfo{{DeviceID: req.Target, Platform: "android", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}})
	out.next(t, "devices")
	setPull(t, a, out, req.Target, "")
	req.PullKey, req.UseDefault = a.pullChoices[req.Target].key, true
	a.pullPhone(req)
	got := out.next(t, "phoneClipboard")
	a.workers.Wait()
	if probes.Load() == 0 || reads.Load() != 0 || got["kind"] != "error" || got["body"] != nil {
		t.Fatal("read proceeded after probe changed identity")
	}
}

func TestMacDefaultPullStaleIdentity(t *testing.T) {
	a, out, req := phoneFixture(t, "")
	p := protocol.DeviceInfo{DeviceID: req.Target, Platform: "android", LANCertFP: "old"}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	cmd := command{Op: "defaultPull", Session: req.Session, ID: req.Target, PullKey: a.pullChoices[req.Target].key}
	p.LANCertFP = "replacement"
	a.discovered[req.Target] = p
	if a.deviceCommand(cmd) == nil {
		t.Fatal("bound stale choice to the replacement")
	}
	a.publishDevices(a.store.Get())
	out.next(t, "devices")
	if cmd.PullKey == a.pullChoices[req.Target].key || a.deviceCommand(cmd) == nil {
		t.Fatal("stale key still accepted")
	}
	setPull(t, a, out, req.Target, "")
	c := a.store.Get()
	for _, change := range []string{"token", "device", "epoch", "binding"} {
		stale := c
		switch change {
		case "token":
			stale.Token = config.GenerateToken()
		case "device":
			stale.DeviceID = "other-mac"
		case "epoch":
			stale.ReceiptEpoch++
		case "binding":
			stale.PullBinding = "corrupt"
		}
		validateMacPullSource(&stale)
		if stale.DefaultPullID != "" || stale.PullFingerprint != "" || stale.PullBinding != "" {
			t.Fatalf("re-signed invalid %s", change)
		}
	}
}

func TestMacDefaultPullChangedRoutePin(t *testing.T) {
	a, out := testEngine(t)
	p := protocol.DeviceInfo{DeviceID: "and-phone", Platform: "android", LANCertFP: "original"}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	setPull(t, a, out, p.DeviceID, "")
	oldKey := a.pullChoices[p.DeviceID].key
	if oldKey == "" {
		t.Fatal("expected an initially usable choice")
	}
	c, err := a.store.Update(func(c *config.Config) {
		c.Routes[p.DeviceID] = config.Route{Fingerprint: "replacement"}
	})
	if err != nil {
		t.Fatal(err)
	}
	a.publishDevices(c)
	e := out.next(t, "devices")
	row := pullRow(t, e, p.DeviceID)
	if row["canPull"] != false || row["pullKey"] != "" {
		t.Fatal("changed route pin still allowed a pull")
	}
	for _, useDefault := range []bool{true, false} {
		if _, ok := a.selectedPhoneLocked(c, p.DeviceID, oldKey, useDefault); ok {
			t.Fatal("old choice survived route pin change")
		}
	}
	if runtime.GOOS == "windows" {
		// Windows validates during Store.Update. It must drop all three
		// fields, not silently bind the old choice to the replacement pin.
		if c.DefaultPullID != "" || c.PullBinding != "" || c.PullFingerprint != "" || e["defaultPull"] != "" || row["pullChanged"] != false {
			t.Fatal("Windows retained an invalid default pull binding")
		}
		if err := a.deviceCommand(command{Op: "defaultPull", ExpectedPull: p.DeviceID}); err == nil {
			t.Fatal("accepted stale clear of an already-invalidated source")
		}
	} else {
		if e["defaultPull"] != p.DeviceID || row["pullChanged"] != true || c.PullFingerprint != p.LANCertFP || c.PullBinding == "" {
			t.Fatal("missing original source or pin-change warning")
		}
		setPull(t, a, out, "", p.DeviceID)
	}
	saved, err := config.LoadFromPath(a.store.Path(), "")
	if err != nil || saved.DefaultPullID != "" || saved.PullBinding != "" || saved.PullFingerprint != "" {
		t.Fatal("cleared source returned after restart")
	}
}
