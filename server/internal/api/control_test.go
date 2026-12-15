package api

import (
	"airclip/server/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestControlOwnership(t *testing.T) {
	var c controlStore
	if c.exchange("batch:0", "send", "paused") != "running" || c.exchange("batch:0", "receive", "running") != "paused" {
		t.Fatal("peer pause lost")
	}
	if c.exchange("batch:1", "receive", "running") != "running" {
		t.Fatal("affected another file")
	}
	if c.exchange("batch:0", "send", "running") != "running" {
		t.Fatal("resume failed")
	}
	if c.exchange("batch:0", "receive", "cancelled") != "cancelled" || c.exchange("batch:0", "send", "running") != "cancelled" {
		t.Fatal("resurrected cancelled file")
	}
}
func TestOfflineTTLUpdate(t *testing.T) {
	srv, err := NewServer(&config.Config{DataDir: t.TempDir(), OfflineTTL: 24 * time.Hour, MaxOfflineFileBytes: 1 << 26, MaxOfflineTotalBytes: 1 << 28}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown()
	req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"max_offline_mb":50,"offline_ttl_seconds":10800}`))
	w := httptest.NewRecorder()
	srv.handleUpdateServerConfig(w, req)
	if w.Code != 200 || srv.offline.TTL() != 3*time.Hour {
		t.Fatal(w.Body.String())
	}
	s, err := NewServer(srv.cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	if s.offline.TTL() != 3*time.Hour {
		t.Fatal("retention not restored")
	}
}
