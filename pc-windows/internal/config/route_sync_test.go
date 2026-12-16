package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func syncTestStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	s, err := NewStore(filepath.Join(t.TempDir(), "settings.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(func(c *Config) {
		c.DeviceID, c.ServerURL, c.SendLANOnly = "pc", server.URL, true
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The original server includes string device IDs at routes.*.a/b and integer
// clocks at policies.*.a/b. A single non-empty row used to fail the whole poll.
func TestRouteSyncPublicControlWithLANOnly(t *testing.T) {
	var calls atomic.Int32
	s := syncTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Policies map[string]Policy }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		p := req.Policies["phone"]
		switch calls.Add(1) {
		case 1:
			if p.Mask != Local || p.A+p.B != 0 {
				t.Error(p)
			}
			io.WriteString(w, `{"version":2,"routes":{"phone":{"a":"pc","b":"phone","rev":5,"mask":6,"waiting":"pc"}},"policies":{"phone":{"a":0,"b":1,"at":10,"source":"phone","mask":6}}}`)
		case 2, 3:
			if p.Mask != Local || p.A != 1 || p.B != 1 || p.Source != "pc" {
				t.Error(p)
			}
			waiting := "phone"
			if calls.Load() == 3 {
				waiting = ""
			}
			json.NewEncoder(w).Encode(map[string]any{"version": 2, "policies": req.Policies, "routes": map[string]any{
				"phone": map[string]any{"rev": 6, "mask": Local, "waiting": waiting},
			}})
		default:
			t.Error("server contacted while disconnected")
		}
	})
	s.PeerPolicy("phone")
	poll := func() Route {
		t.Helper()
		if err := s.SyncRoutes(context.Background()); err != nil {
			t.Fatal(err)
		}
		return s.Get().Routes["phone"]
	}
	if r := poll(); r.Effective() != Direct|Relay || r.Source != "phone" || r.Pending() {
		t.Fatal(r)
	}
	if _, err := s.Update(func(c *Config) { c.SetRoute("phone", Local, "") }); err != nil {
		t.Fatal(err)
	}
	if r := poll(); r.Waiting != "phone" || r.Edit != 0 || s.Get().Allowed("phone") != Local {
		t.Fatal(r)
	}
	if r := poll(); r.Pending() || r.Revision != 6 {
		t.Fatal(r)
	}
	if _, err := s.Update(func(c *Config) { c.Disconnect = true }); err != nil {
		t.Fatal(err)
	}
	poll()
}

func TestRouteSyncConcurrentChanges(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		var s *Store
		started, resume := make(chan struct{}), make(chan struct{})
		s = syncTestStore(t, func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-resume
			io.WriteString(w, `{"version":2,"routes":{"phone":{"rev":1,"mask":4},"other":{"rev":1,"mask":2}},"policies":{"phone":{"mask":4,"a":0,"b":1,"source":"phone"},"other":{"mask":2,"a":1,"b":0,"source":"other"}}}`)
		})
		done := make(chan error, 1)
		go func() { done <- s.SyncRoutes(context.Background()) }()
		select {
		case <-started:
		case err := <-done:
			t.Fatalf("no request: %v", err)
		}
		_, err := s.Update(func(c *Config) {
			c.SetRoute("phone", Local, "10.0.0.1:18443")
			c.Disconnect = disconnect
		})
		close(resume)
		if pollErr := <-done; err != nil || pollErr != nil {
			t.Fatal(err, pollErr)
		}
		rows := s.Get().Routes
		if r := rows["phone"]; r.Edit != Local || r.A != 1 || r.Address == "" || r.Conflict != 0 {
			t.Fatal("lost concurrent edit", r)
		}
		if other, ok := rows["other"]; ok == disconnect || ok && other.Mask != Direct {
			t.Fatal("wrong peer applied", disconnect, other)
		}
	}
}

func TestRouteSyncHTTPFailureIsActionable(t *testing.T) {
	s := syncTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private body", http.StatusUnauthorized)
	})
	err := s.SyncRoutes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "private body") {
		t.Fatal(err)
	}
}
