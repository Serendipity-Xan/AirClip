package main

import (
	"context"
	"time"
)

const sendBusy = "发送忙碌，请等待当前发送完成或先取消等待"
const dropCheckDelay = 500 * time.Millisecond
const appendNotStored = "本次暂存仅包含已确认的项目，追加的文件未发送，请重新拖入"

// Root metadata and opens may block in the kernel. Keep the pipe reader
// available for cancellation, group changes and shutdown. Only this exact
// check can admit a result; a cancelled syscall can return arbitrarily late.
type dropCheck struct {
	req           command      // original, unverified selection
	wait          *pendingSend // non-nil only for an append
	cancel        context.CancelFunc
	timer, reveal *time.Timer
	id            string // only assigned when the initial check becomes visible
}

func (a *engine) stopDropCheckLocked() {
	check := a.checking
	a.checking = nil
	check.cancel()
	check.timer.Stop()
	if check.reveal != nil {
		check.reveal.Stop()
	}
	if check.id != "" && a.ctx.Err() == nil {
		_ = a.emit(event{"event": "dropCheck", "id": check.id, "phase": "ended"})
	}
}

func (a *engine) cancelDropCheckLocked() {
	if check := a.checking; check != nil {
		a.stopDropCheckLocked()
		if check.wait == nil && a.ctx.Err() == nil {
			a.notice("status", "已取消检查文件，未发送")
		}
	}
}

func (a *engine) cancelDropCheck(id string) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	if id != "" && a.checking != nil && a.checking.id == id {
		a.cancelDropCheckLocked()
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
	check := &dropCheck{req: req, wait: w, cancel: cancel}
	a.checking = check
	if w == nil {
		check.reveal = time.AfterFunc(dropCheckDelay, func() {
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if a.checking == check && ctx.Err() == nil && time.Now().Before(deadline) {
				check.id = transferID()
				_ = a.emit(event{"event": "dropCheck", "id": check.id, "phase": "checking", "deadlineMs": deadline.UnixMilli()})
			}
		})
	}
	// The original wait timer stays armed throughout an append. A drop with
	// an earlier release timestamp must also respect its own deadline.
	check.timer = time.AfterFunc(time.Until(deadline), func() {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.checking == check {
			a.finishDropLocked(check, req, deadline)
		}
	})
	a.workers.Go(func() {
		selection := req
		capture(&selection, ctx)
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.checking == check {
			a.finishDropLocked(check, selection, deadline)
		}
	})
}

func (a *engine) finishDropLocked(check *dropCheck, selection command, deadline time.Time) {
	a.stopDropCheckLocked()
	if a.ctx.Err() != nil || a.waiting != check.wait {
		return
	}
	w := check.wait
	if w == nil {
		a.sendLocked(selection, deadline)
		return
	}
	// Never admit an append as a new send. Retry resolution even on an
	// unreadable or duplicate append: discovery may already have finished.
	defer a.resolveWaitLocked()
	if !a.validSendLocked(selection) {
		return
	}
	now := time.Now()
	if !now.Before(w.deadline) || !now.Before(deadline) {
		a.rejected(check.req, check.req.Target, waitTimeout)
		return
	}
	if len(selection.approved) == 0 {
		a.rejected(selection, selection.Target, "无法读取追加的文件或文件夹，未发送，请重新拖入")
		return
	}
	before := len(w.req.Paths)
	w.req.mergeDrop(selection)
	if len(w.req.Paths) != before {
		// Rotate the offer, not the wait ID or deadline.
		a.refreshOfferLocked(w, a.store.Get(), true)
	}
}
