package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

// The JVM harness terminates the first process after Android saves item 7,
// before its response. Other phases must work with nothing but local disk.
func TestWindowsOutboxInterop(t *testing.T) {
	phase := os.Getenv("AIRCLIP_JVM_OUTBOX_PHASE")
	if phase == "" {
		t.Skip("JVM receipt harness only")
	}
	addr := os.Getenv("AIRCLIP_JVM_OUTBOX_ADDR")
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || !ap.Addr().IsLoopback() {
		t.Fatal("loopback only")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	store, err := config.NewStore(filepath.Join(root, "settings.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	if phase == "send" || phase == "exitSend" || phase == "seedPartial" || phase == "handover" || phase == "batchGap" {
		_, err = store.Update(func(c *config.Config) { c.DeviceID = "desk"; c.Token = "synthetic-receipt-test"; c.ServerURL = "" })
		if err != nil {
			t.Fatal(err)
		}
	}
	c := store.Network()
	q := &windowsSends{store: store, status: func() relay.Status { return relay.Status{} }, local: func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: "phone", Platform: "android", LANCertFP: os.Getenv("AIRCLIP_JVM_OUTBOX_PIN"), LANAddrs: []string{addr}}}
	}}
	q.ledger = openDeliveryShelf(filepath.Join(root, "outbox"), c, nil)
	if phase == "batchGap" {
		testBatchGap(t, q, root, phase)
		return
	}
	if phase == "cancelResume" || phase == "cancelVerify" {
		cards := q.deliveries()
		if len(cards) != 1 || !cards[0].CanCheck && phase == "cancelResume" {
			t.Fatal("missing expected ledger card")
		}
		id := cards[0].ID
		d := q.ledger.index[id]
		if phase == "cancelResume" {
			q.ledger.busy[id] = true
			if err := q.reconcile(t.Context(), c, d, true); !errors.Is(err, sender.ErrLANBatchCancelled) {
				t.Fatalf("expected verified cancellation, got %v", err)
			}
			d = q.ledger.index[id]
		} else if cards[0].CanResume {
			t.Fatal("continued from reopened cancelled batch")
		}
		if !d.BatchCancelled || len(d.Items) != 10 || d.Items[6].State != savedItem {
			t.Fatal("missing durable cancellation or preserved delivery")
		}
		for i, it := range d.Items {
			if i <= 6 && it.State != savedItem || i > 6 && it.State != stoppedItem {
				t.Fatalf("incorrect cancelled ledger state: ordinal %d", i)
			}
		}
		return
	}
	if phase == "handover" {
		next, e := netip.ParseAddrPort(os.Getenv("AIRCLIP_JVM_OUTBOX_NEXT"))
		if e != nil || !next.Addr().IsLoopback() {
			t.Fatal("invalid alternate endpoint")
		}
		var probes atomic.Int32
		q.discover = func(context.Context, config.Config) []protocol.DeviceInfo {
			peers := q.local()
			if probes.Add(1) > 1 {
				peers[0].LANAddrs = []string{next.String()}
			}
			return peers
		}
		ctx, stop := context.WithTimeout(t.Context(), 65*time.Second)
		defer stop()
		res, e := q.send(ctx, c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{filepath.Join(root, "handover.mp4")}}, time.Now().Add(8*time.Second))
		if e != nil || res.Count != 1 || res.Mode != protocol.ModeLAN || probes.Load() < 2 || len(q.deliveries()) != 0 {
			t.Fatalf("handover failed: mode=%s count=%d probes=%d, err=%v", res.Mode, res.Count, probes.Load(), e)
		}
		return
	}
	if phase == "seedPartial" || phase == "recoverPartial" {
		testOutboxPartial(t, q, root, phase)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if phase == "send" || phase == "exitSend" {
		var files []string
		for i := 0; i < 10; i++ {
			path := filepath.Join(root, fmt.Sprintf("fixture%d.bin", i))
			if os.WriteFile(path, []byte(fmt.Sprintf("fixture-%d", i)), 0600) != nil {
				t.Fatal("fixture")
			}
			files = append(files, path)
		}
		var exited chan error
		if phase == "exitSend" {
			exited = make(chan error, 1)
			go func() {
				var command string
				if _, e := fmt.Fscan(os.Stdin, &command); e != nil || command != "pause" {
					exited <- errors.New("exit request missing")
					return
				}
				exited <- q.prepareExit(true)
			}()
		}
		_, err = q.send(ctx, c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(10*time.Second))
		if exited != nil {
			if err == nil || <-exited != nil {
				t.Fatal("did not checkpoint exit")
			}
			cards := q.deliveries()
			if len(cards) != 1 || !cards[0].CanCheck || !strings.Contains(cards[0].Hold, "已暂停") {
				t.Fatal("exit hold missing")
			}
			return
		}
		t.Fatalf("expected interruption, got %v", err)
	}
	cards := q.deliveries()
	if len(cards) != 1 || len(cards[0].Items) != 10 {
		t.Fatal("missing restart card")
	}
	id := cards[0].ID
	d := q.ledger.index[id]
	for i, it := range d.Items {
		want := savedItem
		if i == 6 && (phase == "check" || phase == "exitCheck") {
			want = pendingItem
		}
		if i >= 7 && phase != "verify" {
			want = unsentItem
		}
		if it.State != want {
			t.Fatalf("%s: item %d expected %s, got %s", phase, i, want, it.State)
		}
	}
	if phase == "verify" {
		if d.ExitPaused {
			t.Fatal("stale pause")
		}
		return
	}
	if phase == "exitCheck" && (!d.ExitPaused || d.BatchCancelled || !d.RequireGap) {
		t.Fatal("exit lost or became cancellation")
	}
	q.ledger.busy[id] = true
	if err := q.reconcile(ctx, c, d, phase == "resume"); err != nil {
		t.Fatal(err)
	}
}

