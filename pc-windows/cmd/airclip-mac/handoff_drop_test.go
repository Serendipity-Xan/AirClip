// AirClip PR #9 (b2b32e5). Use as an extra test file in cmd/airclip-mac.
// All traffic is local. No production services, real profiles or Finder needed.
package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Hold append B until A is dispatched or the implementation explicitly waits
// for B. Accept either a single delivery of each item or explicit rejection of B.
func TestHandoffSlowAppendOnline(t *testing.T) {
	q := qaSetup(t)
	dir := t.TempDir()
	q.drop(qaFile(t, filepath.Join(dir, "A.txt"), "A"))
	q.out.next(t, "waiting")
	b := command{Op: "send", Target: q.p.DeviceID, Kind: "files", StartedAtMs: time.Now().UnixMilli(), Paths: []string{qaFile(t, filepath.Join(dir, "B.txt"), "B")}}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	q.a.queueDrop(b, func(req *command, ctx context.Context) { req.captureSelection(ctx); close(started); <-release })
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("append did not start")
	}
	q.online()
	counts := map[string]int{}
	select {
	case body := <-q.bodies:
		counts[string(body)]++
	case <-time.After(2 * time.Second):
	}
	unblock()
	q.a.workers.Wait()
	for len(q.bodies) > 0 {
		counts[string(<-q.bodies)]++
	}
	rejected := false
	for len(q.out) > 0 {
		e := <-q.out
		t.Logf("event=%v phase=%v name=%v message=%v", e["event"], e["phase"], e["name"], e["message"])
		// Adapt this check if a dedicated append-rejected event is added.
		if e["event"] == "transfer" && e["name"] == "B.txt" && e["phase"] == "failed" {
			rejected = true
		}
	}
	if counts["A"] != 1 || counts["B"] > 1 || (counts["B"] == 0) != rejected {
		t.Errorf("A=%d B=%d B explicitly rejected=%v", counts["A"], counts["B"], rejected)
	}
}
