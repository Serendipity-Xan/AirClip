package receiver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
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

func TestConcurrentPublish(t *testing.T) {
	dir, staging := t.TempDir(), t.TempDir()
	const count = 12
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			value := fmt.Sprint(i)
			src := filepath.Join(staging, value)
			if err := os.WriteFile(src, []byte(value), 0o600); err != nil {
				t.Error(err)
				return
			}
			item := receivedItem{path: src, meta: protocol.TransferMeta{Filename: "same.png"}}
			if err := publishInDir(&item, dir); err != nil {
				t.Error(err)
				return
			}
			if data, err := os.ReadFile(item.path); err != nil || string(data) != value {
				t.Errorf("published %q as %q: %v", value, data, err)
			}
		})
	}
	wg.Wait()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != count {
		t.Fatalf("got %d files, want %d: %v", len(entries), count, err)
	}
}

func TestPublishWithoutClobber(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(string, string, string) (string, error)
	}{
		{"same volume", moveUnique},
		{"cross volume fallback", copyAcrossVolumes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			original := filepath.Join(dir, "photo.jpg")
			if err := os.WriteFile(original, []byte("first"), 0o600); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(t.TempDir(), "temp")
			if err := os.WriteFile(src, []byte("second"), 0o600); err != nil {
				t.Fatal(err)
			}
			path, err := tc.move(src, dir, "photo.jpg")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(original)
			d, _ := os.ReadFile(path)
			if string(b) != "first" || string(d) != "second" || filepath.Base(path) != "photo (1).jpg" {
				t.Fatal(path)
			}
			if _, err := os.Stat(src); !os.IsNotExist(err) {
				t.Fatalf("unexpected source after publish: %v", err)
			}
		})
	}
}

func TestCopyCancellationBeforePublish(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(t.TempDir(), "incoming.part")
	if err := os.WriteFile(src, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	cancelled := errors.New("cancelled")
	reads := 0
	_, err := checkedCopyAcrossVolumes(src, dir, "out.bin", func() error {
		reads++
		if reads > 1 {
			return cancelled
		}
		return nil
	})
	if !errors.Is(err, cancelled) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatal("partial visible", err)
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != "keep" {
		t.Fatal("removed source", err)
	}
}

func TestFailedCopyPreservesSource(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(t.TempDir(), "temp")
	if err := os.WriteFile(src, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Force publication to fail after the temporary copy has been closed.
	if _, err := copyAcrossVolumes(src, dir, "invalid\x00name"); err == nil {
		t.Fatal("unexpected publication of invalid filename")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("staging copy left behind: %v, %v", entries, err)
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != "original" {
		t.Fatalf("lost source: %s, %v", b, err)
	}
}
