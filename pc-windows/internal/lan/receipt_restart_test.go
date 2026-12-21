//go:build windows || darwin

package lan

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const restartWire = "X-AirClip-Restart-After"

func restartNext(endpoint, index, id string) *http.Request {
	r := cancelBatchReq(endpoint, index)
	r.Header.Set(restartWire, id)
	if index != "2" {
		r.Header.Set(gapHeader, strings.Repeat("c", 32))
	}
	return r
}

func restartProof(t *testing.T, mux http.Handler, index string) string {
	t.Helper()
	proof := receiptCall(t, mux, cancelBatchReq("receipt", index), 200)
	id, _ := proof["restart_id"].(string)
	if proof["state"] != "delivered" || !gapID.MatchString(id) || proof["gap_id"] != nil || proof["gap_cancelled"] != nil || proof["gap_cancel_unconfirmed"] != nil {
		t.Fatal("missing unambiguous restart proof")
	}
	return id
}

func TestReceiptRestartStorageFailure(t *testing.T) {
	blocked := t.TempDir() + "/not-a-directory"
	if err := os.WriteFile(blocked, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", blocked} {
		// No usable certificate is needed: storage failure precedes listening.
		s, err := StartReceiptServer(0, nil, nil, nil, dir)
		if err == nil || err.Error() != "LAN receipt storage unavailable" || s != nil {
			t.Fatal("receiver did not fail closed before TLS startup")
		}
	}
}

func TestReceiptRestartExit(t *testing.T) {
	get := func() config.Config { return config.Config{DeviceID: "desk", Token: "synthetic-group"} }
	for _, mode := range []string{"before-publish", "after-publish", "gap", "multipart"} {
		t.Run(mode, func(t *testing.T) {
			root, ledger := t.TempDir(), t.TempDir()
			var s *Server
			var mux http.Handler
			state := "unknown"
			switch mode {
			case "before-publish", "after-publish":
				after := mode == "after-publish"
				sink := activeSink{receiptFixture(root), after, func() { s.PauseForExit() }}
				s, mux = newReceiptServerMux(t, get, sink, ledger)
				want := 409
				if after {
					want = 200
					state = "delivered"
				}
				receiptCall(t, mux, activeFirst("push"), want)
			case "gap":
				s, mux = newReceiptServerMux(t, get, receiptFixture(root), ledger)
				first := activeFirst("push")
				receiptCall(t, mux, first, 200)
				state = "delivered"
				s.PauseForExit()
				if activeStatus(mux, cancelGapReq(first.Header.Get(gapHeader), transfer.Cancelled, true)) != 409 {
					t.Fatal("late gap control")
				}
			case "multipart":
				s, mux = newReceiptServerMux(t, get, receiptFixture(root), ledger)
				id := receiptCall(t, mux, activeFirst("multipart/init"), 200)["transfer_id"].(string)
				receiptCall(t, mux, receiptReq("multipart/"+id+"/0", "abc"), 200)
				s.PauseForExit()
				if activeStatus(mux, activeCancel(0)) != 409 {
					t.Fatal("late active control")
				}
				if err := transfer.Apply([]string{activeKey(0)}, transfer.Cancelled, true); err == nil {
					t.Fatal("accepted stale local cancel")
				}
				receiptCall(t, mux, receiptReq("multipart/"+id+"/complete", ""), 409)
				resume := resumeReq(id)
				resume.Header.Set(protocol.HeaderBatchTotal, "3")
				receiptCall(t, mux, resume, 409)
			}
			s.PauseForExit()
			q := cancelBatchReq("receipt", "0")
			if p := receiptCall(t, mux, q, 200); p["state"] != state || p["gap_id"] != nil || p["restart_id"] != nil || p["gap_cancelled"] != nil {
				t.Fatal("wrong exit state or stale control issued")
			}
			for _, path := range []string{"push", "multipart/init"} {
				newBatch := activeFirst(path)
				newBatch.Header.Set(protocol.HeaderBatchID, "b_"+strings.Repeat("e", 32))
				receiptCall(t, mux, newBatch, 409)
			}
			reopened := newReceiptMux(t, get, receiptFixture(root), ledger)
			if p := receiptCall(t, reopened, q, 200); p["state"] != state || (p["restart_id"] != nil) != (state == "delivered") || p["gap_cancelled"] != nil {
				t.Fatal("incorrect result after exit")
			}
		})
	}
}

