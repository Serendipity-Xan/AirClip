package main

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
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
			a.workers.Wait()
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

// A slow append must not become a new wait after cancellation, even if
// another drop for exactly the same device has already replaced the first.
func TestDropCancelDuringChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		dir := t.TempDir()
		drop := func(name string) command {
			return command{Op: "send", Target: "A", Kind: "files", StartedAtMs: time.Now().UnixMilli(),
				Paths: []string{qaFile(t, filepath.Join(dir, name), "fixture")}}
		}
		a.send(drop("first"))
		id := out.next(t, "waiting")["id"].(string)
		gate := make(chan struct{})
		a.queueDrop(drop("slow"), func(req *command, ctx context.Context) {
			req.captureSelection(ctx)
			<-gate
		})
		synctest.Wait()
		a.cancelWait(id)
		out.next(t, "waiting")
		out.next(t, "status")
		a.send(drop("fresh"))
		fresh := out.next(t, "waiting")["id"].(string)
		close(gate)
		synctest.Wait()
		if len(out) != 0 || a.waiting == nil || a.waiting.id != fresh || len(a.waiting.req.Paths) != 1 || filepath.Base(a.waiting.req.Paths[0]) != "fresh" {
			t.Fatal("cancelled append leaked into the replacement wait")
		}
		a.cancelWait(fresh)
	})
}

func TestDropSlowPreflightDeadline(t *testing.T) {
	for _, delay := range []time.Duration{4 * time.Second, 14 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, out := testEngine(t)
				file := qaFile(t, filepath.Join(t.TempDir(), "one"), "fixture")
				start := time.Now().Add(-2 * time.Second)
				req := command{Op: "send", Target: "A", Kind: "files", Paths: []string{file}, StartedAtMs: start.UnixMilli()}
				gate := make(chan struct{})
				a.queueDrop(req, func(req *command, ctx context.Context) {
					<-gate
					req.captureSelection(ctx)
				})
				synctest.Wait()
				if len(out) != 0 || a.waiting != nil || a.sending {
					t.Fatal("preflight exposed an unapproved selection")
				}
				<-time.After(delay)
				synctest.Wait()
				if delay >= 13*time.Second && (a.checking != nil || len(out) != 2) {
					t.Fatal("timeout blocked on filesystem")
				}
				close(gate)
				synctest.Wait()
				if delay < 13*time.Second {
					if w := out.next(t, "waiting"); w["deadlineMs"] != float64(start.Add(15*time.Second).UnixMilli()) || w["target"] != "A" {
						t.Fatal("preflight reset the wait window or changed target")
					}
					<-time.After(13*time.Second - delay)
					synctest.Wait()
					if out.next(t, "waiting")["id"] != "" {
						t.Fatal("wait not cleared")
					}
				}
				if out.next(t, "transfer")["phase"] != "failed" || out.next(t, "error")["message"] != waitTimeout || len(out) != 0 || a.waiting != nil || a.sending {
					t.Fatal("missing timeout or late delivery")
				}
			})
		})
	}
}

func TestDropInvalidatedDuringChecks(t *testing.T) {
	for _, change := range []string{"pair", "network", "hide", "remove", "exit"} {
		t.Run(change, func(t *testing.T) {
			q := qaSetup(t)
			a := q.a
			ctx, stop := context.WithCancel(a.ctx)
			defer stop()
			a.ctx = ctx
			q.online()
			q.out.next(t, "devices")
			if change == "remove" { // Only offline devices can be forgotten.
				a.updatePeers(nil)
				q.out.next(t, "devices")
			}
			if change == "network" {
				a.netState.ctx, a.netState.cancel = context.WithCancel(ctx)
			}
			file := qaFile(t, filepath.Join(t.TempDir(), "file"), "fixture")
			req := command{Op: "send", Target: q.p.DeviceID, Kind: "files", Paths: []string{file}, StartedAtMs: time.Now().UnixMilli()}
			ready := make(chan context.Context, 1)
			gate := make(chan struct{})
			a.queueDrop(req, func(req *command, ctx context.Context) {
				req.captureSelection(ctx)
				ready <- ctx
				select {
				case <-gate:
				case <-time.After(3 * time.Second):
					t.Error("command reader blocked on preflight")
				}
			})
			var check context.Context
			select {
			case check = <-ready:
			case <-time.After(3 * time.Second):
				t.Fatal("preflight did not start")
			}
			var err error
			switch change {
			case "pair":
				err = a.configure(command{Op: "pair", URI: "airclip://pair?target_id=PC&token=other"})
			case "network":
				a.networkChanged()
				a.netState.cancel()
			case "hide", "remove":
				err = a.deviceCommand(command{Op: change, ID: req.Target})
			case "exit":
				stop()
			}
			cancelled := check.Err() != nil
			close(gate)
			a.workers.Wait()
			if err != nil || !cancelled || a.checking != nil || a.waiting != nil || a.sending {
				t.Fatalf("preflight survived invalidation: %v", err)
			}
			for len(q.out) > 0 {
				switch (<-q.out)["event"] {
				case "transfer", "waiting":
					t.Fatal("stale selection published")
				}
			}
			if len(q.bodies) != 0 {
				t.Fatal("late upload")
			}
		})
	}
}
