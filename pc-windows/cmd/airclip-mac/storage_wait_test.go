package main

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func configureStoragePeers(c *config.Config) {
	c.DefaultTargetID = "phone-B"
	c.Routes = map[string]config.Route{
		"phone-A": {Name: "same", Mask: config.Local | config.Relay},
		"phone-B": {Name: "same", Mask: config.Local | config.Relay},
	}
}

func storageTestEngine(t *testing.T, server string) (*engine, events) {
	t.Helper()
	a, out := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) {
		c.ServerURL = server
		c.SendLANOnly = false
		configureStoragePeers(c)
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.peerMu.Lock(); a.cancelWaitLocked(""); a.peerMu.Unlock(); a.workers.Wait() })
	return a, out
}

func storageChoice(t *testing.T, out events) command {
	t.Helper()
	ev := out.next(t, "waiting")
	key, _ := ev["storageOffer"].(string)
	if key == "" || ev["deadlineMs"] == nil || ev["target"] != "phone-A" {
		t.Fatal("missing explicit storage choice", ev)
	}
	return command{Op: "storeWait", ID: ev["id"].(string), Target: "phone-A", StorageOffer: key}
}

func TestStorageRequiresCurrentChoice(t *testing.T) {
	for _, action := range []string{"cancel", "expired", "wrong-target", "wrong-offer", "disconnect", "session", "group", "hidden", "disabled", "changed-server", "append"} {
		t.Run(action, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(500) }))
			defer srv.Close()
			a, out := storageTestEngine(t, srv.URL)
			path := qaFile(t, filepath.Join(t.TempDir(), "first.bin"), "first")
			req := command{Op: "send", Target: "phone-A", Kind: "files", Paths: []string{path}, StartedAtMs: time.Now().UnixMilli()}
			a.send(req)
			a.workers.Wait()
			choice := storageChoice(t, out)
			switch action {
			case "cancel":
				a.cancelWait(choice.ID)
			case "expired":
				a.peerMu.Lock()
				a.waiting.deadline = time.Now().Add(-time.Second)
				a.peerMu.Unlock()
			case "wrong-target":
				choice.Target = "phone-B"
			case "wrong-offer":
				choice.StorageOffer = transferID()
			case "session":
				a.netState.session++
			case "append":
				req.Paths = []string{qaFile(t, filepath.Join(t.TempDir(), "second.bin"), "second")}
				a.send(req)
				if next := storageChoice(t, out); next.ID != choice.ID || next.StorageOffer == choice.StorageOffer {
					t.Fatal("append reused consent or lost wait handle")
				}
			default:
				before := a.store.Get()
				if _, err := a.store.Update(func(c *config.Config) {
					switch action {
					case "disconnect":
						c.Disconnect = true
					case "group":
						c.Token = config.GenerateToken()
					case "hidden":
						c.HiddenDeviceIDs = []string{choice.Target}
					case "disabled":
						c.SetRoute(choice.Target, config.Local, "")
					case "changed-server":
						c.ServerURL = srv.URL + "/different"
					}
				}); err != nil {
					t.Fatal(err)
				}
				if action == "group" {
					if _, err := a.store.Update(func(c *config.Config) { c.Token = before.Token }); err != nil {
						t.Fatal(err)
					}
				}
			}
			a.storeWait(choice)
			a.workers.Wait()
			if hits.Load() != 0 {
				t.Fatalf("%s triggered %d requests", action, hits.Load())
			}
		})
	}
}

func TestStorageTimeoutAndLANRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := storageTestEngine(t, "http://127.0.0.1:1")
		start := time.Now()
		a.send(command{Op: "send", Target: "phone-A", Kind: "text", Text: "synthetic"})
		click := storageChoice(t, out)
		a.peerMu.Lock()
		deadline := a.waiting.deadline
		a.peerMu.Unlock()
		if !deadline.Equal(start.Add(15 * time.Second)) {
			t.Fatal("changed deadline")
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if out.next(t, "waiting")["id"] != "" || out.next(t, "error")["message"] != waitTimeout {
			t.Fatal("timeout not reported")
		}
		a.storeWait(click)
		synctest.Wait()
		if len(out) != 0 || a.waiting != nil || a.sending {
			t.Fatal("late consent revived wait")
		}
	})
	q := qaSetup(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(400) }))
	defer server.Close()
	if _, err := q.a.store.Update(func(c *config.Config) { c.ServerURL = server.URL; c.SendLANOnly = false }); err != nil {
		t.Fatal(err)
	}
	q.online()
	q.out.next(t, "devices")
	q.unavailable.Store(true)
	q.a.send(command{Op: "send", Target: q.p.DeviceID, Kind: "text", Text: "original"})
	e := q.out.next(t, "waiting")
	q.a.workers.Wait()
	q.unavailable.Store(false)
	q.online()
	q.a.workers.Wait()
	q.a.storeWait(command{Op: "storeWait", ID: e["id"].(string), Target: q.p.DeviceID, StorageOffer: e["storageOffer"].(string)})
	if results := q.phases(); results["success"] != 1 || hits.Load() != 0 || len(q.bodies) != 1 || string(<-q.bodies) != "original" {
		t.Fatal("LAN recovery sent more than once", results, hits.Load())
	}
}

func TestStorageExplicitSingleUse(t *testing.T) {
	for _, mode := range []string{"authorized", "old-server", "bad-receipt"} {
		t.Run(mode, func(t *testing.T) {
			var grants, uploads, bytesSent atomic.Int64
			const data = "synthetic shared payload"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/relay/control" {
					http.NotFound(w, r)
					return
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				bytesSent.Add(int64(len(b)))
				if r.Header.Get(protocol.HeaderToID) != "phone-A" || r.Header.Get(protocol.HeaderBatchID) == "" {
					t.Error("lost batch or misdirected upload")
				}
				switch r.URL.Path {
				case "/api/v1/relay/authorize":
					grants.Add(1)
					if len(b) != 0 || r.Header.Get("X-AirClip-Storage") != "allow" {
						t.Error("unexpected consent preflight")
					}
					if mode == "old-server" {
						http.NotFound(w, r)
						return
					}
					_ = json.NewEncoder(w).Encode(event{"ok": true, "permit": strings.Repeat("a", 64)})
				case "/api/v1/relay/push":
					uploads.Add(1)
					if r.Header.Get("X-AirClip-Permit") != strings.Repeat("a", 64) || sha256.Sum256(b) != sha256.Sum256([]byte(data)) {
						t.Error("invalid permit or bytes")
					}
					w.WriteHeader(202)
					if mode != "bad-receipt" {
						_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: "offline", TransferID: "saved", Bytes: int64(len(b))})
					}
				default:
					t.Error("unexpected request", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			a, out := storageTestEngine(t, srv.URL)
			a.send(command{Op: "send", Target: "phone-A", Kind: "text", Text: data})
			choice := storageChoice(t, out)
			if grants.Load() != 0 || uploads.Load() != 0 {
				t.Fatal("pre-consent request")
			}
			choice.Text = "must not replace original"
			a.storeWait(choice)
			a.workers.Wait()
			a.storeWait(choice)
			a.workers.Wait()
			want := int64(1)
			if mode == "old-server" {
				want = 0
			}
			if grants.Load() != 1 || uploads.Load() != want || bytesSent.Load() != want*int64(len(data)) {
				t.Fatal(grants.Load(), uploads.Load(), bytesSent.Load())
			}
			var result event
			for len(out) > 0 {
				e := <-out
				if e["event"] == "transfer" && e["phase"] != "running" {
					if result != nil {
						t.Fatal("extra terminal event")
					}
					result = e
				}
			}
			if result["target"] != "phone-A" || (mode == "authorized" && result["phase"] != "stored") || (mode != "authorized" && result["phase"] != "failed") || (mode == "bad-receipt" && result["unconfirmed"] != true) {
				t.Fatal(result)
			}
		})
	}
}
