package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func expiredPhone(t *testing.T) *qaPeer {
	t.Helper()
	q := qaSetup(t)
	a, p := q.a, q.p
	a.includeLoopback = true
	cfg := a.store.Network()
	a.acceptDiscoveryLocked(0, cfg.Token, []protocol.DeviceInfo{p})
	q.out.next(t, "devices")
	a.recent[p.DeviceID] = seenPeer{peer: p, seen: time.Now().Add(-presenceTTL)}
	a.acceptDiscoveryLocked(0, cfg.Token, nil)
	q.out.next(t, "devices")
	if _, live := a.livePeerLocked(p.DeviceID); live || len(a.extraHintsLocked(cfg)) != 1 || len(a.discovered) != 0 {
		t.Fatal("expired peer should be only a hint")
	}
	return q
}

func TestRecoveryWithoutUDPDeliversOnce(t *testing.T) {
	q := expiredPhone(t)
	a := q.a
	q.drop(qaFile(t, filepath.Join(t.TempDir(), "check.txt"), "original only"))
	q.out.next(t, "waiting")
	ctx, stop := context.WithCancel(a.ctx)
	defer stop()
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	a.workers.Add(1)
	go a.syncLoop(ctx, wake)
	select {
	case b := <-q.bodies:
		if string(b) != "original only" {
			t.Fatal("wrong payload")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no automatic delivery after verified ping")
	}
	stop()
	if m := q.phases(); m["success"] != 1 || len(q.bodies) != 0 || len(a.recovery) != 0 || a.waiting != nil {
		t.Fatalf("expected exactly one delivery, got %v", m)
	}

	// UDP resumes after HTTPS recovery. The same ID should update the row,
	// not requeue the completed drop or create a second device.
	returned := q.p
	returned.Name = "back on UDP"
	a.acceptDiscoveryLocked(a.discoveryEpoch, a.store.Network().Token, []protocol.DeviceInfo{returned})
	rows := q.out.next(t, "devices")["devices"].([]any)
	if len(rows) != 1 {
		t.Fatalf("got %d rows after UDP resumed, want one", len(rows))
	}
	row := rows[0].(map[string]any)
	if row["id"] != returned.DeviceID || row["name"] != returned.Name || row["lanOnline"] != true {
		t.Fatal("UDP did not refresh the recovered peer")
	}
	if m := q.phases(); len(m) != 0 || len(q.bodies) != 0 || a.waiting != nil {
		t.Fatalf("UDP return replayed the completed drop: %v", m)
	}
}

func TestRecoveryRejectsStaleResults(t *testing.T) {
	for _, action := range []string{"network", "remove", "hide", "expired", "group", "changed", "deadline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			q := expiredPhone(t)
			a, id := q.a, q.p.DeviceID
			c, epoch := a.store.Network(), a.discoveryEpoch
			verified := a.recheckHints(a.ctx, sender.New(a.lanConfig), a.extraHintsLocked(c))
			if len(verified) != 1 {
				t.Fatal("fixture not verified")
			}
			switch action {
			case "network":
				a.networkChanged()
			case "remove", "hide":
				if err := a.deviceCommand(command{Op: action, ID: id}); err != nil {
					t.Fatal(err)
				}
			case "expired":
				a.recovery[id] = seenPeer{peer: q.p, seen: time.Now().Add(-recoveryTTL)}
			case "group":
				c.GroupGeneration++
			case "changed":
				other := q.p
				other.LANCertFP = "new"
				a.acceptDiscoveryLocked(epoch, c.Token, []protocol.DeviceInfo{other})
			case "deadline", "cancel":
				q.drop(qaFile(t, filepath.Join(t.TempDir(), "a.txt"), "never send"))
				q.out.next(t, "waiting")
				a.peerMu.Lock()
				if action == "deadline" {
					a.waiting.deadline = time.Now()
				} else {
					a.cancelWaitLocked("")
				}
				a.peerMu.Unlock()
			}
			a.peerMu.Lock()
			a.recoverLocked(epoch, c, verified)
			a.peerMu.Unlock()
			a.workers.Wait()
			p, live := a.livePeerLocked(id)
			if a.waiting != nil || len(q.bodies) != 0 {
				t.Fatal("late delivery")
			}
			switch action {
			case "deadline", "cancel":
				if !live {
					t.Fatal("new presence should not depend on a send")
				}
			case "changed":
				if !live || p.LANCertFP != "new" {
					t.Fatal("newer discovery lost")
				}
			default:
				if live || action != "group" && len(a.recoveryHintsLocked(a.store.Get())) != 0 {
					t.Fatal("stale endpoint survived")
				}
			}
		})
	}
}

func TestRecoveryRequiresPinnedExactIdentity(t *testing.T) {
	a, _ := testEngine(t)
	a.includeLoopback = true
	for _, id := range []string{"", "other", "correct"} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/lan/ping" || r.Header.Get("Authorization") != "Bearer "+a.store.Get().Token {
				t.Error("expected only authenticated ping")
			}
			json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: id})
		}))
		defer srv.Close()
		p := protocol.DeviceInfo{DeviceID: "correct", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
		if id == "correct" {
			p.LANCertFP = strings.Repeat("0", 64)
		}
		if got := a.recheckHints(a.ctx, sender.New(a.lanConfig), []protocol.DeviceInfo{p}); len(got) != 0 {
			t.Fatal("unverified hint accepted")
		}
	}
}
