package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func testWindowsLAN(t *testing.T, answer string, ping func()) (*windowsLANCache, *config.Config, *protocol.DeviceInfo, *atomic.Int64) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/lan/ping" || r.Header.Get("Authorization") != "Bearer unit-test" {
			t.Error("expected authenticated ping only")
		}
		ping()
		json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: answer})
	}))
	t.Cleanup(server.Close)
	c := config.Config{Token: "unit-test", DeviceID: "pc"}
	l := newWindowsLANCache(func() config.Config { return c })
	clock := new(atomic.Int64)
	clock.Store(100)
	l.now = func() time.Time { return time.Unix(clock.Load(), 0) }
	l.onLink = func([]protocol.DeviceInfo) map[string]bool { return map[string]bool{"127.0.0.1": true} }
	p := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(server.Certificate().Raw),
		LANAddrs: []string{server.Listener.Addr().String(), "192.0.2.5:1", "invalid"}, LastSeen: 100}
	l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) { return nil, nil }
	return l, &c, &p, clock
}

func TestWindowsLANRediscoveryScope(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
	if err != nil {
		t.Fatal(err)
	}
	d := delivery{Certificate: strings.Repeat("a", 64), Epoch: c.ReceiptEpoch, Scope: sendDraft{Peer: "phone", Server: c.ServerURL, Group: groupKey(c), Mask: c.Allowed("phone")}}
	p := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: d.Certificate, LANAddrs: []string{"127.0.0.1:5432"}}
	q.discover = func(context.Context, config.Config) []protocol.DeviceInfo {
		other, wrong := p, p
		other.DeviceID = "phone-other"
		wrong.LANCertFP = strings.Repeat("b", 64)
		return []protocol.DeviceInfo{other, wrong, p}
	}
	discover := q.recoveryCandidates(c, d)
	result := discover(t.Context())
	if len(result) != 1 || !result[0].LANOnly || result[0].DeviceID != "phone" || result[0].LANCertFP != d.Certificate {
		t.Fatal("wrong candidate")
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if len(discover(ctx)) != 0 {
		t.Fatal("cancelled")
	}
	q.discover = func(context.Context, config.Config) []protocol.DeviceInfo {
		if _, err := f.store.Update(func(c *config.Config) { c.HiddenDeviceIDs = []string{"phone"} }); err != nil {
			t.Fatal(err)
		}
		return []protocol.DeviceInfo{p}
	}
	if len(discover(t.Context())) != 0 {
		t.Fatal("revoked during discovery")
	}
}

func TestWindowsLANRecovery(t *testing.T) {
	var calls atomic.Int32
	l, c, p, clock := testWindowsLAN(t, "phone", func() { calls.Add(1) })
	miss := l.udp
	l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
		return []protocol.DeviceInfo{*p}, nil
	}
	l.discover(t.Context(), *c)
	l.udp = miss
	clock.Store(107)
	if len(l.snapshot()) != 1 || len(l.discover(t.Context(), *c)) != 0 || calls.Load() != 0 {
		t.Fatal("live address should not need rechecking")
	}
	clock.Store(115)
	if len(l.snapshot()) != 1 {
		t.Fatal("lease ended too early")
	}
	clock.Store(116)
	if len(l.snapshot()) != 0 {
		t.Fatal("expired address still visible")
	}
	got := l.discover(t.Context(), *c)
	if len(got) != 1 || calls.Load() != 1 || got[0].LastSeen != 116 || !slices.Equal(got[0].LANAddrs, p.LANAddrs[:1]) || len(l.snapshot()) != 1 {
		t.Fatalf("expected only the strictly verified endpoint, got %+v", got)
	}
}

