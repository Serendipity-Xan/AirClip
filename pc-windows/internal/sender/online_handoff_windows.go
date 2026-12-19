package sender

import "context"

// UseOnlineFallback binds the direct attempt to an online-only continuation.
// offerStorage still requires proof that no item started and claims the same
// batch. A storage-capable grant is rejected even if the peer goes offline.
func (s *Sender) UseOnlineFallback(next func(context.Context) *Sender) {
	if s.direct != nil {
		s.direct.onlineFallback = true
		s.OnDirectUnavailable = next
	}
}
