//go:build windows || darwin

package receiver

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func batchFile(t *testing.T, a *Aggregator, m protocol.TransferMeta, receipt bool) {
	t.Helper()
	m.Filename = fmt.Sprintf("item-%d.bin", m.BatchIndex)
	data := []byte(m.Filename)
	m.Size = int64(len(data))
	path := filepath.Join(a.cache.Root(), m.Filename)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ingest := a.IngestVerifiedFile
	if receipt {
		ingest = a.IngestLANReceiptFile
	}
	if err := ingest(m, path, m.Size, sha256.Sum256(data), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestLANBatchGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan DeliveryEvent, 4)
		a, store := newBatchTest(t, AggregatorOptions{LANBatchGap: 120 * time.Second, OnDelivered: func(ev DeliveryEvent) { events <- ev }})
		m := protocol.TransferMeta{Mode: protocol.ModeLAN, Kind: protocol.KindFile, BatchID: "batch", BatchTotal: 10, FromDeviceID: "source"}
		for i := 0; i < 6; i++ {
			m.BatchIndex = i
			batchFile(t, a, m, true)
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if files, err := os.ReadDir(store.Get().ReceiveDir); err != nil || len(files) != 6 || len(events) != 0 {
			t.Fatal("must publish six files but not copy yet", len(files), err, len(events))
		}
		for _, i := range []int{9, 6, 8, 7} {
			m.BatchIndex = i
			batchFile(t, a, m, true)
		}
		if len(events) != 1 {
			t.Fatal("complete batch must flush immediately")
		}
		ev := <-events
		if ev.Partial || ev.Count != 10 || len(ev.Paths) != 10 {
			t.Fatal(ev)
		}
		for i, p := range ev.Paths {
			if filepath.Base(p) != fmt.Sprintf("item-%d.bin", i) {
				t.Fatal("wrong order")
			}
		}
		time.Sleep(121 * time.Second)
		synctest.Wait()
		if len(events) != 0 || len(a.clip.(*mockClipboard).fileBatches) != 1 {
			t.Fatal("stale timer produced another delivery")
		}
	})
}

func TestLANBatchGapEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan DeliveryEvent, 3)
		a, s := newBatchTest(t, AggregatorOptions{LANBatchGap: 120 * time.Second, OnDelivered: func(ev DeliveryEvent) { events <- ev }})
		gen := s.Get().GroupGeneration
		m := protocol.TransferMeta{GroupGeneration: &gen, Mode: protocol.ModeLAN, Kind: protocol.KindFile, BatchID: "chain", BatchTotal: 3, FromDeviceID: "source", TransferID: "first"}
		batchFile(t, a, m, true)
		time.Sleep(110 * time.Second)
		a.HoldLANReceiptBatch(m)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		stale := m
		stale.TransferID = "other"
		a.EndLANReceiptBatch(stale)
		synctest.Wait()
		if len(events) != 0 {
			t.Fatal("early timeout or stale end")
		}
		a.EndLANReceiptBatch(m)
		a.EndLANReceiptBatch(m)
		synctest.Wait()
		time.Sleep(130 * time.Second)
		synctest.Wait()
		if len(events) != 1 || len(a.clip.(*mockClipboard).fileBatches) != 0 {
			t.Fatal("duplicate event or clipboard overwrite")
		}
		ev := <-events
		if ev.WrittenAs != "saved" || !ev.Partial || ev.Count != 1 || len(ev.Paths) != 1 {
			t.Fatal("partial file not recorded")
		}
		if _, err := os.Stat(ev.Paths[0]); err != nil {
			t.Fatal("removed saved file")
		}
	})
}

func TestLANBatchGapScope(t *testing.T) {
	for _, tc := range []string{"v1", "disabled", "legacy", "relay", "mixed", "immediate", "single"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				events := make(chan DeliveryEvent, 4)
				gap := 120 * time.Second
				if tc == "disabled" {
					gap = 0
				}
				a, s := newBatchTest(t, AggregatorOptions{LANBatchGap: gap, OnDelivered: func(ev DeliveryEvent) { events <- ev }})
				m := protocol.TransferMeta{Mode: protocol.ModeLAN, Kind: protocol.KindFile, BatchID: "batch", BatchTotal: 3, FromDeviceID: "source"}
				switch tc {
				case "relay":
					m.Mode = protocol.ModeStream
				case "single":
					m.BatchTotal = 1
				case "immediate":
					if _, err := s.Update(func(c *config.Config) { c.BatchMode = config.BatchModeImmediate }); err != nil {
						t.Fatal(err)
					}
				case "mixed":
					batchFile(t, a, m, false)
					m.BatchIndex++
				}
				batchFile(t, a, m, tc != "legacy")
				if tc == "single" || tc == "immediate" {
					if len(events) != 1 || (<-events).Partial {
						t.Fatal("unexpected delay")
					}
					return
				}
				delay := 15 * time.Second
				if tc == "v1" {
					delay = gap
				}
				time.Sleep(delay - time.Second)
				synctest.Wait()
				if len(events) != 0 {
					t.Fatal("premature delivery")
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if len(events) != 1 || !(<-events).Partial {
					t.Fatal("missing partial fallback")
				}
			})
		})
	}
}