func TestWindowsLANRejectHint(t *testing.T) {
	for _, reason := range []string{"missing-id", "other-id", "wrong-pin", "off-link", "expired", "conflict", "manual", "hidden", "revoked"} {
		t.Run(reason, func(t *testing.T) {
			answer := "phone"
			if reason == "missing-id" {
				answer = ""
			}
			if reason == "other-id" {
				answer = "another"
			}
			var calls atomic.Int32
			l, c, p, clock := testWindowsLAN(t, answer, func() { calls.Add(1) })
			clock.Store(120)
			switch reason {
			case "wrong-pin":
				p.LANCertFP = strings.Repeat("0", 64)
			case "off-link":
				l.onLink = func([]protocol.DeviceInfo) map[string]bool { return nil }
			case "expired":
				clock.Store(160)
			case "conflict":
				c.Routes = map[string]config.Route{"phone": {Conflict: 1}}
			case "manual":
				c.Routes = map[string]config.Route{"phone": {Address: "192.0.2.6:1"}}
			case "hidden":
				c.HiddenDeviceIDs = []string{"phone"}
			case "revoked":
				c.Routes = map[string]config.Route{"phone": {Edit: config.Relay}}
			}
			l.peers["phone"] = &windowsLANEntry{peer: *p}
			for range 2 {
				if len(l.discover(t.Context(), *c)) != 0 || len(l.snapshot()) != 0 {
					t.Fatal("unverified hint promoted")
				}
			}
			var want int32
			if answer != "phone" {
				want = 1
			}
			if calls.Load() != want {
				t.Fatalf("got %d pings, want %d", calls.Load(), want)
			}
			clock.Store(160)
			l.snapshot()
			if len(l.peers) != 0 {
				t.Fatal("failure extended hint lifetime")
			}
		})
	}
}

func TestWindowsLiveSourceConflictClearsHints(t *testing.T) {
	for _, age := range []int64{1, 16, 60} {
		cfg := config.Config{Token: "synthetic", DeviceID: "source"}
		cache := newWindowsLANCache(func() config.Config { return cfg })
		cache.now = func() time.Time { return time.Unix(100+age, 0) }
		cache.onLink = func([]protocol.DeviceInfo) map[string]bool {
			t.Fatal("a conflict must not enter the missed-packet probe")
			return nil
		}
		cache.peers["phone"] = &windowsLANEntry{peer: protocol.DeviceInfo{DeviceID: "phone", LastSeen: 100, LANCertFP: strings.Repeat("a", 64), LANAddrs: []string{"127.0.0.1:1"}}}
		cache.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
			return nil, []string{"phone"}
		}
		if len(cache.discover(t.Context(), cfg)) != 0 || len(cache.peers) != 0 {
			t.Fatalf("hint aged %d survived a conflict", age)
		}
	}
}

func TestWindowsLANLateReply(t *testing.T) {
	for _, action := range []string{"group", "hide-unhide", "revoke", "fresh", "expire", "cancel", "certificate-conflict"} {
		t.Run(action, func(t *testing.T) {
			started, resume := make(chan struct{}), make(chan struct{})
			l, c, p, clock := testWindowsLAN(t, "phone", func() { close(started); <-resume })
			l.peers["phone"] = &windowsLANEntry{peer: *p}
			clock.Store(120)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan []protocol.DeviceInfo, 1)
			go func() { done <- l.discover(ctx, *c) }()
			select {
			case <-started:
			case <-done:
				close(resume)
				t.Fatal("expected an in-flight ping")
			}
			l.mu.Lock()
			switch action {
			case "group":
				c.GroupGeneration++ // Before the listener runs.
			case "hide-unhide":
				c.HiddenDeviceIDs = []string{"phone"}
			case "revoke":
				c.Routes = map[string]config.Route{"phone": {Mask: config.Direct}}
			case "certificate-conflict":
				l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
					return nil, []string{"phone"}
				}
			case "fresh":
				fresh := *p
				fresh.LANAddrs, fresh.LastSeen = []string{"192.0.2.7:1"}, 120
				l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
					return []protocol.DeviceInfo{fresh}, nil
				}
			case "expire":
				clock.Store(160)
			case "cancel":
				cancel()
			}
			l.mu.Unlock()
			if action == "hide-unhide" {
				l.changed(*c)
				l.mu.Lock()
				c.HiddenDeviceIDs = nil
				l.mu.Unlock()
			}
			if action == "fresh" || action == "certificate-conflict" {
				l.discover(t.Context(), *c)
			}
			close(resume)
			if len(<-done) != 0 {
				t.Fatal("late response returned")
			}
			got := l.snapshot()
			if action == "fresh" {
				if len(got) != 1 || got[0].LANAddrs[0] != "192.0.2.7:1" {
					t.Fatal("fresh UDP lost")
				}
			} else if len(got) != 0 {
				t.Fatal("late response cached")
			}
		})
	}
}
