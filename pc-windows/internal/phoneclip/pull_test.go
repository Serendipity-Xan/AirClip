package phoneclip

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func fixture() (config.Config, protocol.DeviceInfo) {
	return config.Config{DeviceID: "mac-test", Token: config.GenerateToken(), GroupGeneration: 3, DefaultTargetID: "other", Routes: map[string]config.Route{}}, protocol.DeviceInfo{DeviceID: "and-test", Platform: "android", Online: true}
}
func text(w http.ResponseWriter, id, body string) {
	w.Header().Set(protocol.HeaderFromID, id)
	w.Header().Set(protocol.HeaderKind, "text")
	w.Header().Set(protocol.HeaderMime, "text/plain; charset=utf-8")
	w.Write([]byte(body))
}
func TestPinnedPhoneSingleRead(t *testing.T) {
	c, p := fixture()
	var reads, public atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { public.Add(1) }))
	defer relay.Close()
	c.ServerURL = relay.URL
	var denied atomic.Bool
	phone := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+c.Token {
			t.Error("missing group auth")
		}
		if r.URL.Path == "/api/v1/lan/ping" {
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "device_id": p.DeviceID})
			return
		}
		if r.URL.Path != "/api/v1/lan/clipboard" || r.Header.Get(protocol.HeaderFromID) != c.DeviceID || r.Header.Get(protocol.HeaderToID) != p.DeviceID {
			t.Error("wrong peer")
		}
		reads.Add(1)
		if denied.Load() {
			w.WriteHeader(403)
			return
		}
		text(w, p.DeviceID, "本次\n响应+ ")
	}))
	defer phone.Close()
	host := strings.TrimPrefix(phone.URL, "https://")
	p.LANAddrs = []string{host, host}
	p.LANCertFP = strings.Repeat("a", 64)
	c.Routes[p.DeviceID] = config.Route{Address: host, Fingerprint: lan.CertFingerprintDER(phone.Certificate().Raw)}
	current := func() config.Config { return c }
	got, err := Pull(t.Context(), current, c, p)
	if err != nil || !got.Valid(c) || got.Via != config.Local || string(got.Body) != "本次\n响应+ " {
		t.Fatalf("LAN: %v %d", err, got.Via)
	}
	denied.Store(true)
	if _, err = Pull(t.Context(), current, c, p); err == nil {
		t.Fatal("permission failure accepted")
	}
	if reads.Load() != 2 || public.Load() != 0 {
		t.Fatalf("reads %d public %d", reads.Load(), public.Load())
	}
	c.Routes[p.DeviceID] = config.Route{Address: host, Fingerprint: p.LANCertFP}
	if got.Valid(c) {
		t.Fatal("stale manual pin accepted")
	}
	p.LANOnly = true
	if _, err = Pull(t.Context(), current, c, p); err == nil || reads.Load() != 2 || public.Load() != 0 {
		t.Fatal("bad certificate accepted or LAN-only leaked")
	}
}

func TestLivePhoneAndLateReply(t *testing.T) {
	c, p := fixture()
	var payload bytes.Buffer
	if err := png.Encode(&payload, image.NewRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	var changed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]string
		if r.URL.Path != "/api/v1/clipboard/pull" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+c.Token || json.NewDecoder(r.Body).Decode(&req) != nil || req["from_device_id"] != c.DeviceID || req["to_device_id"] != p.DeviceID {
			t.Error("bad live pull")
		}
		w.Header().Set(protocol.HeaderFromID, p.DeviceID)
		w.Header().Set(protocol.HeaderKind, "image")
		w.Header().Set(protocol.HeaderMime, "image/png")
		changed.Store(true)
		w.Write(payload.Bytes())
	}))
	defer srv.Close()
	c.ServerURL = srv.URL
	got, err := Pull(t.Context(), func() config.Config { return c }, c, p)
	if err != nil || !got.Valid(c) || got.Via != config.Relay || !bytes.Equal(got.Body, payload.Bytes()) {
		t.Fatal("bad relay response", err)
	}
	for _, edit := range []func(*config.Config){func(n *config.Config) { n.GroupGeneration += 2 }, func(n *config.Config) { n.HiddenDeviceIDs = []string{p.DeviceID} }, func(n *config.Config) { n.ServerURL += "/new" }, func(n *config.Config) { n.Disconnect = true }, func(n *config.Config) { n.Routes = map[string]config.Route{p.DeviceID: {Mask: config.Direct}} }} {
		changed.Store(false)
		current := func() config.Config {
			n := c
			if changed.Load() {
				edit(&n)
			}
			return n
		}
		v, e := Pull(t.Context(), current, c, p)
		if e == nil || v.Body != nil || got.Valid(current()) {
			t.Fatal("published a stale response")
		}
	}
}
func TestRejectBeforePull(t *testing.T) {
	c, p := fixture()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); text(w, p.DeviceID, "no") }))
	defer srv.Close()
	c.ServerURL = srv.URL
	for _, edit := range []func(*config.Config, *protocol.DeviceInfo){func(c *config.Config, p *protocol.DeviceInfo) { p.Platform = "windows" }, func(c *config.Config, p *protocol.DeviceInfo) { p.DeviceID = c.DeviceID }, func(c *config.Config, p *protocol.DeviceInfo) { p.DeviceID = "" }, func(c *config.Config, p *protocol.DeviceInfo) { p.LANOnly = true }, func(c *config.Config, p *protocol.DeviceInfo) { c.HiddenDeviceIDs = []string{p.DeviceID} }, func(c *config.Config, p *protocol.DeviceInfo) {
		c.Routes = map[string]config.Route{p.DeviceID: {Mask: config.Direct}}
	}, func(c *config.Config, p *protocol.DeviceInfo) { c.Token = "" }} {
		n, q := c, p
		edit(&n, &q)
		if _, err := Pull(t.Context(), func() config.Config { return n }, n, q); err == nil {
			t.Error("request accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Pull(ctx, func() config.Config { return c }, c, p); err == nil {
		t.Error("ignored cancel")
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected calls %d", calls.Load())
	}
}
