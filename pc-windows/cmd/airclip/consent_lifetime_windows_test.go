package main

import (
	"airclip/pc-windows/internal/config"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDev18RevokedServerPolicyCannotAuthorize(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/routes" || r.Method != http.MethodPost {
			t.Errorf("unexpected request after revocation: %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"routes":{"phone":{"rev":8,"mask":1}}}`)
	}))
	defer srv.Close()
	c, err := f.store.Update(func(c *config.Config) { c.ServerURL = srv.URL })
	if err != nil {
		t.Fatal(err)
	}
	w := &sendSelection{peer: "phone", auth: c}
	if err := q.checkPublic(t.Context(), w, true); !errors.Is(err, errSendChanged) || f.store.Network().Allowed("phone") != config.Local {
		t.Fatal("server policy not applied", err)
	}
}

// The native UI is stubbed. Exercise the production offer refresh and cancel
// path with both real loopback rosters beyond the old first-send deadline.
func TestDev18ConsentOutlivesLegacyWait(t *testing.T) {
	for _, online := range []bool{false, true} {
		name := "storage"
		if online {
			name = "public"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSendFixture(t, online)
			q := f.queue()
			done := beginSend(t, q, nil, 15*time.Second)
			key := offerForTest(t, q, "")
			start := time.Now()
			select {
			case err := <-done:
				t.Fatalf("premature completion: %v", err)
			case <-time.After(15500 * time.Millisecond):
			}
			o := q.waiting()
			if o == nil || o.ID != key || o.CanWAN != online || o.CanStore == online || o.Seconds != 0 {
				t.Fatalf("offer changed: %+v", o)
			}
			if err := q.chooseRoute(key, 0); err != nil {
				t.Fatal(err)
			}
			awaitOutcome(t, done, context.Canceled)
			if f.auth.Load() != 0 || f.offers.Load() != 0 || f.pushes.Load() != 0 || q.waiting() != nil {
				t.Fatal("cancel left active work")
			}
			t.Logf("offer=%s elapsedMs=%d cancelled=true uploads=0", name, time.Since(start).Milliseconds())
		})
	}
}
