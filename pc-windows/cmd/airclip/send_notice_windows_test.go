package main

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

type testNotification struct {
	title, body, key string
	sound            bool
}

func (n testNotification) args() []string { return []string{noticeSwitch, noticeURI + n.key} }
func testNotices(t *testing.T, f *sendFixture) (*windowsSends, *[]testNotification) {
	t.Helper()
	q := f.queue()
	root := filepath.Dir(f.store.Path())
	var got []testNotification
	q.notices = openNoticeHub(root, f.store.Network, openHistory(root), func(title, body string, sound bool, key string) {
		got = append(got, testNotification{title, body, key, sound})
	})
	q.ledger = openDeliveryShelf(filepath.Join(root, "ledger"), f.store.Network(), nil)
	return q, &got
}
func drainNotices(h *sendNoticeHub) {
	for len(h.events) > 0 {
		h.handle(<-h.events)
	}
}
func TestSendNoticeWaitingHandoff(t *testing.T) {
	for _, online := range []bool{false, true} {
		f := newSendFixture(t, online)
		q, got := testNotices(t, f)
		err := setDesktopPreference(q.store, command{Action: "sendNoticeSettings", Value: `{"enabled":true,"start":true,"failure":true,"success":true,"sound":false}`})
		if err != nil {
			t.Fatal(err)
		}
		done := beginSend(t, q, nil, 5*time.Second)
		id := offerForTest(t, q, "")
		drainNotices(q.notices)
		if len(*got) != 0 || f.auth.Load() != 0 || f.pushes.Load() != 0 {
			t.Fatal("premature transfer notification or upload")
		}
		desk := &desktop{active: true}
		route := explicitStorage
		if online {
			route = explicitWAN
		}
		if err = q.chooseRoute(id, route); err != nil {
			t.Fatal(err)
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		drainNotices(q.notices)
		want := "已暂存，等待对方领取"
		if online {
			want = "已送达"
		}
		if len(*got) != 2 || !strings.HasSuffix((*got)[0].title, "正在发送") || !strings.HasSuffix((*got)[1].title, want) || (*got)[1].sound {
			t.Fatalf("wrong result %v", *got)
		}
		for _, n := range *got {
			if strings.Contains(n.title+n.body, "sample") || !noticeKey(n.key) {
				t.Fatal("privacy")
			}
		}
		q.activateNotice(t.Context(), desk, (*got)[0].args())
		batch := takeNotice(t, desk).Batch
		q.activateNotice(t.Context(), desk, (*got)[1].args())
		target := takeNotice(t, desk)
		if batch == "" || len(target.History) != 1 || target.History[0] != batch || f.pushes.Load() != 1 || f.auth.Load() != 1 {
			t.Fatal("not bound to original batch")
		}
		q.notices.history.sent(transfer.View{Batch: batch, Index: 0, Size: 6, Name: "private.bin"})
		root := filepath.Dir(f.store.Path())
		key := (*got)[1].key
		if detail := coldNoticeDetail(root, key); !strings.Contains(detail, want) || strings.Contains(detail, "private.bin") {
			t.Fatal("cold activation")
		}
		q.notices.history.Lock()
		err = q.notices.history.clearLocked(1)
		q.notices.history.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if coldNoticeDetail(root, key) != "" {
			t.Fatal("resurrected deleted batch")
		}
		_, _ = q.store.Update(func(c *config.Config) { c.Token = "different-group" })
		q.activateNotice(t.Context(), desk, (*got)[1].args())
		if desk.takePage() != "" {
			t.Fatal("changed group")
		}
	}
}
func TestSendNoticeReconnectEpochs(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	h := q.notices
	c := f.store.Network()
	a := h.begin(c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: make([]string, 10)}, "", false)
	a.ref.Batch = "exact"
	a.ref.Tracked = true
	for range 5 {
		a.reconnect(6, true)
	}
	a.reconnect(7, true)
	a.reconnect(6, false)
	a.reconnect(6, true)
	a.reconnect(7, false)
	a.reconnect(6, false)
	a.reconnect(6, true)
	d := delivery{ID: "exact", Items: make([]deliveryFile, 10)}
	for i := range d.Items {
		switch {
		case i < 6:
			d.Items[i].State = savedItem
		case i == 6:
			d.Items[i].State = pendingItem
		default:
			d.Items[i].State = unsentItem
		}
	}
	q.ledger.index[d.ID] = d
	a.capture(q.ledger, d.ID)
	a.finish(errors.New(`D:\private\secret.txt`))
	a.finish(nil)
	a.reconnect(7, true)
	drainNotices(h)
	if len(*got) != 3 || !strings.Contains((*got)[2].title, "重连已停止") || !strings.Contains((*got)[2].body, "已送达 6 · 待确认 1 · 未发送 3") {
		t.Fatal(*got)
	}
	for _, n := range *got {
		if !n.sound || strings.Contains(n.title+n.body, "secret") || strings.Contains(n.body, "phone") {
			t.Fatal("privacy or sound")
		}
	}
}
func TestSendNoticeProofAndPrivacy(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	h := q.notices
	c := f.store.Network()
	c.Aliases = map[string]string{"phone": `D:\secret.bin`}
	if noticeDevice(c, "phone") != "对方设备" {
		t.Fatal("unsafe alias")
	}
	for _, tc := range []struct {
		batch                         string
		confirmed, duplicate, missing bool
		want                          string
	}{
		{"no-ack", false, false, false, "待确认"}, {"duplicate", true, true, false, "待确认"}, {"missing", true, false, true, "待确认"}, {"complete", true, false, false, "已送达"},
	} {
		a := h.begin(c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{"secret.bin", "other"}}, "", false)
		for i := 0; i < 2; i++ {
			if i == 1 && tc.missing {
				break
			}
			task := transfer.Begin(tc.batch, i, 2, "secret.bin", "same", 12, true)
			a.attach(task)
			if tc.duplicate {
				a.attach(task)
			}
			task.SetBytes(12)
			task.FinishUpload(transfer.Receipt{Mode: protocol.ModeStream, PeerConfirmed: i == 0 || tc.confirmed})
		}
		drainNotices(h)
		if len(*got) > 0 {
			t.Fatal("premature notification")
		}
		a.finish(nil)
		drainNotices(h)
		if len(*got) != 1 || !strings.Contains((*got)[0].title, tc.want) || strings.Contains((*got)[0].body, "secret") {
			t.Fatal(tc.batch, *got)
		}
		*got = nil
	}
}
func TestSendNoticeDraftAndDisabled(t *testing.T) {
	f := newSendFixture(t, false)
	q, got := testNotices(t, f)
	q.drafts = openDraftShelf(t.TempDir(), q.store.Network())
	// A retained legacy draft still supports read-only notice navigation.
	c := q.store.Network()
	w := &sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}}
	w.notice = q.notices.begin(c, w.peer, w.content, "", false)
	if err := q.drafts.save(w, q.store.Network); err != nil {
		t.Fatal(err)
	}
	w.notice.finish(errDraftSaved)
	drainNotices(q.notices)
	if len(*got) != 1 || !strings.Contains((*got)[0].title, "已保留") {
		t.Fatal(*got)
	}
	desk := &desktop{active: true}
	q.activateNotice(t.Context(), desk, (*got)[0].args())
	target := takeNotice(t, desk)
	if target.DraftID == "" || len(q.draftsList()) != 1 || target.DraftID != q.draftsList()[0].ID || q.waiting() != nil || f.pushes.Load() != 0 {
		t.Fatal("wrong draft")
	}
	_, err := f.store.Update(func(c *config.Config) { c.SetSendNotices(config.SendNoticePreferences{}) })
	if err != nil {
		t.Fatal(err)
	}
	q.noticeError(errors.New("secret"))
	a := q.notices.begin(f.store.Network(), "phone", clipboard.Content{}, "", false)
	a.start(true)
	a.finish(errDraftSaved)
	drainNotices(q.notices)
	if len(*got) != 1 {
		t.Fatal("disabled")
	}
}
func TestSendNoticePipeHandoff(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	desk := &desktop{active: true}
	r := makeNoticeRef(q.store.Network(), "phone", randomNoticeKey())
	r.Batch = "only-this-batch"
	q.notices.handle(noticeEvent{ref: r, scene: noticeDelivered, title: "已送达", kind: "文本", total: 1})
	if len(*got) != 1 {
		t.Fatal("missing notice")
	}
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`\\.\pipe\AirClip.Notice.Test.%d.%d`, os.Getpid(), pipeAttempt.Add(1)))
	ready := make(chan struct{})
	done := make(chan struct{}, 1)
	go serveExplorer(name, ready, func(_ string, args []string) { q.activateNotice(context.Background(), desk, args); done <- struct{}{} })
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("listener unavailable")
	}
	for _, args := range [][]string{{"--send", "test.bin"}, {noticeSwitch, noticeURI + randomNoticeKey()}, (*got)[0].args()} {
		if !forwardToPipe(name, args) {
			t.Fatal("handoff failed")
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("handoff timeout")
		}
		if args[1] != (*got)[0].args()[1] && desk.takePage() != "" {
			t.Fatal("invalid activation")
		}
	}
	target := takeNotice(t, desk)
	if len(target.History) != 1 || target.History[0] != r.Batch || f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("incorrect routing")
	}
}

