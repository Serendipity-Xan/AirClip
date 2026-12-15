package api

import (
	"airclip/server/internal/config"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPolicyMixedVersionsAndRestart(t *testing.T) {
	s := &Server{cfg: &config.Config{DataDir: t.TempDir()}}
	exchange := func(body string) (map[string]routePolicy, map[string]pairRoute) {
		t.Helper()
		w := httptest.NewRecorder()
		s.syncRoutes(w, httptest.NewRequest("POST", "/api/v1/routes", strings.NewReader(body)))
		var reply struct {
			Version  int
			Policies map[string]routePolicy
			Routes   map[string]pairRoute
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != 200 || reply.Version != 2 {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return reply.Policies, reply.Routes
	}
	const a = `{"version":2,"device":"a","policies":{"b":{"mask":1,"source":"a","a":1,"at":10000}}}`
	const b = `{"version":2,"device":"b","policies":{"a":{"mask":4,"source":"b","b":1,"at":20000}}}`
	exchange(a)
	exchange(b)
	s = &Server{cfg: s.cfg}
	p, r := exchange(a)
	if p["b"].Mask != 4 || r["b"].Revision != 2 {
		t.Fatal(p, r)
	}
	_, r = exchange(`{"device":"a","changes":{"b":{"rev":2,"edit":2}}}`)
	if r["b"].Waiting != "" || r["b"].Mask != 2 {
		t.Fatal(r)
	}
	p, _ = exchange(b)
	if p["a"].Mask != 2 || p["a"].Source != "a" {
		t.Fatal(p)
	}
	p, r = exchange(`{"device":"third","version":2}`)
	if len(p)+len(r) != 0 {
		t.Fatal("pair leaked")
	}
}
func TestPolicySimultaneousOfflineEdits(t *testing.T) {
	var pair pairRoute
	a := routePolicy{Mask: 1, Source: "a", A: 1, At: 30000}
	b := routePolicy{Mask: 4, Source: "b", B: 1, At: 30001}
	pair.receive("a", "b", a)
	pair.receive("b", "a", b)
	if pair.Policy != a || pair.Other != b {
		t.Fatal(pair)
	}
	a.A++
	a.B = 1
	pair.receive("a", "b", a)
	pair.receive("b", "a", b)
	if pair.Policy != a || pair.Other.Mask != 0 {
		t.Fatal(pair)
	}
}
