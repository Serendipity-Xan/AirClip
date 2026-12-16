package receiver

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestRelayTempPublication(t *testing.T) {
	cache, err := NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	cfg := config.DefaultConfig()
	cfg.ReceiveDir = ""
	agg := NewAggregator(AggregatorOptions{Cache: cache, Clipboard: clip, GetConfig: func() config.Config { return cfg }})
	defer agg.Close()
	file, err := agg.CreateRelayTemp()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("file"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	meta := protocol.TransferMeta{Mode: protocol.ModeStream, Kind: protocol.KindFile, BatchID: "test", BatchTotal: 1, Filename: "data.bin", Size: 5}
	if err := agg.IngestRelayFile(meta, file.Name()); err == nil || len(clip.fileBatches) != 0 {
		t.Fatal("published an incomplete file")
	}
	meta.Size = 4
	if err := agg.IngestRelayFile(meta, file.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file.Name()); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
	if len(clip.fileBatches) != 1 || clip.fileBatches[0][0] != filepath.Join(cache.Root(), "test", "data.bin") {
		t.Fatalf("wrong clipboard path: %v", clip.fileBatches)
	}
}

func TestPublishWithoutClobber(t *testing.T) {
	dir := t.TempDir()
	a := &Aggregator{getConfig: func() config.Config { return config.Config{ReceiveDir: dir} }}
	original := filepath.Join(dir, "photo.jpg")
	os.WriteFile(original, []byte("first"), 0600)
	src := filepath.Join(t.TempDir(), "temp")
	os.WriteFile(src, []byte("second"), 0600)
	item := receivedItem{path: src, meta: protocol.TransferMeta{Filename: "photo.jpg"}}
	if e := a.publish(&item); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(original)
	d, _ := os.ReadFile(item.path)
	if string(b) != "first" || string(d) != "second" || filepath.Base(item.path) != "photo (1).jpg" {
		t.Fatal(item.path)
	}
}
