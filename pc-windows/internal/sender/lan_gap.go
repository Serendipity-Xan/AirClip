//go:build windows || darwin

package sender

import (
	"context"
	"net/http"
	"time"

	"airclip/pc-windows/internal/transfer"
)

// Bind before the first Wait so cancellation and revocation also interrupt
// a paused queue, a discovery callback or an in-flight ping.
func (ep receiptEndpoint) watchGap(parent context.Context, task *transfer.Task) (context.Context, func()) {
	bound, stop := task.Bind(parent)
	ctx, cancel := context.WithCancelCause(bound)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := ep.check(); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil); stop(); <-done }
}

// Only after a confirmed sibling. This gate sends no file metadata or POST.
// Reuse the upload client's pinned HTTP/1.1 pool, including a moved endpoint.
func (ep receiptEndpoint) waitForNext(ctx context.Context, client *http.Client, task *transfer.Task) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	defer task.Note("")
	probe := func(addr string) (bool, error) {
		if err := task.Wait(ctx); err != nil {
			return false, err
		}
		if err := ep.check(); err != nil {
			return false, err
		}
		candidate := ep
		candidate.addr = addr
		ping, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
		ok := candidate.ping(ping, client)
		stop()
		if err := ep.check(); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, context.Cause(ctx)
		}
		if !ok {
			task.ReportReconnect(true)
			return false, nil
		}
		if !candidate.resumable {
			return false, ErrDeliveryUnconfirmed
		}
		// Discard a ping obtained while the user put this item on hold.
		if task.State() != transfer.Running || task.Held() {
			return false, nil
		}
		task.ReportReconnect(false)
		return true, nil
	}
	for delay := 250 * time.Millisecond; ; delay = min(4*time.Second, delay*2) {
		if ok, err := probe(ep.addr); err != nil || ok {
			return ep.addr, err
		}
		task.Note("等待局域网恢复，下一项尚未发送")
		if err := task.Wait(ctx); err != nil {
			return "", err
		}
		for _, addr := range ep.alternates(ctx, ep.addr) {
			if ok, err := probe(addr); err != nil || ok {
				return addr, err
			}
		}
		select {
		case <-ctx.Done():
			return "", context.Cause(ctx)
		case <-time.After(delay):
		}
	}
}
