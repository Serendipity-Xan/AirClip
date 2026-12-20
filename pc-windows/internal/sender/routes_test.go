package sender

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
)

func routeStore(t *testing.T, id, server string) *config.Store {
	t.Helper()
	s, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(func(c *config.Config) {
		c.DeviceID = id
		c.ServerURL = server
		c.Token = "test-pair"
		c.SendLANOnly = true
		c.RelayMaxThreads = 1
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func setRoute(t *testing.T, s *config.Store, peer string, mask int) {
	t.Helper()
	if _, err := s.Update(func(c *config.Config) { c.SetRoute(peer, mask, "") }); err != nil {
		t.Fatal(err)
	}
}

func TestLANPeerRouteExchange(t *testing.T) {
	ctx := context.Background()
	var relayHits atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/relay/push" {
			http.NotFound(w, r)
			return
		}
		relayHits.Add(1)
		_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: protocol.ModeStream, Bytes: r.ContentLength})
	}))
	defer relay.Close()
	pc, phone := routeStore(t, "pc", relay.URL), routeStore(t, "phone", relay.URL)
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inbox := &captureIngestor{}
	srv, err := lan.StartServer(0, cert, phone.Get, inbox, phone)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(ctx)
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Port())
	target := protocol.DeviceInfo{DeviceID: "phone", LANAddrs: []string{addr}, LANCertFP: cert.Fingerprint}
	client := newPinnedLANClient(cert.Fingerprint, time.Second)
	defer client.CloseIdleConnections()
	for _, tc := range []struct {
		token, target string
		status        int
	}{{"bad", "phone", 401}, {"test-pair", "other", 400}} {
		data, _ := json.Marshal(lan.PeerRoute{Device: "pc", Target: tc.target, Policy: config.Policy{Source: "pc", Mask: config.Direct, A: 8}})
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+lan.PeerRoutePath, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status || len(phone.Get().Routes) != 0 {
			t.Fatalf("invalid exchange status=%d routes=%v", resp.StatusCode, phone.Get().Routes)
		}
	}
	sender := New(pc.Network, pc)
	setRoute(t, pc, "phone", config.Relay)
	sender.SyncLANRoutes(ctx, []protocol.DeviceInfo{target})
	if phone.Get().Allowed("pc") != config.Relay {
		t.Fatal("LAN discovery did not sync relay-only policy")
	}
	res, err := sender.SendText(ctx, target, "one", protocol.SyncSourceShare)
	if err != nil || res.Mode != protocol.ModeStream || relayHits.Load() != 1 {
		t.Fatalf("relay-only transfer: %+v %v", res, err)
	}
	setRoute(t, phone, "pc", config.Local)
	res, err = sender.SendText(ctx, target, "two", protocol.SyncSourceShare)
	if err != nil || res.Mode != protocol.ModeLAN || relayHits.Load() != 1 || pc.Get().Allowed("phone") != config.Local {
		t.Fatalf("pre-send sync: %+v %v", res, err)
	}
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if len(inbox.items) != 1 || string(inbox.items[0].body) != "two" {
		t.Fatal("LAN file permissions violated")
	}
}

func TestLegacyPeerMissingRouteEndpoint(t *testing.T) {
	pc, phone := routeStore(t, "pc", ""), routeStore(t, "phone", "")
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := lan.StartServer(0, cert, phone.Get, &captureIngestor{})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())
	target := protocol.DeviceInfo{DeviceID: "phone", LANAddrs: []string{fmt.Sprintf("127.0.0.1:%d", srv.Port())}, LANCertFP: cert.Fingerprint}
	if _, err = pc.Update(func(c *config.Config) {
		c.Routes = map[string]config.Route{"phone": {Edit: config.Local, Waiting: "phone"}}
	}); err != nil {
		t.Fatal(err)
	}
	res, err := New(pc.Network, pc).SendText(context.Background(), target, "legacy", protocol.SyncSourceShare)
	if err != nil || res.Mode != protocol.ModeLAN {
		t.Fatalf("legacy peer: %+v %v", res, err)
	}
}

