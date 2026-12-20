package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

func TestDev19LANDirectDuringRenewal(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	cache, c, phone, clock := testWindowsLAN(t, "phone", func() {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
	})
	defer close(release)
	phone.LANAddrs = phone.LANAddrs[:1]
	phone.Platform = "android"
	cache.peers[phone.DeviceID] = &windowsLANEntry{peer: *phone}
	clock.Store(116)
	var notified atomic.Int32
	cache.onVisible = func() {
		if len(cache.snapshot()) == 1 {
			notified.Add(1)
		}
	}
	ctx := sender.WithLANObservation(t.Context(), cache.observe)
	background, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.refresh(background, *c)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("background recheck did not start")
	}
	if addr := sender.New(cache.current).RecheckLAN(ctx, *phone); addr != phone.LANAddrs[0] {
		t.Fatal("direct verification failed")
	}
	cancel()
	<-done
	live := cache.snapshot()
	if len(live) != 1 || live[0].LastSeen != 116 || live[0].LANChecking {
		t.Fatalf("direct verification succeeded but visible LAN peers=%d", len(live))
	}
	peers := peerList(*c, nil, live, false)
	_, tip := trayStatus(*c, relay.Status{}, peers)
	if notified.Load() != 1 || len(peers) != 1 || !peers[0].LANFound || peers[0].DeviceID != "phone" || !strings.Contains(tip, "发现 1 台") {
		t.Fatal("inconsistent LAN presence across peer list and tray")
	}
}

func TestDev19LANBetweenTicks(t *testing.T) {
	var probes atomic.Int32
	cache, c, phone, clock := testWindowsLAN(t, "phone", func() { probes.Add(1) })
	phone.LANAddrs = phone.LANAddrs[:1]
	cache.observe(*c, *phone)(phone.LANAddrs[0])
	// A foreground verification at t=100 falls between ticks at 97 and 107.
	// With no UDP reply the next opportunity won't be until t=117.
	clock.Store(107)
	cache.scan(t.Context(), *c, true)
	clock.Store(116)
	if len(cache.snapshot()) != 1 || probes.Load() != 1 {
		t.Fatalf("reachable peer vanished between ticks, renewal probes=%d", probes.Load())
	}
}

func TestDev19LANConflictRejectsOldAddress(t *testing.T) {
	var pings atomic.Int32
	cache, c, phone, _ := testWindowsLAN(t, "phone", func() { pings.Add(1) })
	store := dev18PullStore(t)
	cfg, err := store.Update(func(v *config.Config) { v.Token = c.Token; v.ServerURL = "" })
	if err != nil {
		t.Fatal(err)
	}
	*c = cfg
	cache.generation = cfg.GroupGeneration
	phone.Platform = "android"
	phone.LANAddrs = phone.LANAddrs[:1]
	cache.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
		return nil, []string{phone.DeviceID}
	}
	q := &windowsSends{store: store, discover: cache.refresh, local: cache.snapshot, lan: cache,
		status: func() relay.Status { return relay.Status{Devices: []protocol.DeviceInfo{*phone}} }}
	p, route := q.probe(t.Context(), &sendSelection{auth: cfg, peer: phone.DeviceID})
	if route != 0 || p.DeviceID != "" || pings.Load() != 0 {
		t.Errorf("conflict allowed stale send target: route=%d pings=%d", route, pings.Load())
	}
	pull := &desktopPhonePull{discover: cache.refresh, lan: cache}
	if _, err = pull.refreshSource(t.Context(), cfg, *phone, time.Now().Add(time.Second)); !errors.Is(err, errSendChanged) {
		t.Errorf("conflict allowed stale pull source: %v", err)
	}
}

