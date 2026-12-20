package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func TestDev20PullShortcutSurvivesWindowClose(t *testing.T) {
	for _, mode := range []string{"sole", "default_offline", "multi", "copy", "cancel", "revoke", "denial", "new_address"} {
		t.Run(mode, func(t *testing.T) {
			store := dev18PullStore(t)
			_, err := store.Update(func(c *config.Config) {
				c.ServerURL = ""
				c.DefaultTargetID = "A"
				if mode == "default_offline" {
					c.SetPullSource("A", "")
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			writer := &phoneTestWriter{}
			p := &desktopPhonePull{writer: writer, guard: clipboard.NewEchoGuard(0)}
			store.OnChange(p.changed)
			var reads atomic.Int32
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					_, _ = w.Write([]byte(`{"ok":true,"device_id":"B"}`))
					return
				}
				if r.URL.Path != "/api/v1/lan/clipboard" || r.Header.Get(protocol.HeaderToID) != "B" || r.Header.Get(lan.PullIDHeader) == "" {
					t.Error("unbound read")
				}
				reads.Add(1)
				p.closeWindow()
				if mode == "denial" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set(protocol.HeaderFromID, "B")
				w.Header().Set(protocol.HeaderKind, "text")
				w.Header().Set(protocol.HeaderMime, "text/plain")
				_, _ = w.Write([]byte("synthetic"))
			}))
			defer s.Close()
			b := protocol.DeviceInfo{DeviceID: "B", Name: "same", Platform: "android", LANFound: true, LANAddrs: []string{strings.TrimPrefix(s.URL, "https://")}, LANCertFP: lan.CertFingerprintDER(s.Certificate().Raw)}
			var picks int
			p.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
				picks++
				p.closeWindow()
				if mode == "copy" {
					writer.revision++
				}
				if mode == "cancel" {
					return "", false
				}
				if mode == "revoke" {
					_, _ = store.Update(func(c *config.Config) { c.RemoveWindowsPeer("B") })
				}
				return "B", false
			}
			var refreshed atomic.Bool
			if mode == "new_address" {
				p.discover = func(context.Context, config.Config) []protocol.DeviceInfo {
					refreshed.Store(true)
					return []protocol.DeviceInfo{b}
				}
			}
			peers := func() []protocol.DeviceInfo {
				if mode == "sole" || mode == "new_address" {
					d := b
					if mode == "new_address" && !refreshed.Load() {
						d.LANAddrs = []string{"invalid"}
					}
					return []protocol.DeviceInfo{d}
				}
				return []protocol.DeviceInfo{{DeviceID: "A", Name: "same", Platform: "android", LANFound: picks > 0}, b}
			}
			var msg string
			p.shortcut(t.Context(), store, peers, nil, func(v string) { msg = v })
			want := 1
			if mode == "copy" || mode == "cancel" || mode == "revoke" {
				want = 0
			}
			if msg == "" || int(reads.Load()) != want || (picks == 0) != (mode == "sole" || mode == "new_address") {
				t.Fatalf("picks=%d reads=%d msg=%q", picks, reads.Load(), msg)
			}
			if mode == "denial" {
				want = 0
			}
			if writer.writes != want || p.status().ID != 0 || mode == "default_offline" && store.Get().DefaultPullID != "A" {
				t.Fatal("wrong publication, UI state or default", msg)
			}
		})
	}
}

