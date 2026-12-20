package main

import (
	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDev19ActiveTextReceipt(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	root := t.TempDir()
	h := openHistory(root)
	saved := make(chan struct{}, 2)
	transfer.OnSent(func(v transfer.View) { h.sent(v); saved <- struct{}{} })
	defer transfer.OnSent(nil)
	for range 2 {
		done := beginSend(t, q, nil, 4*time.Second)
		if err := q.chooseRoute(offerForTest(t, q, ""), explicitWAN); err != nil {
			t.Fatal(err)
		}
		awaitOutcome(t, done, nil)
		select {
		case <-saved:
		case <-time.After(3 * time.Second):
			t.Fatal("missing sent callback")
		}
	}
	rows, _ := openHistory(root).snapshot()
	if len(rows) != 2 || f.pushes.Load() != 2 {
		t.Fatal("repeat merged")
	}
	for _, r := range rows {
		if r.Name != "sample" {
			t.Fatal("missing sent text preview after restart")
		}
	}
}

func TestDev19HistoryRestart(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	body := " preview\t😀\r\n" + strings.Repeat("文字", 2050) + "\n尾行  "
	for i := range 121 {
		if i == 50 {
			h.add(entry{Name: "image.png"}, entry{Name: "file"})
		}
		h.received(receiver.DeliveryEvent{Kind: protocol.KindText, SyncSource: protocol.SyncSourceShare, TextPreview: "preview", HistoryText: body, Count: 1})
	}
	h = openHistory(root)
	rows, v := h.snapshot()
	if len(rows) != 123 || !strings.Contains(rows[0].Name, "preview") || rows[0].TextID == rows[122].TextID {
		t.Fatal("missing received preview after restart")
	}
	raw, _ := os.ReadFile(h.path)
	ui, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "preview") || strings.Contains(string(ui), "尾行") || strings.Contains(string(ui), "SealedPreview") {
		t.Fatal("body exposed")
	}
	w := &phoneTestWriter{}
	p := &desktopPhonePull{guard: clipboard.NewEchoGuard(0), writer: w}
	if err := h.textAction(rows[0].TextID, false, p); err != nil || w.text != body || w.writes != 1 {
		t.Fatal("copy failed", err)
	}
	h.add(entry{Name: "new"})
	if h.clearLocked(v) == nil {
		t.Fatal("stale clear")
	}
	if h.textAction(rows[0].TextID, true, nil) != nil || h.textAction(rows[0].TextID, false, p) == nil || w.writes != 1 {
		t.Fatal("stale or duplicate id")
	}
	h = openHistory(root)
	h.expire(rows[122].At.Add(h.lifetime - time.Nanosecond))
	before, _ := h.snapshot()
	if before[len(before)-2].TextID != rows[122].TextID {
		t.Fatal("early expiry")
	}
	h.expire(rows[122].At.Add(h.lifetime))
	left, _ := openHistory(root).snapshot()
	files, _ := os.ReadDir(h.textDir())
	if len(left) != 3 || len(files) != 0 || left[2].Name != "new" {
		t.Fatal("expiration damaged files or left bodies")
	}

}

func TestDev19HistoryProtection(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	for _, body := range []string{"one", "two"} {
		h.received(receiver.DeliveryEvent{HistoryText: body})
	}
	rows, _ := h.snapshot()
	if len(rows) != 2 {
		t.Fatal("missing text")
	}
	originalDir := h.textDir()
	f := func(i int) string { return filepath.Join(originalDir, rows[i].TextID) }
	if err := os.Rename(f(0), f(1)); err != nil {
		t.Fatal(err)
	}
	w := &phoneTestWriter{}
	p := &desktopPhonePull{guard: clipboard.NewEchoGuard(0), writer: w}
	if h.textAction(rows[1].TextID, false, p) == nil || w.writes != 0 {
		t.Fatal("swapped text copied")
	}
	if err := os.WriteFile(h.path, []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	h = openHistory(root)
	h.add(entry{Name: "recovered"})
	left, _ := openHistory(root).snapshot()
	if len(left) != 1 || left[0].Name != "recovered" {
		t.Fatal("lost recovery journal")
	}
	if _, err := os.Stat(f(1)); err != nil {
		t.Fatal("swept protected original")
	}
}

func TestDev19ClipboardSetting(t *testing.T) {
	f := newSendFixture(t, true)
	for _, enabled := range []bool{false, true} {
		if err := setDesktopPreference(f.store, command{Action: "toggle", ID: "autoCopy", Flag: enabled}); err != nil || f.store.Get().DisableClipboardWrite == enabled {
			t.Fatal("auto copy preference", err)
		}
	}
}

func TestDev19HistoryDiskFailure(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	h.add(entry{Name: "file"})
	if err := os.Mkdir(filepath.Join(root, "history.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	_, v := h.snapshot()
	if err := h.clearLocked(v); err == nil {
		t.Fatal("expected disk failure")
	}
	rows, _ := h.snapshot()
	if len(rows) != 1 {
		t.Fatal("unsaved clear hid existing history")
	}
}
