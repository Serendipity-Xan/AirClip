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
