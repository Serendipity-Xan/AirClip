package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func TestStaleClipboardSettings(t *testing.T) {
	a, _ := testEngine(t)
	if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=demo&token=" + config.GenerateToken()}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []command{{Op: "clipboardSettings", BatchMode: "immediate"}, {Op: "settings", Auto: new(bool)}} {
		if a.configure(cmd) == nil {
			t.Errorf("accepted stale %s", cmd.Op)
		}
		c := a.store.Get()
		if c.BatchMode != "atomic" || c.DisableClipboardWrite {
			t.Fatal("stale request changed current preferences")
		}
		cmd.GroupEpoch = a.groupEpoch
		if err := a.configure(cmd); err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.Update(func(c *config.Config) { c.BatchMode = "atomic"; c.DisableClipboardWrite = false }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOfflineHistoryHasNoRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		path := qaFile(t, filepath.Join(t.TempDir(), "offline.bin"), "test")
		a.send(command{Op: "send", Kind: "files", Paths: []string{path}, Target: "offline"})
		out.next(t, "waiting")
		time.Sleep(15 * time.Second)
		synctest.Wait()
		out.next(t, "waiting")
		failed := out.phase(t, "failed")
		if failed["route"] != "" || failed["message"] != waitTimeout || failed["done"] != float64(0) || failed["path"] != path {
			t.Fatal("unexpected timeout history", failed)
		}
		out.next(t, "error")
	})
}

func TestDiscoveryProbesSurviveResponderFailure(t *testing.T) {
	for _, err := range []error{nil, syscall.EADDRINUSE, syscall.EACCES, errors.New("unexpected")} {
		a, out := testEngine(t)
		started := make(chan struct{})
		a.startDiscovery(err, func() { close(started) })
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("active probing did not start")
		}
		if err != nil && out.next(t, "error")["message"] != discoveryFailure(err) {
			t.Fatal("wrong startup warning")
		}
		if len(out) > 0 {
			t.Fatal("unexpected status")
		}
	}
}

func TestDiscoveryFailureReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{{syscall.EADDRINUSE, "占用"}, {syscall.EACCES, "权限"}, {syscall.EPERM, "权限"}, {errors.New("sensitive detail"), "无法监听"}} {
		msg := discoveryFailure(&net.OpError{Op: "listen", Net: "udp", Err: os.NewSyscallError("bind", tc.err)})
		if !strings.Contains(msg, tc.want) || strings.Contains(msg, "占用") != (tc.err == syscall.EADDRINUSE) || strings.Contains(msg, "sensitive") || !strings.Contains(msg, "主动探测") {
			t.Errorf("%v: %s", tc.err, msg)
		}
	}
}

// The control exchange must stay available even when no data route is allowed.
func TestPolicyBlockedAndRestored(t *testing.T) {
	a, b, out, in, l, r := pairedEngines(t)
	tx := sender.New(b.store.Network, b.store)
	set := func(mask int) {
		t.Helper()
		if _, err := b.store.Update(func(c *config.Config) { c.SetRoute(l.DeviceID, mask, "") }); err != nil {
			t.Fatal(err)
		}
		tx.SyncLANRoutes(t.Context(), []protocol.DeviceInfo{l})
	}
	for _, mask := range []int{config.Relay, config.Direct, config.Direct | config.Relay} {
		set(mask)
		if c := a.store.Get(); c.Routes[r.DeviceID].Effective() != mask || c.Allowed(r.DeviceID) != 0 {
			t.Fatal("expected closed route")
		}
		a.updatePeers([]protocol.DeviceInfo{r})
		row := out.next(t, "devices")["devices"].([]any)[0].(map[string]any)
		if row["online"] != true || row["mask"] != float64(0) || row["policyMask"] != float64(mask) || row["blockedReason"] != blockedRoute {
			t.Errorf("missing block reason: %v", row)
		}
		a.send(command{Op: "send", Target: r.DeviceID, Kind: "text", Text: "synthetic"})
		a.workers.Wait()
		failed, alert := false, false
		for len(out) > 0 {
			ev := <-out
			switch {
			case ev["phase"] == "failed":
				failed = ev["message"] == blockedRoute && ev["route"] == ""
			case ev["event"] == "error":
				alert = ev["message"] == blockedRoute
			case ev["phase"] == "success":
				t.Fatal("reported blocked data as sent")
			}
		}
		if !failed || !alert || len(in) > 0 {
			t.Errorf("mask=%d failure=%v alert=%v incoming=%d", mask, failed, alert, len(in))
		}
	}
	set(config.Local)
	a.updatePeers([]protocol.DeviceInfo{r})
	row := out.next(t, "devices")["devices"].([]any)[0].(map[string]any)
	if row["mask"] != float64(config.Local) || row["blockedReason"] != "" {
		t.Errorf("stale route: %v", row)
	}
	a.send(command{Op: "send", Target: r.DeviceID, Kind: "text", Text: "synthetic"})
	_, sent := out.completed(t, "send", 1)
	pub, received := in.completed(t, "receive", 1)
	a.workers.Wait()
	if sent[0]["route"] != "lan" || received[0]["route"] != "lan" || pub["text"] != "synthetic" {
		t.Fatal("wrong LAN delivery")
	}
}