func TestReceiptRestartMultipart(t *testing.T) {
	get := func() config.Config { return config.Config{DeviceID: "desk", Token: "synthetic-group"} }
	root, ledger := t.TempDir(), t.TempDir()
	mux := newReceiptMux(t, get, receiptFixture(root), ledger)
	first := activeFirst("push")
	receiptCall(t, mux, first, 200)
	receiptCall(t, mux, cancelGapReq(first.Header.Get(gapHeader), transfer.Running, true), 200)
	proof := restartProof(t, mux, "0")
	done := make(chan int, 2)
	for range 2 {
		go func() { done <- activeStatus(mux, restartNext("multipart/init", "1", proof)) }()
	}
	if a, b := <-done, <-done; min(a, b) != 200 || max(a, b) != 409 {
		t.Fatal("duplicate restart admission", a, b)
	}
	if receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)["restart_id"] != nil {
		t.Fatal("active successor replay")
	}
	partial := receiptCall(t, mux, cancelBatchReq("receipt", "1"), 200)
	id := partial["transfer_id"].(string)
	reopened := newReceiptMux(t, get, receiptFixture(root), ledger)
	if receiptCall(t, reopened, cancelBatchReq("receipt", "0"), 200)["restart_id"] != nil {
		t.Fatal("pending successor replay")
	}
	receiptCall(t, reopened, restartNext("push", "2", proof), 409)
	resume := resumeReq(id)
	resume.Header = cancelBatchReq("receipt", "1").Header
	rotated := receiptCall(t, mux, resume, 200)["transfer_id"].(string)
	if rotated == id {
		t.Fatal("session not rotated")
	}
	receiptCall(t, mux, receiptReq("multipart/"+rotated+"/0", "abc"), 200)
	receiptCall(t, mux, receiptReq("multipart/"+rotated+"/complete", ""), 200)
	if p := receiptCall(t, mux, cancelBatchReq("receipt", "1"), 200); p["state"] != "delivered" || p["gap_id"] == nil || p["restart_id"] != nil {
		t.Fatal("original handoff missing")
	}
}

func TestReceiptRestartProtected(t *testing.T) {
	for _, mode := range []string{"pending", "delivered", "manual"} {
		t.Run(mode, func(t *testing.T) {
			c := config.Config{DeviceID: "desk", Token: "synthetic-group", GroupGeneration: 6, ReceiptEpoch: 4}
			root, ledger := t.TempDir(), t.TempDir()
			open := func() http.Handler {
				return newReceiptMux(t, func() config.Config { return c }, receiptFixture(root), ledger)
			}
			t.Run("initial", func(t *testing.T) {
				mux := newReceiptMux(t, func() config.Config { return c }, receiptFixture(root), ledger)
				if mode == "pending" {
					receiptCall(t, mux, activeFirst("multipart/init"), 200)
					return
				}
				receiptCall(t, mux, activeFirst("push"), 200)
				if receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)["restart_id"] != nil {
					t.Fatal("live gap exposed restart")
				}
			})
			c.GroupGeneration = 0
			mux := open()
			if mode != "manual" {
				for _, endpoint := range []string{"push", "multipart/init"} {
					for _, legacy := range []bool{false, true} {
						r := cancelBatchReq(endpoint, "1")
						if legacy {
							for _, h := range []string{receiptHeader, digestHeader, protocol.HeaderToID, protocol.HeaderBatchIndex, protocol.HeaderBatchTotal} {
								r.Header.Del(h)
							}
						}
						if code := receiptCall(t, mux, r, 409)["code"]; code != "GAP_CONFLICT" {
							t.Fatal(code)
						}
					}
				}
				if mode == "pending" {
					if p := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200); p["state"] != "unknown" || p["gap_cancelled"] != nil || p["restart_id"] != nil {
						t.Fatal("pending is neither delivered nor cancelled")
					}
				} else {
					restartProof(t, mux, "0")
				}
				newBatch := cancelBatchReq("push", "1")
				newBatch.Header.Set(protocol.HeaderBatchID, "b_"+strings.Repeat("f", 32))
				receiptCall(t, mux, newBatch, 200)
				return
			}
			old := restartProof(t, mux, "0")
			mux = open()
			receiptCall(t, mux, restartNext("push", "1", old), 409)
			id := restartProof(t, mux, "0")
			if id == old {
				t.Fatal("restart proof outlived receiver")
			}
			c.SetRoute("phone", config.Direct, "")
			receiptCall(t, mux, restartNext("push", "1", id), 409)
			c.SetRoute("phone", config.Local, "")
			receiptCall(t, mux, restartNext("push", "1", id), 409)
			id = restartProof(t, mux, "0")
			for _, mutate := range []func(http.Header){
				func(h http.Header) { h.Set(protocol.HeaderBatchTotal, "4") },
				func(h http.Header) { h.Set(protocol.HeaderFromID, "other") },
				func(h http.Header) { h.Set(previousHeader, strings.Repeat("d", 32)) },
				func(h http.Header) { h.Add(restartWire, id) },
				func(h http.Header) { h.Del(gapHeader) },
			} {
				r := restartNext("push", "1", id)
				mutate(r.Header)
				receiptCall(t, mux, r, 409)
			}
			receiptCall(t, mux, restartNext("push", "2", id), 409)
			middle := restartNext("push", "1", id)
			receiptCall(t, mux, middle, 200)
			receiptCall(t, mux, restartNext("push", "1", id), 409)
			receiptCall(t, mux, cancelGapReq(middle.Header.Get(gapHeader), transfer.Running, true), 200)
			if receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)["restart_id"] != nil {
				t.Fatal("already occupied successor")
			}
			last := restartProof(t, mux, "1")
			receiptCall(t, mux, restartNext("push", "2", last), 200)
			if receiptCall(t, mux, cancelBatchReq("receipt", "2"), 200)["restart_id"] != nil {
				t.Fatal("last item has no successor")
			}
			if files, err := os.ReadDir(root); err != nil || len(files) != 3 {
				t.Fatal("incorrect published count")
			}
		})
	}
}
