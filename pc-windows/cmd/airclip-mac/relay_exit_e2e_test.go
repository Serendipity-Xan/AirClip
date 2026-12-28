package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Re-exec the helper engine and its actual JSON bridge, not run(), which
// also starts LAN discovery. The parent owns the server and the 202 barrier.
func TestRelayExitAfterCommit(t *testing.T) {
	if endpoint := os.Getenv("AIRCLIP_TEST_EXIT_RELAY"); endpoint != "" {
		relayExitChild(t, endpoint)
		return
	}
	for _, route := range []string{"", protocol.ModeP2P} {
		name := "last-empty"
		if route != "" {
			name = "last-" + route
		}
		t.Run(name, func(t *testing.T) {
			s := newMacRelayServer(t)
			registerPhone(t, s, "phone-A")
			origin, _ := url.Parse(s.base)
			origin.Path = ""
			proxy := httputil.NewSingleHostReverseProxy(origin)
			proxy.Transport = s.client.Transport
			barrier := newReceiptBarrier()
			var commits atomic.Int32
			proxy.ModifyResponse = func(r *http.Response) error {
				if strings.HasSuffix(r.Request.URL.Path, "/relay/push") && r.StatusCode == http.StatusAccepted {
					commits.Add(1)
					barrier.hold(t)
				}
				return nil
			}
			srv := httptest.NewServer(proxy)
			defer srv.Close()
			defer barrier.unblock()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRelayExitAfterCommit$")
			cmd.Dir = t.TempDir()
			cmd.Env = append(isolatedEnv(cmd.Dir), "AIRCLIP_TEST_EXIT_RELAY="+srv.URL+testPrefix, "AIRCLIP_TEST_LAST_ROUTE="+route)
			var frames, diagnostics bytes.Buffer
			cmd.Stdout, cmd.Stderr = &frames, &diagnostics
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			if err := json.NewEncoder(in).Encode(s.token); err != nil {
				t.Fatal(err)
			}
			select {
			case <-barrier.reached:
			case err := <-done:
				t.Fatal("helper exited before relay commit", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			// Request an abrupt exit without releasing the response or ever
			// issuing a transfer cancellation. No terminal can reach the pipe.
			in.Close()
			var exit *exec.ExitError
			if err := <-done; !errors.As(err, &exit) || exit.ExitCode() != 23 || diagnostics.Len() != 0 {
				t.Fatal("helper did not exit at the receipt barrier", err)
			}
			barrier.unblock()
			var pending struct{ Items []protocol.TransferMeta }
			s.api("relay/pending?device_id=phone-A", &pending)
			var last event
			d := json.NewDecoder(&frames)
			for {
				var e event
				if err := d.Decode(&e); err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				if e["event"] == "transfer" {
					if e["phase"] != "running" {
						t.Fatal("unexpected terminal")
					}
					last = e
				}
			}
			if commits.Load() != 1 || len(pending.Items) != 1 || pending.Items[0].Size != 6 || last["route"] != route || last["done"] != float64(0) || last["target"] != "phone-A" || last["path"] == nil || last["path"] == "" {
				t.Fatal("missing interrupted send or durable commit")
			}
			t.Logf("last emitted route=%q state=running bytes=0 actual=stream bytes=6 commits=1 pending=1", route)
		})
	}
}

func relayExitChild(t *testing.T, endpoint string) {
	a, out := storageTestEngine(t, endpoint)
	a.bridge.out = json.NewEncoder(io.MultiWriter(os.Stdout, out))
	var token string
	if err := json.NewDecoder(os.Stdin).Decode(&token); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.Update(func(c *config.Config) { c.Token = token }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.Update(func(c *config.Config) { c.SetRoute("phone-A", config.Direct|config.Relay, "") }); err != nil {
		t.Fatal(err)
	}
	a.stunServers, a.includeLoopback = []string{}, true
	a.netState = networkState{ctx: t.Context(), connected: true, devices: map[string]protocol.DeviceInfo{"phone-A": {DeviceID: "phone-A", Online: true}}}
	// Drive ticks explicitly so a slow CI host exercises the same interval
	// between reports. Allow one P2P report only in the second case.
	a.monitor = time.NewTimer(time.Hour)
	a.monitor.Stop()
	file := qaFile(t, filepath.Join(t.TempDir(), "fixture.bin"), "sample")
	a.send(command{Op: "send", Kind: "files", Target: "phone-A", Paths: []string{file}})
	out.next(t, "waiting")
	run := waitForEvent(t, out, func(e event) bool { return e["phase"] == "running" })
	next := waitForEvent(t, out, func(e event) bool { return e["event"] == "waiting" && e["id"] != "" })
	route := os.Getenv("AIRCLIP_TEST_LAST_ROUTE")
	if route == protocol.ModeP2P {
		a.report(true)
	}
	a.storeWait(command{ID: next["id"].(string), Target: "phone-A", StorageOffer: next["storageOffer"].(string)})
	if _, err := os.Stdin.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("expected parent exit signal")
	}
	a.taskMu.Lock()
	row := a.active[run["id"].(string)]
	if row == nil {
		a.taskMu.Unlock()
		t.Fatal("missing live row")
	}
	last, actual := row.last, row.task.View()
	a.taskMu.Unlock()
	if last.Route != route || last.State != "running" || last.Bytes != 0 || actual.Route != protocol.ModeStream || !actual.DeliveryPending || actual.Bytes != 6 || row.path != file {
		t.Fatal("unexpected last frame or task state")
	}
	os.Exit(23)
}
