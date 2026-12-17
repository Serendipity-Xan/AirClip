package main

import (
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
	"os"
	"path/filepath"
	"testing"
)

func TestMixedOfflineHistorySurvivesRestart(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	for index, mode := range []string{"offline", "stream"} {
		task := transfer.Begin("mixed-history", index, 2, "file", "same", 3, true)
		task.Route("stream")
		task.SetBytes(3)
		task.FinishUpload(transfer.Receipt{Mode: mode, TransferID: "internal-only", PeerConfirmed: mode == "stream"})
		v := task.View()
		if v.Bytes != 3 || v.Route != mode {
			t.Errorf("route=%s bytes=%d", v.Route, v.Bytes)
		}
		h.sent(v)
	}
	rows, _ := openHistory(root).snapshot()
	if len(rows) != 2 || rows[0].Route != "offline" || rows[1].Route != "stream" {
		t.Fatal("wrong per-item route after reopen", rows)
	}
}

func TestKeepUnrelatedAndReplacedFiles(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	makeFile := func(name string) string {
		p := filepath.Join(root, name)
		if e := os.WriteFile(p, []byte("original"), 0600); e != nil {
			t.Fatal(e)
		}
		return p
	}
	keep := makeFile("existing.jpg")
	changed := makeFile("edited.jpg")
	own := makeFile("received.jpg")
	if checkClipboardFiles([]string{own, root}) == nil || checkClipboardFiles([]string{own, changed}) != nil {
		t.Fatal("batch validation")
	}
	h.received(receiver.DeliveryEvent{Paths: []string{own, changed}})
	h = openHistory(root)
	os.WriteFile(changed, []byte("changed by owner"), 0600)
	var deleted []string
	clear := func(p string) error { deleted = append(deleted, p); return nil }
	if h.clear(999, clear) == nil || len(deleted) > 0 {
		t.Fatal("stale confirmation")
	}
	if err := h.clear(0, clear); err != nil || len(deleted) != 1 || deleted[0] != own {
		t.Fatal(err, deleted, keep)
	}
}
