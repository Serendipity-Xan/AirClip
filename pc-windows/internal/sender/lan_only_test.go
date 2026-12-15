package sender

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConfiguredLANOnlyRejectsStaleOnlineFallback(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected relay request"); w.WriteHeader(500) }))
	defer relay.Close()
	s := New(func() config.Config {
		return config.Config{DeviceID: "pc", Token: "test", ServerURL: relay.URL, SendLANOnly: true}
	})
	if _, err := s.SendText(context.Background(), protocol.DeviceInfo{DeviceID: "phone", Online: true}, "test", protocol.SyncSourceClipboard); err == nil {
		t.Fatal("expected failure")
	}
}

func TestLANOnlyDoesNotUploadOnFailedProbe(t *testing.T) {
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected relay request"); w.WriteHeader(500) }))
	defer relay.Close()
	s := New(func() config.Config { return config.Config{DeviceID: "pc", Token: "test", ServerURL: relay.URL} })
	_, err := s.SendText(context.Background(), protocol.DeviceInfo{DeviceID: "phone", Online: true, LANOnly: true}, "hello", protocol.SyncSourceClipboard)
	if err == nil {
		t.Fatal("expected LAN error")
	}
}
