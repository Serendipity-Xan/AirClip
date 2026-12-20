package transfer

import (
	"crypto/rand"
	"errors"
	"slices"
	"time"
)

// ObserveReconnect installs a task-local observer before routing. The sender
// calls it synchronously in transition order: true on automatic retry, false
// only on verified recovery. It must only enqueue in memory, never do I/O.
func (t *Task) ObserveReconnect(fn func(bool)) {
	registry.Lock()
	defer registry.Unlock()
	if t.live() && t.v.Sending {
		t.onReconnect = fn
	}
}

// ReportReconnect is called by the route coordinator (serialized across PUT
// workers). Never call the observer under the transfer registry lock.
func (t *Task) ReportReconnect(retrying bool) {
	if t == nil {
		return
	}
	registry.Lock()
	fn := t.onReconnect
	if fn == nil || !t.live() || t.reconnecting == retrying {
		registry.Unlock()
		return
	}
	t.reconnecting = retrying
	registry.Unlock()
	fn(retrying)
}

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
	t.v.Finished, t.v.FailureID = time.Now(), rand.Text()
	t.releaseGroup()
	t.signal()
}

var stale = errors.New("任务状态已变化，请刷新后再试")

func Resolve(id, action string) error {
	registry.Lock()
	defer registry.Unlock()
	return resolveLocked(registry.tasks.unique(id), action)
}

// The desktop must present the failed attempt it displayed. Different peers
// and retries can reuse an ID, even within the same clock tick.
func ResolveFailure(id, failureID, action string) error {
	registry.Lock()
	defer registry.Unlock()
	for _, t := range registry.tasks[id] {
		if failureID != "" && t.v.FailureID == failureID {
			return resolveLocked(t, action)
		}
	}
	return stale
}

func (t *Task) removable() bool { return t.local == Failed && !t.retrying }

func (t *Task) dismissLocked() {
	registry.tasks.remove(t)
	if t.cleanup != nil {
		go t.cleanup()
	}
	t.cleanup, t.retry = nil, nil
}

func resolveLocked(t *Task, action string) error {
	if t == nil || !t.removable() {
		return stale
	}
	switch action {
	case "dismiss":
		t.dismissLocked()
	case "retry":
		if t.retry == nil {
			return stale
		}
		t.retrying = true
		go func() {
			t.retry()
			registry.Lock()
			t.retrying = false
			if t.current() {
				// A retry stopped before registering a replacement.
				t.v.Finished, t.v.FailureID = time.Now(), rand.Text()
			}
			registry.Unlock()
		}()
	default:
		return stale
	}
	return nil
}

func failureIDsLocked() []string {
	var ids []string
	for t := range registry.tasks.all {
		if t.removable() {
			ids = append(ids, t.v.FailureID)
		}
	}
	slices.Sort(ids)
	return ids
}

func FailureIDs() []string {
	registry.Lock()
	defer registry.Unlock()
	return failureIDsLocked()
}

// Validate again after the journal commit. Never hold the registry lock
// during disk I/O, and never remove a task added while the user was deciding.
func DismissFailures(reviewed []string) error {
	registry.Lock()
	defer registry.Unlock()
	if !slices.Equal(reviewed, failureIDsLocked()) {
		return stale
	}
	dismissFailuresLocked(time.Time{})
	return nil
}

func ExpireFailures(cutoff time.Time) {
	registry.Lock()
	defer registry.Unlock()
	dismissFailuresLocked(cutoff)
}

func dismissFailuresLocked(cutoff time.Time) {
	// Removing one colliding wire key mutates the backing slice.
	var targets []*Task
	for t := range registry.tasks.all {
		if t.removable() && (cutoff.IsZero() || !t.v.Finished.After(cutoff)) {
			targets = append(targets, t)
		}
	}
	for _, t := range targets {
		t.dismissLocked()
	}
}
