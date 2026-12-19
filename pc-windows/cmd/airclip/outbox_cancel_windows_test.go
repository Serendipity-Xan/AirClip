package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func TestWindowsOutboxVerifiedBatchCancel(t *testing.T) {
	for _, mode := range []string{"saved-with-hole", "pending-proof", "published-unconfirmed", "wrong-proof", "unconfirmed", "network-error", "active", "active-invalid", "active-unconfirmed", "active-offline", "active-downgrade"} {
		t.Run(mode, func(t *testing.T) {
			f := newSendFixture(t, true)
			c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
			if err != nil {
				t.Fatal(err)
			}
			var query, uploads atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					if mode == "active-downgrade" {
						io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1}`)
						return
					}
					io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1,"gap_version":1}`)
				case "/api/v1/lan/receipt":
					query.Add(1)
					h := r.Header
					if mode == "network-error" || mode == "active-offline" {
						w.WriteHeader(503)
						return
					}
					if h.Get(protocol.HeaderBatchIndex) != "0" {
						io.WriteString(w, `{"ok":true,"state":"unknown"}`)
						return
					}
					m := map[string]any{"ok": true, "state": "delivered", "from_id": c.DeviceID, "to_id": "phone", "batch_id": h.Get(protocol.HeaderBatchID), "batch_index": 0, "batch_total": 3, "bytes": 6, "sha256": h.Get("X-AirClip-Sha256"), "gap_cancelled": true}
					if strings.HasPrefix(mode, "active") {
						m["state"] = "unknown"
					}
					if mode == "wrong-proof" || mode == "active-invalid" {
						m["to_id"] = "phone-other"
					}
					if mode == "unconfirmed" || mode == "active-unconfirmed" || mode == "published-unconfirmed" {
						delete(m, "gap_cancelled")
						m["gap_cancel_unconfirmed"] = true
					}
					_ = json.NewEncoder(w).Encode(m)
				default:
					uploads.Add(1)
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			p := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
			q := f.queue()
			q.local = func() []protocol.DeviceInfo { return []protocol.DeviceInfo{p} }
			paths := append(append(sampleSelection(t), sampleSelection(t)...), sampleSelection(t)...)
			info, err := clipboard.ApproveFiles(paths)
			if err != nil {
				t.Fatal(err)
			}
			d, err := prepareDelivery(&sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: info}, p)
			if err != nil {
				t.Fatal(err)
			}
			active := strings.HasPrefix(mode, "active")
			d.RequireGap = active
			if mode == "pending-proof" || mode == "published-unconfirmed" || active {
				d.Items[0].State = pendingItem
			} else {
				d.Items[0].State = savedItem
			}
			if !active {
				d.Items[1].State = pendingItem
			}
			dir := t.TempDir()
			q.ledger = openDeliveryShelf(dir, c, nil)
			if err := q.ledger.write(d); err != nil {
				t.Fatal(err)
			}
			q.ledger.busy[d.ID] = true
			err = q.reconcile(t.Context(), c, d, true)
			cancelled := mode == "saved-with-hole" || mode == "pending-proof" || mode == "active"
			if err == nil || errors.Is(err, sender.ErrLANBatchCancelled) != cancelled || (query.Load() == 0) != (mode == "active-downgrade") || uploads.Load() != 0 {
				t.Fatalf("failed to stop before dispatch: cancelled=%v queries=%d uploads=%d error=%v", cancelled, query.Load(), uploads.Load(), err)
			}
			q.ledger = openDeliveryShelf(dir, c, nil)
			current := q.ledger.index[d.ID]
			if active {
				if current.BatchCancelled != cancelled || current.Items[0].State != pendingItem || current.Items[0].AllowPartial == cancelled || (current.Items[1].State == stoppedItem) != cancelled || (current.Items[2].State == stoppedItem) != cancelled {
					t.Fatal("ambiguous active result or cancelled tail changed on reopen")
				}
				return
			}
			if current.BatchCancelled != cancelled || current.Items[0].State != savedItem || current.Items[1].State != pendingItem {
				t.Fatal("changed delivery evidence")
			}
			if cancelled {
				if current.Items[2].State != stoppedItem || current.Items[1].AllowPartial {
					t.Fatal("cancelled tail reopened")
				}
				if !errors.Is(q.deliveryAction(t.Context(), d.ID, "continueLAN"), errDraftUnavailable) {
					t.Fatal("cancelled task offered continue")
				}
			} else if current.Items[2].State != unsentItem {
				t.Fatal("unconfirmed status altered the tail")
			}
		})
	}
}
