package sender

import (
	"context"
	"time"
)

// GuardRelayUpload checks the original selection after each permit and
// any pause, before payload. Report only proven pre-upload failures.
func (s *Sender) GuardRelayUpload(check func(context.Context, bool) (bool, error), report func(int), trace func(string, string, time.Time, error), payload func()) {
	if s.storage != nil && s.storage.batch.Load() == nil && report != nil {
		s.storage.beforeUpload, s.storage.permitFailure, s.storage.trace = check, report, trace
		s.storage.bodyEvent = payload
	}
}

// CheckBeforeRelayBatch runs after the first permit, before any relay task
// exists. An error consumes the sender without starting a body or controls.
func (s *Sender) CheckBeforeRelayBatch(check func(context.Context) error) {
	if s.storage != nil && s.storage.batch.Load() == nil {
		s.storage.beforeBatch = check
	}
}

// UseOnlineFallback binds the direct attempt to an online-only continuation.
// offerStorage still requires proof that no item started and claims the same
// batch. A storage-capable grant is rejected even if the peer goes offline.
func (s *Sender) UseOnlineFallback(next func(context.Context) *Sender) {
	if s.direct != nil {
		s.direct.onlineFallback = true
		s.OnDirectUnavailable = next
	}
}
