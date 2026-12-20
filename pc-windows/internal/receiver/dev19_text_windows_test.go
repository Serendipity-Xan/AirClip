package receiver

import (
	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"os"
	"strings"
	"testing"
)

func TestDev19AutoCopyOff(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DisableClipboardWrite = true
	cfg.ReceiveDir = t.TempDir()
	cache, err := NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	var events []DeliveryEvent
	a := NewAggregator(AggregatorOptions{GetConfig: func() config.Config { return cfg }, Cache: cache, Clipboard: clip, EchoGuard: clipboard.NewEchoGuard(0), OnDelivered: func(e DeliveryEvent) { events = append(events, e) }})
	defer a.Close()
	for _, kind := range []string{protocol.KindFile, protocol.KindImage} {
		_, err = a.Ingest(protocol.TransferMeta{BatchID: kind, BatchTotal: 1, FromDeviceID: "phone", Kind: kind, Filename: "sample", Mode: protocol.ModeLAN, SyncSource: protocol.SyncSourceShare}, strings.NewReader("bytes"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(clip.fileBatches)+clip.dibCount != 0 {
		t.Fatal("automatic clipboard changed despite setting")
	}
	if len(events) != 2 {
		t.Fatal("missing saved events")
	}
	for _, e := range events {
		if e.WrittenAs != "saved" || len(e.Paths) != 1 {
			t.Fatal("missing saved file")
		}
		if _, err := os.Stat(e.Paths[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDev19TextDelivery(t *testing.T) {
	for _, disabled := range []bool{true, false} {
		cfg := config.DefaultConfig()
		cfg.DisableClipboardWrite = disabled
		cfg.ReceiveDir = t.TempDir()
		cache, err := NewCacheManager(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		clip := &mockClipboard{}
		var events []DeliveryEvent
		a := NewAggregator(AggregatorOptions{GetConfig: func() config.Config { return cfg }, Cache: cache, Clipboard: clip, EchoGuard: clipboard.NewEchoGuard(0), OnDelivered: func(e DeliveryEvent) { events = append(events, e) }})
		body := "\t" + strings.Repeat("文😀", 4096) + "\r\n  "
		for _, batch := range []string{"a", "a", "b", "sync"} {
			src := protocol.SyncSourceShare
			if batch == "sync" {
				src = protocol.SyncSourceClipboard
			}
			_, err = a.Ingest(protocol.TransferMeta{BatchID: batch, BatchTotal: 1, FromDeviceID: "phone", Kind: protocol.KindText, Mode: protocol.ModeLAN, SyncSource: src}, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
		}
		a.Close()
		if len(events) != 3 || events[0].HistoryText != body || events[1].HistoryText != body || events[2].HistoryText != "" {
			t.Fatal("lost, merged, or replayed text")
		}
		if disabled {
			if len(clip.texts)+len(clip.fileBatches) != 0 || len(events[0].Paths) != 1 {
				t.Fatal("disabled automatic write")
			}
			data, err := os.ReadFile(events[0].Paths[0])
			if err != nil || string(data) != body {
				t.Fatal("missing original")
			}
			title, _ := FormatNotification(events[0])
			if strings.Contains(title, "已写入") {
				t.Fatal("claimed a clipboard write when automatic copy was off")
			}
		} else if len(clip.texts) != 3 || clip.texts[0] != body {
			t.Fatal("clipboard text")
		}
	}
}
