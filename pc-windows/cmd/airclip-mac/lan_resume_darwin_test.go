package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

type lanReview struct {
	a                               *engine
	out                             events
	req                             command
	inits, puts, completes, lookups atomic.Int32
}

// Forward pinned HTTPS to a real receiver with an isolated receipt ledger.
func newLANReview(t *testing.T, modify func(*http.Response) error) *lanReview {
	t.Helper()
	a, out := testEngine(t)
	b, _ := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) { c.SendLANOnly = true; c.ServerURL = "" }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token; c.DisableClipboardWrite = true }); err != nil {
		t.Fatal(err)
	}
	peer, client := listen(t, b)
	if err := b.server.EnableLANReceipts(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	origin := &url.URL{Scheme: "https", Host: peer.LANAddrs[0]}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport, proxy.ModifyResponse = client.Transport, modify
	path := qaFile(t, filepath.Join(t.TempDir(), "sample.bin"), "sample")
	if err := os.Truncate(path, sender.LANMultipartThreshold+1); err != nil {
		t.Fatal(err)
	}
	q := &lanReview{a: a, out: out, req: command{Op: "send", Kind: "files", Target: peer.DeviceID, Paths: []string{path}}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/lan/multipart/init":
			q.inits.Add(1)
		case r.Method == http.MethodPut:
			q.puts.Add(1)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			q.completes.Add(1)
		case r.URL.Path == "/api/v1/lan/receipt":
			q.lookups.Add(1)
		case r.URL.Path == "/api/v1/lan/push":
			t.Error("unexpected fallback")
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	peer.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
	peer.LANAddrs = []string{srv.Listener.Addr().String()}
	a.updatePeers([]protocol.DeviceInfo{peer})
	out.next(t, "devices")
	return q
}

func (q *lanReview) checkpoint(t *testing.T) event {
	t.Helper()
	q.a.send(q.req)
	run := waitForEvent(t, q.out, func(e event) bool { return e["phase"] == "running" })
	if run["lanResume"] == nil || waitForEvent(t, q.out, func(e event) bool { return e["event"] == "checkpointLAN" })["id"] != run["id"] {
		t.Fatal("missing checkpoint for live task")
	}
	return run
}

func (q *lanReview) finish(t *testing.T, id string) (event, string) {
	t.Helper()
	done := make(chan struct{})
	go func() { q.a.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("send did not settle")
	}
	var end event
	var notice string
	for len(q.out) > 0 {
		e := <-q.out
		switch e["event"] {
		case "transfer":
			if e["phase"] != "running" && e["phase"] != "paused" {
				if end != nil || e["id"] != id {
					t.Fatal("duplicate or unrelated terminal")
				}
				end = e
			}
		case "error", "status":
			notice = e["message"].(string)
		case "retried", "retryRejected", "checkpointLAN":
			t.Fatal("unexpected extra event", e["event"])
		}
	}
	t.Logf("init=%d PUT=%d complete=%d receipt=%d phase=%v key=%t unconfirmed=%v", q.inits.Load(), q.puts.Load(), q.completes.Load(), q.lookups.Load(), end["phase"], end["lanResume"] != nil, end["unconfirmed"])
	return end, notice
}

func TestLANVerifyCancelAfterDelivery(t *testing.T) {
	lookup, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	q := newLANReview(t, func(resp *http.Response) error {
		path := resp.Request.URL.Path
		switch {
		case strings.HasSuffix(path, "/complete"):
			if resp.StatusCode != http.StatusOK {
				t.Error("real commit failed", resp.StatusCode)
			}
			resp.Body.Close()
			resp.StatusCode, resp.Body, resp.ContentLength = http.StatusBadGateway, http.NoBody, 0
			resp.Header.Del("Content-Length")
		case path == "/api/v1/lan/receipt" && held.CompareAndSwap(false, true):
			close(lookup)
			select {
			case <-release:
			case <-time.After(6 * time.Second):
				t.Error("receipt not released")
			}
		}
		return nil
	})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	run := q.checkpoint(t)
	id := run["id"].(string)
	q.a.reply(command{Op: "checkpointLAN", ID: id, Saved: true})
	lost, _ := q.finish(t, id)
	if lost["phase"] != "failed" || lost["unconfirmed"] != true || lost["lanResume"] != run["lanResume"] || q.inits.Load() != 1 || q.puts.Load() != 3 || q.completes.Load() != 1 || q.lookups.Load() != 0 {
		t.Fatal("lost completion must keep the checkpoint")
	}
	q.req.LANResume = lost["lanResume"].(string)
	for i, phase := range []string{"failed", "success"} {
		q.req.ID = transferID()
		q.a.send(q.req)
		live := waitForEvent(t, q.out, func(e event) bool { return e["phase"] == "running" })
		if live["lanResume"] != q.req.LANResume || q.out.next(t, "retried")["id"] != q.req.ID {
			t.Fatal("wrong replacement")
		}
		id = live["id"].(string)
		if i == 0 {
			select {
			case <-lookup:
			case <-time.After(4 * time.Second):
				t.Fatal("no receipt query")
			}
			q.a.control(command{Op: "cancel", ID: id})
			unblock()
		}
		end, notice := q.finish(t, id)
		if q.inits.Load() != 1 || q.puts.Load() != 3 || q.completes.Load() != 1 || q.lookups.Load() != int32(i+1) {
			t.Fatal("verification replayed upload or missed lookup")
		}
		if end["phase"] != phase {
			t.Errorf("want %s, got %v", phase, end["phase"])
		}
		if i == 0 && (end["lanResume"] != q.req.LANResume || end["unconfirmed"] != true || end["path"] != q.req.Paths[0] || end["message"] != lanResumeNote || notice != lanResumeNote) {
			t.Error("cancel lost delivery uncertainty or offered ordinary retry")
		}
		if i == 1 && (end["lanResume"] != nil || end["unconfirmed"] != nil) {
			t.Fatal("confirmed delivery still pending")
		}
	}
}
