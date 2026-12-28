//go:build windows || darwin

package lan

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func activeFirst(endpoint string) *http.Request {
	r := cancelBatchReq(endpoint, "0")
	r.Header.Set(gapHeader, strings.Repeat("a", 32))
	return r
}

func activeKey(index int) string {
	return transfer.Key(receiptReq("receipt", "").Header.Get(protocol.HeaderBatchID), index)
}

func activeCancel(index int) *http.Request {
	r := cancelGapReq("", transfer.Cancelled, false)
	r.Header.Set("X-AirClip-Task", activeKey(index))
	r.Header.Set("X-AirClip-Cancel-Batch", "1")
	return r
}

func activeStatus(mux http.Handler, r *http.Request) int {
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w.Code
}

func assertActiveProof(t *testing.T, mux http.Handler, index, state, flag string) {
	t.Helper()
	q := cancelBatchReq("receipt", index)
	got := receiptCall(t, mux, q, 200)
	if got["state"] != state || got[flag] != true || got["gap_id"] != nil || got["transfer_id"] != nil ||
		got["from_id"] != "phone" || got["to_id"] != "desk" || got["batch_id"] != q.Header.Get(protocol.HeaderBatchID) ||
		got["batch_index"] != float64(index[0]-'0') || got["batch_total"] != float64(3) || got["bytes"] != float64(3) ||
		got["sha256"] != q.Header.Get(digestHeader) || got["gap_cancelled"] == got["gap_cancel_unconfirmed"] {
		t.Fatalf("expected exact %s/%s, got state=%v cancelled=%v unconfirmed=%v gap=%v", state, flag, got["state"], got["gap_cancelled"], got["gap_cancel_unconfirmed"], got["gap_id"] != nil)
	}
}

func TestReceiptActiveCancelPUT(t *testing.T) {
	for _, mode := range []string{"local", "remote", "disk-failure", "remote-disk-failure", "admission"} {
		t.Run(mode, func(t *testing.T) {
			c := config.Config{Token: "synthetic-group", DeviceID: "desk", ReceiptEpoch: 8}
			get := func() config.Config { return c }
			root, ledger := t.TempDir(), t.TempDir()
			mux := newReceiptMux(t, get, receiptFixture(root), ledger)
			init := activeFirst("multipart/init")
			id := receiptCall(t, mux, init, 200)["transfer_id"].(string)
			if mode == "admission" {
				for _, legacy := range []bool{true, false} {
					next := cancelBatchReq("push", "1")
					if legacy {
						next.Header.Del(receiptHeader)
						next.Header.Del(digestHeader)
						next.Header.Del(protocol.HeaderToID)
					}
					if code := receiptCall(t, mux, next, 409)["code"]; code != "GAP_CONFLICT" {
						t.Fatal(code)
					}
				}
				return
			}
			if strings.HasSuffix(mode, "disk-failure") {
				m, err := protocol.ParseTransferMetaFromHeaders(init.Header, protocol.ModeLAN)
				if err != nil {
					t.Fatal(err)
				}
				book := receiptBook{dir: ledger}
				path := book.cancelPath(c, m)
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "remote-disk-failure" {
					if code := receiptCall(t, mux, activeCancel(0), 500)["code"]; code != "CANCEL_UNCONFIRMED" {
						t.Fatal(code)
					}
				} else if err := transfer.Apply([]string{activeKey(0)}, transfer.Cancelled, true); err == nil {
					t.Fatal("reported success after failed durable cancel")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				assertActiveProof(t, mux, "0", "unknown", "gap_cancel_unconfirmed")
				if code := receiptCall(t, mux, cancelBatchReq("push", "1"), 500)["code"]; code != "CANCEL_UNCONFIRMED" {
					t.Fatal(code)
				}
				return
			}
			entered, release := make(chan struct{}), make(chan struct{})
			put := receiptReq("multipart/"+id+"/0", "abc")
			put.Body = &delayedChunk{put.Body, entered, release}
			done := make(chan int, 1)
			go func() { done <- activeStatus(mux, put) }()
			select {
			case <-entered:
			case code := <-done:
				t.Fatalf("PUT exited early: %d", code)
			}
			if mode == "remote" {
				if code := activeStatus(mux, activeCancel(0)); code != 200 {
					t.Errorf("remote cancel: %d", code)
				}
			} else if err := transfer.Apply([]string{activeKey(0)}, transfer.Cancelled, true); err != nil {
				t.Error(err)
			}
			close(release)
			if code := <-done; code != 409 && code != 404 {
				t.Fatalf("stale PUT: %d", code)
			}
			if activeStatus(mux, receiptReq("multipart/"+id+"/complete", "")) == 200 {
				t.Fatal("cancelled commit")
			}
			resume := resumeReq(id)
			resume.Header.Set(protocol.HeaderBatchTotal, "3")
			if activeStatus(mux, resume) == 200 {
				t.Fatal("cancelled resume")
			}
			assertActiveProof(t, mux, "0", "unknown", "gap_cancelled")
			mux = newReceiptMux(t, get, receiptFixture(root), ledger)
			assertActiveProof(t, mux, "0", "unknown", "gap_cancelled")
			wrong := cancelBatchReq("receipt", "0")
			wrong.Header.Set(digestHeader, strings.Repeat("a", 64))
			receiptCall(t, mux, wrong, 409)
			if got := receiptCall(t, mux, cancelBatchReq("receipt", "1"), 200); got["state"] != "unknown" || got["gap_cancelled"] != nil {
				t.Fatal("proof without claim")
			}
			if code := receiptCall(t, mux, cancelBatchReq("push", "1"), 409)["code"]; code != "BATCH_CANCELLED" {
				t.Fatal(code)
			}
			if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
				t.Fatal("unexpected publication")
			}
		})
	}
}

