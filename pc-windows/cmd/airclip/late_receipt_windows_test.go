package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// Reproduce the receiver's publication window: the session is detached,
// complete loses its response and the first GET has no durable receipt yet.
func TestWindowsLANResumeLateReceipt(t *testing.T) {
	for _, mode := range []string{"confirmed", "wrong-item", "partial", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newSendFixture(t, true)
			c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var rotations, commits, checks atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proof := map[string]any{"ok": true, "state": "partial", "from_id": c.DeviceID, "to_id": "phone", "batch_id": r.Header.Get(protocol.HeaderBatchID), "batch_index": 0, "batch_total": 1, "bytes": 6, "sha256": r.Header.Get("X-AirClip-SHA256"), "chunk_size": 262144, "chunk_count": 1, "received": "01", "transfer_id": "old"}
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1}`)
					return
				case "/api/v1/lan/control":
					w.WriteHeader(404)
					return
				case "/api/v1/lan/receipt":
					if r.Method != "GET" || r.ContentLength != 0 {
						t.Error("receipt lookup sent a body")
					}
					if commits.Load() > 0 {
						if checks.Add(1) == 1 {
							io.WriteString(w, `{"ok":true,"state":"unknown"}`)
							if mode == "cancel" {
								cancel()
							}
							return
						}
						if mode != "partial" {
							proof["state"] = "delivered"
						}
						if mode == "wrong-item" {
							proof["batch_index"] = 1
						}
					}
				case "/api/v1/lan/multipart/old/resume":
					rotations.Add(1)
					proof["transfer_id"] = "new"
				case "/api/v1/lan/multipart/new/complete":
					commits.Add(1)
					panic(http.ErrAbortHandler)
				default:
					t.Error("unexpected body replay or route")
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(proof)
			}))
			defer server.Close()
			p := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(server.Certificate().Raw), LANAddrs: []string{server.Listener.Addr().String()}}
			q := f.queue()
			q.local = func() []protocol.DeviceInfo { return []protocol.DeviceInfo{p} }
			dir := t.TempDir()
			q.ledger = openDeliveryShelf(dir, c, nil)
			paths := sampleSelection(t)
			info, err := clipboard.ApproveFiles(paths)
			if err != nil {
				t.Fatal(err)
			}
			d, err := prepareDelivery(&sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: info}, p)
			if err != nil {
				t.Fatal(err)
			}
			d.Items[0].State = pendingItem
			if err = q.ledger.write(d); err != nil {
				t.Fatal(err)
			}
			q.ledger.busy[d.ID] = true
			bytes := int64(6)
			q.ledger.partialHint(d.ID, 0, &bytes)
			err = q.reconcile(ctx, c, q.ledger.index[d.ID], true)
			want := int32(2)
			if mode == "cancel" {
				want = 1
			}
			if checks.Load() != want || rotations.Load() != 1 || commits.Load() != 1 || f.pushes.Load() != 0 || f.auth.Load() != 0 {
				t.Fatalf("unexpected requests: get=%d rotate=%d complete=%d err=%v", checks.Load(), rotations.Load(), commits.Load(), err)
			}
			saved := openDeliveryShelf(dir, c, nil).index[d.ID].Items[0].State
			if mode == "confirmed" {
				if err != nil || saved != savedItem {
					t.Fatalf("late proof not saved: %v", err)
				}
			} else if err == nil || saved != pendingItem {
				t.Fatalf("false success: %s", saved)
			}
			if mode == "partial" && !q.ledger.index[d.ID].hasPartial() {
				t.Fatal("lost partial evidence")
			}
		})
	}
}

func TestWindowsLANResumeReceiptBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	unexpected := func() (bool, *sender.LANPartial, bool, error) {
		t.Fatal("request beyond remaining budget")
		return true, nil, false, nil
	}
	if ok, p, stop, err := awaitResumeReceipt(ctx, unexpected); ok || p != nil || stop || err != nil {
		t.Fatal("short budget changed unknown state")
	}
	cancel()
	if _, _, _, err := awaitResumeReceipt(ctx, unexpected); !errors.Is(err, context.Canceled) {
		t.Fatal("did not honor cancellation")
	}
}
