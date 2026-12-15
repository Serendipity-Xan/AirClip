package receiver

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

type mockClipboard struct {
	mu           sync.Mutex
	texts        []string
	dibCount     int
	fileBatches  [][]string
	failNextDIB  bool
}

func (m *mockClipboard) WriteText(text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.texts = append(m.texts, text)
	return nil
}

func (m *mockClipboard) WriteImageDIB(imgBytes []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNextDIB {
		m.failNextDIB = false
		return errors.New("unsupported image format")
	}
	m.dibCount++
	return nil
}

func (m *mockClipboard) WriteFiles(paths []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := append([]string(nil), paths...)
	m.fileBatches = append(m.fileBatches, cp)
	return nil
}

func makeTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAggregatorAtomicBatchOrdering(t *testing.T) {
	cache, err := NewCacheManager(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	cfg := config.DefaultConfig()
	cfg.BatchMode = config.BatchModeAtomic

	var events []DeliveryEvent
	var evMu sync.Mutex
	agg := NewAggregator(AggregatorOptions{
		Cache:             cache,
		Clipboard:         clip,
		GetConfig:         func() config.Config { return cfg },
		InactivityTimeout: 2 * time.Second,
		OnDelivered: func(ev DeliveryEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
	})
	defer agg.Close()

	// Deliver out-of-order: index 2, 0, 1
	send := func(idx int, name string) {
		_, err := agg.Ingest(protocol.TransferMeta{
			BatchID:        "b_order_test",
			BatchIndex:     idx,
			BatchTotal:     3,
			FromDeviceName: "Xiaomi 14",
			Kind:           protocol.KindFile,
			Filename:       name,
			Mode:           protocol.ModeLAN,
		}, strings.NewReader("payload-"+name))
		if err != nil {
			t.Fatalf("Ingest(%s) failed: %v", name, err)
		}
	}

	send(2, "third.txt")
	send(0, "first.txt")
	if len(clip.fileBatches) != 0 {
		t.Fatalf("atomic batch should not flush before all items arrive, got %d writes", len(clip.fileBatches))
	}
	send(1, "second.txt")

	if len(clip.fileBatches) != 1 {
		t.Fatalf("expected 1 atomic WriteFiles call, got %d", len(clip.fileBatches))
	}
	gotNames := []string{
		filepath.Base(clip.fileBatches[0][0]),
		filepath.Base(clip.fileBatches[0][1]),
		filepath.Base(clip.fileBatches[0][2]),
	}
	wantNames := []string{"first.txt", "second.txt", "third.txt"}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("index %d: got %q, want %q (all=%v)", i, gotNames[i], wantNames[i], gotNames)
		}
	}
}

func TestAggregatorAtomicTimeoutFallback(t *testing.T) {
	cache, err := NewCacheManager(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	cfg := config.DefaultConfig()
	cfg.BatchMode = config.BatchModeAtomic

	doneCh := make(chan DeliveryEvent, 1)
	agg := NewAggregator(AggregatorOptions{
		Cache:             cache,
		Clipboard:         clip,
		GetConfig:         func() config.Config { return cfg },
		InactivityTimeout: 100 * time.Millisecond,
		OnDelivered: func(ev DeliveryEvent) {
			doneCh <- ev
		},
	})
	defer agg.Close()

	for i := 0; i < 2; i++ {
		_, err := agg.Ingest(protocol.TransferMeta{
			BatchID:        "b_partial",
			BatchIndex:     i,
			BatchTotal:     3,
			FromDeviceName: "Phone",
			Kind:           protocol.KindFile,
			Filename:       "part.bin", // also exercises duplicate filename handling
			Mode:           protocol.ModeStream,
		}, strings.NewReader("data"))
		if err != nil {
			t.Fatal(err)
		}
	}

	select {
	case ev := <-doneCh:
		if !ev.Partial {
			t.Fatalf("expected Partial=true on timeout fallback")
		}
		if ev.Count != 2 || len(ev.Paths) != 2 {
			t.Fatalf("expected 2 delivered files, got count=%d paths=%v", ev.Count, ev.Paths)
		}
		if ev.Paths[0] == ev.Paths[1] {
			t.Fatalf("duplicate filenames collided: %v", ev.Paths)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for partial batch fallback delivery")
	}
}

func TestAggregatorImmediateAndSingleImageRouting(t *testing.T) {
	cache, err := NewCacheManager(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	var cfgMu sync.RWMutex
	cfg := config.DefaultConfig()
	cfg.BatchMode = config.BatchModeImmediate
	cfg.SingleImageMode = config.SingleImageBitmap

	agg := NewAggregator(AggregatorOptions{
		Cache:     cache,
		Clipboard: clip,
		GetConfig: func() config.Config {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return cfg
		},
	})
	defer agg.Close()

	// 1. Immediate mode with 2 files -> 2 separate WriteFiles calls.
	for i := 0; i < 2; i++ {
		_, err := agg.Ingest(protocol.TransferMeta{
			BatchID:    "b_imm",
			BatchIndex: i,
			BatchTotal: 2,
			Kind:       protocol.KindFile,
			Filename:   "doc.pdf",
			Mode:       protocol.ModeLAN,
		}, strings.NewReader("pdf-bytes"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(clip.fileBatches) != 2 {
		t.Fatalf("immediate mode expected 2 WriteFiles calls, got %d", len(clip.fileBatches))
	}

	// 2. Single image in bitmap mode -> WriteImageDIB AND file remains in cache.
	pngData := makeTinyPNG(t)
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_img_bitmap",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindImage,
		Filename:   "shot.png",
		Mode:       protocol.ModeLAN,
	}, bytes.NewReader(pngData))
	if err != nil {
		t.Fatal(err)
	}
	if clip.dibCount != 1 {
		t.Fatalf("expected 1 WriteImageDIB call, got %d", clip.dibCount)
	}
	cachedImg := filepath.Join(cache.Root(), "b_img_bitmap", "shot.png")
	if _, err := os.Stat(cachedImg); err != nil {
		t.Fatalf("expected original image preserved in cache at %s: %v", cachedImg, err)
	}

	// 3. Single image in bitmap mode when DIB decode fails -> fallback to WriteFiles.
	clip.failNextDIB = true
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_img_fallback",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindImage,
		Filename:   "photo.heic",
		Mode:       protocol.ModeLAN,
	}, strings.NewReader("heic-raw"))
	if err != nil {
		t.Fatal(err)
	}
	if len(clip.fileBatches) != 3 {
		t.Fatalf("expected fallback WriteFiles call (total 3), got %d", len(clip.fileBatches))
	}

	// 4. Single image in file mode -> WriteFiles directly (no DIB call).
	cfgMu.Lock()
	cfg.SingleImageMode = config.SingleImageFile
	cfgMu.Unlock()
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_img_file",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindImage,
		Filename:   "shot2.png",
		Mode:       protocol.ModeLAN,
	}, bytes.NewReader(pngData))
	if err != nil {
		t.Fatal(err)
	}
	if clip.dibCount != 1 || len(clip.fileBatches) != 4 {
		t.Fatalf("expected file-mode single image to call WriteFiles only: dib=%d files=%d", clip.dibCount, len(clip.fileBatches))
	}

	// 5. Single text -> WriteText.
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_txt",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindText,
		Filename:   "clipboard.txt",
		Mode:       protocol.ModeLAN,
	}, strings.NewReader("你好 AirClip"))
	if err != nil {
		t.Fatal(err)
	}
	if len(clip.texts) != 1 || clip.texts[0] != "你好 AirClip" {
		t.Fatalf("unexpected texts written: %v", clip.texts)
	}
}

