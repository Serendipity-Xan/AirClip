package sender

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func routeTLSPeer(t *testing.T, handler http.HandlerFunc) protocol.DeviceInfo {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	return protocol.DeviceInfo{DeviceID: "phone", LANOnly: true, LANAddrs: []string{srv.Listener.Addr().String()}, LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw)}
}

func TestLANRouteManualPin(t *testing.T) {
	var hits atomic.Int32
	peer := routeTLSPeer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, `{"ok":true}`)
	})
	s := routeStore(t, "pc", "")
	sender := New(s.Network, s)
	for _, pin := range []string{strings.Repeat("a", 64), ""} {
		cfg, err := s.Update(func(c *config.Config) {
			c.Routes = map[string]config.Route{"phone": {Address: peer.LANAddrs[0], Fingerprint: pin}}
		})
		if err != nil {
			t.Fatal(err)
		}
		sender.SyncLANRoutes(context.Background(), []protocol.DeviceInfo{peer})
		target := peer
		if addr := sender.prepareRoute(context.Background(), cfg, &target); addr != "" || hits.Load() != 0 {
			t.Fatalf("discovery replaced the saved pin, addr=%q requests=%d", addr, hits.Load())
		}
	}
}

func TestLANRouteRejectsLateReply(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	peer := routeTLSPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == lan.PeerRoutePath {
			close(started)
			<-resume
			io.WriteString(w, `{"device":"phone","target":"pc","policy":{"mask":4,"source":"phone","b":1}}`)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	})
	s := routeStore(t, "pc", "")
	cfg := s.Get()
	sender := New(func() config.Config { return cfg }, s)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sender.SyncLANRoutes(context.Background(), []protocol.DeviceInfo{peer})
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("no exchange")
	}
	for _, token := range []string{"other", cfg.Token} {
		if _, err := s.Update(func(c *config.Config) { c.Token, c.Routes = token, nil }); err != nil {
			close(resume)
			t.Fatal(err)
		}
	}
	s.OnChange(func(config.Config) { t.Error("stale reply wrote settings") })
	close(resume)
	<-done
	if len(s.Get().Routes) != 0 {
		t.Fatal(s.Get().Routes)
	}
}

func TestLANRouteBoundAddressAndSnapshot(t *testing.T) {
	var hits atomic.Int32
	peer := routeTLSPeer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == lan.PeerRoutePath {
			io.WriteString(w, `{"device":"phone","target":"pc","policy":{"mask":4,"source":"phone","b":1}}`)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	})
	s := routeStore(t, "pc", "")
	cfg, err := s.Update(func(c *config.Config) {
		c.Disconnect = true
		c.Routes = map[string]config.Route{"phone": {Address: peer.LANAddrs[0], Fingerprint: peer.LANCertFP}}
	})
	if err != nil {
		t.Fatal(err)
	}
	// The virtual LAN endpoint is absent from discovery and its advertised
	// certificate is stale. Only the persisted binding authenticates the peer.
	peers := []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: strings.Repeat("b", 64), LANOnly: true}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender := New(func() config.Config { return cfg }, s)
	sender.SyncLANRoutes(ctx, peers)
	stale := cfg
	stale.GroupGeneration++
	New(func() config.Config { return stale }, s).SyncLANRoutes(context.Background(), peers)
	if hits.Load() != 0 || s.Get().Routes["phone"].Effective() != 0 {
		t.Fatal("stale or cancelled sync reached a peer")
	}
	sender.SyncLANRoutes(context.Background(), peers)
	if r := s.Get().Routes["phone"]; hits.Load() != 2 || r.Mask != config.Relay || r.Fingerprint != peer.LANCertFP || r.Address != peer.LANAddrs[0] {
		t.Fatal("manual LAN sync failed while disconnected", hits.Load(), r)
	}
}
