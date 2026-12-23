package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/protocol"
)

func fixtureDrop(t *testing.T, id, name string) command {
	t.Helper()
	return command{Op: "send", Target: id, Kind: "files", StartedAtMs: time.Now().UnixMilli(),
		Paths: []string{qaFile(t, filepath.Join(t.TempDir(), name), name)}}
}

// Simulate a syscall returning an otherwise valid selection after cancellation.
func holdDrop(t *testing.T, a *engine, req command) func() {
	t.Helper()
	ready, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	a.queueDrop(req, func(req *command, ctx context.Context) {
		req.captureSelection(ctx)
		close(ready)
		<-gate
	})
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("append did not start")
	}
	return release
}

func TestDropAppendOriginalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		a.send(fixtureDrop(t, "phone", "A"))
		first := out.next(t, "waiting")
		<-time.After(10 * time.Second)
		release := holdDrop(t, a, fixtureDrop(t, "phone", "B"))
		<-time.After(5 * time.Second)
		synctest.Wait()
		if a.waiting != nil || a.checking != nil || a.sending || out.next(t, "waiting")["id"] != "" {
			t.Fatal("append extended the original deadline")
		}
		for _, name := range []string{"A", "B"} {
			e := out.next(t, "transfer")
			if e["phase"] != "failed" || e["name"] != name || e["message"] != waitTimeout || name == "B" && e["path"] != "" || out.next(t, "error")["message"] != waitTimeout {
				t.Fatal("missing or unsafe timeout", name)
			}
		}
		a.send(fixtureDrop(t, "phone", "fresh"))
		fresh := out.next(t, "waiting")
		release()
		synctest.Wait()
		if first["id"] == fresh["id"] || len(out) != 0 || len(a.waiting.req.Paths) != 1 || filepath.Base(a.waiting.req.Paths[0]) != "fresh" {
			t.Fatal("expired append reused")
		}
		a.cancelWait(fresh["id"].(string))
	})
}

func TestDropAppendInvalidation(t *testing.T) {
	for _, change := range []string{"pair", "remove", "hide", "network", "cancel"} {
		t.Run(change, func(t *testing.T) {
			q := qaSetup(t)
			a, id := q.a, q.p.DeviceID
			q.online()
			q.out.next(t, "devices")
			a.updatePeers(nil)
			q.out.next(t, "devices")
			a.send(fixtureDrop(t, id, "A"))
			wait := q.out.next(t, "waiting")["id"].(string)
			release := holdDrop(t, a, fixtureDrop(t, id, "B"))
			var err error
			switch change {
			case "pair":
				err = a.configure(command{Op: "pair", URI: "airclip://pair?target_id=PC&token=other"})
			case "network":
				a.netState.ctx, a.netState.cancel = context.WithCancel(a.ctx)
				a.networkChanged()
				a.netState.cancel()
			case "cancel":
				a.cancelWait(wait)
			default:
				err = a.deviceCommand(command{Op: change, ID: id})
			}
			if err != nil || q.out.next(t, "waiting")["id"] != "" || !strings.Contains(q.out.next(t, "status")["message"].(string), "追加") {
				t.Fatal("missing batch cancellation", err)
			}
			q.online()
			release()
			if m := q.phases(); len(m) != 0 || len(q.bodies) != 0 || a.waiting != nil || a.checking != nil {
				t.Fatal("old selection survived", m)
			}
		})
	}
}

func TestDropAppendOnlineResolution(t *testing.T) {
	for _, mode := range []string{"checked-first", "online-first", "duplicate", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			q := qaSetup(t)
			a, id := q.a, q.p.DeviceID
			first := fixtureDrop(t, id, "A")
			a.send(first)
			wait := q.out.next(t, "waiting")
			add := fixtureDrop(t, id, "B")
			if mode == "duplicate" {
				add = first
			}
			if mode == "unreadable" {
				add.Paths[0] = filepath.Join(t.TempDir(), "B")
			}
			release := holdDrop(t, a, add)
			if mode != "checked-first" {
				q.online()
				q.out.next(t, "devices")
				a.peerMu.Lock()
				blocked := a.waiting != nil && !a.sending && a.waiting.cancelProbe == nil
				a.peerMu.Unlock()
				if !blocked {
					t.Fatal("dispatched before validation")
				}
			}
			release()
			want := 1
			switch mode {
			case "checked-first", "online-first":
				merged := q.out.next(t, "waiting")
				if merged["id"] != wait["id"] || merged["deadlineMs"] != wait["deadlineMs"] || merged["total"] != float64(2) {
					t.Fatal("merge changed identity, deadline or count")
				}
				want = 2
			case "unreadable":
				e := q.out.next(t, "transfer")
				if e["phase"] != "failed" || e["name"] != "B" || e["path"] != "" {
					t.Fatal("missing B failure")
				}
				q.out.next(t, "error")
			}
			if mode == "checked-first" {
				q.online()
			}
			m := q.phases()
			counts := map[string]int{}
			for len(q.bodies) > 0 {
				counts[string(<-q.bodies)]++
			}
			if m["success"] != want || counts["A"] != 1 || counts["B"] != want-1 || a.waiting != nil {
				t.Fatal(m, counts)
			}
		})
	}
}

func TestDropAppendConsentOnlyCoversA(t *testing.T) {
	var grants, uploads atomic.Int32
	permit := strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/relay/control" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get(protocol.HeaderToID) != "phone-A" {
			t.Error("unexpected target or read error")
		}
		switch r.URL.Path {
		case "/api/v1/relay/authorize":
			grants.Add(1)
			if len(body) != 0 || r.Header.Get("X-AirClip-Storage") != "allow" {
				t.Error("invalid authorization")
			}
			json.NewEncoder(w).Encode(event{"ok": true, "permit": permit})
		case "/api/v1/relay/push":
			uploads.Add(1)
			if string(body) != "A" || r.Header.Get("X-AirClip-Permit") != permit {
				t.Error("unapproved content or permit")
			}
			w.WriteHeader(http.StatusAccepted)
			json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: "offline", TransferID: "saved", Bytes: 1})
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a, out := storageTestEngine(t, srv.URL)
	a.send(fixtureDrop(t, "phone-A", "A"))
	click := storageChoice(t, out)
	release := holdDrop(t, a, fixtureDrop(t, "phone-A", "B"))
	if grants.Load() != 0 || uploads.Load() != 0 {
		t.Fatal("pre-consent traffic")
	}
	a.storeWait(click)
	a.storeWait(click)
	failed := out.next(t, "transfer")
	if failed["phase"] != "failed" || failed["name"] != "B" || failed["path"] != "" || failed["message"] != appendNotStored || out.next(t, "error")["message"] != appendNotStored {
		t.Fatal("missing explicit append refusal")
	}
	release()
	a.workers.Wait()
	stored := 0
	for len(out) > 0 {
		e := <-out
		if e["event"] == "transfer" {
			if e["name"] != "A" {
				t.Fatal("late B transfer")
			}
			if e["phase"] == "stored" {
				stored++
			}
		}
	}
	if grants.Load() != 1 || uploads.Load() != 1 || stored != 1 || a.waiting != nil || a.checking != nil {
		t.Fatal(grants.Load(), uploads.Load(), stored)
	}
}
