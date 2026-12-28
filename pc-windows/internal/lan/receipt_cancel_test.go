//go:build windows || darwin

package lan

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func cancelBatchReq(endpoint string, index string) *http.Request {
	body := ""
	if endpoint == "push" {
		body = "abc"
	}
	r := receiptReq(endpoint, body)
	r.Header.Set(protocol.HeaderBatchTotal, "3")
	r.Header.Set(protocol.HeaderBatchIndex, index)
	r.Header.Set(protocol.HeaderFilename, "item"+index+".bin")
	if endpoint == "receipt" {
		r.Header.Del(protocol.HeaderFilename)
	}
	return r
}

func cancelGapReq(id, state string, end bool) *http.Request {
	r := receiptReq("control", "")
	h := r.Header
	h.Set("X-AirClip-Control-Version", "1")
	h.Set("X-AirClip-Side", "send")
	h.Set("X-AirClip-Task", "gap:"+id)
	h.Set("X-AirClip-State", state)
	if end {
		h.Set(endHeader, "1")
	}
	return r
}

func TestReceiptBatchCancellationRestart(t *testing.T) {
	for _, mode := range []string{"local", "remote", "running-end", "expired", "unauthenticated", "wrong-peer", "bare-cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := config.Config{DeviceID: "desk", Token: "synthetic-group", ReceiptEpoch: 19, GroupGeneration: 23}
				get := func() config.Config { return c }
				root, ledger := t.TempDir(), t.TempDir()
				mux := newReceiptMux(t, get, receiptFixture(root), ledger)
				id := strings.Repeat("9", 32)
				first := cancelBatchReq("push", "0")
				first.Header.Set(gapHeader, id)
				receiptCall(t, mux, first, 200)
				assertControl := func(r *http.Request, want int) {
					t.Helper()
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, r)
					if w.Code != want {
						t.Fatalf("control: got %d, want %d: %s", w.Code, want, w.Body)
					}
				}
				cancelled := mode == "local" || mode == "remote"
				switch mode {
				case "local":
					if err := transfer.Apply([]string{"gap:" + id}, transfer.Cancelled, true); err != nil {
						t.Fatal(err)
					}
				case "remote":
					if proof := receiptCall(t, mux, cancelGapReq(id, transfer.Cancelled, true), 200); proof["state"] != transfer.Cancelled {
						t.Fatal(proof)
					}
				case "running-end":
					assertControl(cancelGapReq(id, transfer.Running, true), 200)
				case "unauthenticated":
					r := cancelGapReq(id, transfer.Cancelled, true)
					r.Header.Del("Authorization")
					assertControl(r, 401)
				case "wrong-peer":
					r := cancelGapReq(id, transfer.Cancelled, true)
					r.Header.Set(protocol.HeaderFromID, "phone-other")
					assertControl(r, 404)
				case "bare-cancel":
					assertControl(cancelGapReq(id, transfer.Cancelled, false), 400)
				}
				time.Sleep(gapLifetime + 2*time.Second)
				synctest.Wait()
				if mode == "expired" {
					assertControl(cancelGapReq(id, transfer.Cancelled, true), 404)
				}
				if cancelled {
					if proof := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200); proof["gap_cancelled"] != true || proof["gap_id"] != nil {
						t.Fatal(proof)
					}
				}
				c.GroupGeneration = 0 // a new process; same durable epoch
				mux = newReceiptMux(t, get, receiptFixture(root), ledger)
				proof := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)
				if proof["state"] != "delivered" || proof["gap_id"] != nil || (proof["gap_cancelled"] == true) != cancelled {
					t.Fatal(proof)
				}
				if !cancelled {
					receiptCall(t, mux, cancelBatchReq("push", "1"), 409)
					receiptCall(t, mux, restartNext("push", "1", restartProof(t, mux, "0")), 200)
					return
				}
				for _, endpoint := range []string{"push", "multipart/init"} {
					for _, total := range []string{"3", "4", ""} {
						for _, legacy := range []bool{false, true} {
							if !legacy && total == "" { // negotiated receipts require explicit total
								continue
							}
							r := cancelBatchReq(endpoint, "1")
							if total == "" {
								r.Header.Del(protocol.HeaderBatchTotal)
								r.Header.Del(protocol.HeaderBatchIndex)
							} else {
								r.Header.Set(protocol.HeaderBatchTotal, total)
							}
							if legacy {
								r.Header.Del(receiptHeader)
								r.Header.Del(digestHeader)
								r.Header.Del(protocol.HeaderToID)
							}
							if got := receiptCall(t, mux, r, 409)["code"]; got != "BATCH_CANCELLED" {
								t.Fatal(got)
							}
						}
					}
				}
				wrongTotal := cancelBatchReq("receipt", "0")
				wrongTotal.Header.Set(protocol.HeaderBatchTotal, "4")
				if receiptCall(t, mux, wrongTotal, 409)["gap_cancelled"] != nil {
					t.Fatal("cancellation disclosed without an exact receipt")
				}
				if files, err := os.ReadDir(root); err != nil || len(files) != 1 {
					t.Fatalf("cancel modified published files: %v %v", files, err)
				}
				if contents, err := os.ReadFile(filepath.Join(root, "item0.bin")); err != nil || string(contents) != "abc" {
					t.Fatalf("cancel changed delivered bytes: %q %v", contents, err)
				}
				other := cancelBatchReq("push", "1")
				other.Header.Set(protocol.HeaderFromID, "phone-other")
				other.Header.Set(protocol.HeaderFilename, "other-peer.bin")
				receiptCall(t, mux, other, 200)
				c.ReceiptEpoch++
				receiptCall(t, mux, cancelBatchReq("push", "1"), 200)
			})
		})
	}
}

func TestReceiptBatchCancellationDiskFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config.Config{DeviceID: "desk", Token: "synthetic-group"}
		root, ledger := t.TempDir(), t.TempDir()
		mux := newReceiptMux(t, func() config.Config { return c }, receiptFixture(root), ledger)
		id := strings.Repeat("7", 32)
		first := cancelBatchReq("push", "0")
		first.Header.Set(gapHeader, id)
		receiptCall(t, mux, first, 200)
		meta, err := protocol.ParseTransferMetaFromHeaders(first.Header, protocol.ModeLAN)
		if err != nil {
			t.Fatal(err)
		}
		book := receiptBook{dir: ledger}
		path := book.cancelPath(c, meta)
		if err := os.Mkdir(path, 0700); err != nil { // cannot replace a directory with the marker
			t.Fatal(err)
		}
		if err := transfer.Apply([]string{"gap:" + id}, transfer.Cancelled, true); err == nil {
			t.Fatal("local cancel falsely acknowledged persistence")
		}
		if proof := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200); proof["state"] != "delivered" || proof["gap_cancelled"] != nil || proof["gap_cancel_unconfirmed"] != true {
			t.Fatal(proof)
		}
		if got := receiptCall(t, mux, cancelGapReq(id, transfer.Cancelled, true), 500)["code"]; got != "CANCEL_UNCONFIRMED" {
			t.Fatal(got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if got := receiptCall(t, mux, cancelBatchReq("push", "1"), 500)["code"]; got != "CANCEL_UNCONFIRMED" {
			t.Fatal(got)
		}
		if err := transfer.Apply([]string{"gap:" + id}, transfer.Cancelled, true); err != nil {
			t.Fatal(err)
		}
		if got := receiptCall(t, mux, cancelBatchReq("push", "1"), 409)["code"]; got != "BATCH_CANCELLED" {
			t.Fatal(got)
		}
	})
}

func TestReceiptBatchCancellationDoesNotOwnActiveFile(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		c := config.Config{DeviceID: "desk", Token: "synthetic-group"}
		mux := newReceiptMux(t, func() config.Config { return c }, receiptFixture(t.TempDir()), t.TempDir())
		ongoing := cancelBatchReq("multipart/init", "1")
		if legacy {
			ongoing.Header.Del(receiptHeader)
			ongoing.Header.Del(digestHeader)
			ongoing.Header.Del(protocol.HeaderToID)
		}
		receiptCall(t, mux, ongoing, 200)
		id := strings.Repeat("8", 32)
		first := cancelBatchReq("push", "0")
		first.Header.Set(gapHeader, id)
		receiptCall(t, mux, first, 200)
		proof := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)
		if proof["state"] != "delivered" || proof["gap_id"] != nil {
			t.Fatal(proof)
		}
		receiptCall(t, mux, cancelGapReq(id, transfer.Cancelled, true), 404)
		last := cancelBatchReq("push", "2")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, last)
		var response protocol.LANPushResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Bytes != 3 {
			t.Fatal(w.Code, w.Body)
		}
	}
}
