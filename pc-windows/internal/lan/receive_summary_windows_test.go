package lan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func summaryConfig() config.Config {
	return config.Config{Token: "synthetic-group", DeviceID: "desk", ReceiptEpoch: 8, GroupGeneration: 4, Routes: map[string]config.Route{"phone": {Mask: config.Local}}}
}

func singleSummary(t *testing.T, s *Server, want ReceiveSummary) string {
	t.Helper()
	rows := s.ReceiveSummaries()
	if len(rows) != 1 || !regexp.MustCompile(`^[0-9a-f]{8,16}$`).MatchString(rows[0].Key) {
		t.Fatal("missing single opaque summary", len(rows))
	}
	want.Key = rows[0].Key
	if rows[0] != want {
		t.Fatalf("unexpected summary: %+v", rows[0])
	}
	return want.Key
}

func TestReceiveSummariesReopen(t *testing.T) {
	c := summaryConfig()
	get := func() config.Config { return c }
	dir, ledger := t.TempDir(), t.TempDir()
	s, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	first := activeFirst("push")
	receiptCall(t, mux, first, 200)
	if len(s.ReceiveSummaries()) != 0 {
		t.Fatal("active gap listed")
	}
	id := first.Header.Get(gapHeader)
	receiptCall(t, mux, cancelGapReq(id, transfer.Running, false), 200)
	next := cancelBatchReq("multipart/init", "1")
	next.Header.Set(previousHeader, id)
	next.Header.Set(gapHeader, strings.Repeat("e", 32))
	receiptCall(t, mux, next, 200)
	if len(s.ReceiveSummaries()) != 0 {
		t.Fatal("active multipart listed")
	}
	c.GroupGeneration = 0
	reopened, mux2 := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	expected := ReceiveSummary{Total: 3, Saved: 1, Pending: 1}
	key := singleSummary(t, reopened, expected)
	if p := receiptCall(t, mux2, cancelBatchReq("receipt", "1"), 200); p["state"] != "unknown" || p["restart_id"] != nil {
		t.Fatal("summary changed recovery state")
	}
	receiptCall(t, mux2, cancelBatchReq("push", "2"), 409)
	data, err := os.ReadFile(filepath.Join(ledger, receiveIndexName))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{c.Token, c.DeviceID, "phone", first.Header.Get(protocol.HeaderBatchID), first.Header.Get(protocol.HeaderFilename), first.Header.Get(digestHeader), dir, ledger, id} {
		if strings.Contains(string(data), raw) {
			t.Fatal("private metadata stored in index")
		}
	}
	for _, alter := range []func(*config.Config){
		func(c *config.Config) { c.ReceiptEpoch++ },
		func(c *config.Config) { c.DeviceID = "other" },
		func(c *config.Config) { c.Token = "other" },
		func(c *config.Config) { c.HiddenDeviceIDs = []string{"phone"} },
		func(c *config.Config) { c.WindowsPeers = map[string]config.PeerState{"phone": {Removed: true}} },
		func(c *config.Config) { c.WindowsPeers = map[string]config.PeerState{"phone": {Version: 2}} },
		func(c *config.Config) { c.Routes = nil },
		func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Direct} },
		func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local, Conflict: 1} },
	} {
		c = summaryConfig()
		alter(&c)
		if len(reopened.ReceiveSummaries()) != 0 {
			t.Fatal("scope change did not hide summary")
		}
	}
	c = summaryConfig()
	// Remove only the test index: refresh must not scan, reconstruct, or write it.
	if err := os.Remove(filepath.Join(ledger, receiveIndexName)); err != nil {
		t.Fatal(err)
	}
	if key != singleSummary(t, reopened, expected) {
		t.Fatal("unstable key")
	}
	fresh, _ := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if len(fresh.ReceiveSummaries()) != 0 {
		t.Fatal("old receipts were backfilled")
	}
}

func TestReceiveSummariesCancel(t *testing.T) {
	for _, mode := range []string{"gap", "pending", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			c := summaryConfig()
			get := func() config.Config { return c }
			dir, ledger := t.TempDir(), t.TempDir()
			s, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
			want := ReceiveSummary{Total: 3, Cancelled: true}
			if mode == "gap" {
				first := activeFirst("push")
				receiptCall(t, mux, first, 200)
				receiptCall(t, mux, cancelGapReq(first.Header.Get(gapHeader), transfer.Cancelled, true), 200)
				want.Saved = 1
			} else {
				init := activeFirst("multipart/init")
				receiptCall(t, mux, init, 200)
				status := 200
				if mode == "unconfirmed" {
					m, err := protocol.ParseTransferMetaFromHeaders(init.Header, protocol.ModeLAN)
					if err != nil {
						t.Fatal(err)
					}
					b := receiptBook{dir: ledger}
					if err := os.Mkdir(b.cancelPath(c, m), 0700); err != nil {
						t.Fatal(err)
					}
					status = 500
					want.Cancelled = false
					want.Unconfirmed = true
				}
				receiptCall(t, mux, activeCancel(0), status)
				want.Pending = 1
			}
			key := singleSummary(t, s, want)
			reopened, _ := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
			if key != singleSummary(t, reopened, want) {
				t.Fatal("unstable summary after restart")
			}
		})
	}
}

func TestReceiveSummariesBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir, ledger := t.TempDir(), t.TempDir()
		get := func() config.Config { return summaryConfig() }
		s, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
		receiptCall(t, mux, receiptReq("push", "abc"), 200)
		if len(s.ReceiveSummaries()) != 0 {
			t.Fatal("completed batch listed")
		}
		for i := 0; i < receiveBatchLimit+1; i++ {
			r := cancelBatchReq("push", "0")
			r.Header.Set(protocol.HeaderBatchID, fmt.Sprintf("b_%032x", i+1))
			r.Header.Set(protocol.HeaderFilename, fmt.Sprintf("%d.bin", i))
			receiptCall(t, mux, r, 200)
		}
		data, err := os.ReadFile(filepath.Join(ledger, receiveIndexName))
		var records []json.RawMessage
		if err != nil || json.Unmarshal(data, &records) != nil || len(records) > receiveBatchLimit || len(data) > receiveIndexBytes {
			t.Fatal("index bound exceeded")
		}
		reopened, _ := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
		if len(s.ReceiveSummaries()) != 20 || len(reopened.ReceiveSummaries()) != 20 {
			t.Fatal("incorrect view limit")
		}
		time.Sleep(7*24*time.Hour + time.Second)
		if len(s.ReceiveSummaries()) != 0 || len(reopened.ReceiveSummaries()) != 0 {
			t.Fatal("expired evidence listed")
		}
	})
}

func TestReceiveSummariesStorageFailure(t *testing.T) {
	dir, ledger := t.TempDir(), t.TempDir()
	get := func() config.Config { return summaryConfig() }
	if err := os.Mkdir(filepath.Join(ledger, receiveIndexName), 0700); err != nil {
		t.Fatal(err)
	}
	_, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	receiptCall(t, mux, cancelBatchReq("push", "0"), 200)
	reopened, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if len(reopened.ReceiveSummaries()) != 0 {
		t.Fatal("invalid index trusted")
	}
	if p := receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200); p["state"] != "delivered" {
		t.Fatal("view write failure affected actual receipt")
	}
	receiptCall(t, mux, cancelBatchReq("push", "0"), 409)
}
