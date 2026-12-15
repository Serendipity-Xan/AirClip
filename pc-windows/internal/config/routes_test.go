package config

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteAcknowledgementAndLocalAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/api/v1/routes" || strings.Contains(string(data), "10.0.0.8") || strings.Contains(string(data), "private alias") {
			t.Error("local metadata in sync")
		}
		if strings.Contains(string(data), `"edit":4`) {
			io.WriteString(w, `{"routes":{"phone":{"mask":4,"rev":1,"waiting":"phone"}}}`)
		} else {
			io.WriteString(w, `{"routes":{"phone":{"mask":4,"rev":1,"waiting":""}}}`)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "settings.json")
	s, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(func(c *Config) {
		c.ServerURL = server.URL
		c.DeviceID = "pc"
		c.Token = "sample"
		c.Routes = map[string]Route{"phone": {Edit: 4, Name: "private alias", Address: "10.0.0.8:18443"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SyncRoutes(context.Background()); err != nil || s.Get().Allowed("phone") != Relay || !s.Get().Routes["phone"].Pending() {
		t.Fatal("pending must not block transmission", err)
	}
	s, err = NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SyncRoutes(context.Background()); err != nil || s.Get().Allowed("phone") != Relay || s.Get().Routes["phone"].Address != "10.0.0.8:18443" {
		t.Fatal("did not restore pair", err)
	}
	c := s.Get()
	if !c.Accept("phone", "batch", 3, Relay) {
		t.Fatal("receive denied")
	}
	c.Routes["phone"] = Route{Mask: Local}
	if !c.Accept("phone", "batch", 3, Relay) || c.Accept("phone", "new", 3, Relay) {
		t.Fatal("batch policy not respected")
	}
}

func TestPairLimits(t *testing.T) {
	c := Config{ServerURL: "https://example.invalid", SendLANOnly: true, Routes: map[string]Route{"a": {Mask: Relay}, "b": {Mask: Direct, Waiting: "b"}, "c": {Mask: Local | Direct}, "d": {Edit: Relay}}}
	if c.Allowed("a") != Relay || c.Allowed("b") != Direct || c.Allowed("c") != 3 || c.Allowed("d") != Relay || c.Allowed("other") != Local {
		t.Fatal("pair selection")
	}
	c.Disconnect = true
	if c.Allowed("a") != 0 || c.Allowed("c") != Local {
		t.Fatal("server disconnect")
	}
}
