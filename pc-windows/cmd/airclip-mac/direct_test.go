package main

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Real signaling and UDP. No public STUN, discovery loop, clipboard access
// or application configuration. Only control metadata may traverse the VPS.
func TestMacDirectBothWays(t *testing.T) {
	s := newMacRelayServer(t)
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = s.client.Transport
	var offers, unexpected atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, testPrefix+"/api/v1/") {
		case "ws", "routes", "relay/control":
		case "p2p/offer":
			offers.Add(1)
		default:
			unexpected.Add(1)
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	a, left := testEngine(t)
	b, right := testEngine(t)
	ids := []string{a.store.Get().DeviceID, b.store.Get().DeviceID}
	for i, x := range []*engine{a, b} {
		if _, err := x.store.Update(func(c *config.Config) {
			c.Token = s.token
			c.DeviceName = "same"
			c.SendLANOnly = false
			c.ServerURL = endpoint.URL + testPrefix
			c.SetRoute(ids[1-i], config.Direct, "")
		}); err != nil {
			t.Fatal(err)
		}
		listen(t, x)
		x.stunServers = []string{}
		x.includeLoopback = true
		x.startNetwork()
	}
	defer func() {
		for _, x := range []*engine{a, b} {
			x.peerMu.Lock()
			x.netState.cancel()
			x.peerMu.Unlock()
			x.workers.Wait()
		}
	}()
	for i, x := range []*engine{a, b} {
		networkEventually(t, "direct peer online", func() bool {
			x.peerMu.Lock()
			defer x.peerMu.Unlock()
			return x.directAvailableLocked(x.store.Get(), ids[1-i])
		})
	}
	for i, src := range []*engine{a, b} {
		from, to := ids[i], ids[1-i]
		sent, received := left, right
		if i == 1 {
			sent, received = right, left
		}
		payload := strings.Repeat("UDP content", 13073+i)
		path := qaFile(t, filepath.Join(t.TempDir(), "direct.bin"), payload)
		src.send(command{Op: "send", Target: to, Kind: "files", Paths: []string{path}})
		for _, side := range []struct {
			events            events
			direction, target string
		}{{sent, "send", to}, {received, "receive", from}} {
			timeout := time.After(12 * time.Second)
			var id string
			published := false
			done := false
			for !done {
				select {
				case e := <-side.events:
					if e["event"] == "error" {
						t.Fatal(e["message"])
					}
					if e["event"] == "publish" {
						if published || id == "" || side.direction != "receive" {
							t.Fatal("unexpected publish", e)
						}
						checkDeliveryIDs(t, e, []string{id})
						published = true
					}
					if e["event"] != "transfer" {
						continue
					}
					if e["direction"] != side.direction || e["target"] != side.target {
						t.Fatal("wrong peer", e)
					}
					if id == "" && e["phase"] == "running" {
						id = e["id"].(string)
					}
					if id == "" || e["id"] != id {
						t.Fatal("missing or replaced instance", e)
					}
					if e["phase"] == "running" {
						continue
					}
					if e["phase"] != "success" || e["route"] != "p2p" || e["done"] != float64(len(payload)) {
						t.Fatal("missing direct receipt", e)
					}
					if side.direction == "receive" {
						if !published || e["awaitDelivery"] != true {
							t.Fatal("unbound publication")
						}
						body, err := os.ReadFile(e["path"].(string))
						if err != nil || sha256.Sum256(body) != sha256.Sum256([]byte(payload)) {
							t.Fatal("bad content", err)
						}
						t.Logf("route=p2p from=%s to=%s size=%d SHA256=%x", from, to, len(body), sha256.Sum256(body))
					}
					done = true
				case <-timeout:
					t.Fatal("no direct completion", side.direction, offers.Load(), unexpected.Load())
				}
			}
		}
	}
	for _, x := range []*engine{a, b} {
		if files, err := os.ReadDir(x.store.Get().ReceiveDir); err != nil || len(files) != 1 {
			t.Fatal("copies", len(files), err)
		}
	}
	if offers.Load() != 2 || unexpected.Load() != 0 {
		t.Fatal("unexpected fallback", offers.Load(), unexpected.Load())
	}
}

func TestDirectSignalAdmission(t *testing.T) {
	a, _ := testEngine(t)
	c, err := a.store.Update(func(c *config.Config) { c.ServerURL = "http://127.0.0.1:1"; c.SendLANOnly = false })
	if err != nil {
		t.Fatal(err)
	}
	a.netState.ctx = t.Context()
	a.netState.connected = true
	a.netState.devices = map[string]protocol.DeviceInfo{"peer": {DeviceID: "peer", Online: true}}
	for _, mode := range []string{"direct", "hidden", "conflict", "disabled", "disconnected", "stale", "offline"} {
		cfg := c
		cfg.Routes = map[string]config.Route{"peer": {Mask: config.Direct}}
		switch mode {
		case "hidden":
			cfg.HiddenDeviceIDs = []string{"peer"}
		case "conflict":
			cfg.Routes["peer"] = config.Route{Mask: 7, Conflict: 1}
		case "disabled":
			cfg.SendLANOnly = true
			cfg.Routes = nil
		case "disconnected":
			cfg.Disconnect = true
		case "stale":
			a.netState.connected = false
		case "offline":
			a.netState.connected = true
			a.netState.devices["peer"] = protocol.DeviceInfo{DeviceID: "peer"}
		}
		if a.directAvailableLocked(cfg, "peer") != (mode == "direct") || a.directAvailableLocked(cfg, "other") {
			t.Fatal(mode)
		}
	}
}
