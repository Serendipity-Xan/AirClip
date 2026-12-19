package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
)

func TestDraftUnsentOnly(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	dir := t.TempDir()
	q.drafts = openDraftShelf(dir, f.store.Network())
	// An explicit exit checkpoint can retain an unsent draft. A timer cannot.
	pending := &sendSelection{auth: f.store.Network(), peer: "phone", content: clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}}
	if err := q.drafts.save(pending, f.store.Network); err != nil {
		t.Fatal(err)
	}
	if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("timeout leaked a request")
	}
	c := f.store.Network()
	q.drafts = openDraftShelf(dir, c)
	rows := q.draftsList()
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	id := rows[0].ID
	w, err := q.drafts.restore(id, c)
	if err != nil || w.peer != "phone" || w.content.Text != "sample" {
		t.Fatal(err)
	}
	out := make(chan error, 1)
	go func() { _, err := q.dispatch(t.Context(), w); out <- err }()
	key := offerForTest(t, q, "")
	if q.decide(key, true) != nil {
		t.Fatal("expected explicit consent")
	}
	awaitOutcome(t, out, nil)
	if f.auth.Load() != 1 || f.pushes.Load() != 1 || len(q.draftsList()) != 0 {
		t.Fatal("wrong replay count")
	}
	if _, err = q.drafts.restore(id, c); !errors.Is(err, errDraftUnavailable) {
		t.Fatal("replayed a consumed intent")
	}
	done := beginSend(t, q, nil, time.Second)
	if q.decide(offerForTest(t, q, ""), false) != nil {
		t.Fatal("cancel")
	}
	awaitOutcome(t, done, context.Canceled)
	if len(q.draftsList()) != 0 {
		t.Fatal("cancel saved draft")
	}
}

func TestDraftNeverReplaysUnconfirmedDelivery(t *testing.T) {
	f := newSendFixture(t, false)
	f.lost = true
	q := f.queue()
	dir := t.TempDir()
	c := f.store.Network()
	q.drafts = openDraftShelf(dir, c)
	w := &sendSelection{peer: "phone", auth: c, content: clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}}
	if err := q.drafts.save(w, f.store.Network); err != nil {
		t.Fatal(err)
	}
	cards := q.draftsList()
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	done := make(chan string, 1)
	q.notify = func(title, body string) { done <- title }
	if err := q.draftAction(t.Context(), cards[0].ID, true); err != nil {
		t.Fatal(err)
	}
	key := offerForTest(t, q, "")
	if err := q.draftAction(t.Context(), cards[0].ID, true); err == nil {
		t.Fatal("duplicate resume")
	}
	if err := q.decide(key, true); err != nil {
		t.Fatal(err)
	}
	select {
	case title := <-done:
		if title != "AirClip 发送失败" {
			t.Fatal(title)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing status")
	}
	if f.pushes.Load() != 1 || len(openDraftShelf(dir, c).cards(c)) != 0 {
		t.Fatal("unconfirmed delivery became retryable")
	}
}

func TestDraftSnapshotPrivacyAndTTL(t *testing.T) {
	f := newSendFixture(t, false)
	c := f.store.Network()
	s := openDraftShelf(t.TempDir(), c)
	now := time.Now()
	s.now = func() time.Time { return now }
	png := []byte("unique synthetic snapshot 4353596")
	w := &sendSelection{peer: "phone", auth: c, content: clipboard.Content{Kind: clipboard.ContentImage, PNGBytes: png}}
	if err := s.save(w, f.store.Network); err != nil {
		t.Fatal(err)
	}
	rows := s.cards(c)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	id := rows[0].ID
	raw, err := os.ReadFile(s.path(id))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(png)
	if bytes.Contains(raw, encoded) || bytes.Contains(raw, png) || bytes.Contains(raw, []byte(c.Token)) {
		t.Fatal("plaintext persisted")
	}
	w.content.PNGBytes = []byte("new content")
	restored, err := s.restore(id, c)
	if err != nil || !bytes.Equal(restored.content.PNGBytes, png) {
		t.Fatal("did not recover the original screenshot", err)
	}
	for _, change := range []func(*config.Config){func(c *config.Config) { c.ServerURL += "/changed" }, func(c *config.Config) { c.Token += "2" }, func(c *config.Config) { c.HiddenDeviceIDs = []string{"phone"} }, func(c *config.Config) { c.Routes = nil; c.SendLANOnly = true }} {
		changed := c
		change(&changed)
		if _, e := s.restore(id, changed); e == nil {
			t.Fatal("restored to a different permission scope")
		}
	}
	now = now.Add(draftTTL)
	if len(s.cards(c)) != 0 {
		t.Fatal("expired task still available")
	}
	if _, e := os.Stat(s.path(id)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("expired snapshot remains")
	}
}
func TestDraftChangedFile(t *testing.T) {
	f := newSendFixture(t, false)
	c := f.store.Network()
	s := openDraftShelf(t.TempDir(), c)
	paths := sampleSelection(t)
	approved, err := clipboard.ApproveFiles(paths)
	if err != nil {
		t.Fatal(err)
	}
	w := &sendSelection{peer: "phone", auth: c, content: clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, approved: approved}
	if e := s.save(w, f.store.Network); e != nil {
		t.Fatal(e)
	}
	id := s.cards(c)[0].ID
	if _, e := s.restore(id, c); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(paths[0], []byte("change"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Chtimes(paths[0], approved[0].ModTime(), approved[0].ModTime()); e != nil {
		t.Fatal(e)
	}
	if _, e := s.restore(id, c); !errors.Is(e, errDraftSource) {
		t.Fatal("different content, same size and timestamp accepted")
	}
	if err := s.discard(id); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Clean(paths[0])); err != nil {
		t.Fatal("deleted source")
	}
}
