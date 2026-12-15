package config

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestPolicyConflictAndLastEdit(t *testing.T) {
	const now int64 = 1800000000000
	old := Route{Mask: Local, Source: "pc", A: 1, At: now - 10000, Address: "10.0.0.8:18443", Fingerprint: "private"}
	phone := Policy{Mask: Relay, Source: "phone", B: 1, At: now}
	got := merge(old, "pc", "phone", phone, now)
	if got.Effective() != Relay || got.Source != "phone" || got.Address != old.Address || got.Fingerprint != old.Fingerprint {
		t.Fatal(got)
	}
	if got != merge(got, "pc", "phone", old.policy("pc", "phone"), now) {
		t.Fatal("stale edit won")
	}
	for _, stamp := range []int64{now - 10001, now + 300001, 0} {
		phone.At = stamp
		r := merge(old, "pc", "phone", phone, now)
		if r.Conflict != Relay || r.Effective() != Local {
			t.Fatal(r)
		}
		c := Config{DeviceID: "pc", ServerURL: "https://example.invalid", Routes: map[string]Route{"phone": r}}
		c.SetRoute("phone", Local, old.Address)
		fixed := c.Routes["phone"]
		if fixed.Conflict != 0 || fixed.A != 2 || fixed.B != 1 || c.Allowed("phone") != Local || !c.Accept("phone", "", 1, Local) || c.Accept("phone", "", 1, Relay) {
			t.Fatal(fixed)
		}
		if merge(fixed, "pc", "phone", phone, now) != fixed {
			t.Fatal("conflict reappeared")
		}
	}
	phone.A = 1
	phone.At = now - 30000
	if merge(old, "pc", "phone", phone, now).Effective() != Relay {
		t.Fatal("clock skew trumped causal edit")
	}
}

func TestPairInitializationAndOfflineEdit(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "pc.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(func(c *Config) { c.DeviceID = "win"; c.SendLANOnly = true })
	if err != nil {
		t.Fatal(err)
	}
	if p := s.PeerPolicy("phone"); p.Mask != Local || p.Source != "win" || p.A+p.B != 0 {
		t.Fatal(p)
	}
	_, err = s.Update(func(c *Config) { c.SendLANOnly = false })
	if err != nil {
		t.Fatal(err)
	}
	if s.PeerPolicy("phone").Mask != Local || s.PeerPolicy("other").Mask != 7 {
		t.Fatal("default changed an existing pair")
	}
	_, err = s.Update(func(c *Config) { c.SetRoute("phone", Local|Relay, "10.0.0.8:18443"); c.Disconnect = true })
	if err != nil {
		t.Fatal(err)
	}
	p := s.PeerPolicy("phone")
	if s.Get().Allowed("phone") != Local || p.Mask != 5 || p.B != 1 {
		t.Fatal(p)
	}
	if err := s.MergePolicy("phone", p); err != nil || s.Get().Routes["phone"].Pending() {
		t.Fatal("peer ack", err)
	}
}

func TestLegacyServiceCannotUndoDirectSync(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"routes":{"phone":{"mask":4,"rev":8}}}`)
	}))
	defer srv.Close()
	s, err := NewStore(filepath.Join(t.TempDir(), "pc.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Update(func(c *Config) {
		c.ServerURL = srv.URL
		c.DeviceID = "win"
		c.Routes = map[string]Route{"phone": {Mask: Local, Source: "phone", A: 2, Revision: 8}}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncRoutes(context.Background()); err != nil || s.Get().Allowed("phone") != Local || s.Get().Routes["phone"].Edit != Local {
		t.Fatal(s.Get().Routes, err)
	}
}