type activeHistory struct {
	receiptFixture
	ended []protocol.TransferMeta
}

func (s *activeHistory) EndLANReceiptBatch(m protocol.TransferMeta) { s.ended = append(s.ended, m) }

func TestReceiptActiveCancelLast(t *testing.T) {
	get := func() config.Config { return config.Config{Token: "synthetic-group", DeviceID: "desk"} }
	root, ledger := t.TempDir(), t.TempDir()
	sink := &activeHistory{receiptFixture: receiptFixture(root)}
	mux := newReceiptMux(t, get, sink, ledger)
	first := activeFirst("push")
	receiptCall(t, mux, first, 200)
	prev := first.Header.Get(gapHeader)
	receiptCall(t, mux, cancelGapReq(prev, transfer.Running, false), 200)
	middle := cancelBatchReq("push", "1")
	middle.Header.Set(previousHeader, prev)
	next := strings.Repeat("b", 32)
	middle.Header.Set(gapHeader, next)
	receiptCall(t, mux, middle, 200)
	receiptCall(t, mux, cancelGapReq(next, transfer.Running, false), 200)
	last := cancelBatchReq("multipart/init", "2")
	last.Header.Set(previousHeader, next) // no successor header on the final file
	receiptCall(t, mux, last, 200)
	if activeStatus(mux, activeCancel(1)) != 404 || activeStatus(mux, cancelGapReq(next, transfer.Cancelled, true)) != 404 {
		t.Fatal("stale control applied to new owner")
	}
	if got := receiptCall(t, mux, cancelBatchReq("receipt", "2"), 200); got["state"] != "partial" {
		t.Fatal("last session no longer resumable")
	}
	if activeStatus(mux, activeCancel(2)) != 200 {
		t.Fatal("could not cancel final active file")
	}
	assertActiveProof(t, mux, "0", "delivered", "gap_cancelled")
	assertActiveProof(t, mux, "1", "delivered", "gap_cancelled")
	assertActiveProof(t, mux, "2", "unknown", "gap_cancelled")
	if len(sink.ended) != 1 || sink.ended[0].BatchIndex != 1 || sink.ended[0].TransferID == "" {
		t.Fatal("previously published items left on clipboard timer")
	}
}

