package receiver

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func newBatchTest(t *testing.T, opts AggregatorOptions) (*Aggregator, *config.Store) {
	t.Helper()
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err = store.Update(func(c *config.Config) { c.ReceiveDir = dir; c.BatchMode = config.BatchModeAtomic }); err != nil {
		t.Fatal(err)
	}
	opts.Cache, err = NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts.GetConfig = store.Get
	opts.GroupLock = store.GroupLock.RLocker()
	opts.Clipboard = &mockClipboard{}
	agg := NewAggregator(opts)
	store.OnChange(agg.GroupChanged)
	t.Cleanup(agg.Close)
	return agg, store
}

func TestConcurrentBatchReplay(t *testing.T) {
	var published, duplicate atomic.Int32
	events := make(chan DeliveryEvent, 32)
	a, s := newBatchTest(t, AggregatorOptions{
		OnPublished: func(protocol.TransferMeta, string, string) { published.Add(1) },
		OnDuplicate: func(protocol.TransferMeta) { duplicate.Add(1) },
		OnDelivered: func(ev DeliveryEvent) { events <- ev },
	})
	meta := protocol.TransferMeta{BatchID: "shared", FromDeviceID: "peer", BatchTotal: 2, Kind: protocol.KindFile, Filename: "one.bin"}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			m := meta
			m.BatchIndex = i % 2
			m.TransferID = fmt.Sprint(i)
			content := fmt.Sprintf("payload-%d", m.BatchIndex)
			if n, err := a.Ingest(m, strings.NewReader(content)); err != nil || n != int64(len(content)) {
				t.Errorf("upload %d: %d %v", i, n, err)
			}
		})
	}
	wg.Wait()
	if published.Load() != 2 || duplicate.Load() != 22 || len(events) != 1 {
		t.Fatalf("published=%d duplicate=%d events=%d", published.Load(), duplicate.Load(), len(events))
	}
	ev := <-events
	if ev.FromDeviceID != "peer" || len(ev.Paths) != 2 || ev.Partial {
		t.Fatalf("wrong delivery %+v", ev)
	}
	for i, path := range ev.Paths {
		raw, err := os.ReadFile(path)
		want := fmt.Sprintf("payload-%d", i)
		if err != nil || len(raw) != len(want) || sha256.Sum256(raw) != sha256.Sum256([]byte(want)) {
			t.Fatal("replay changed original", err)
		}
	}
	for _, tc := range []struct {
		index, total int
		body         string
	}{{0, 2, "payload-X"}, {1, 2, "payload-X"}, {0, 1, "payload-0"}, {0, 3, "payload-0"}, {2, 2, "invalid"}, {-1, 2, "invalid"}} {
		m := meta
		m.BatchIndex = tc.index
		m.BatchTotal = tc.total
		if _, err := a.Ingest(m, strings.NewReader(tc.body)); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
	files, err := os.ReadDir(s.Get().ReceiveDir)
	if err != nil || len(files) != 2 || len(events) > 0 || duplicate.Load() != 22 {
		t.Fatal("conflicts accepted", err)
	}
	tmp, err := os.ReadDir(a.cache.Root())
	if err != nil || len(tmp) > 0 {
		t.Fatal("staging leaked", err)
	}
}

func TestBatchGenerationDuringRead(t *testing.T) {
	a, s := newBatchTest(t, AggregatorOptions{})
	m := protocol.TransferMeta{BatchID: "same", FromDeviceID: "A", BatchTotal: 1, Kind: protocol.KindFile, Filename: "late.bin"}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { _, err := a.Ingest(m, r); done <- err }()
	if _, err := w.Write([]byte("old")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(func(c *config.Config) { c.Token = config.GenerateToken() }); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if err := <-done; !errors.Is(err, errGroupChanged) {
		t.Fatalf("stale result %v", err)
	}
	files, err := os.ReadDir(s.Get().ReceiveDir)
	if err != nil || len(files) != 0 {
		t.Fatal("old generation published", err)
	}
	if _, err := a.Ingest(m, strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
}

func TestBatchActiveKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan DeliveryEvent, 4)
		a, s := newBatchTest(t, AggregatorOptions{OnDelivered: func(ev DeliveryEvent) { events <- ev }})
		g := s.Get().GroupGeneration
		m := protocol.TransferMeta{BatchID: "shared", GroupGeneration: &g, BatchTotal: 2, Kind: protocol.KindFile, Filename: "partial.bin"}
		for _, peer := range []string{"B", "A"} {
			m.FromDeviceID = peer
			if _, err := a.Ingest(m, strings.NewReader(peer)); err != nil {
				t.Fatal(err)
			}
		}
		end := a.BeginReceive(m)
		time.Sleep(16 * time.Second)
		if len(events) != 1 {
			t.Fatalf("events %d", len(events))
		}
		if ev := <-events; ev.FromDeviceID != "B" || !ev.Partial {
			t.Fatal(ev)
		}
		end()
		time.Sleep(16 * time.Second)
		if len(events) != 1 {
			t.Fatalf("events %d", len(events))
		}
		if ev := <-events; ev.FromDeviceID != "A" || !ev.Partial {
			t.Fatal(ev)
		}
	})
}
