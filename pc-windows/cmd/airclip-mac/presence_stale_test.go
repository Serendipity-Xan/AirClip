package main

import (
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

func TestForegroundStaleConfirmation(t *testing.T) {
	a, _ := testEngine(t)
	cfg := a.store.Network()
	p := protocol.DeviceInfo{DeviceID: "and-phone", LANCertFP: "pin", LANAddrs: []string{"127.0.0.1:10101"}}
	old := time.Now().Add(-10 * time.Second)
	a.recent = map[string]seenPeer{p.DeviceID: {p, old}}
	stale := cfg
	stale.GroupGeneration++
	a.renewPresenceLocked(0, stale, []protocol.DeviceInfo{p})
	a.renewPresenceLocked(1, cfg, []protocol.DeviceInfo{p})
	moved, replaced := p, p
	moved.LANAddrs = []string{"127.0.0.1:10102"}
	replaced.LANCertFP = "other"
	a.renewPresenceLocked(0, cfg, []protocol.DeviceInfo{moved, replaced})
	if a.recent[p.DeviceID].seen != old {
		t.Fatal("stale confirmation renewed presence")
	}
	delete(a.recent, p.DeviceID)
	a.renewPresenceLocked(0, cfg, []protocol.DeviceInfo{p})
	if len(a.recent) != 0 {
		t.Fatal("removed peer restored")
	}
}

func TestForegroundConfirmationAfterExpiryOrHide(t *testing.T) {
	for _, action := range []string{"expired", "hidden"} {
		t.Run(action, func(t *testing.T) {
			a, out := testEngine(t)
			p := protocol.DeviceInfo{DeviceID: "and-phone", LANCertFP: "pin", LANAddrs: []string{"127.0.0.1:10101"}}
			peers := []protocol.DeviceInfo{p}
			a.acceptDiscoveryLocked(0, a.store.Network().Token, peers)
			out.next(t, "devices")
			cfg, epoch := a.store.Network(), a.discoveryEpoch
			// The exchange started while live. Its result arrives before the
			// next discovery sweep, so the old entry is still in recent.
			if action == "hidden" {
				deviceEdit(t, a, out, "hide", p.DeviceID, "")
			} else {
				a.recent[p.DeviceID] = seenPeer{p, time.Now().Add(-presenceTTL)}
			}
			before := a.recent[p.DeviceID].seen
			if _, live := a.livePeerLocked(p.DeviceID); live {
				t.Fatal("fixture still selectable before late confirmation")
			}
			a.renewPresenceLocked(epoch, cfg, peers)
			if _, live := a.livePeerLocked(p.DeviceID); live || a.recent[p.DeviceID].seen.After(before) {
				t.Fatalf("late confirmation renewed %s peer (live=%v)", action, live)
			}
		})
	}
}
