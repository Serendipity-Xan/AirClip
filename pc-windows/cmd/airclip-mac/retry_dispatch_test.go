package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func TestFolderRetryDisposition(t *testing.T) {
	for _, route := range []string{protocol.ModeP2P, protocol.ModeOffline, protocol.ModeLAN} {
		t.Run(route, func(t *testing.T) {
			q := qaSetup(t)
			dir := t.TempDir()
			qaFile(t, filepath.Join(dir, "item"), "sample")
			req := command{Op: "send", Kind: "files", ID: "history", Paths: []string{dir}, Target: q.p.DeviceID, RetryFolder: true}
			if route != protocol.ModeLAN {
				// Cancel the session after archiveFolder has opened its output,
				// before either transport can accept the history retry.
				req.captureSelection(q.a.ctx)
				ctx, cancel := context.WithCancel(q.a.ctx)
				defer cancel()
				session := cancelDuringArchive{ctx, cancel, q.a.stage, 1}
				q.a.peerMu.Lock()
				q.a.dispatchSendLocked(session, req, q.p, sender.New(q.a.lanConfig), route)
				q.a.peerMu.Unlock()
				q.a.workers.Wait()
				if ctx.Err() != context.Canceled {
					t.Fatal("did not cancel during ZIP walk")
				}
			} else {
				q.online()
				q.holdRoute.Store(true)
				release := sync.OnceFunc(func() { close(q.routeGate) })
				defer release()
				q.a.send(req)
				run := waitForEvent(t, q.out, func(e event) bool { return e["phase"] == "running" })
				q.a.control(command{Op: "cancel", ID: run["id"].(string)})
				release()
				q.a.workers.Wait()
			}
			var accepted, rejected, tasks int
			for len(q.out) > 0 {
				e := <-q.out
				switch e["event"] {
				case "retried", "retryRejected":
					if e["id"] != req.ID {
						t.Fatal("wrong history ID")
					}
					if e["event"] == "retried" {
						accepted++
					} else {
						rejected++
					}
				case "transfer":
					tasks++
				}
			}
			t.Logf("retried=%d retryRejected=%d", accepted, rejected)
			if route == protocol.ModeLAN {
				if accepted != 1 || rejected != 0 {
					t.Fatal("accepted retry settled incorrectly")
				}
			} else if rejected != 1 || accepted != 0 || tasks != 0 {
				t.Fatal("unaccepted retry did not release old row exactly once")
			}
			if entries, err := os.ReadDir(q.a.stage); err != nil || len(entries) != 0 || q.a.sending || len(q.bodies) != 0 {
				t.Fatal("left ZIP, active send or upload")
			}
		})
	}
}
