package main

import (
	"context"
	"time"
)

const sendBusy = "发送忙碌，请等待当前发送完成或先取消等待"

// Root metadata and opens may block in the kernel. Keep the pipe reader
// available for cancellation, group changes and shutdown. Only this exact
// check can admit a result; a cancelled syscall can return arbitrarily late.
type dropCheck struct {
	target string
	cancel context.CancelFunc
	timer  *time.Timer
}

func (a *engine) cancelDropCheckLocked() {
	if check := a.checking; check != nil {
		a.checking = nil
		check.cancel()
		check.timer.Stop()
	}
}

func (a *engine) queueDrop(req command, capture func(*command, context.Context)) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	if !a.validSendLocked(req) {
		return
	}
	now := time.Now()
	// Convert the release time once, before any IO, to a monotonic deadline.
	deadline := now.Add(offlineWait + min(time.UnixMilli(req.StartedAtMs).Sub(now), 0))
	if !now.Before(deadline) {
		a.rejected(req, req.Target, waitTimeout)
		return
	}
	w := a.waiting
	if a.sending || a.checking != nil || w != nil && (w.continuation != nil || !w.req.isDrop() || w.req.Target != req.Target) {
		a.notice("error", sendBusy)
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	check := &dropCheck{target: req.Target, cancel: cancel}
	a.checking = check
	check.timer = time.AfterFunc(time.Until(deadline), func() {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.checking == check {
			a.cancelDropCheckLocked()
			if a.ctx.Err() == nil {
				a.rejected(req, req.Target, waitTimeout)
			}
		}
	})
	a.workers.Go(func() {
		selection := req // timeout owns the unmodified request
		capture(&selection, ctx)
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.checking != check {
			return
		}
		a.cancelDropCheckLocked()
		if a.ctx.Err() == nil && w == a.waiting {
			a.sendLocked(selection, deadline)
		}
	})
}
