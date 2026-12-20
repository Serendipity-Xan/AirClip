package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/transfer"
)

func TestDev22HistoryRetainThirtyDays(t *testing.T) {
	root := t.TempDir()
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	if store.Get().CacheRetentionDays != 7 {
		t.Fatal("new default changed")
	}
	if _, err = store.Update(func(c *config.Config) { c.CacheRetentionDays = 30 }); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-20 * 24 * time.Hour)
	h := openHistory(root)
	h.add(entry{At: at, Name: "file"}, entry{At: at, Name: "sent", Sending: true})
	h.appendLocked(entry{At: at}, "synthetic")
	id := h.entries[2].TextID
	path := filepath.Join(h.textDir(), id)
	store, err = config.NewStore(store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	h = openHistoryWithDays(root, store.Get().CacheRetentionDays)
	if len(h.entries) != 3 {
		t.Fatal("old records pruned at default before loading saved days")
	}
	expires := at.Add(30 * 24 * time.Hour)
	if err := h.maintain(store, expires.Add(-time.Nanosecond), false); err != nil || len(h.entries) != 3 {
		t.Fatal("early expiry", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := h.maintain(store, expires, false); err != nil || len(h.entries) != 0 {
		t.Fatal("late expiry", err)
	}
	if !errors.Is(h.textAction(id, false, nil), errHistoryGone) {
		t.Fatal("expired text readable")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired body on disk")
	}
	if len(openHistoryWithDays(root, 365).entries) != 0 {
		t.Fatal("expired records restored after restart")
	}
}

func TestDev22HistorySettingsSave(t *testing.T) {
	root := t.TempDir()
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	cache, err := openWindowsStaging(root, store.Get)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	h := openHistory(root)
	h.add(entry{Name: "old", At: time.Now().Add(-49 * time.Hour)}, entry{Name: "recent", At: time.Now()})
	handle := desktopHandler(t.Context(), &desktop{cache: cache}, store, root, cache.Root(), h, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	q := command{Action: "limits", Value: `{"lanPort":18443,"cacheDays":2,"cacheMB":128,"relayThreads":2}`}
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(q); err == nil || len(h.entries) != 2 || store.Get().CacheRetentionDays != 7 {
		t.Fatal("failed settings save applied")
	}
	if err := os.Remove(store.Path() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(q); err != nil || len(h.entries) != 1 || h.entries[0].Name != "recent" {
		t.Fatal("did not prune on save", err)
	}
	task := transfer.Begin(t.Name(), 0, 1, "failed", "peer", 1, true)
	defer task.Release()
	task.Fail("test", nil)
	v := task.View()
	if err := h.maintain(store, v.Finished.Add(48*time.Hour-time.Nanosecond), false); err != nil || !slices.Contains(transfer.FailureIDs(), v.FailureID) {
		t.Fatal("early failure expiration", err)
	}
	if err := h.maintain(store, v.Finished.Add(48*time.Hour), false); err != nil || slices.Contains(transfer.FailureIDs(), v.FailureID) {
		t.Fatal("failed task retained", err)
	}
}

func TestDev22HistoryPrivateBodyOwnership(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	h.appendLocked(entry{At: time.Now()}, "private")
	path := filepath.Join(h.textDir(), h.entries[0].TextID)
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.clearLocked(h.version); err != nil {
		t.Fatal(err)
	}
	_ = openHistory(root)
	if b, err := os.ReadFile(path); err != nil || string(b) != "replacement" {
		t.Fatal("removed unrelated data with a private-looking name")
	}
}

func TestDev22HistoryUpgradeAndDiskFailure(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	at := time.Now().Add(-8 * 24 * time.Hour)
	h.add(entry{At: at, Name: "ordinary"}, entry{At: at, Sending: true, Name: "sent"})
	h.appendLocked(entry{At: at}, "private")
	id := h.entries[2].TextID
	if err := os.Mkdir(h.path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	h = openHistory(root)
	if rows, _ := h.snapshot(); len(rows) != 0 || h.warning == "" {
		t.Fatal("exposed expired records or silent write failure")
	}
	if !errors.Is(h.textAction(id, false, nil), errHistoryGone) {
		t.Fatal("expired body accessible")
	}
	h.lifetime = historyLifetime(30)
	if !errors.Is(h.textAction(id, false, nil), errHistoryGone) {
		t.Fatal("extending retention revived an expired body after an index write failure")
	}
	if _, err := os.Stat(filepath.Join(h.textDir(), id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("index failure prevented body cleanup")
	}
	if err := os.Remove(h.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	h = openHistory(root)
	if len(h.entries) != 0 || h.warning != "" {
		t.Fatal("old entries not pruned at startup")
	}
	if _, err := os.Stat(filepath.Join(h.textDir(), id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("body survived upgrade")
	}
}