func TestDev19LANReselectionSameName(t *testing.T) {
	const a, b = "android-A-123456", "android-B-123456"
	var pushes, reads [2]atomic.Int32
	var phones [2]protocol.DeviceInfo
	for i, id := range []string{a, b} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/lan/ping":
				fmt.Fprintf(w, `{"ok":true,"device_id":%q}`, id)
			case "/api/v1/lan/control":
			case "/api/v1/lan/push":
				pushes[i].Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != "sample" || r.Header.Get(protocol.HeaderToID) != id {
					t.Error("wrong push content or destination")
				}
				io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
			case "/api/v1/lan/clipboard":
				reads[i].Add(1)
				if r.Header.Get(protocol.HeaderToID) != id {
					t.Error("wrong pull destination")
				}
				w.Header().Set(protocol.HeaderFromID, id)
				w.Header().Set(protocol.HeaderKind, "text")
				w.Header().Set(protocol.HeaderMime, "text/plain")
				io.WriteString(w, "synthetic "+id)
			default:
				t.Error("unexpected request")
			}
		}))
		t.Cleanup(srv.Close)
		phones[i] = protocol.DeviceInfo{DeviceID: id, Platform: "android", Name: "同名", LANFound: true,
			LANAddrs: []string{srv.Listener.Addr().String()}, LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw)}
	}
	var recovered atomic.Bool
	visible := func() []protocol.DeviceInfo {
		peers := phones
		if !recovered.Load() {
			peers[0].LANFound = false
			peers[0].LANAddrs = nil
		}
		return peers[:]
	}
	var choices atomic.Int32
	pick := func(_ string, rows []pickerRow, _ bool) (string, bool) {
		if len(rows) != 2 || recovered.Load() {
			t.Error("unexpected chooser")
		}
		choices.Add(1)
		recovered.Store(true)
		return b, false
	}
	store := dev18PullStore(t)
	cfg, err := store.Update(func(v *config.Config) {
		v.ServerURL = ""
		v.DefaultTargetID = a
		v.SetPullSource(a, phones[0].LANCertFP)
	})
	if err != nil {
		t.Fatal(err)
	}
	q := &windowsSends{store: store, pick: pick,
		local: func() []protocol.DeviceInfo {
			if !recovered.Load() {
				return phones[1:]
			}
			return phones[:]
		},
		status: func() relay.Status { return relay.Status{Devices: visible()} }}
	if _, err := q.send(t.Context(), cfg, "", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	recovered.Store(false)
	writer := &phoneTestWriter{}
	pull := &desktopPhonePull{writer: writer, guard: clipboard.NewEchoGuard(0), pick: pick, root: t.TempDir()}
	if _, err := pull.start(t.Context(), store, visible, command{State: "default", ID: a, Version: int64(cfg.GroupGeneration)}); err != nil {
		t.Fatal(err)
	}
	st := dev18PullStatus(t, pull)
	if st.Choice == nil || st.Choice.ID != b || reads[0].Load()+reads[1].Load() != 0 {
		t.Fatal("wrong selection or premature read", st.Message)
	}
	if _, err := pull.start(t.Context(), store, visible, command{State: "chosen", ID: b, Version: int64(cfg.GroupGeneration), ListVersion: uint64(st.ID)}); err != nil {
		t.Fatal(err)
	}
	st = dev18PullStatus(t, pull)
	now := store.Network()
	t.Logf("push A=%d B=%d, pull A=%d B=%d, synthetic writes=%d", pushes[0].Load(), pushes[1].Load(), reads[0].Load(), reads[1].Load(), writer.writes)
	if choices.Load() != 2 || now.DefaultTargetID != a || now.DefaultPullID != a || pushes[0].Load() != 0 || pushes[1].Load() != 1 || reads[0].Load() != 0 || reads[1].Load() != 1 || writer.writes != 1 || writer.text != "synthetic "+b {
		t.Fatal("wrong delivery, publication or changed defaults", st.Message)
	}
}

func TestDev19LANOverlappingConflict(t *testing.T) {
	cache, c, phone, clock := testWindowsLAN(t, "phone", func() { t.Error("unexpected probe") })
	clock.Store(101)
	old := *phone
	old.LANCertFP = strings.Repeat("a", 64)
	// The UDP reply predates a direct observation by one second, but both
	// certificates claim the same ID within the same live window.
	phone.LastSeen = 101
	cache.peers[phone.DeviceID] = &windowsLANEntry{peer: *phone}
	cache.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
		return []protocol.DeviceInfo{old}, nil
	}
	if len(cache.refresh(t.Context(), *c)) != 0 || len(cache.snapshot()) != 0 {
		t.Fatal("a concurrent direct verification masked a certificate conflict")
	}
}
