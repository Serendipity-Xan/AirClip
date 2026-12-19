package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/transfer"
)

func TestWindowsDisplayHandoff(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	w := &sendSelection{auth: f.store.Network(), peer: "phone", content: clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, deadline: time.Now().Add(time.Minute), stop: func() {}, choice: make(chan int, 1)}
	q.active = map[*sendSelection]context.CancelCauseFunc{w: func(error) {}}
	if err := q.begin(w); err != nil {
		t.Fatal(err)
	}
	q.publish(w, f.target, false)
	_, o, _, prep, _ := q.transferDisplay()
	if o == nil || o.DisplayID == "" || o.DisplayID == o.ID || len(prep) != 0 {
		t.Fatal("missing distinct wait display")
	}
	f.online.Store(false)
	p := f.target
	p.Online = false
	q.publish(w, p, true)
	next := q.waiting()
	if next == nil || next.DisplayID != o.DisplayID || next.ID == o.ID {
		t.Fatal("presence did not rotate decision only")
	}
	if err := q.decide(o.ID, true); !errors.Is(err, errSendChanged) {
		t.Fatal("old grant accepted")
	}
	if err := q.decide(next.ID, true); err != nil {
		t.Fatal(err)
	}
	_, o, _, prep, _ = q.transferDisplay()
	if o != nil || len(prep) != 1 || prep[0].DisplayID != next.DisplayID {
		t.Fatal("handoff lost selection identity")
	}
	if err := q.decide(next.ID, false); !errors.Is(err, errSendChanged) {
		t.Fatal("old cancel reached handoff")
	}
	const batch = "test-display-tracked"
	q.bindDisplay(w, batch)
	q.bindDisplay(w, "wrong-other-batch")
	_, _, _, prep, _ = q.transferDisplay()
	if len(prep) != 1 {
		t.Fatal("preparation disappeared before task exists")
	}
	task := transfer.Begin(batch, 0, 1, "sample.txt", "phone", 100, true)
	defer task.Finish(true)
	other := transfer.Begin("wrong-other-batch", 0, 1, "sample.txt", "phone", 100, true)
	defer other.Finish(true)
	_, _, _, prep, bindings := q.transferDisplay()
	if len(prep) != 0 || bindings[batch] != next.DisplayID || bindings["wrong-other-batch"] != "" {
		t.Fatal("display handoff did not bind exactly one batch")
	}
}

func TestWindowsDisplayAppendAndDraft(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	makeSelection := func() *sendSelection {
		paths := sampleSelection(t)
		info, err := clipboard.ApproveFiles(paths)
		if err != nil {
			t.Fatal(err)
		}
		return &sendSelection{auth: f.store.Network(), peer: "phone", content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: info, deadline: time.Now().Add(time.Minute), stop: func() {}, choice: make(chan int, 1)}
	}
	first, second := makeSelection(), makeSelection()
	if err := q.begin(first); err != nil {
		t.Fatal(err)
	}
	q.publish(first, f.target, true)
	before := q.waiting()
	if err := q.begin(second); err != nil {
		t.Fatal(err)
	}
	if second.displayID != first.displayID || q.waiting() != nil || first.displayPhase != "" {
		t.Fatal("append reused decision or lost display")
	}
	q.publish(second, f.target, true)
	after := q.waiting()
	if after == nil || after.DisplayID != before.DisplayID || after.ID == before.ID || len(second.approved) != 2 {
		t.Fatal("append identity mismatch")
	}
	if err := q.decide(before.ID, false); !errors.Is(err, errSendChanged) {
		t.Fatal("stale cancel reached merge")
	}
	q.drafts = openDraftShelf(t.TempDir(), f.store.Network())
	// Persist the exact captured synthetic batch as a draft and reopen from disk.
	if err := q.drafts.save(second, f.store.Network); err != nil {
		t.Fatal(err)
	}
	q.pending = nil
	rows := q.drafts.cards(f.store.Network())
	if len(rows) != 1 || rows[0].DisplayID != after.DisplayID || rows[0].ID == after.DisplayID {
		t.Fatal("draft identity mismatch")
	}
	q.drafts = openDraftShelf(q.drafts.dir, f.store.Network())
	w, err := q.drafts.restore(rows[0].ID, f.store.Network())
	if err != nil {
		t.Fatal(err)
	}
	if w.displayID != after.DisplayID {
		t.Fatal("restored draft changed display ID")
	}
	q.restoring = w.draftID
	_, _, drafts, prep, _ := q.transferDisplay()
	if len(drafts) != 0 || len(prep) != 1 || prep[0].DisplayID != after.DisplayID {
		t.Fatal("restore lookup lost original display")
	}
}
