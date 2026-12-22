package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// An authenticated HTTPS exchange can succeed while UDP discovery is lost.
// Drive two actual sync rounds on loopback. Starting the second round is the
// barrier proving that the first round has returned to the engine.
func TestForegroundRoutePresence(t *testing.T) {
	const id = "and-foreground"
	for _, tc := range []struct {
		name, pingID, routeID string
		wrongTarget, live     bool
	}{
		{"confirmed", id, id, false, true},
		{"wrong-target", id, id, true, false},
		{"legacy-confirmed-by-route", "", id, false, true},
		{"legacy-wrong-device", "", "and-other", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := testEngine(t)
			c := a.store.Network()
			var pings atomic.Int32
			barrier := make(chan struct{})
			var replies atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+c.Token {
					http.Error(w, "auth", 401)
					return
				}
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					if pings.Add(1) == 2 {
						close(barrier)
						http.Error(w, "end of test", 503)
						return
					}
					json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: tc.pingID})
				case lan.PeerRoutePath:
					var m lan.PeerRoute
					if json.NewDecoder(r.Body).Decode(&m) != nil || m.Device != c.DeviceID || m.Target != id {
						http.Error(w, "bad request", 400)
						return
					}
					m.Device, m.Target = tc.routeID, c.DeviceID
					if tc.wrongTarget {
						m.Target = "mac-other"
					}
					replies.Add(1)
					json.NewEncoder(w).Encode(m)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			p := protocol.DeviceInfo{DeviceID: id, Name: "test phone", Platform: "android", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
			a.acceptDiscoveryLocked(0, c.Token, []protocol.DeviceInfo{p})
			old := time.Now().Add(-12 * time.Second)
			a.recent[id] = seenPeer{peer: p, seen: old}
			ctx, cancel := context.WithCancel(a.ctx)
			defer func() { cancel(); a.workers.Wait() }()
			wake := make(chan struct{}, 2)
			wake <- struct{}{}
			wake <- struct{}{}
			a.workers.Add(1)
			go a.syncLoop(ctx, wake)
			select {
			case <-barrier:
			case <-time.After(4 * time.Second):
				t.Fatal("missing second round")
			}
			cancel()
			a.workers.Wait()
			if replies.Load() != 1 {
				t.Fatal("missing HTTPS exchange")
			}
			// Advance the age by another discovery period without sleeping.
			entry := a.recent[id]
			entry.seen = entry.seen.Add(-5 * time.Second)
			a.recent[id] = entry
			a.acceptDiscoveryLocked(0, c.Token, nil)
			_, live := a.livePeerLocked(id)
			if live != tc.live {
				t.Fatalf("after 17s UDP silence and one HTTPS exchange: live=%v, want %v", live, tc.live)
			}
			if tc.live {
				entry := a.recent[id]
				entry.seen = entry.seen.Add(-presenceTTL)
				a.recent[id] = entry
				a.acceptDiscoveryLocked(0, c.Token, nil)
				if _, ok := a.livePeerLocked(id); ok {
					t.Fatal("no further confirmations: phone must expire")
				}
			}
		})
	}
}

func TestForegroundManualLegacyPingNeedsIdentity(t *testing.T) {
	a, out := testEngine(t)
	const id = "and-manual"
	token := a.store.Network().Token
	var pings atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v1/lan/ping" {
			pings.Add(1)
			w.Write([]byte(`{"ok":true}`)) // No device ID, and no route exchange to confirm it.
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if _, err := a.store.Update(func(c *config.Config) {
		c.Routes = map[string]config.Route{id: {
			Name: "manual", Address: srv.Listener.Addr().String(), Fingerprint: lan.CertFingerprintDER(srv.Certificate().Raw),
		}}
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(a.ctx)
	defer func() { cancel(); a.workers.Wait() }()
	wake := make(chan struct{})
	a.workers.Add(1)
	go a.syncLoop(ctx, wake)
	// The second unbuffered wake can't be consumed until the first round ends.
	for range 2 {
		select {
		case wake <- struct{}{}:
		case <-time.After(4 * time.Second):
			t.Fatal("sync loop stalled")
		}
	}
	cancel()
	a.workers.Wait()
	if pings.Load() == 0 {
		t.Fatal("manual endpoint never received a pinned ping")
	}
	if _, live := a.livePeerLocked(id); live {
		t.Error("manual endpoint became selectable on a ping without identity")
	}
	for len(out) > 0 {
		e := <-out
		if e["event"] == "devices" {
			for _, raw := range e["devices"].([]any) {
				if row := raw.(map[string]any); row["id"] == id && row["lanOnline"] == true {
					t.Fatal("unconfirmed manual endpoint was published online")
				}
			}
		}
	}
}
