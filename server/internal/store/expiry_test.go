package store

import (
	"airclip/server/internal/protocol"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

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
	_, f, release, e := s.ClaimOpen("file1")
	if e != nil {
		t.Fatal(e)
	}
	now = now.Add(time.Hour)
	if s.CleanExpired() != 0 || !s.ExpiredPull("a", 0) {
		t.Fatal("lost active pull")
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
	if _, ok := s.Revoke("file1", "b"); ok {
		t.Fatal("wrong owner")
	}
	if _, ok := s.Revoke("file1", "a"); !ok {
		t.Fatal("revoke")
	}
}
