package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

func TestDev22HistoryClear(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	handle := desktopHandler(t.Context(), &desktop{}, store, root, root, h, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	path := filepath.Join(root, "received.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	h.received(receiver.DeliveryEvent{Paths: []string{path}, HistoryText: "synthetic"})
	body := filepath.Join(h.textDir(), h.entries[0].TextID)
	h.add(entry{Path: path, Sending: true, At: time.Now()})
	begin := func(i int) *transfer.Task {
		v := transfer.Begin(t.Name(), i, 4, "same", "peer", 100, true)
		t.Cleanup(func() { v.Finish(false); v.Release() })
		return v
	}
	live, paused, dead, failed := begin(0), begin(1), begin(2), begin(3)
	if err := paused.Control(transfer.Paused); err != nil {
		t.Fatal(err)
	}
	dead.Fail("not retryable", nil)
	failed.Fail("retryable", func() { t.Error("retried") })
	review := func() command {
		r, err := handle(command{Action: "review"})
		if err != nil {
			t.Fatal(err)
		}
		data := r.(objectMap)
		if data["count"] != len(h.entries) || data["failed"] != len(transfer.FailureIDs()) {
			t.Fatal("wrong preview")
		}
		return command{Action: "clear", Token: data["token"].(string)}
	}
	q := review()
	h.add(entry{At: time.Now()})
	if _, err := handle(q); err == nil {
		t.Fatal("cleared concurrent addition")
	}
	q = review()
	old := dead.View()
	dead = begin(2)
	dead.Fail("replacement", nil)
	if _, err := handle(q); err == nil {
		t.Fatal("cleared replacement")
	}
	if _, err := handle(command{Action: "resolve", ID: old.ID, Value: old.FailureID, State: "dismiss"}); err == nil {
		t.Fatal("stale single removal")
	}
	if err := os.Mkdir(h.path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(review()); err == nil || !slices.Contains(transfer.FailureIDs(), failed.View().FailureID) || len(h.entries) != 3 {
		t.Fatal("lost data on failed write")
	}
	if _, err := os.Stat(body); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	q = review()
	if _, err := handle(q); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(q); err == nil {
		t.Fatal("replayed clear")
	}
	if len(transfer.FailureIDs()) != 0 || live.State() != transfer.Running || paused.State() != transfer.Paused || len(openHistory(root).entries) != 0 {
		t.Fatal("invalid post-clear state")
	}
	if _, err := os.Stat(body); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("body retained")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "original" {
		t.Fatal("original changed")
	}
}

func TestDev22HistoryBlockedBody(t *testing.T) {
	root := t.TempDir()
	h := openHistory(root)
	h.received(receiver.DeliveryEvent{HistoryText: "synthetic"})
	id := h.entries[0].TextID
	path := filepath.Join(h.textDir(), id)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := h.review(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.clearReviewed(r["token"].(string), nil); !errors.Is(err, errBodyCleanup) {
		t.Fatal("partial cleanup not reported", err)
	}
	if !errors.Is(h.textAction(id, false, nil), errHistoryGone) {
		t.Fatal("orphan still accessible")
	}
	f.Close()
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.maintain(store, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan not retried")
	}
}
