package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestDropStaleSession(t *testing.T) {
	for _, change := range []string{"group", "session", "cancelled session"} {
		t.Run(change, func(t *testing.T) {
			q := qaSetup(t)
			a := q.a
			path := qaFile(t, filepath.Join(t.TempDir(), "file"), "fixture")
			req := command{Op: "send", Target: q.p.DeviceID, Kind: "files", Paths: []string{path}, StartedAtMs: time.Now().UnixMilli()}
			switch change {
			case "group":
				a.groupEpoch++
			case "session":
				a.netState.session++
			case "cancelled session":
				a.netState.ctx, a.netState.cancel = context.WithCancel(a.ctx)
				a.netState.cancel()
			}
			a.send(req)
			if a.waiting != nil || a.sending {
				t.Fatal("stale drop accepted")
			}
			q.out.next(t, "error")
			q.online()
			if phases := q.phases(); len(q.bodies) != 0 || len(phases) != 0 {
				t.Fatal("stale drop produced transfer or retry history")
			}
		})
	}
}

func TestDropCancelledOnRestart(t *testing.T) {
	q := qaSetup(t)
	a := q.a
	a.netState.ctx, a.netState.cancel = context.WithCancel(a.ctx)
	a.netState.session = 7
	req := command{Op: "send", Target: q.p.DeviceID, Kind: "files", Session: 7,
		Paths: []string{qaFile(t, filepath.Join(t.TempDir(), "file"), "fixture")}, StartedAtMs: time.Now().UnixMilli()}
	a.send(req)
	q.out.next(t, "waiting")
	a.networkChanged()
	a.netState.cancel()
	a.workers.Wait()
	if a.waiting != nil {
		t.Fatal("old drop survived network session replacement")
	}
	q.out.next(t, "waiting")
	q.online()
	if phases := q.phases(); len(q.bodies) != 0 || len(phases) != 0 {
		t.Fatal("old session delivered after rediscovery")
	}
}
