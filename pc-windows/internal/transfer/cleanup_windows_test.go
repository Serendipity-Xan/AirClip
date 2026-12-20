package transfer

import (
	"slices"
	"testing"
	"time"
)

func TestDev22FailureIdentityAndRetry(t *testing.T) {
	makeTask := func(peer string) *Task {
		v := BeginForPeer(t.Name(), 0, 1, "same", "same", 5, true, peer, "local")
		t.Cleanup(func() { v.Finish(false); v.Release() })
		return v
	}
	old := makeTask("a")
	old.Fail("old", nil)
	before := FailureIDs()
	x := makeTask("a")
	entered, finish := make(chan struct{}), make(chan struct{})
	x.Fail("again", func() { close(entered); <-finish })
	defer close(finish)
	v := x.View()
	if DismissFailures(before) == nil || ResolveFailure(v.ID, old.View().FailureID, "dismiss") == nil || ResolveFailure(v.ID, "", "dismiss") == nil {
		t.Fatal("stale selection accepted")
	}
	y := makeTask("b")
	y.Fail("same key", nil)
	if err := ResolveFailure(v.ID, y.View().FailureID, "dismiss"); err != nil {
		t.Fatal(err)
	}
	before = FailureIDs()
	if err := ResolveFailure(v.ID, v.FailureID, "retry"); err != nil {
		t.Fatal(err)
	}
	<-entered
	if DismissFailures(before) == nil || ResolveFailure(v.ID, v.FailureID, "dismiss") == nil || slices.Contains(FailureIDs(), v.FailureID) || x.View().FailureID != "" {
		t.Fatal("retry was dismissible")
	}
	ExpireFailures(v.Finished)
	registry.Lock()
	defer registry.Unlock()
	if !x.current() || y.current() {
		t.Fatal("wrong instance retained")
	}
}

func TestDev22FailureExpiry(t *testing.T) {
	job := Begin(t.Name(), 0, 1, "file", "peer", 1, true)
	defer job.Release()
	registry.Lock()
	job.v.Started = time.Now().Add(-40 * 24 * time.Hour)
	registry.Unlock()
	cleaned := make(chan struct{})
	job.RetryCleanup(func() { close(cleaned) })
	job.Fail("failed", func() { t.Error("unexpected retry") })
	v := job.View()
	if v.Finished.Before(v.Started.Add(39 * 24 * time.Hour)) {
		t.Fatal("aging from start")
	}
	ExpireFailures(v.Finished.Add(-time.Nanosecond))
	if !slices.Contains(FailureIDs(), v.FailureID) {
		t.Fatal("early expiry")
	}
	ExpireFailures(v.Finished)
	if slices.Contains(FailureIDs(), v.FailureID) {
		t.Fatal("late expiry")
	}
	select {
	case <-cleaned:
	case <-time.After(time.Second):
		t.Fatal("missing cleanup")
	}
}
