package api

import (
	"airclip/server/internal/config"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRouteHandshake(t *testing.T) {
	s := &Server{cfg: &config.Config{DataDir: t.TempDir()}}
	sync := func(body string) map[string]pairRoute {
		w := httptest.NewRecorder()
		s.syncRoutes(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		var result struct{ Routes map[string]pairRoute }
		if err := json.Unmarshal(w.Body.Bytes(), &result); w.Code != 200 || err != nil {
			t.Fatal(w.Code, err)
		}
		return result.Routes
	}
	a := sync(`{"device":"a","changes":{"b":{"edit":4}}}`)["b"]
	if a.Waiting != "b" || a.Revision != 1 {
		t.Fatal(a)
	}
	if len(sync(`{"device":"c"}`)) != 0 {
		t.Fatal("leaked unrelated pair")
	}
	b := sync(`{"device":"b","changes":{"a":{"rev":0,"edit":1}}}`)["a"]
	if b != a {
		t.Fatal("stale write", b)
	}
	if sync(`{"device":"b","changes":{"a":{"rev":1}}}`)["a"].Waiting != "" {
		t.Fatal("ack failed")
	}
	s = &Server{cfg: s.cfg}
	if p := sync(`{"device":"a"}`)["b"]; p.Waiting != "" || p.Mask != 4 {
		t.Fatal(p)
	}
}