func TestReceiptActiveCancelScope(t *testing.T) {
	for _, mode := range []string{"local-single", "remote-single", "unnegotiated", "revoked", "new-epoch", "wrong-peer", "malformed", "unversioned", "pause", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			c := config.Config{Token: "synthetic-group", DeviceID: "desk"}
			get := func() config.Config { return c }
			root, ledger := t.TempDir(), t.TempDir()
			mux := newReceiptMux(t, get, receiptFixture(root), ledger)
			init := activeFirst("multipart/init")
			if mode == "unnegotiated" {
				init.Header.Del(gapHeader)
			}
			receiptCall(t, mux, init, 200)
			control := activeCancel(0)
			status := 0
			switch mode {
			case "local-single", "unnegotiated", "pause":
				state := transfer.Cancelled
				if mode == "pause" {
					state = transfer.Paused
				}
				if err := transfer.Apply([]string{activeKey(0)}, state, mode != "local-single"); err != nil {
					t.Fatal(err)
				}
			case "remote-single":
				control.Header.Del("X-AirClip-Cancel-Batch")
				status = 200
			case "unversioned":
				control.Header.Del("X-AirClip-Control-Version")
				status = 409
			case "wrong-peer":
				control.Header.Set(protocol.HeaderFromID, "other")
				status = 404
			case "malformed":
				control.Header.Add("X-AirClip-Cancel-Batch", "1")
				status = 400
			case "revoked", "new-epoch":
				if mode == "revoked" {
					c.HiddenDeviceIDs = []string{"phone"}
				} else {
					c.ReceiptEpoch++
				}
				if err := transfer.Apply([]string{activeKey(0)}, transfer.Cancelled, true); err == nil {
					t.Fatal("stale local cancellation accepted")
				}
				status = 409
			}
			if status != 0 {
				if got := activeStatus(mux, control); got != status {
					t.Fatalf("control: got %d, expected %d", got, status)
				}
			}
			c.HiddenDeviceIDs = nil
			c.ReceiptEpoch = 0
			reopened := newReceiptMux(t, get, receiptFixture(root), ledger)
			if got := receiptCall(t, reopened, cancelBatchReq("receipt", "0"), 200); got["state"] != "unknown" || got["gap_cancelled"] != nil || got["gap_cancel_unconfirmed"] != nil {
				t.Fatal("non-batch action persisted cancellation")
			}
			want := 409 // pending predecessor, no restart proof
			if mode == "unnegotiated" {
				want = 200
			}
			receiptCall(t, reopened, cancelBatchReq("push", "1"), want)
		})
	}
}

// Interrupt at the sink's final permission check or right after publication,
// before the receiving handler can replace pending with delivered.
type activeSink struct {
	receiptFixture
	after  bool
	cancel func()
}

func (s activeSink) IngestLANReceiptFile(m protocol.TransferMeta, path string, _ int64, _ [32]byte, check func() error) error {
	if !s.after {
		s.cancel()
	}
	if err := check(); err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(string(s.receiptFixture), m.Filename)); err != nil {
		return err
	}
	if s.after {
		s.cancel()
	}
	return nil
}

func TestReceiptActiveCancelPublish(t *testing.T) {
	for _, mode := range []string{"push", "multipart"} {
		for _, state := range []string{"unknown", "delivered"} {
			t.Run(mode+"/"+state, func(t *testing.T) {
				get := func() config.Config { return config.Config{Token: "synthetic-group", DeviceID: "desk"} }
				root, ledger := t.TempDir(), t.TempDir()
				sink := activeSink{receiptFixture(root), state == "delivered", func() {
					if err := transfer.Apply([]string{activeKey(0)}, transfer.Cancelled, true); err != nil {
						t.Error(err)
					}
				}}
				mux := newReceiptMux(t, get, sink, ledger)
				r := activeFirst("push")
				if mode == "multipart" {
					id := receiptCall(t, mux, activeFirst("multipart/init"), 200)["transfer_id"].(string)
					receiptCall(t, mux, receiptReq("multipart/"+id+"/0", "abc"), 200)
					r = receiptReq("multipart/"+id+"/complete", "")
				}
				if success := activeStatus(mux, r) == 200; success != sink.after {
					t.Fatalf("publication success=%v", success)
				}
				assertActiveProof(t, mux, "0", state, "gap_cancelled")
				mux = newReceiptMux(t, get, sink, ledger)
				assertActiveProof(t, mux, "0", state, "gap_cancelled")
				if code := receiptCall(t, mux, cancelBatchReq("push", "1"), 409)["code"]; code != "BATCH_CANCELLED" {
					t.Fatal(code)
				}
				data, err := os.ReadFile(filepath.Join(root, "item0.bin"))
				if sink.after && (err != nil || string(data) != "abc") || !sink.after && !os.IsNotExist(err) {
					t.Fatal("wrong publication result")
				}
			})
		}
	}
}
