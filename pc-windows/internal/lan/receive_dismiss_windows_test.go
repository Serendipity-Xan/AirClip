package lan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev23PendingCardsSurviveOnlyUntilRemoved(t *testing.T) {
	get := func() config.Config { return summaryConfig() }
	ledger, dir := t.TempDir(), t.TempDir()
	s, mux := newReceiptServerMux(t, get, uncertainSink{receiptFixture(dir)}, ledger)
	for i := 1; i <= 2; i++ {
		req := receiptReq("push", "abc")
		req.Header.Set(protocol.HeaderBatchID, fmt.Sprintf("b_%032x", i))
		req.Header.Set(protocol.HeaderFilename, fmt.Sprintf("%d.bin", i))
		receiptCall(t, mux, req, 500)
	}
	cards := s.ReceiveCards()
	if len(cards) != 2 {
		t.Fatal(cards)
	}
	for _, r := range cards {
		if r.Total != 1 || r.Saved != 0 || r.Pending != 1 || len(r.Revision) != 32 {
			t.Fatal(r)
		}
	}
	if err := s.DismissReceiveCards(cards[:1], true); err != nil {
		t.Fatal(err)
	}
	s, _ = newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if !slices.Equal(s.ReceiveCards(), cards[1:]) {
		t.Fatal("wrong batch after restart")
	}
	if err := s.DismissReceiveCards(cards[:1], true); !errors.Is(err, errReceiveChanged) {
		t.Fatal("stale click accepted")
	}
	if err := s.DismissReceiveCards(cards[1:], false); err != nil {
		t.Fatal(err)
	}
	s, mux = newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if len(s.ReceiveSummaries()) != 0 {
		t.Fatal("cleared rows returned")
	}
	for i := 1; i <= 2; i++ {
		id := fmt.Sprintf("b_%032x", i)
		req := receiptReq("receipt", "")
		req.Header.Set(protocol.HeaderBatchID, id)
		if receiptCall(t, mux, req, 200)["state"] != "unknown" {
			t.Fatal("receipt changed")
		}
		replay := receiptReq("push", "abc")
		replay.Header.Set(protocol.HeaderBatchID, id)
		receiptCall(t, mux, replay, 409)
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.bin", i)))
		if err != nil || string(data) != "abc" {
			t.Fatal("received file lost", err)
		}
	}
}

func TestDev23ClearAllCardsBeyondPage(t *testing.T) {
	c := summaryConfig()
	get := func() config.Config { return c }
	ledger, dir := t.TempDir(), t.TempDir()
	s, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	for i := 1; i <= 25; i++ {
		req := cancelBatchReq("push", "0")
		req.Header.Set(protocol.HeaderBatchID, fmt.Sprintf("b_%032x", i))
		req.Header.Set(protocol.HeaderFilename, fmt.Sprintf("%d.bin", i))
		receiptCall(t, mux, req, 200)
	}
	cards := s.ReceiveCards()
	if len(cards) != 25 || len(s.ReceiveSummaries()) != 20 {
		t.Fatal("batch count")
	}
	if err := s.DismissReceiveCards(cards[:20], false); err == nil {
		t.Fatal("accepted partial review")
	}
	c.HiddenDeviceIDs = []string{"phone"}
	if err := s.DismissReceiveCards(cards, false); err == nil {
		t.Fatal("scope changed")
	}
	c = summaryConfig()
	if err := s.DismissReceiveCards(cards, false); err != nil {
		t.Fatal(err)
	}
	s, _ = newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if len(s.ReceiveCards()) != 0 {
		t.Fatal("second page remained")
	}
}

func TestDev23CardWriteFailureAndNewProgress(t *testing.T) {
	get := func() config.Config { return summaryConfig() }
	ledger, dir := t.TempDir(), t.TempDir()
	s, mux := newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	receiptCall(t, mux, cancelBatchReq("push", "0"), 200)
	cards := s.ReceiveCards()
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	index := filepath.Join(ledger, receiveIndexName)
	f, err := os.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = s.DismissReceiveCards(cards, true); !errors.Is(err, errReceiveIndex) || !slices.Equal(s.ReceiveCards(), cards) {
		t.Fatal("unexpected success on locked index", err)
	}
	f.Close()
	if err = s.DismissReceiveCards(cards, true); err != nil {
		t.Fatal(err)
	}
	s, mux = newReceiptServerMux(t, get, receiptFixture(dir), ledger)
	if receiptCall(t, mux, cancelBatchReq("receipt", "0"), 200)["state"] != "delivered" {
		t.Fatal("lost confirmation")
	}
	next := cancelBatchReq("push", "1")
	next.Header.Set(protocol.HeaderFilename, "second.bin")
	receiptCall(t, mux, next, 200)
	singleSummary(t, s, ReceiveSummary{Total: 3, Saved: 2})
	if err = s.DismissReceiveCards(cards, true); err == nil {
		t.Fatal("removed new progress with stale click")
	}
	if err = s.DismissReceiveCards(cards, false); err == nil {
		t.Fatal("cleared changed batch")
	}
}
