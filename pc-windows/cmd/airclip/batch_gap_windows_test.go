package main

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
)

// Exercise the production desktop control action, not just Task.Control:
// cancellation must be durable before a rediscovery result is released.
func TestWindowsBatchGapCancel(t *testing.T) {
	f := newSendFixture(t, true)
	c, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay} })
	if err != nil {
		t.Fatal(err)
	}
	var pushes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			if pushes.Load() == 6 {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"ok":true,"device_id":"phone","receipt_version":1,"resume_version":1}`)
		case "/api/v1/lan/push":
			_, _ = io.Copy(io.Discard, r.Body)
			pushes.Add(1)
			io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	q := f.queue()
	dir := t.TempDir()
	q.ledger = openDeliveryShelf(dir, c, nil)
	q.local = func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: "phone", LANAddrs: []string{srv.Listener.Addr().String()}, LANCertFP: fmt.Sprintf("%x", sha256.Sum256(srv.Certificate().Raw))}}
	}
	waiting := make(chan struct{}, 1)
	q.discover = func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
		if pushes.Load() < 6 {
			return q.local()
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	var files []string
	for range 10 {
		files = append(files, sampleSelection(t)...)
	}
	outcome := make(chan error, 1)
	go func() {
		_, e := q.send(ctx, c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(3*time.Second))
		outcome <- e
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("no batch gap")
	}
	var ids []string
	q.ledger.mu.Lock()
	for _, d := range q.ledger.index {
		for i := 6; i < 10; i++ {
			ids = append(ids, transfer.Key(d.ID, i))
		}
	}
	q.ledger.mu.Unlock()
	if len(ids) != 4 || q.waiting() != nil {
		t.Fatal("incorrect gap state")
	}
	desk := &desktop{sends: q}
	action := desktopHandler(ctx, desk, f.store, dir, dir, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if _, err = action(command{Action: "control", State: transfer.Cancelled, IDs: ids, Whole: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-outcome:
		if err == nil {
			t.Fatal("cancel reported success")
		}
	case <-ctx.Done():
		t.Fatal("did not cancel")
	}
	reopened := openDeliveryShelf(dir, c, nil)
	if len(reopened.index) != 1 {
		t.Fatal("lost batch")
	}
	for _, d := range reopened.index {
		for i, item := range d.Items {
			if (i < 6 && item.State != savedItem) || (i >= 6 && item.State != stoppedItem) {
				t.Fatalf("item %d: %s", i, item.State)
			}
		}
	}
	if pushes.Load() != 6 || f.auth.Load() != 0 || f.pushes.Load() != 0 || f.offers.Load() != 0 {
		t.Fatal("unexpected replay or public fallback")
	}
}

func testBatchGap(t *testing.T, q *windowsSends, root, phase string) {
	if phase != "batchGap" {
		t.Fatal("wrong fixture")
	}
	next, err := netip.ParseAddrPort(os.Getenv("AIRCLIP_JVM_OUTBOX_NEXT"))
	if err != nil || !next.Addr().IsLoopback() {
		t.Fatal("loopback only")
	}
	var files []string
	for i := 0; i < 100; i++ {
		file := filepath.Join(root, fmt.Sprintf("file%d.bin", i))
		if os.WriteFile(file, []byte(fmt.Sprintf("synthetic-%d", i)), 0600) != nil {
			t.Fatal("fixture")
		}
		files = append(files, file)
	}
	var start time.Time
	first := true
	q.discover = func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
		peers := q.local()
		if first {
			first = false
			return peers
		}
		if start.IsZero() {
			start = time.Now()
		}
		q.ledger.mu.Lock()
		defer q.ledger.mu.Unlock()
		if len(q.ledger.index) != 1 {
			t.Error("waiting without a manifest")
			return nil
		}
		for _, d := range q.ledger.index {
			for i, it := range d.Items {
				if (i < 6 && it.State != savedItem) || (i >= 6 && it.State != unsentItem) {
					t.Errorf("invalid gap state %d: %s", i, it.State)
					return nil
				}
			}
		}
		if ctx.Err() != nil || os.Getenv("AIRCLIP_BATCH_BREAK") == "1" && time.Since(start) < 30*time.Second {
			return nil
		}
		peers[0].LANAddrs = []string{next.String()}
		return peers
	}
	ctx, stop := context.WithTimeout(t.Context(), 80*time.Second)
	defer stop()
	result, err := q.send(ctx, q.store.Network(), "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Now().Add(8*time.Second))
	if err != nil || result.Count != 100 || result.Mode != protocol.ModeLAN || start.IsZero() || len(q.deliveries()) != 0 || q.waiting() != nil {
		t.Fatalf("batch: count=%d err=%v", result.Count, err)
	}
	fmt.Printf("windows-to-android gapThroughFinishMs=%d savedBeforeGap=6 total=100\n", time.Since(start).Milliseconds())
}
