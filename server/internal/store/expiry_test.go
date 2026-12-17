package store

import (
	"airclip/server/internal/protocol"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestSupersededClipboardDoesNotReturnOnRelease(t *testing.T) {
	s, err := NewOfflineStore(t.TempDir(), 100, 200, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	save := func(id string) {
		t.Helper()
		m := protocol.TransferMeta{TransferID: id, FromDeviceID: "a", ToDeviceID: "b", Size: 3,
			Kind: protocol.KindText, SyncSource: protocol.SyncSourceClipboard}
		if _, err := s.Save(t.Context(), m, strings.NewReader("abc")); err != nil {
			t.Fatal(err)
		}
	}
	save("old")
	_, f, release, err := s.ClaimOpen("old", true)
	if err != nil {
		t.Fatal(err)
	}
	save("new")
	f.Close()
	release()
	if items := s.PendingForDevice("b"); len(items) != 1 || items[0].TransferID != "new" {
		t.Fatal(items)
	}
	if count, size := s.Stats(); count != 1 || size != 3 {
		t.Fatalf("unexpected quota after release: %d items / %d bytes", count, size)
	}
}

func TestExpiryDuringActivePullAndRevoke(t *testing.T) {
	s, e := NewOfflineStore(t.TempDir(), 100, 200, time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().Truncate(time.Second)
	s.SetClock(func() time.Time { return now })
	m := protocol.TransferMeta{TransferID: "file1", BatchID: "a", FromDeviceID: "a", ToDeviceID: "b", Size: 3}
	if _, e := s.Save(context.Background(), m, strings.NewReader("abc")); e != nil {
		t.Fatal(e)
	}
	if rows := s.OutgoingFor("a"); len(rows) != 1 || rows[0].ExpiresAt != now.Add(time.Hour).Unix() {
		t.Fatal(rows)
	}
	_, f, release, e := s.ClaimOpen("file1", true)
	if e != nil {
		t.Fatal(e)
	}
	if err := s.AckLegacy("file1"); err != ErrOfflineInProgress {
		t.Fatalf("legacy ACK during negotiated download: %v", err)
	}
	now = now.Add(time.Hour)
	if s.CleanExpired() != 0 || !s.ExpiredPull("a", 0) {
		t.Fatal("lost active pull")
	}
	if _, err := s.Revoke("file1", "a"); err != ErrOfflineInProgress {
		t.Fatalf("revoke during active pull: %v", err)
	}
	if len(s.OutgoingFor("a")) != 0 {
		t.Fatal("expired item still advertised")
	}
	body, e := io.ReadAll(f)
	f.Close()
	release()
	if e != nil || string(body) != "abc" || len(s.OutgoingFor("a")) > 0 {
		t.Fatal(e)
	}
	if _, e := s.Save(context.Background(), m, strings.NewReader("abc")); e != nil {
		t.Fatal(e)
	}
	if _, err := s.Revoke("file1", "b"); err != ErrOfflineNotFound {
		t.Fatal("wrong owner")
	}
	if _, err := s.Revoke("file1", "a"); err != nil {
		t.Fatal("revoke")
	}
}