func TestDev20PullCancelAndLateReply(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	d, store, w, all := phoneTestHost(t, func(rw http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		rw.Header().Set(protocol.HeaderFromID, "and-test")
		rw.Header().Set(protocol.HeaderKind, "text")
		rw.Header().Set(protocol.HeaderMime, "text/plain")
		_, _ = rw.Write([]byte("late"))
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go d.phone.shortcut(ctx, store, func() []protocol.DeviceInfo { return all()[1:2] },
		func(protocol.DeviceInfo) bool { return true }, func(msg string) { done <- msg })
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no request")
	}
	d.phone.mu.Lock()
	id := d.phone.state.ID
	d.phone.mu.Unlock()
	d.phone.closeWindow()
	d.phone.stop(id - 1)
	d.phone.mu.Lock()
	active := d.phone.cancel != nil
	d.phone.mu.Unlock()
	if !active {
		t.Fatal("stale cancellation affected a new request")
	}
	d.phone.stop(id)
	select {
	case msg := <-done:
		if msg != "已取消拉取" || w.writes != 0 {
			t.Fatal("cancelled result published")
		}
	case <-ctx.Done():
		t.Fatal("ticket cancellation not delivered")
	}
}

func TestDev20PullDiscoveryReservesPing(t *testing.T) {
	store := dev18PullStore(t)
	cfg := store.Network()
	cache := newWindowsLANCache(store.Network)
	peer := protocol.DeviceInfo{DeviceID: "synthetic", Platform: "android", LANCertFP: strings.Repeat("a", 64),
		LANAddrs: []string{"127.0.0.1:18443"}, LastSeen: time.Now().Unix()}
	until := time.Now().Add(time.Second)
	p := &desktopPhonePull{lan: cache, discover: func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
		deadline, ok := ctx.Deadline()
		if !ok || until.Sub(deadline) < 300*time.Millisecond {
			t.Fatal("unrelated devices can consume the pinned probe budget")
		}
		cache.peers[peer.DeviceID] = &windowsLANEntry{peer: peer}
		return nil
	}}
	got, err := p.refreshSource(t.Context(), cfg, protocol.DeviceInfo{DeviceID: peer.DeviceID, Platform: peer.Platform}, until)
	if err != nil || !samePullPeer(peer, got) || !got.LANFound {
		t.Fatal("lost selected UDP result", err)
	}
	peer.LANCertFP = strings.Repeat("b", 64)
	got.LANFound = false
	if _, err = p.refreshSource(t.Context(), cfg, got, until); err == nil {
		t.Fatal("changed pin accepted")
	}
}

func TestDev20PullShortcutConsentBound(t *testing.T) {
	for _, mode := range []string{"deny", "copy", "removed", "ok", "relay_only"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			d, store, w, all := phoneTestHost(t, func(rw http.ResponseWriter, r *http.Request) {
				var body map[string]string
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["to_device_id"] != "and-test" || r.URL.Path != "/api/v1/clipboard/pull" {
					t.Error("wrong request")
				}
				calls.Add(1)
				rw.Header().Set(protocol.HeaderFromID, "and-test")
				rw.Header().Set(protocol.HeaderKind, "text")
				rw.Header().Set(protocol.HeaderMime, "text/plain")
				_, _ = rw.Write([]byte("synthetic"))
			})
			if mode == "relay_only" {
				if _, err := store.Update(func(c *config.Config) {
					c.Routes = map[string]config.Route{"and-test": {Mask: config.Relay}}
				}); err != nil {
					t.Fatal(err)
				}
			}
			var prompts int
			d.phone.shortcut(t.Context(), store, func() []protocol.DeviceInfo { return all()[1:2] }, func(peer protocol.DeviceInfo) bool {
				prompts++
				if calls.Load() != 0 || peer.DeviceID != "and-test" {
					t.Fatal("wrong consent")
				}
				d.phone.closeWindow()
				if mode == "copy" {
					w.revision++
				}
				if mode == "removed" {
					_, _ = store.Update(func(c *config.Config) { c.RemoveWindowsPeer(peer.DeviceID) })
				}
				return mode != "deny"
			}, func(string) {})
			want := 0
			if mode == "ok" || mode == "relay_only" {
				want = 1
			}
			if prompts != 1 || int(calls.Load()) != want || w.writes != want {
				t.Fatalf("prompts=%d calls=%d writes=%d", prompts, calls.Load(), w.writes)
			}
		})
	}
}
