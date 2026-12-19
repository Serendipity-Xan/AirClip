package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestWindowsExitWaiting(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	dir := t.TempDir()
	c := f.store.Network()
	q.drafts = openDraftShelf(dir, c)
	done := beginSend(t, q, nil, time.Minute)
	key := offerForTest(t, q, "")
	closed := make(chan struct{}, 1)
	h := desktopHandler(t.Context(), &desktop{sends: q}, f.store, dir, dir, nil, nil, nil, nil, nil, nil, func() { closed <- struct{}{} }, nil, nil, nil)
	if busy, err := h(command{Action: "exitStatus"}); err != nil || busy != true {
		t.Fatal("missing exit warning")
	}
	if _, err := h(command{Action: "quit"}); !errors.Is(err, errExitBusy) || q.waiting() == nil {
		t.Fatal("stale idle confirmation interrupted transfer")
	}
	q.drafts = openDraftShelf(sampleSelection(t)[0], c)
	if _, err := h(command{Action: "quit", Flag: true}); !errors.Is(err, errDraftDisk) || q.waiting() == nil {
		t.Fatal("exited without saving")
	}
	q.drafts = openDraftShelf(dir, c)
	if _, err := h(command{Action: "quit", Flag: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("exit not issued")
	}
	awaitOutcome(t, done, context.Canceled)
	if q.decide(key, true) == nil || q.prepareExit(true) == nil {
		t.Fatal("late choice or double exit")
	}
	fresh := openDraftShelf(dir, c)
	cards := fresh.cards(c)
	if len(cards) != 1 {
		t.Fatal("wrong number of drafts")
	}
	w, err := fresh.restore(cards[0].ID, c)
	if err != nil || w.content.Text != "sample" || w.peer != "phone" {
		t.Fatal("lost original capture")
	}
	if _, err = q.dispatch(t.Context(), w); !errors.Is(err, errExiting) || f.auth.Load()+f.pushes.Load() != 0 {
		t.Fatal("replayed while exiting")
	}
}

func TestWindowsExitInFlight(t *testing.T) {
	f := newSendFixture(t, true)
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
	if err != nil {
		t.Fatal(err)
	}
	q := f.queue()
	dir := t.TempDir()
	q.ledger = openDeliveryShelf(dir, c, nil)
	q.drafts = openDraftShelf(t.TempDir(), c)
	var pushes, stops atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1,"gap_version":1}`)
		case "/api/v1/lan/push":
			pushes.Add(1)
			io.Copy(io.Discard, r.Body)
			if err := q.prepareExit(true); err != nil {
				t.Error(err)
			}
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("POST not stopped")
			}
		case "/api/v1/lan/control":
			if r.Header.Get("X-AirClip-State") == "cancelled" {
				stops.Add(1)
			}
			w.WriteHeader(404)
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	q.local = func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}}
	}
	files := append(sampleSelection(t), sampleSelection(t)...)
	_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(5*time.Second))
	if err == nil || pushes.Load() != 1 || stops.Load() != 0 || len(q.draftsList()) != 0 {
		t.Fatalf("unexpected dispatch: %v %d %d", err, pushes.Load(), stops.Load())
	}
	fresh := f.queue()
	fresh.ledger = openDeliveryShelf(dir, c, nil)
	cards := fresh.deliveries()
	if len(cards) != 1 || !cards[0].CanCheck || cards[0].HasPartial || !strings.Contains(cards[0].Hold, "已暂停") {
		t.Fatal("missing pause evidence")
	}
	d := fresh.ledger.index[cards[0].ID]
	if d.BatchCancelled || d.Items[0].State != pendingItem || d.Items[1].State != unsentItem || d.Items[0].ExitBytes != 6 {
		t.Fatal("lost progress or false receipt")
	}
	if err := q.deliveryAction(t.Context(), d.ID, "continueLAN"); err == nil {
		t.Fatal("late continue")
	}
}

func TestWindowsExitReceiveOnly(t *testing.T) {
	q := newSendFixture(t, true).queue()
	task := transfer.Begin(t.Name(), 0, 1, "file", "test", 1, false)
	defer task.Finish(true)
	if !q.exitStatus() || !errors.Is(q.prepareExit(false), errExitBusy) || task.State() != transfer.Running {
		t.Fatal("receive-only not protected")
	}
	task.Finish(true)
	if err := q.prepareExit(false); err != nil {
		t.Fatal(err)
	}
}
