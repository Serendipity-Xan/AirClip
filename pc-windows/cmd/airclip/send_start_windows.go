package main

import (
	"context"
	"errors"
	"fmt"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// TARGET_OFFLINE is returned by signalling, before a direct tunnel exists.
// An interrupted transfer, including an empty file, must stay unconfirmed.
func directOfflineBeforeUpload(err error) bool {
	return errors.Is(err, p2p.ErrTargetOffline) && !errors.Is(err, p2p.ErrTransfer) && !errors.Is(err, sender.ErrDeliveryUnconfirmed)
}

// Never render an arbitrary transport error, source path or URL in a toast.
func sendReason(err error) string {
	for _, known := range []error{errSendServer, errSendSync, errSendIdentity, errSendWentOffline, errSendQuota,
		errSendUnknown, errSendLocal, errSendTarget, errSendPermission, errSendLimit, errSendDialog,
		errSendChanged, sender.ErrOnlinePeerOffline, sender.ErrOnlineUnavailable, sender.ErrStorageDenied, sender.ErrStorageUnavailable, sender.ErrDirectDenied, errDraftUnavailable} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if directOfflineBeforeUpload(err) {
		return errSendWentOffline.Error()
	}
	if errors.Is(err, sender.ErrDeliveryUnconfirmed) {
		return sender.ErrDeliveryUnconfirmed.Error()
	}
	for _, cause := range []error{p2p.ErrRouteDisabled, p2p.ErrNoCandidates, p2p.ErrNoPeerCandidates, p2p.ErrOffer, p2p.ErrOfferTimeout, p2p.ErrSocket, p2p.ErrPunchTimeout, p2p.ErrTransfer} {
		if errors.Is(err, cause) {
			return p2p.FailureReason(err)
		}
	}
	var api *sender.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case "OFFLINE_QUOTA_FULL", "TARGET_OFFLINE_TOO_LARGE":
			return "暂存额度不足或文件过大，请核对各项结果"
		case "TARGET_OFFLINE":
			return "设备已离线，请核对各项结果"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "建立连接超时，请重新发送"
	}
	return ""
}

// A preflight failure has no wire batch, no retry grant and no sent history.
// Use a separate local failure key so the notice can locate the task without
// turning the offer or display key into a transport/control identifier.
func (w *sendSelection) recordUnsent(err error) {
	if w.notice != nil && w.notice.ref.Tracked {
		return
	}
	reason := sendReason(err)
	if errors.Is(err, errDraftSource) {
		reason = "源文件已变化或不可读取，本次未发送"
	}
	if reason == "" {
		reason = "本次未发送，请检查设备和所选内容"
	}
	batch := "unsent_" + randomNoticeKey()
	count, size, _ := w.sizes()
	t := transfer.BeginForPeer(batch, 0, 1, fmt.Sprintf("未发送 · %d 件", count), noticeDevice(w.auth, w.peer), size, true, w.peer, w.auth.DeviceID)
	t.Fail(reason, nil)
	if w.notice != nil {
		w.notice.ref.Batch = batch
	}
}

func (w *sendSelection) observeUpload(client *sender.Sender) {
	prev := client.OnTask
	ch := w.uploadStarted
	client.OnTask = func(t *transfer.Task, kind, path string) {
		if prev != nil {
			prev(t, kind, path)
		}
		w.hasTasks = true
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
		if route == config.Local || route == config.Direct {
			w.trace.bodyStarted()
		}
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
