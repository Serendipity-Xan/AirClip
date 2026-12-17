package config

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRouteSyncRejectsReusedGroup(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	s := syncTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-resume
		io.WriteString(w, `{"routes":{"phone":{"rev":1,"mask":4}}}`)
	})
	original := s.Get()
	done := make(chan error, 1)
	go func() { done <- s.SyncRoutes(context.Background()) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("no request: %v", err)
	}
	for _, token := range []string{"other", original.Token} {
		if _, err := s.Update(func(c *Config) { c.Token = token }); err != nil {
			close(resume)
			t.Fatal(err)
		}
	}
	s.OnChange(func(Config) { t.Error("stale poll wrote settings") })
	close(resume)
	if err := <-done; err != nil || len(s.Get().Routes) != 0 {
		t.Fatal("old reply survived group switch", err, s.Get().Routes)
	}
}

func TestRouteSyncForRequiresActiveSnapshot(t *testing.T) {
	var calls atomic.Int32
	s := syncTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"routes":{"phone":{"rev":1,"mask":4}}}`)
	})
	cfg := s.Get()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.SyncRoutesFor(canceled, cfg); err != context.Canceled {
		t.Fatal(err)
	}
	for _, reason := range []string{"group", "server", "disconnected"} {
		stale := cfg
		switch reason {
		case "group":
			stale.GroupGeneration++
		case "server":
			stale.ServerURL += "/old"
		case "disconnected":
			stale.Disconnect = true
		}
		if err := s.SyncRoutesFor(context.Background(), stale); err != nil {
			t.Fatal(reason, err)
		}
	}
	if calls.Load() != 0 || len(s.Get().Routes) != 0 {
		t.Fatal("obsolete poll made a request")
	}
	if err := s.SyncRoutesFor(context.Background(), cfg); err != nil || calls.Load() != 1 || s.Get().Routes["phone"].Mask != Relay {
		t.Fatal("current poll failed", err)
	}
}

func TestUnchangedPolicyOnlyReadsDuringDelivery(t *testing.T) {
	s := syncTestStore(t, http.NotFound)
	p := s.PeerPolicy("phone")
	s.OnChange(func(Config) { t.Error("unchanged policy wrote settings") })
	s.GroupLock.RLock()
	defer s.GroupLock.RUnlock()
	if got, err := s.ExchangePolicy(context.Background(), s.Get(), "phone", p); err != nil || got != p {
		t.Fatal(got, err)
	}
}

// Signal when the initial check has passed so cancellation is deterministic
// while the writer is held out of the configuration transaction.
type routeCheckContext struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *routeCheckContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestExchangePolicyCancelQueuedWriter(t *testing.T) {
	s := syncTestStore(t, http.NotFound)
	cfg := s.Get()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observed := &routeCheckContext{Context: ctx, checked: make(chan struct{})}
	s.OnChange(func(Config) { t.Error("cancelled writer changed settings") })
	done := make(chan error, 1)
	s.GroupLock.RLock()
	go func() {
		_, err := s.ExchangePolicy(observed, cfg, "phone", Policy{Mask: Local, Source: "phone"})
		done <- err
	}()
	<-observed.checked
	cancel()
	s.GroupLock.RUnlock()
	if err := <-done; err != context.Canceled || len(s.Get().Routes) != 0 {
		t.Fatal("cancelled writer committed", err)
	}
}