// Seed the exact on-disk state before the first PUT. The JVM drives the
// initial non-contiguous uploads, then launches a fresh Windows process.
func testOutboxPartial(t *testing.T, q *windowsSends, root, phase string) {
	const id = "b_44444444444444444444444444444444"
	c := q.store.Network()
	s := q.ledger
	if phase == "seedPartial" {
		paths := []string{filepath.Join(root, "fixture.mp4")}
		info, err := clipboard.ApproveFiles(paths)
		if err != nil {
			t.Fatal(err)
		}
		d, err := prepareDelivery(&sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: info}, q.local()[0])
		if err != nil {
			t.Fatal(err)
		}
		d.ID = id
		if s.write(d) != nil {
			t.Fatal("manifest")
		}
		s.busy[id] = true
		if s.mark(id, 0, pendingItem) != nil {
			t.Fatal("pending")
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	done := make(chan string, 2)
	q.notify = func(_, msg string) { done <- msg }
	for _, action := range []string{"checkLAN", "resumeLAN"} {
		if err := q.deliveryAction(ctx, id, action); err != nil {
			t.Fatal(err)
		}
		select {
		case msg := <-done:
			cards := q.deliveries()
			if len(cards) != 1 {
				t.Fatal("missing card")
			}
			if action == "checkLAN" && (!cards[0].HasPartial || !cards[0].CanResume) {
				t.Fatal(msg)
			}
			if action == "resumeLAN" && (cards[0].CanCheck || cards[0].CanResume || !strings.Contains(cards[0].Items[0], "已送达")) {
				t.Fatal(msg)
			}
		case <-ctx.Done():
			t.Fatal("action timed out")
		}
	}
}

func TestWindowsOutboxUnknown(t *testing.T) {
	f := newSendFixture(t, true)
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay} })
	if err != nil {
		t.Fatal(err)
	}
	var pushes, queries atomic.Int32
	var legacy atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			if legacy.Load() {
				io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
				return
			}
			io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1}`)
		case "/api/v1/lan/receipt":
			queries.Add(1)
			io.WriteString(w, `{"ok":true,"state":"unknown"}`)
		case "/api/v1/lan/push":
			index := r.Header.Get(protocol.HeaderBatchIndex)
			if fmt.Sprint(pushes.Add(1)-1) != index {
				t.Error("replayed body")
			}
			_, _ = io.Copy(io.Discard, r.Body)
			if index == "0" {
				panic(http.ErrAbortHandler)
			}
			io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
		case "/api/v1/lan/control":
		default:
			t.Error("unexpected path")
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	q := f.queue()
	q.ledger = openDeliveryShelf(dir, c, nil)
	q.local = func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: fmt.Sprintf("%x", sha256.Sum256(srv.Certificate().Raw)), LANAddrs: []string{srv.Listener.Addr().String()}}}
	}
	files := append(sampleSelection(t), sampleSelection(t)...)
	_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(4*time.Second))
	if !errors.Is(err, errInterrupted) || pushes.Load() != 1 || queries.Load() != 1 {
		t.Fatalf("unexpected outcome %v pushes=%d queries=%d", err, pushes.Load(), queries.Load())
	}
	q.ledger = openDeliveryShelf(dir, c, nil)
	cards := q.deliveries()
	if len(cards) != 1 || !cards[0].CanResume || !cards[0].CanCheck {
		t.Fatal("missing progress")
	}
	id := cards[0].ID
	q.ledger.busy[id] = true
	d := q.ledger.index[id]
	if os.Remove(files[0]) != nil {
		t.Fatal("cleanup")
	}
	legacy.Store(true)
	if !errors.Is(q.reconcile(t.Context(), c, d, true), errNotAvailable) {
		t.Fatal("legacy downgrade")
	}
	legacy.Store(false)
	if err := os.WriteFile(files[1], []byte("change"), 0600); err != nil {
		t.Fatal(err)
	}
	if q.reconcile(t.Context(), c, d, true) == nil || pushes.Load() != 1 {
		t.Fatal("source change not stopped")
	}
	if os.WriteFile(files[1], []byte("sample"), 0600) != nil {
		t.Fatal("fixture")
	}
	mtime := time.Unix(0, d.Items[1].Identity.Modified)
	if os.Chtimes(files[1], mtime, mtime) != nil {
		t.Fatal("mtime")
	}
	if err := q.reconcile(t.Context(), c, d, true); !errors.Is(err, errInterrupted) {
		t.Fatal(err)
	}
	got := openDeliveryShelf(dir, c, nil).index[id]
	if pushes.Load() != 2 || got.Items[0].State != pendingItem || got.Items[1].State != savedItem || f.pushes.Load() != 0 || f.auth.Load() != 0 {
		t.Fatal("wrong delivery or WAN fallback")
	}
}

func TestWindowsOutboxTransitions(t *testing.T) {
	f := newSendFixture(t, false)
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local} })
	if err != nil {
		t.Fatal(err)
	}
	paths := append(sampleSelection(t), sampleSelection(t)...)
	info, err := clipboard.ApproveFiles(paths)
	if err != nil {
		t.Fatal(err)
	}
	w := &sendSelection{auth: c, peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: info}
	p := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: strings.Repeat("a", 64)}
	d, err := prepareDelivery(w, p)
	if err != nil {
		t.Fatal(err)
	}
	next, err := prepareDelivery(w, p)
	if err != nil || next.ID == d.ID {
		t.Fatal("new intent was merged")
	}
	q := f.queue()
	dir := t.TempDir()
	s := openDeliveryShelf(dir, c, nil)
	q.ledger = s
	if s.write(d) != nil {
		t.Fatal("write")
	}
	s.busy[d.ID] = true
	if s.mark(d.ID, 0, pendingItem) != nil || s.mark(d.ID, 0, pendingItem) == nil || s.mark(d.ID, 1, savedItem) == nil {
		t.Fatal("invalid transition")
	}
	if q.deliveryAction(t.Context(), d.ID, "continueLAN") == nil || q.deliveryAction(t.Context(), d.ID, "removeLAN") == nil {
		t.Fatal("action raced active send")
	}
	progress := int64(3)
	s.partialHint(d.ID, 0, &progress)
	if !s.index[d.ID].hasPartial() {
		t.Fatal("missing live hint")
	}
	if openDeliveryShelf(dir, c, nil).index[d.ID].hasPartial() {
		t.Fatal("durable hint")
	}
	if err = s.cancelBatch(d.ID); err != nil {
		t.Fatal(err)
	}
	s = openDeliveryShelf(dir, c, nil)
	q.ledger = s
	s.busy[d.ID] = true
	s.partialHint(d.ID, 0, &progress)
	s.release(d.ID)
	cards := q.deliveries()
	if len(cards) != 1 || !cards[0].CanCheck || cards[0].CanResume || cards[0].HasPartial {
		t.Fatal("cancelled item resumed or unknown discarded")
	}
	if !errors.Is(q.deliveryAction(t.Context(), d.ID, "continueLAN"), errDraftUnavailable) {
		t.Fatal("nothing eligible")
	}
	raw, err := os.ReadFile(s.path(d.ID))
	if err != nil || strings.Contains(string(raw), "sample.bin") {
		t.Fatal("plaintext source")
	}
	revoked := f.store.Network()
	revoked.Routes["phone"] = config.Route{Mask: config.Relay}
	s.changed(revoked)
	if len(openDeliveryShelf(dir, c, nil).index) != 0 {
		t.Fatal("restoring access revived an invalid task")
	}
}
