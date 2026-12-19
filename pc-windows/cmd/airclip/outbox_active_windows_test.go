package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestWindowsOutboxActiveCancelWriteFailure(t *testing.T) {
	f := newSendFixture(t, true)
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
	if err != nil {
		t.Fatal(err)
	}
	files := append(sampleSelection(t), sampleSelection(t)...)
	info, err := clipboard.ApproveFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	d, err := prepareDelivery(&sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, approved: info}, protocol.DeviceInfo{DeviceID: "phone", LANCertFP: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	d.Items[0].State = pendingItem
	dir := t.TempDir()
	s := openDeliveryShelf(dir, c, nil)
	if err := s.write(d); err != nil {
		t.Fatal(err)
	}
	s.busy[d.ID] = true
	// A regular fixture file cannot accept child files. The old record stays intact.
	s.dir = files[0]
	if !errors.Is(s.cancelBatch(d.ID), errLedger) {
		t.Fatal("reported a durable cancellation")
	}
	s.dir = dir
	if s.mark(d.ID, 1, pendingItem) == nil || s.index[d.ID].Items[0].AllowPartial {
		t.Fatal("a failed stop permitted another dispatch")
	}
	if openDeliveryShelf(dir, c, nil).index[d.ID].BatchCancelled {
		t.Fatal("unexpected write to original ledger")
	}
	// A later exact delivery proof may commit both facts, never undo the stop.
	if err := s.mark(d.ID, 0, savedItem); err != nil {
		t.Fatal(err)
	}
	got := openDeliveryShelf(dir, c, nil).index[d.ID]
	if !got.BatchCancelled || got.Items[0].State != savedItem || got.Items[1].State != stoppedItem {
		t.Fatal("lost stop during reconciliation")
	}
}

// Cancel after the real POST has arrived, but before the response. A UI
// snapshot can name only the active file and still intend the entire batch.
func TestWindowsOutboxActiveCancel(t *testing.T) {
	for _, mode := range []string{"published", "offline", "single", "legacy", "remote"} {
		t.Run(mode, func(t *testing.T) {
			f := newSendFixture(t, true)
			c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
			if err != nil {
				t.Fatal(err)
			}
			var pushes, controls atomic.Int32
			var ready atomic.Bool
			dir := t.TempDir()
			q := f.queue()
			q.ledger = openDeliveryShelf(dir, c, nil)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h := r.Header
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					if mode == "legacy" {
						io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1}`)
						return
					}
					io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1,"gap_version":1}`)
				case "/api/v1/lan/push":
					if pushes.Add(1) != 1 || h.Get(protocol.HeaderBatchIndex) != "0" {
						t.Error("unexpected tail")
						w.WriteHeader(409)
						return
					}
					io.Copy(io.Discard, r.Body)
					id := h.Get(protocol.HeaderBatchID)
					ready.Store(true)
					if mode != "remote" {
						if err := transfer.Apply([]string{transfer.Key(id, 0)}, transfer.Cancelled, mode != "single"); err != nil {
							t.Error(err)
						}
						disk := openDeliveryShelf(dir, c, nil).index[id]
						if len(disk.Items) != 3 || disk.BatchCancelled != (mode != "single") || disk.Items[0].AllowPartial {
							t.Error("cancel not durable before UI action returned")
						}
					}
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
						t.Error("request was not stopped")
					}
				case "/api/v1/lan/control":
					key := h.Get("X-AirClip-Task")
					if strings.HasPrefix(key, "gap:") {
						if mode == "single" && h.Get("X-AirClip-State") == "cancelled" {
							t.Error("item became gap cancel")
						}
						w.WriteHeader(404)
						return
					}
					if h.Get("X-AirClip-State") == "cancelled" {
						controls.Add(1)
						if (h.Get("X-AirClip-Cancel-Batch") == "1") != (mode != "legacy" && mode != "single" && mode != "remote") {
							t.Error("wrong control scope")
						}
					}
					if mode == "offline" {
						w.WriteHeader(503)
						return
					}
					m := map[string]any{"task": key, "state": "running", "control_version": 1}
					if mode == "remote" && ready.Load() {
						m["state"] = "cancelled"
						m["group"] = "7/cancelled"
					}
					json.NewEncoder(w).Encode(m)
				case "/api/v1/lan/receipt":
					if mode != "published" {
						w.WriteHeader(503)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"ok": true, "state": "delivered", "from_id": c.DeviceID, "to_id": "phone", "batch_id": h.Get(protocol.HeaderBatchID), "batch_index": 0, "batch_total": 3, "bytes": 6, "sha256": h.Get("X-AirClip-Sha256")})
				default:
					t.Error("unexpected route")
				}
			}))
			defer srv.Close()
			q.local = func() []protocol.DeviceInfo {
				return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}}
			}
			files := append(append(sampleSelection(t), sampleSelection(t)...), sampleSelection(t)...)
			ctx, end := context.WithTimeout(t.Context(), 6*time.Second)
			defer end()
			_, err = q.send(ctx, c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(4*time.Second))
			if err == nil || errors.Is(err, context.DeadlineExceeded) || pushes.Load() != 1 || (mode != "remote" && controls.Load() != 1) {
				t.Fatalf("pushes=%d controls=%d err=%v", pushes.Load(), controls.Load(), err)
			}
			q.ledger = openDeliveryShelf(dir, c, nil)
			cards := q.deliveries()
			if len(cards) != 1 || cards[0].CanResume || cards[0].CanCheck != (mode != "published") {
				t.Fatal("wrong action after reopening")
			}
			d := q.ledger.index[cards[0].ID]
			if d.RequireGap != (mode != "legacy") || d.BatchCancelled != (mode != "single") || d.Items[0].AllowPartial || (mode == "single" && (d.Items[1].State != unsentItem || d.Items[2].State != unsentItem || !strings.Contains(cards[0].Hold, "请先核对前项"))) || (d.Items[0].State == savedItem) != (mode == "published") || (d.Items[2].State == stoppedItem) != (mode != "single") {
				t.Fatal("wrong durable evidence")
			}
		})
	}
}
