package receiver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

type nativeClipboard struct {
	mockClipboard
	images []string
	reject bool
}

func (c *nativeClipboard) WriteImageFile(path string) error {
	c.images = append(c.images, path)
	if c.reject {
		return errors.New("unsupported native image")
	}
	return nil
}

func TestNativeImageDelivery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		count      int
		reject     bool
		wantNative bool
		wantFiles  bool
	}{
		{"single", config.SingleImageBitmap, 1, false, true, false},
		{"native failure", config.SingleImageBitmap, 1, true, true, true},
		{"file mode", config.SingleImageFile, 1, false, false, true},
		{"batch", config.SingleImageBitmap, 2, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache, err := NewCacheManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultConfig()
			cfg.ReceiveDir = t.TempDir()
			cfg.SingleImageMode = tc.mode
			cfg.BatchMode = config.BatchModeAtomic
			clip := &nativeClipboard{reject: tc.reject}
			guard := clipboard.NewEchoGuard(0)
			var events []DeliveryEvent
			a := NewAggregator(AggregatorOptions{
				Cache: cache, Clipboard: clip, EchoGuard: guard,
				GetConfig:   func() config.Config { return cfg },
				OnDelivered: func(e DeliveryEvent) { events = append(events, e) },
			})
			defer a.Close()
			data := makeTinyPNG(t)
			var want []string
			for i := 0; i < tc.count; i++ {
				name := []string{"截图.png", "other.png"}[i]
				want = append(want, filepath.Join(cfg.ReceiveDir, name))
				_, err := a.Ingest(protocol.TransferMeta{
					Kind: protocol.KindImage, Filename: name,
					BatchID: "batch", BatchIndex: i, BatchTotal: tc.count,
				}, bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(events) != 1 || events[0].Err != nil || !slices.Equal(events[0].Paths, want) {
				t.Fatalf("unexpected delivery: %+v", events)
			}
			if clip.dibCount != 0 || (tc.wantNative && !slices.Equal(clip.images, want)) || (!tc.wantNative && len(clip.images) != 0) {
				t.Fatalf("DIB writes=%d native writes=%v", clip.dibCount, clip.images)
			}
			if tc.wantFiles {
				if events[0].WrittenAs != "files" || len(clip.fileBatches) != 1 || !slices.Equal(clip.fileBatches[0], want) || !guard.IsSuppressed(clipboard.HashFiles(want)) {
					t.Fatalf("unexpected file delivery: %+v files=%v", events, clip.fileBatches)
				}
			} else if events[0].WrittenAs != "bitmap" || len(clip.fileBatches) != 0 {
				t.Fatalf("unexpected image delivery: %+v files=%v", events, clip.fileBatches)
			}
			if _, err := cache.ClearAll(); err != nil {
				t.Fatal(err)
			}
			for _, path := range want {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Fatalf("original image missing or changed at %s: %v", path, err)
				}
			}
		})
	}
}
