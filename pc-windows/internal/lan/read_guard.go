package lan

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/transfer"
)

// IdleGuard bounds one LAN read or response wait. A live pause on one task
// must not extend the deadlines of other requests sharing the TLS pool.
type IdleGuard struct {
	progress atomic.Bool
	start    chan struct{}
	once     sync.Once
	done     chan struct{}
	stopped  chan struct{}
}

// NewIdleGuard waits for Start before counting idle time. Call Stop even if
// the request fails before its body is written.
func NewIdleGuard(ctx context.Context, task *transfer.Task, idle time.Duration, expire func()) *IdleGuard {
	g := &IdleGuard{start: make(chan struct{}), done: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(g.stopped)
		select {
		case <-g.done:
			return
		case <-ctx.Done():
			expire()
			return
		case <-g.start:
		}
		tick := time.NewTicker(min(time.Second, max(idle/5, time.Millisecond)))
		defer tick.Stop()
		last := time.Now()
		for {
			select {
			case <-g.done:
				return
			case <-ctx.Done():
				expire()
				return
			case <-tick.C:
				// Multipart requests share a task. Binding a new cancel
				// function per PUT would orphan concurrent readers.
				if task != nil {
					switch task.State() {
					case transfer.Cancelled, transfer.Failed:
						expire()
						return
					}
				}
				if g.progress.Swap(false) || (task != nil && task.Held()) {
					last = time.Now()
				} else if time.Since(last) >= idle {
					expire()
					return
				}
			}
		}
	}()
	return g
}

func (g *IdleGuard) Start() { g.once.Do(func() { close(g.start) }) }

func (g *IdleGuard) Stop() {
	close(g.done)
	<-g.stopped // Never access the response writer after the handler returns.
}

// TLS reads cannot reliably be retried after a deadline. Interrupt only once
// the peer is actually idle, even when a pause arrived inside Body.Read.
func (s *Server) watchRead(ctx context.Context, w http.ResponseWriter, task *transfer.Task) *IdleGuard {
	s.mpMu.Lock()
	idle := s.mpIdleTimeout
	s.mpMu.Unlock()
	if idle <= 0 {
		idle = defaultMultipartIdleTimeout
	}
	controller := http.NewResponseController(w)
	g := NewIdleGuard(ctx, task, idle, func() { _ = controller.SetReadDeadline(time.Now()) })
	g.Start()
	return g
}