func TestSendNoticeStoredThenDelivered(t *testing.T) {
	f := newSendFixture(t, false)
	q, got := testNotices(t, f)
	h := q.notices
	r := makeNoticeRef(q.store.Network(), "phone", randomNoticeKey())
	r.Batch = "exact-stored"
	stored := noticeEvent{ref: r, scene: noticeStored, title: "已暂存，等待对方领取", kind: "文本", total: 1}
	h.handle(stored)
	h.handle(stored)
	if len(*got) != 1 || strings.Contains((*got)[0].title, "已送达") {
		t.Fatal("storage is not delivery")
	}
	// Synthetic already-verified event only; there is no server sender-side
	// post-claim proof API today. A pending-list change is not such an event.
	delivered := stored
	delivered.scene = noticeDelivered
	delivered.title = "已送达"
	h.handle(delivered)
	h.handle(delivered)
	h.handle(stored)
	if len(*got) != 2 || !strings.Contains((*got)[1].title, "已送达") {
		t.Fatal("duplicate or missing proof")
	}
}

func TestSendNoticeActivationInput(t *testing.T) {
	k := randomNoticeKey()
	uri := noticeURI + k
	for _, args := range [][]string{{noticeSwitch}, {noticeSwitch, uri + "?send=1"}, {noticeSwitch, uri, "file"}, {"--send", uri}, {"--send", noticeSwitch, "file"}, {uri}, {noticeSwitch, noticeURI + strings.Repeat("A", 32)}, {noticeSwitch, "file"}, {noticeSwitch, uri + "\x00"}} {
		if token, reserved := parseNoticeArgs(args); token != "" || !reserved {
			t.Fatal("unsafe arguments")
		}
	}
	if token, reserved := parseNoticeArgs([]string{noticeSwitch, uri}); !reserved || token != k {
		t.Fatal("valid activation")
	}
	if _, reserved := parseNoticeArgs([]string{"--send", `C:\airclip-notice.txt`}); reserved {
		t.Fatal("ordinary file")
	}
}
func TestSendNoticeCatchUpDedup(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	h := q.notices
	c, err := q.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"same-1", "same-2", "unknown", "deleted", "legacy"} {
		d := delivery{ID: id, NoticeID: randomNoticeKey(), Certificate: "pin", Epoch: c.ReceiptEpoch, Scope: sendDraft{Group: groupKey(c), Server: c.ServerURL, Peer: "phone", Mask: c.Allowed("phone"), PeerVersion: c.WindowsPeerVersion("phone")}, Items: []deliveryFile{{State: savedItem}}}
		if id == "unknown" {
			d.Items[0].State = pendingItem
		}
		if id == "legacy" {
			d.NoticeID = ""
		}
		q.ledger.index[id] = d
		if id != "deleted" {
			h.history.sent(transfer.View{Batch: id, Name: "private", Index: 0, Peer: "same"})
		}
	}
	h.catchUp(q.ledger)
	if len(*got) != 1 || !strings.Contains((*got)[0].body, "2 批") {
		t.Fatal(*got)
	}
	root := filepath.Dir(h.path)
	raw, err := os.ReadFile(h.path)
	if err != nil || strings.Contains(string(raw), "same-1") {
		t.Fatal("unprotected index")
	}
	q.notices = openNoticeHub(root, q.store.Network, h.history, h.show)
	q.notices.catchUp(q.ledger)
	if len(*got) != 1 {
		t.Fatal("duplicate catchup")
	}
	desk := &desktop{active: true}
	q.activateNotice(t.Context(), desk, (*got)[0].args())
	target := takeNotice(t, desk)
	if len(target.History) != 2 || target.History[0] == target.History[1] {
		t.Fatal(target)
	}
	for _, id := range target.History {
		if !strings.HasPrefix(id, "same-") {
			t.Fatal(target)
		}
	}
	q.notices.links[0].Expires = time.Now().Unix()
	q.activateNotice(t.Context(), desk, (*got)[0].args())
	if desk.takePage() != "" {
		t.Fatal("expired")
	}
}
func TestSendNoticeCancellationAndLateProof(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	h := q.notices
	c := f.store.Network()
	d := delivery{NoticeID: randomNoticeKey(), ID: "batch", Scope: sendDraft{Peer: "phone"}, BatchCancelled: true, Items: []deliveryFile{{State: savedItem}, {State: pendingItem}, {State: stoppedItem}}}
	for _, err := range []error{sender.ErrLANCancelUnconfirmed, errStoppedBatch} {
		q.ledger.index[d.ID] = d
		a := h.resume(c, d)
		a.capture(q.ledger, d.ID)
		a.finish(err)
		drainNotices(h)
		d.Items[1].State = savedItem
	}
	if len(*got) != 2 || !strings.Contains((*got)[0].title, "取消未确认") || !strings.Contains((*got)[1].body, "已送达 2") || !strings.Contains((*got)[1].body, "已取消 1") {
		t.Fatal(*got)
	}
}
