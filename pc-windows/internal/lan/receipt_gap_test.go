//go:build windows || darwin

package lan

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestReceiptGap(t *testing.T) {
	for _, mode := range []string{"continue", "end", "timeout", "cancel", "revoke", "remove"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := config.Config{DeviceID: "desk", Token: "synthetic-group"}
				mux := newReceiptMux(t, func() config.Config { return c }, receiptFixture(t.TempDir()), t.TempDir())
				if receiptCall(t, mux, receiptReq("ping", ""), 200)["gap_version"] != float64(1) {
					t.Fatal("missing capability")
				}
				id := strings.Repeat("e", 32)
				key := "gap:" + id
				first := receiptReq("push", "abc")
				first.Header.Set(protocol.HeaderBatchTotal, "2")
				first.Header.Set(gapHeader, id)
				receiptCall(t, mux, first, 200)
				query := receiptReq("receipt", "")
				query.Header.Set(protocol.HeaderBatchTotal, "2")
				if proof := receiptCall(t, mux, query, 200); proof["gap_id"] != id || proof["gap_cancelled"] != false {
					t.Fatal("missing exact successor")
				}
				next := receiptReq("push", "abc")
				next.Header.Set(protocol.HeaderBatchTotal, "2")
				next.Header.Set(protocol.HeaderBatchIndex, "1")
				next.Header.Set(protocol.HeaderFilename, "next.bin")
				receiptCall(t, mux, next, 409)
				next.Header.Set(previousHeader, id)
				receiptCall(t, mux, next, 409) // no live handshake yet
				poll := func(resume string, end bool, status int) map[string]any {
					r := receiptReq("control", "")
					h := r.Header
					h.Set("X-AirClip-Control-Version", "1")
					h.Set("X-AirClip-Side", "send")
					h.Set("X-AirClip-Task", key)
					h.Set("X-AirClip-State", "running")
					if resume != "" {
						h.Set("X-AirClip-Resume-Id", resume)
					}
					if end {
						h.Set(endHeader, "1")
					}
					if status != 200 {
						w := httptest.NewRecorder()
						mux.ServeHTTP(w, r)
						if w.Code != status {
							t.Fatal(w.Code, status)
						}
						return nil
					}
					return receiptCall(t, mux, r, status)
				}
				change := func(state string) { transfer.Apply([]string{key}, state, true) }
				change(transfer.Paused)
				nonce := poll("", false, 200)["pause_id"].(string)
				if poll("", false, 200)["state"] != "paused" {
					t.Fatal("ordinary heartbeat resumed")
				}
				receiptCall(t, mux, next, 409)
				time.Sleep(2 * time.Second)
				// Drain the timer at this exact synthetic instant before later
				// mutating the test config (the real store returns snapshots).
				synctest.Wait()
				change(transfer.Running)
				if poll("", false, 200)["state"] != "paused" {
					t.Fatal("queued offline continue")
				}
				switch mode {
				case "continue":
					change(transfer.Paused)
					newer := poll(nonce, false, 200)["pause_id"].(string)
					if newer == nonce || poll(newer, false, 200)["state"] != "running" {
						t.Fatal("wrong pause scope")
					}
					receiptCall(t, mux, next, 200)
					poll("", true, 404)
					return
				case "end":
					poll("", true, 200)
					poll("", true, 404)
				case "timeout":
					time.Sleep(121 * time.Second)
					poll("", false, 404)
				case "cancel":
					change(transfer.Cancelled)
					if proof := receiptCall(t, mux, query, 200); proof["gap_cancelled"] != true {
						t.Fatal("cancelled successor advertised as live")
					}
					if poll(nonce, false, 200)["state"] != "cancelled" {
						t.Fatal("cancel reversed")
					}
				case "revoke":
					c.ReceiptEpoch++
					poll("", false, 409)
				case "remove":
					c.WindowsPeers = map[string]config.PeerState{"phone": {Removed: true, Version: 2}}
					c.MacLANPeerVersions = map[string]uint64{"phone": 2}
					poll("", false, 409)
				}
				receiptCall(t, mux, next, 409)
				time.Sleep(121 * time.Second)
				synctest.Wait()
				for _, v := range transfer.Snapshot() {
					if v.ID == key {
						t.Fatal("leaked waiting task")
					}
				}
			})
		})
	}
}
