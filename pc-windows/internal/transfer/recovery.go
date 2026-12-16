package transfer

import (
	"context"
	"errors"
	"time"
)

func (t *Task) Note(message string) {
	registry.Lock()
	defer registry.Unlock()
	if t.live() {
		t.v.Note = message
	}
}

func (t *Task) Fallback(reason string) {
	registry.Lock()
	defer registry.Unlock()
	t.v.Fallback = reason
}

// Cleanup belongs to an abandoned partial file. Retry takes ownership of it.
func (t *Task) RetryCleanup(clean func()) {
	registry.Lock()
	defer registry.Unlock()
	t.cleanup = clean
}

func (t *Task) Fail(reason string, retry func()) {
	registry.Lock()
	defer registry.Unlock()
	if t.live() {
		t.fail(reason, retry)
	}
}

func (t *Task) fail(reason string, retry func()) {
	t.local, t.v.Note, t.retry = Failed, reason, retry
	t.signal()
}

// ConfirmWAN is deliberately separate from remote pause/resume commands.
// Only a decision made on the sending desktop can allow this transition.
func (t *Task) ConfirmWAN(ctx context.Context) bool {
	registry.Lock()
	if !t.live() || t.choice != nil || !t.v.Sending {
		registry.Unlock()
		return false
	}
	choice := make(chan bool, 1)
	t.choice = choice
	registry.Unlock()
	defer func() { registry.Lock(); t.choice = nil; registry.Unlock() }()
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	for {
		registry.Lock()
		live, change := t.live(), t.changed
		registry.Unlock()
		if !live {
			return false
		}
		select {
		case yes := <-choice:
			return yes && ctx.Err() == nil && t.State() != Cancelled
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		case <-change:
		}
	}
}

func Resolve(id, action string) error {
	registry.Lock()
	defer registry.Unlock()
	t := registry.tasks[id]
	stale := errors.New("任务状态已变化，请刷新后再试")
	if t == nil || t.retrying {
		return stale
	}
	if t.live() && t.choice != nil && (action == "allowWAN" || action == "denyWAN") {
		select {
		case t.choice <- action == "allowWAN":
			return nil
		default:
			return stale
		}
	}
	if t.local != Failed {
		return stale
	}
	switch action {
	case "dismiss":
		delete(registry.tasks, id)
		if t.cleanup != nil {
			go t.cleanup()
		}
	case "retry":
		if t.retry == nil {
			return stale
		}
		t.retrying = true
		go func() {
			t.retry()
			registry.Lock()
			t.retrying = false
			registry.Unlock()
		}()
	default:
		return stale
	}
	return nil
}
