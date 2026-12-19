package transfer

import "errors"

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
	t.releaseGroup()
	t.signal()
}

func Resolve(id, action string) error {
	registry.Lock()
	defer registry.Unlock()
	t := registry.tasks.unique(id)
	stale := errors.New("任务状态已变化，请刷新后再试")
	if t == nil || t.retrying || t.local != Failed {
		return stale
	}
	switch action {
	case "dismiss":
		registry.tasks.remove(t)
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
