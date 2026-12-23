package main

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Even a fresh send is uncertain once the upload gate has opened. Hold the
// successful complete response until after the helper processes cancellation.
func TestLANCheckpointCancelAfterCommit(t *testing.T) {
	committed, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	q := newLANReview(t, func(resp *http.Response) error {
		if strings.HasSuffix(resp.Request.URL.Path, "/complete") && resp.StatusCode == http.StatusOK {
			close(committed)
			select {
			case <-release:
			case <-time.After(6 * time.Second):
				t.Error("commit not released")
			}
		}
		return nil
	})
	t.Cleanup(unblock)
	run := q.checkpoint(t)
	id := run["id"].(string)
	q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: true})
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("no commit")
	}
	q.a.control(command{Op: "cancel", ID: id})
	unblock()
	end, notice := q.finish(t, id)
	if q.inits.Load() != 1 || q.puts.Load() != 3 || q.completes.Load() != 1 || end["phase"] != "failed" || end["lanResume"] != run["lanResume"] || end["unconfirmed"] != true || end["message"] != lanResumeNote || notice != lanResumeNote {
		t.Fatal("post-commit cancellation lost proof")
	}
}

func TestLANCheckpointNotSaved(t *testing.T) {
	for _, mode := range []string{"negative", "timeout", "cancel-before-ack"} {
		t.Run(mode, func(t *testing.T) {
			q := newLANReview(t, nil)
			run := q.checkpoint(t)
			id := run["id"].(string)
			start := time.Now()
			want := "failed"
			switch mode {
			case "negative":
				q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: false})
			case "cancel-before-ack":
				want = "cancelled"
				q.a.control(command{Op: "cancel", ID: id})
				q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: true})
			}
			end, notice := q.finish(t, id)
			if mode == "timeout" && time.Since(start) < 9*time.Second {
				t.Error("did not exercise checkpoint deadline")
			}
			q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: true}) // late ACK cannot restart
			if len(q.a.pending) != 0 || q.inits.Load() != 0 || q.puts.Load() != 0 || q.completes.Load() != 0 || q.lookups.Load() != 0 {
				t.Fatal("checkpoint refusal left a pending request or started upload")
			}
			if end["phase"] != want || end["path"] != q.req.Paths[0] || end["target"] != q.req.Target || end["lanResume"] != nil || end["unconfirmed"] != nil {
				t.Error("no upload: expected ordinary retry, not verification")
			}
			if want == "failed" && (end["message"] != errLANCheckpoint.Error() || notice != errLANCheckpoint.Error()) {
				t.Error("checkpoint error must match history and notice")
			}
			if mode == "negative" {
				// After storage recovers an ordinary history retry starts a new batch.
				q.req.ID = transferID()
				next := q.checkpoint(t)
				id = next["id"].(string)
				q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: true})
				sent, _ := q.finish(t, id)
				if next["lanResume"] == run["lanResume"] || sent["phase"] != "success" || q.inits.Load() != 1 || q.puts.Load() != 3 || q.completes.Load() != 1 || q.lookups.Load() != 0 {
					t.Fatal("expected one fresh upload, not a receipt query")
				}
			}
		})
	}
}
