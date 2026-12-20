package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// The receiver saves item seven but loses the HTTP response. Until an
// exact receipt arrives Windows cannot know whether that item was saved.
func TestDev19Accounting(t *testing.T) {
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprintf("gap=%t", gap), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			f := newSendFixture(t, true)
			cfg, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			var files []string
			var bodies, digests [10]string
			for i := range bodies {
				bodies[i] = fmt.Sprintf("item-%d", i)
				digests[i] = fmt.Sprintf("%x", sha256.Sum256([]byte(bodies[i])))
				path := filepath.Join(root, bodies[i]+".bin")
				if err := os.WriteFile(path, []byte(bodies[i]), 0600); err != nil {
					t.Fatal(err)
				}
				files = append(files, path)
			}
			var saved [10]atomic.Int32
			var batch, seventhGap atomic.Value
			var proof, allowTail atomic.Bool
			var queries atomic.Int32
			gapVersion := 0
			if gap {
				gapVersion = 1
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h := r.Header
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					fmt.Fprintf(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1,"gap_version":%d}`, gapVersion)
					return
				case "/api/v1/lan/control":
					fmt.Fprintf(w, `{"task":%q,"state":"running","control_version":1}`, h.Get("X-AirClip-Task"))
					return
				}
				i, err := strconv.Atoi(h.Get(protocol.HeaderBatchIndex))
				id := h.Get(protocol.HeaderBatchID)
				if i == 0 && batch.Load() == nil {
					batch.Store(id)
				}
				if err != nil || i < 0 || i >= 10 || id == "" || id != batch.Load() || h.Get(protocol.HeaderBatchTotal) != "10" || h.Get(protocol.HeaderFromID) != cfg.DeviceID || h.Get(protocol.HeaderToID) != "phone" || h.Get("X-AirClip-SHA256") != digests[i] || h.Get(protocol.HeaderSize) != "6" {
					t.Error("wrong manifest, target or digest")
					cancel()
					return
				}
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/lan/push":
					if saved[i].Load() != 0 || i >= 7 && !allowTail.Load() {
						t.Errorf("duplicate or unauthorized POST for item %d", i+1)
						cancel()
						return
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != bodies[i] || saved[i].Add(1) != 1 {
						t.Error("invalid body or duplicate save")
						cancel()
						return
					}
					if i == 6 {
						seventhGap.Store(h.Get("X-AirClip-Gap-Id"))
						panic(http.ErrAbortHandler)
					}
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
				case "GET /api/v1/lan/receipt":
					if i != 6 || r.ContentLength != 0 || h.Get(protocol.HeaderFilename) != "" {
						t.Error("unexpected receipt query")
						cancel()
						return
					}
					queries.Add(1)
					if !proof.Load() {
						io.WriteString(w, `{"ok":true,"state":"unknown"}`)
						return
					}
					extra := ""
					if gap {
						extra = fmt.Sprintf(`,"gap_id":%q`, seventhGap.Load())
					}
					fmt.Fprintf(w, `{"ok":true,"state":"delivered","from_id":%q,"to_id":"phone","batch_id":%q,"batch_index":6,"batch_total":10,"bytes":6,"sha256":%q%s}`, cfg.DeviceID, id, digests[6], extra)
				default:
					t.Error("unexpected transport operation")
					cancel()
				}
			}))
			defer srv.Close()
			q := f.queue()
			q.local = func() []protocol.DeviceInfo {
				return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}}
			}
			q.ledger = openDeliveryShelf(root, cfg, nil)
			_, err = q.send(ctx, cfg, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Time{})
			if !errors.Is(err, errInterrupted) || queries.Load() == 0 {
				t.Fatalf("initial delivery: %v, receipt queries=%d", err, queries.Load())
			}
			id := batch.Load().(string)
			check := func(wantDelivered, wantPending, wantUnsent int) {
				t.Helper()
				q.ledger = openDeliveryShelf(root, cfg, nil)
				d := q.ledger.index[id]
				if len(q.ledger.index) != 1 || len(d.Items) != 10 || d.Scope.Peer != "phone" || d.RequireGap != gap {
					t.Fatal("lost original batch or capability")
				}
				counts := make(map[string]int)
				var copies int32
				for i, it := range d.Items {
					counts[it.State]++
					copies += saved[i].Load()
					want, count := savedItem, int32(1)
					if i == 6 && wantPending == 1 {
						want = pendingItem
					} else if i >= 7 && wantUnsent == 3 {
						want, count = unsentItem, 0
					}
					if it.State != want || it.Identity.Digest != digests[i] || saved[i].Load() != count {
						t.Fatalf("item %d state=%s saves=%d", i+1, it.State, saved[i].Load())
					}
				}
				cards := q.deliveries()
				if len(cards) != 1 || cards[0].CanCheck != (wantPending > 0) || cards[0].CanResume != (wantUnsent > 0 && !(gap && wantPending > 0)) || f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
					t.Fatal("incorrect actions or public fallback")
				}
				t.Logf("reopened: confirmed=%d pending=%d unsent=%d receiver copies=%d public=0", counts[savedItem], counts[pendingItem], counts[unsentItem], copies)
				if counts[savedItem] != wantDelivered || counts[pendingItem] != wantPending || counts[unsentItem] != wantUnsent {
					t.Fatal("wrong delivery counts")
				}
			}
			done := make(chan string, 1)
			q.notify = func(_, msg string) { done <- msg }
			action := func(name string) {
				t.Helper()
				before := queries.Load()
				if err := q.deliveryAction(ctx, id, name); err != nil {
					t.Fatal(err)
				}
				select {
				case msg := <-done:
					if name == "checkLAN" && queries.Load() != before+1 {
						t.Fatal("expected one query for item seven only")
					}
					if !proof.Load() && !strings.Contains(msg, "待确认") {
						t.Fatal("missing unresolved item warning", msg)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			check(6, 1, 3)
			action("checkLAN")
			check(6, 1, 3)
			if gap {
				if !errors.Is(q.deliveryAction(ctx, id, "continueLAN"), errDraftUnavailable) {
					t.Fatal("skipped unconfirmed predecessor")
				}
				proof.Store(true)
				action("checkLAN")
				check(7, 0, 3)
			}
			allowTail.Store(true)
			action("continueLAN")
			if !gap {
				check(9, 1, 0)
				proof.Store(true)
				action("checkLAN")
			}
			check(10, 0, 0)
			if !errors.Is(q.deliveryAction(ctx, id, "continueLAN"), errDraftUnavailable) {
				t.Fatal("accepted duplicate continue")
			}
		})
	}
}
