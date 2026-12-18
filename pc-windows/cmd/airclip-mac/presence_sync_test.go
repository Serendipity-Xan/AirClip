package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// An authenticated HTTPS exchange can succeed while UDP discovery is lost.
// Drive two actual sync rounds on loopback. Starting the second round is the
// barrier proving that the first round has returned to the engine.
func TestForegroundRoutePresence(t *testing.T) {
	for _, tt := range []struct {
		name, pingID    string
		goodRoute, live bool
	}{
		{"confirmed", "and-foreground", true, true},
		{"ping-without-route", "and-foreground", false, true},
		{"legacy-confirmed", "", true, true},
		{"legacy-wrong-target", "", false, false},
	} {
		name := tt.name
		t.Run(name, func(t *testing.T) {
			a, _ := testEngine(t)
			c := a.store.Network()
			const id = "and-foreground"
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
					if pings.Add(1) == map[bool]int32{true: 3, false: 2}[tt.pingID == ""] {
						close(barrier)
						http.Error(w, "end of test", 503)
						return
					}
					json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: tt.pingID})
				case lan.PeerRoutePath:
					var m lan.PeerRoute
					if json.NewDecoder(r.Body).Decode(&m) != nil || m.Device != c.DeviceID || m.Target != id {
						http.Error(w, "bad request", 400)
						return
					}
					m.Device, m.Target = id, c.DeviceID
					if !tt.goodRoute {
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
			a.recent[id] = seenPeer{p, old}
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
			if live != tt.live {
				t.Fatalf("after 17s UDP silence and one HTTPS exchange: live=%v, want %v", live, tt.live)
			}
			if tt.live {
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
