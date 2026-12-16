package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"airclip/server/internal/config"
)

func TestRouteSyncBothDirectionsWithLegacyDesktopDecoder(t *testing.T) {
	s := &Server{cfg: &config.Config{DataDir: t.TempDir()}}
	type oldDesktopRoute struct {
		A, B, Rev int64
		Mask      int
		Waiting   string
	}
	poll := func(peer, body string) (oldDesktopRoute, routePolicy) {
		t.Helper()
		w := httptest.NewRecorder()
		s.syncRoutes(w, httptest.NewRequest("POST", "/api/v1/routes", strings.NewReader(body)))
		var answer struct {
			Routes   map[string]oldDesktopRoute
			Policies map[string]routePolicy
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != 200 {
			t.Fatalf("desktop cannot read response: %v %s", err, w.Body)
		}
		var raw struct{ Routes map[string]map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw.Routes[peer]) != 3 {
			t.Fatalf("unexpected storage fields: %s", w.Body)
		}
		return answer.Routes[peer], answer.Policies[peer]
	}
	const pc = `{"device":"pc","version":2,"policies":{"phone":{"source":"pc","a":1,"b":0,"at":100,"mask":1}}}`
	const phone = `{"device":"phone","version":2,"policies":{"pc":{"source":"phone","a":1,"b":1,"at":90,"mask":6}}}`
	if r, _ := poll("phone", pc); r.Waiting != "phone" || r.Rev != 1 {
		t.Fatal(r)
	}
	if _, p := poll("pc", `{"device":"phone","version":2}`); p.Mask != 1 || p.A != 1 {
		t.Fatal(p)
	}
	if r, p := poll("pc", phone); r.Waiting != "pc" || r.Rev != 2 || p.Mask != 6 {
		t.Fatal(r, p)
	}
	if r, p := poll("phone", pc); r.Waiting != "pc" || p.Source != "phone" || p.Mask != 6 {
		t.Fatal(r, p)
	}
	poll("phone", `{"device":"pc","version":2,"policies":{"phone":{"source":"phone","a":1,"b":1,"at":90,"mask":6}}}`)
	if r, _ := poll("pc", phone); r.Waiting != "" || r.Rev != 2 {
		t.Fatal(r)
	}
}
