package main

import (
	"errors"
	"strings"
	"testing"

	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

type feedbackInbox struct {
	cards []lan.ReceiveCard
	err   error
}

func (f *feedbackInbox) ReceiveCards() []lan.ReceiveCard {
	return append([]lan.ReceiveCard(nil), f.cards...)
}
func (f *feedbackInbox) DismissReceiveCards(cards []lan.ReceiveCard, single bool) error {
	if f.err != nil {
		return f.err
	}
	if !single {
		f.cards = nil
		return nil
	}
	for i, card := range f.cards {
		if card == cards[0] {
			f.cards = append(f.cards[:i], f.cards[i+1:]...)
			return nil
		}
	}
	return errors.New("stale")
}

func TestWindowsRecoveryFeedbackSnapshot(t *testing.T) {
	f := newSendFixture(t, true)
	root := t.TempDir()
	inbox := &feedbackInbox{cards: []lan.ReceiveCard{{ReceiveSummary: lan.ReceiveSummary{Key: "012345abcdef", Total: 10, Saved: 6, Pending: 1}}}}
	desk := &desktop{sends: f.queue(), received: inbox}
	h := desktopHandler(t.Context(), desk, f.store, root, root, &journal{}, func() []protocol.DeviceInfo { return nil }, nil, nil, nil, nil, nil, func() bool { return true }, nil, nil)
	for _, show := range []bool{true, false} {
		if !show {
			inbox.cards = nil
		}
		v, err := h(command{Action: "snapshot"})
		if err != nil {
			t.Fatal(err)
		}
		rows, ok := v.(objectMap)["lanReceived"].([]lan.ReceiveCard)
		if !ok || (len(rows) == 1) != show || show && (rows[0].Saved != 6 || rows[0].Pending != 1) {
			t.Fatal("missing or stale receiving summary")
		}
	}
	if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("read-only snapshot triggered a send")
	}
}

func TestDev23DesktopClearReceivedOnly(t *testing.T) {
	f := newSendFixture(t, true)
	root := t.TempDir()
	j := openHistory(root)
	inbox := &feedbackInbox{cards: []lan.ReceiveCard{
		{ReceiveSummary: lan.ReceiveSummary{Key: "08b1d62675d9", Total: 1, Pending: 1}, Revision: "11111111111111111111111111111111"},
		{ReceiveSummary: lan.ReceiveSummary{Key: "d60fa1a79db3", Total: 1, Pending: 1}, Revision: "22222222222222222222222222222222"},
	}}
	handle := desktopHandler(t.Context(), &desktop{received: inbox}, f.store, root, root, j, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	review := func(n int) command {
		t.Helper()
		v, err := handle(command{Action: "review"})
		if err != nil {
			t.Fatal(err)
		}
		r := v.(objectMap)
		if r["received"] != n || r["count"] != 0 {
			t.Fatal(r)
		}
		return command{Action: "clear", Token: r["token"].(string)}
	}
	stale := review(2)
	single := command{Action: "dismissReceived", ID: inbox.cards[0].Key, Value: inbox.cards[1].Revision}
	if _, err := handle(single); err == nil {
		t.Fatal("mismatched card")
	}
	single.Value = inbox.cards[0].Revision
	if _, err := handle(single); err != nil || len(inbox.cards) != 1 {
		t.Fatal(err)
	}
	if _, err := handle(stale); err == nil {
		t.Fatal("old confirmation accepted")
	}
	inbox.err = errors.New("disk")
	if _, err := handle(review(1)); !errors.Is(err, inbox.err) {
		t.Fatal("partial failure hidden", err)
	}
	inbox.err = nil
	if _, err := handle(review(1)); err != nil || len(inbox.cards) != 0 {
		t.Fatal(err)
	}
	review(0)
}

func TestWindowsRecoveryFeedback(t *testing.T) {
	d := delivery{Items: []deliveryFile{{State: pendingItem, AllowPartial: true}, {State: unsentItem}}, RequireGap: true}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errRecoveryIdentity, "证书"}, {errRecoveryCapability, "恢复能力"}, {errRecoveryProof, "上一项"},
		{errRecoverySource, "源文件"}, {sender.ErrLANHandoffMissing, "凭据"}, {errInterrupted, "断点"},
		{errNotAvailable, "同一局域网"}, {sender.ErrLANCancelUnconfirmed, "取消记录"},
		{errors.New("private-file-name"), "逐项结果"},
	} {
		got := recoveryFeedback(d, true, tc.err)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private-file-name") {
			t.Fatal(got)
		}
	}
	n := int64(12)
	d.Items[0].Partial = &n
	s := &deliveryShelf{index: map[string]delivery{"batch": d}, busy: map[string]bool{"batch": true}}
	if s.completeAction("batch", true, errNotAvailable) == "" || s.busy["batch"] || s.index["batch"].hasPartial() || !d.hasPartial() {
		t.Fatal("stale partial or changed snapshot")
	}
	if s.completeAction("batch", true, nil) != "" {
		t.Fatal("stale completion replaced feedback")
	}
	d.BatchCancelled = true
	if !strings.Contains(recoveryFeedback(d, false, nil), "仅可核对") {
		t.Fatal("cancelled pending offered replay")
	}
}
