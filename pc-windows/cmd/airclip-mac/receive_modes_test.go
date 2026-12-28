package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

func clipboardReceiver(t *testing.T, a *engine) *macReceiver {
	t.Helper()
	cache, err := receiver.NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return a.newReceiver(cache)
}

func TestClipboardPreferencesPersist(t *testing.T) {
	a, _ := testEngine(t)
	if err := a.configure(command{Op: "clipboardSettings", BatchMode: "immediate", SingleImageMode: "file"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []command{{BatchMode: "incorrect"}, {SingleImageMode: "incorrect"}} {
		cmd.Op = "clipboardSettings"
		if a.configure(cmd) == nil {
			t.Fatal("invalid mode accepted")
		}
	}
	store, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	if c := store.Get(); c.BatchMode != "immediate" || c.SingleImageMode != "file" {
		t.Fatal("settings not retained")
	}
	if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=win&token=" + config.GenerateToken()}); err != nil {
		t.Fatal(err)
	}
	if c := a.store.Get(); c.BatchMode != "immediate" || c.SingleImageMode != "file" || c.GroupGeneration == store.Get().GroupGeneration {
		t.Fatal("group change lost local preferences or did not invalidate old requests")
	}
}

func TestClipboardSingleImageModes(t *testing.T) {
	a, out := testEngine(t)
	agg := clipboardReceiver(t, a)
	defer agg.Close()
	var original bytes.Buffer
	if err := png.Encode(&original, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		mode, kind string
		disabled   bool
	}{{"file", "files", false}, {"bitmap", "image", false}, {"bitmap", "", true}, {"file", "", true}} {
		if err := a.configure(command{Op: "clipboardSettings", SingleImageMode: tc.mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.Update(func(c *config.Config) { c.DisableClipboardWrite = tc.disabled }); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("image%d.png", i)
		meta := protocol.TransferMeta{Kind: protocol.KindImage, Filename: name, BatchTotal: 1, BatchID: transferID()}
		if _, err := agg.Ingest(meta, bytes.NewReader(original.Bytes())); err != nil {
			t.Fatal(err)
		}
		if tc.kind != "" && out.next(t, "publish")["kind"] != tc.kind {
			t.Fatal("wrong pasteboard type")
		}
		out.next(t, "status")
		data, err := os.ReadFile(filepath.Join(a.store.Get().ReceiveDir, name))
		if err != nil || !bytes.Equal(data, original.Bytes()) || len(out) != 0 {
			t.Fatal("original PNG changed or extra write")
		}
	}
}

func TestClipboardOutOfOrderBatches(t *testing.T) {
	for _, mode := range []string{"atomic", "immediate"} {
		t.Run(mode, func(t *testing.T) {
			a, out := testEngine(t)
			if err := a.configure(command{Op: "clipboardSettings", BatchMode: mode}); err != nil {
				t.Fatal(err)
			}
			agg := clipboardReceiver(t, a)
			defer agg.Close()
			id := transferID()
			for _, index := range []int{2, 0, 1} {
				name := fmt.Sprintf("%d.bin", index)
				meta := protocol.TransferMeta{Kind: protocol.KindFile, Filename: name, BatchTotal: 3, BatchID: id, BatchIndex: index}
				if _, err := agg.Ingest(meta, strings.NewReader(name)); err != nil {
					t.Fatal(err)
				}
				if mode == "immediate" {
					paths := out.next(t, "publish")["paths"].([]any)
					if len(paths) != 1 || filepath.Base(paths[0].(string)) != name {
						t.Fatal("wrong immediate order")
					}
					out.next(t, "status")
				} else if index != 1 && len(out) != 0 {
					t.Fatal("premature atomic write")
				}
			}
			if mode == "atomic" {
				paths := out.next(t, "publish")["paths"].([]any)
				if len(paths) != 3 {
					t.Fatal("incomplete batch")
				}
				for i, p := range paths {
					if filepath.Base(p.(string)) != fmt.Sprintf("%d.bin", i) {
						t.Fatal("batch reordered")
					}
				}
				out.next(t, "status")
			}
			if len(out) != 0 {
				t.Fatal("extra write")
			}
		})
	}
}

func TestClipboardPausedBatchAndPartialFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		agg := clipboardReceiver(t, a)
		defer agg.Close()
		id := transferID()
		meta := protocol.TransferMeta{Kind: protocol.KindFile, Filename: "ready.bin", FromDeviceID: "phone", BatchID: id, BatchTotal: 2}
		if _, err := agg.Ingest(meta, strings.NewReader("ready")); err != nil {
			t.Fatal(err)
		}
		job := transfer.Begin(id, 1, 2, "pending.bin", "phone", 5, false)
		handle := transferID()
		a.track(handle, job, "phone", "file", "")
		out.phase(t, "running")
		a.control(command{ID: handle, Op: "pause"})
		out.phase(t, "paused")
		time.Sleep(16 * time.Second)
		if len(out) != 0 {
			t.Fatal("paused batch split after timeout")
		}
		a.control(command{ID: handle, Op: "cancel"})
		out.phase(t, "cancelled")
		time.Sleep(16 * time.Second)
		pub, status := out.next(t, "publish"), out.next(t, "error")
		if len(pub["paths"].([]any)) != 1 || pub["partial"] != true || status["partial"] != true || !strings.Contains(status["message"].(string), "不完整") {
			t.Fatal("missing partial batch alert")
		}
	})
}