func TestCacheRetentionAndSizeCleanup(t *testing.T) {
	cache, err := NewCacheManager(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	makeBatch := func(id string, size int, age time.Duration) string {
		data := bytes.Repeat([]byte("A"), size)
		p, err := cache.SaveBytes(id, "blob.bin", data)
		if err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-age)
		dir := filepath.Dir(p)
		_ = os.Chtimes(p, ts, ts)
		_ = os.Chtimes(dir, ts, ts)
		return dir
	}

	oldDir := makeBatch("b_old_10d", 512*1024, 10*24*time.Hour)
	midDir := makeBatch("b_mid_2d", 800*1024, 2*24*time.Hour)
	newDir := makeBatch("b_new_1h", 800*1024, 1*time.Hour)

	// Retention 7 days removes oldDir; maxMB=1 (1 MiB) also evicts midDir (800K+800K > 1M), keeping newDir.
	stats, err := cache.Cleanup(7, 1, now)
	if err != nil {
		t.Fatalf("Cleanup failed: %v", err)
	}
	if stats.RemovedDirs != 2 {
		t.Fatalf("expected 2 removed dirs, got %d (freed=%d)", stats.RemovedDirs, stats.FreedBytes)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("oldDir should be deleted")
	}
	if _, err := os.Stat(midDir); !os.IsNotExist(err) {
		t.Fatalf("midDir should be evicted for size quota")
	}
	if _, err := os.Stat(newDir); err != nil {
		t.Fatalf("newDir should remain: %v", err)
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		`..\..\evil.exe`:       "evil.exe",
		`bad:name*?.png`:       "bad_name__.png",
		`CON.txt`:              "_CON.txt",
		`   .   `:              "file.bin",
		`Screenshot 2026.png`:  "Screenshot 2026.png",
	}
	for in, want := range cases {
		if got := SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAggregatorRegistersEchoGuardBeforeClipboardWrite(t *testing.T) {
	cache, err := NewCacheManager(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	clip := &mockClipboard{}
	guard := clipboard.NewEchoGuard(clipboard.DefaultEchoTTL)
	cfg := config.DefaultConfig()
	cfg.SingleImageMode = config.SingleImageBitmap

	agg := NewAggregator(AggregatorOptions{
		Cache:     cache,
		Clipboard: clip,
		EchoGuard: guard,
		GetConfig: func() config.Config { return cfg },
	})
	defer agg.Close()

	// Text -> suppressed in EchoGuard
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_echo_txt",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindText,
		Filename:   "clipboard.txt",
		Mode:       protocol.ModeLAN,
		SyncSource: protocol.SyncSourceClipboard,
	}, strings.NewReader("echo test text"))
	if err != nil {
		t.Fatal(err)
	}
	if !guard.IsSuppressed(clipboard.HashText("echo test text")) {
		t.Fatal("expected received text hash to be suppressed in EchoGuard")
	}

	// Single image DIB -> suppressed in EchoGuard matching DecodeDIBToPNGWithHash
	pngData := makeTinyPNG(t)
	_, err = agg.Ingest(protocol.TransferMeta{
		BatchID:    "b_echo_img",
		BatchIndex: 0,
		BatchTotal: 1,
		Kind:       protocol.KindImage,
		Filename:   "snap.png",
		Mode:       protocol.ModeLAN,
	}, bytes.NewReader(pngData))
	if err != nil {
		t.Fatal(err)
	}
	dib, err := clipboard.EncodeDIB(pngData)
	if err != nil {
		t.Fatal(err)
	}
	_, readBackHash, err := clipboard.DecodeDIBToPNGWithHash(dib)
	if err != nil {
		t.Fatal(err)
	}
	if !guard.IsSuppressed(readBackHash) {
		t.Fatal("expected received image DIB readback hash to be suppressed in EchoGuard")
	}
}
