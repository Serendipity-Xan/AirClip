package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Force a report in the gap between cancelling I/O and the worker returning.
// Neither a click nor a tick owns the provisional terminal.
func TestLANPendingReport(t *testing.T) {
	a, out := testEngine(t)
	job := transfer.Begin(transferID(), 0, 1, "sample.bin", "peer", 0, true)
	id := transferID()
	a.track(id, job, "peer", protocol.KindFile, "sample.bin")
	out.phase(t, "running")
	job.Route(protocol.ModeLAN)
	ctx, stop := job.Bind(t.Context())
	defer stop()
	if !job.BeginDelivery() {
		t.Fatal("ordinary LAN not pending")
	}
	a.control(command{Op: "cancel", ID: id})
	a.report(true)
	if ctx.Err() == nil || len(out) != 0 {
		t.Fatal("expected immediate I/O stop without terminal")
	}
	job.SettleDelivery(transfer.Receipt{}, sender.ErrDeliveryUnconfirmed, sender.ErrDeliveryUnconfirmed)
	a.report(false)
	a.report(true)
	if e := out.phase(t, "failed"); e["unconfirmed"] != true || e["lanResume"] != nil || len(out) != 0 {
		t.Fatal("expected one unconfirmed failure")
	}
}

// Use a real inbox, blocking only a probe (no data sent), or the first
// item's successful response. In a mixed batch the large sibling can't even
// start until the cancelled small-file worker returns.
func TestOrdinaryLANSettlement(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		size                                     int64
		before, late, mixed, legacy, noMultipart bool
	}{
		{name: "before-send", size: 6, before: true},
		{name: "late-cancel", size: 6, late: true},
		{name: "empty-post"},
		{name: "at-8MiB", size: 8 << 20},
		{name: "legacy-complete", size: 8<<20 + 1, legacy: true},
		{name: "legacy-push", size: 8<<20 + 1, legacy: true, noMultipart: true},
		{name: "mixed-before-send", size: 6, mixed: true, before: true},
		{name: "mixed-after-save", size: 6, mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, out := testEngine(t)
			b, _ := testEngine(t)
			if _, err := a.store.Update(func(c *config.Config) { c.SendLANOnly = true; c.ServerURL = "" }); err != nil {
				t.Fatal(err)
			}
			if _, err := b.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token; c.DisableClipboardWrite = true }); err != nil {
				t.Fatal(err)
			}
			peer, client := listen(t, b)
			if !tc.legacy {
				if err := b.server.EnableLANReceipts(t.TempDir()); err != nil {
					t.Fatal(err)
				}
			}
			barrier := newReceiptBarrier()
			var pushes, inits, puts, completes atomic.Int32
			proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "https", Host: peer.LANAddrs[0]})
			proxy.Transport = client.Transport
			const root = "/api/v1/lan/"
			proxy.ModifyResponse = func(r *http.Response) error {
				path := r.Request.URL.Path
				commit := path == root+"push" || strings.HasSuffix(path, "/complete")
				if r.StatusCode == 200 && (tc.before && path == root+"ping" || !tc.before && !tc.late && commit && (!tc.mixed || path == root+"push")) {
					barrier.hold(t)
				}
				return nil
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == root+"push":
					pushes.Add(1)
				case r.URL.Path == root+"multipart/init":
					inits.Add(1)
					if tc.noMultipart {
						http.NotFound(w, r)
						return
					}
				case r.Method == http.MethodPut:
					puts.Add(1)
				case strings.HasSuffix(r.URL.Path, "/complete"):
					completes.Add(1)
				case r.URL.Path == root+"receipt":
					t.Error("unexpected verification")
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			defer barrier.unblock()
			peer.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
			peer.LANAddrs = []string{srv.Listener.Addr().String()}
			a.updatePeers([]protocol.DeviceInfo{peer})
			out.next(t, "devices")
			dir := t.TempDir()
			file := func(name string, n int64) string {
				p := qaFile(t, filepath.Join(dir, name), "sample")
				if err := os.Truncate(p, n); err != nil {
					t.Fatal(err)
				}
				return p
			}
			paths := []string{file("sample.bin", tc.size)}
			if tc.mixed {
				paths = append(paths, file("sibling.bin", 8<<20+1))
			}
			a.send(command{Op: "send", Kind: "files", Target: peer.DeviceID, Paths: paths})
			first := waitForEvent(t, out, func(e event) bool { return e["phase"] == "running" })
			id := first["id"].(string)
			if first["lanResume"] != nil || first["path"] != paths[0] {
				t.Fatal("wrong initial task")
			}
			if !tc.late {
				select {
				case <-barrier.reached:
				case <-time.After(5 * time.Second):
					t.Fatal("barrier not reached")
				}
				a.control(command{Op: "cancel", ID: id})
				a.report(true)
				if tc.before {
					// The pre-send probe is shared with the uncancelled sibling.
					barrier.unblock()
				}
			}
			// Keep the valid 200 withheld until the client has settled cancellation.
			a.workers.Wait()
			barrier.unblock()
			a.control(command{Op: "cancel", ID: id})
			a.report(true)
			ends := map[string]event{}
			var notices []event
			for len(out) > 0 {
				e := <-out
				switch e["event"] {
				case "transfer":
					if e["lanResume"] != nil {
						t.Fatal("ordinary send exposed verification")
					}
					if e["phase"] == "running" || e["phase"] == "paused" {
						continue
					}
					p := e["path"].(string)
					if ends[p] != nil || e["target"] != peer.DeviceID || e["cancellable"] != false {
						t.Fatal("duplicate or misdirected terminal")
					}
					ends[p] = e
				case "status", "error":
					notices = append(notices, e)
				case "checkpointLAN", "waiting":
					t.Fatal("unexpected handoff", e["event"])
				}
			}
			end := ends[paths[0]]
			if len(ends) != len(paths) || end["id"] != id || len(notices) != 1 {
				t.Fatalf("terminals=%d notices=%d", len(ends), len(notices))
			}
			msg := notices[0]["message"].(string)
			wantPush, wantInit, wantComplete := int32(1), int32(0), int32(0)
			if tc.mixed || tc.legacy {
				wantInit, wantComplete = 1, 1
			}
			if tc.noMultipart {
				wantComplete = 0
			}
			if tc.before || tc.legacy && !tc.noMultipart {
				wantPush = 0
			}
			if pushes.Load() != wantPush || inits.Load() != wantInit || puts.Load() != 3*wantComplete || completes.Load() != wantComplete {
				t.Fatalf("push=%d init=%d PUT=%d complete=%d", pushes.Load(), inits.Load(), puts.Load(), completes.Load())
			}
			if tc.mixed {
				sibling := ends[paths[1]]
				if sibling["phase"] != "success" || sibling["unconfirmed"] != nil || sibling["batch"] != end["batch"] || sibling["id"] == id {
					t.Fatal("cancel affected sibling")
				}
			}
			switch {
			case tc.before:
				want := "已取消发送"
				if tc.mixed {
					want = "已发送 1 项，取消 1 项"
				}
				if end["phase"] != "cancelled" || end["unconfirmed"] != nil || msg != want {
					t.Fatal("wrong pre-send cancellation", msg)
				}
				paths = paths[1:]
			case tc.late:
				if end["phase"] != "success" || end["unconfirmed"] != nil || !strings.HasPrefix(msg, "已发送至 ") {
					t.Fatal("late cancel lost success", msg)
				}
			default:
				want := sender.ErrDeliveryUnconfirmed.Error()
				if tc.mixed {
					want = "已确认发送 1/2 项，" + want
				}
				if end["phase"] != "failed" || end["unconfirmed"] != true || end["route"] != "lan" || end["message"] != sender.ErrDeliveryUnconfirmed.Error() || notices[0]["event"] != "error" || msg != want {
					t.Fatal("inconsistent uncertainty", msg)
				}
			}
			inbox := b.store.Get().ReceiveDir
			files, err := os.ReadDir(inbox)
			if err != nil || len(files) != len(paths) {
				t.Fatalf("copies=%d want=%d err=%v", len(files), len(paths), err)
			}
			for _, p := range paths {
				got, err := os.ReadFile(filepath.Join(inbox, filepath.Base(p)))
				want, srcErr := os.ReadFile(p)
				if err != nil || srcErr != nil || !bytes.Equal(got, want) {
					t.Fatal("saved content mismatch")
				}
			}
			t.Logf("copies=%d push=%d init=%d PUT=%d complete=%d phase=%v unconfirmed=%t", len(files), pushes.Load(), inits.Load(), puts.Load(), completes.Load(), end["phase"], end["unconfirmed"] == true)
		})
	}
}