// Exercise both directions over a real loopback tunnel. No HTTP route server
// is available, so the second transfer can learn about the edit only through
// the encrypted session close returned before the receiver admits any bytes.
func TestP2PRouteExchangeAndReselect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var offers, relays atomic.Int32
	phone := routeStore(t, "phone", "")
	inbox := &captureIngestor{}
	finished := make(chan error, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/p2p/offer":
			offers.Add(1)
			var offer protocol.P2POfferRequest
			if json.NewDecoder(r.Body).Decode(&offer) != nil {
				w.WriteHeader(400)
				return
			}
			answer := make(chan []string, 1)
			go func() {
				finished <- p2p.HandleOffer(ctx, p2p.OfferOptions{SessionID: offer.SessionID, Token: phone.Get().Token, FromDeviceID: offer.FromDeviceID, RemoteCandidates: offer.Candidates, Store: phone, Ingestor: inbox, STUNServers: []string{}, IncludeLoopback: true,
					SendAnswer: func(_ string, a []string) error { answer <- a; return nil },
				})
			}()
			select {
			case candidates := <-answer:
				_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: offer.SessionID, Candidates: candidates})
			case <-ctx.Done():
				w.WriteHeader(504)
			}
		case "/api/v1/relay/push":
			relays.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: protocol.ModeStream, Bytes: r.ContentLength})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	// Both peers need a signaling server, even with policy exchange over UDP.
	if _, err := phone.Update(func(c *config.Config) { c.ServerURL = server.URL }); err != nil {
		t.Fatal(err)
	}
	pc := routeStore(t, "pc", server.URL)
	setRoute(t, pc, "phone", config.Direct)
	sender := New(pc.Network, pc)
	sender.p2pSTUNServers = []string{}
	sender.p2pIncludeLoopback = true
	peer := protocol.DeviceInfo{DeviceID: "phone", Online: true}
	for _, mode := range []string{protocol.ModeP2P, protocol.ModeStream} {
		if mode == protocol.ModeStream {
			setRoute(t, phone, "pc", config.Relay)
		}
		res, err := sender.SendText(ctx, peer, mode, protocol.SyncSourceShare)
		if mode == protocol.ModeStream {
			if !routeRejected(err) || relays.Load() != 0 {
				t.Fatalf("peer policy change must not relay a direct-only batch: %+v err=%v", res, err)
			}
		} else if err != nil || res.Mode != mode {
			t.Fatalf("expected %s: %+v err=%v", mode, res, err)
		}
		select {
		case e := <-finished:
			if mode == protocol.ModeP2P && e != nil || mode == protocol.ModeStream && !routeRejected(e) {
				t.Fatalf("responder for %s: %v", mode, e)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if pc.PeerPolicy("phone") != phone.PeerPolicy("pc") || pc.Get().Routes["phone"].Edit != 0 {
			t.Fatal("P2P route reply not applied")
		}
	}
	// A fresh user action can now use the newly synchronized route.
	if res, err := sender.SendText(ctx, peer, "new send", protocol.SyncSourceShare); err != nil || res.Mode != protocol.ModeStream {
		t.Fatalf("fresh relay batch: %+v err=%v", res, err)
	}
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if len(inbox.items) != 1 || string(inbox.items[0].body) != protocol.ModeP2P || relays.Load() != 1 || offers.Load() != 2 {
		t.Fatalf("P2P received=%d relays=%d offers=%d", len(inbox.items), relays.Load(), offers.Load())
	}
}

func TestRouteRetrySkipsCompletedItems(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(fmt.Sprint(persistent), func(t *testing.T) {
			var first, second, syncs atomic.Int32
			batches := make(chan string, 5)
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/routes":
					syncs.Add(1)
					http.NotFound(w, r)
				case "/api/v1/relay/push":
					meta, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeStream)
					if err != nil || meta.BatchTotal != 2 {
						t.Errorf("batch: %+v %v", meta, err)
						w.WriteHeader(400)
						return
					}
					batches <- meta.BatchID
					if meta.BatchIndex == 0 {
						first.Add(1)
					} else if second.Add(1) == 1 || persistent {
						w.WriteHeader(409)
						_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
						return
					}
					_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: protocol.ModeStream, Bytes: r.ContentLength})
				default:
					http.NotFound(w, r)
				}
			}))
			defer relay.Close()
			pc := routeStore(t, "pc", relay.URL)
			setRoute(t, pc, "phone", config.Relay)
			dir := t.TempDir()
			paths := []string{filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")}
			for _, p := range paths {
				if err := os.WriteFile(p, []byte("hi"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := New(pc.Network, pc).SendFiles(context.Background(), protocol.DeviceInfo{DeviceID: "phone"}, paths, protocol.SyncSourceShare)
			if first.Load() != 1 || second.Load() != 2 || syncs.Load() != 2 || routeRejected(err) != persistent || !persistent && (err != nil || res.Count != 2 || res.Bytes != 4) {
				t.Fatalf("first=%d second=%d syncs=%d result=%+v err=%v", first.Load(), second.Load(), syncs.Load(), res, err)
			}
			batch := <-batches
			if batch == "" || <-batches != batch || <-batches != batch {
				t.Fatal("retry changed batch ID")
			}
		})
	}
}
