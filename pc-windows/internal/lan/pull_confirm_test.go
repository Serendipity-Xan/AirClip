package lan

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestLivePullTicketBoundAndConsumed(t *testing.T) {
	const confirm = "/api/v1/lan/clipboard/confirm"
	const pending = "/api/v1/lan/clipboard/pending"
	cfg := config.Config{DeviceID: "dest", Token: "synthetic"}
	srv := Server{getConfig: func() config.Config { return cfg }}
	var valid atomic.Bool
	valid.Store(true)
	changed := errors.New("changed")
	issue := func() *PullTicket {
		ticket := NewPullTicket("source", "dest", "127.0.0.1:123", func(config.Config) error {
			if !valid.Load() {
				return changed
			}
			return nil
		})
		t.Cleanup(ticket.Close)
		return ticket
	}
	check := func(ticket *PullTicket, path string, edit func(*http.Request)) int {
		r := httptest.NewRequest(http.MethodHead, path, nil)
		r.RemoteAddr = "127.0.0.1:555"
		r.Header.Set("Authorization", "Bearer synthetic")
		r.Header.Set(protocol.HeaderFromID, "source")
		r.Header.Set(protocol.HeaderToID, "dest")
		r.Header.Set(PullIDHeader, ticket.ID)
		if edit != nil {
			edit(r)
		}
		rr := httptest.NewRecorder()
		srv.handlePullConfirm(rr, r)
		if rr.Body.Len() != 0 {
			t.Error("unexpected content")
		}
		return rr.Code
	}
	ticket := issue()
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Method = http.MethodGet },
		func(r *http.Request) { r.RequestURI += "?id=1" },
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Add(PullIDHeader, ticket.ID) },
		func(r *http.Request) { r.Header.Set(protocol.HeaderFromID, "other") },
		func(r *http.Request) { r.Header.Set(protocol.HeaderToID, "other") },
		func(r *http.Request) { r.RemoteAddr = "127.0.0.2:555" },
		func(r *http.Request) { r.ContentLength = 1 },
	} {
		if check(ticket, confirm, edit) != 403 {
			t.Fatal("unbound confirm")
		}
	}
	if check(ticket, pending, nil) != 204 || check(ticket, pending, nil) != 403 {
		t.Fatal("duplicate prompt")
	}
	var claims atomic.Int32
	var group sync.WaitGroup
	for i := 0; i < 16; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if check(ticket, confirm, nil) == 204 {
				claims.Add(1)
			}
		}()
	}
	group.Wait()
	if claims.Load() != 1 {
		t.Fatal("not one-shot")
	}
	ticket.CancelWaiting(func() error { return changed }, func(error) { t.Fatal("already started") })
	later := issue()
	if check(later, pending, nil) != 204 {
		t.Fatal("not pending")
	}
	var canceled error
	later.CancelWaiting(func() error { return changed }, func(err error) { canceled = err })
	if canceled != changed || check(later, confirm, nil) != 403 {
		t.Fatal("late confirmation")
	}
	next := issue()
	valid.Store(false)
	if check(next, confirm, nil) != 403 {
		t.Fatal("revoked")
	}
	valid.Store(true)
	if check(next, confirm, nil) != 403 {
		t.Fatal("restored")
	}
	closed := issue()
	closed.Close()
	if check(closed, confirm, nil) != 403 {
		t.Fatal("stale ticket")
	}
}
