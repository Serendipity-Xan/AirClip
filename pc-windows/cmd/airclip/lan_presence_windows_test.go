package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func TestDev18MissedBroadcastBeforeExpiry(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	var probes, scans atomic.Int32
	l, c, p, clock := testWindowsLAN(t, "phone", func() {
		if probes.Add(1) == 1 {
			close(started)
			<-resume
		}
	})
	l.peers[p.DeviceID] = &windowsLANEntry{peer: *p}
	l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
		scans.Add(1)
		return nil, nil
	}
	clock.Store(110)
	done := make(chan []protocol.DeviceInfo, 1)
	ctx := sender.WithLANObservation(t.Context(), l.observe)
	go func() { done <- l.refresh(ctx, *c) }()
	select {
	case <-started:
	case <-done:
		t.Fatal("miss did not trigger early verification")
	}
	snap := l.snapshot()
	if len(snap) != 1 || !strings.Contains(snap[0].Presence(), "正在确认") {
		close(resume)
		t.Fatal(snap)
	}
	// One impatient caller cannot interrupt the shared scan or add a broadcast.
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	other := l.refresh(short, *c)
	cancel()
	close(resume)
	found := <-done
	if len(other) != 0 || scans.Load() != 1 || probes.Load() != 1 || len(found) != 1 || found[0].LastSeen != 110 || len(found[0].LANAddrs) != 1 {
		t.Fatal(scans.Load(), probes.Load(), other, found)
	}
	for now := int64(120); now <= 400; now += 10 {
		clock.Store(now)
		if len(l.snapshot()) != 1 || len(l.refresh(ctx, *c)) != 1 {
			t.Fatalf("display gap at %d", now)
		}
	}
	if probes.Load() != 30 {
		t.Fatal(probes.Load())
	}
}

func TestDev18FailedRenewalDoesNotExtendLease(t *testing.T) {
	l, c, p, clock := testWindowsLAN(t, "other", func() {})
	l.peers[p.DeviceID] = &windowsLANEntry{peer: *p}
	clock.Store(110)
	if len(l.refresh(t.Context(), *c)) != 0 {
		t.Fatal("mismatched ID accepted")
	}
	clock.Store(116)
	if len(l.snapshot()) != 0 {
		t.Fatal("a failed ping renewed presence")
	}
}

func TestDev18TransferProbesUpdateOnlyOriginalPeer(t *testing.T) {
	for _, answer := range []string{"phone", "", "another"} {
		t.Run("reply-"+answer, func(t *testing.T) {
			l, c, p, clock := testWindowsLAN(t, answer, func() {})
			p.LANAddrs = p.LANAddrs[:1]
			clock.Store(125)
			ctx := sender.WithLANObservation(t.Context(), l.observe)
			s := sender.New(func() config.Config { return *c })
			ok := s.LANReachable(ctx, *p)
			peers := l.snapshot()
			if answer != "phone" {
				if len(peers) != 0 {
					t.Fatal("unidentified reply published")
				}
				return
			}
			if !ok || len(peers) != 1 || peers[0].LastSeen != 125 {
				t.Fatal("not visible after direct ping", peers)
			}
			late := l.observe(*c, *p)
			moved := *p
			moved.LANAddrs = []string{"127.0.0.1:50200"}
			moved.LastSeen = 126
			clock.Store(126)
			l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
				return []protocol.DeviceInfo{moved}, nil
			}
			l.refresh(ctx, *c)
			late(p.LANAddrs[0])
			if s := l.snapshot(); len(s) != 1 || s[0].LANAddrs[0] != moved.LANAddrs[0] {
				t.Fatal("late probe displaced new address")
			}
			stale := l.observe(*c, moved)
			c.HiddenDeviceIDs = []string{"phone"}
			l.changed(*c)
			c.HiddenDeviceIDs = nil
			stale(moved.LANAddrs[0])
			if len(l.snapshot()) != 0 {
				t.Fatal("hidden peer revived")
			}
		})
	}
}

func TestDev18CrossRoundPinConflict(t *testing.T) {
	l, c, p, clock := testWindowsLAN(t, "phone", func() { t.Error("conflicting pin probed") })
	l.peers[p.DeviceID] = &windowsLANEntry{peer: *p}
	late := l.observe(*c, *p)
	clock.Store(110)
	changed := *p
	changed.LastSeen = 110
	changed.LANCertFP = strings.Repeat("b", 64)
	l.udp = func(context.Context, string, int, time.Duration) ([]protocol.DeviceInfo, []string) {
		return []protocol.DeviceInfo{changed}, nil
	}
	for range 2 {
		if len(l.refresh(t.Context(), *c)) != 0 {
			t.Fatal("conflict was promoted")
		}
		late(p.LANAddrs[0])
		if len(l.snapshot()) != 0 {
			t.Fatal("late ping revived conflicting identity")
		}
	}
}
