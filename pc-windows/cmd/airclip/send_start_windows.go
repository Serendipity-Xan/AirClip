package main

import (
	"context"
	"errors"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Never render an arbitrary transport error, source path or URL in a toast.
func sendReason(err error) string {
	for _, known := range []error{errSendUnknown, errSendLocal, errSendTarget, errSendPermission, errSendLimit, errSendDialog, errSendChanged, sender.ErrStorageDenied, sender.ErrStorageUnavailable, sender.ErrDirectDenied, errDraftUnavailable} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "建立连接超时，请重新发送"
	}
	return ""
}

func (w *sendSelection) observeUpload(client *sender.Sender) {
	prev := client.OnTask
	ch := w.uploadStarted
	client.OnTask = func(t *transfer.Task, kind, path string) {
		if prev != nil {
			prev(t, kind, path)
		}
		t.NotifyUpload(ch)
	}
}

// Task creation precedes P2P setup and relay admission. Wait for a payload
// signal, joining the observer before publishing the final per-item receipts.
func (w *sendSelection) watchStart(route int) func() {
	if w.notice != nil {
		w.notice.waitForUpload = true
	}
	w.uploadStarted = make(chan struct{}, 1)
	started := func() {
		w.closePrompt()
		a := w.notice
		if a == nil {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if route == config.Local && w.offer.ID != "" {
			a.started = true
			a.emit(noticeStart, recoveredSendTitle, "")
		} else {
			a.startLocked(false)
		}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-w.uploadStarted:
		case <-stop:
			select {
			case <-w.uploadStarted:
			default:
				return
			}
		}
		started()
	}()
	return func() { close(stop); <-done }
}

const recoveredSendTitle = "已通过局域网开始发送"
