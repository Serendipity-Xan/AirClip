package main

import (
	"context"
	"errors"
	"slices"

	"airclip/pc-windows/internal/transfer"
)

var errExitBusy = errors.New("有新的传输任务，请重新选择「暂停并退出」")
var errExiting = errors.New("正在暂停并退出，未开始新的发送")

func (q *windowsSends) exitStatus() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busyLocked(transfer.Snapshot())
}

func (q *windowsSends) busyLocked(rows []transfer.View) bool {
	if q.pending != nil || len(q.active) != 0 || q.restoring != "" {
		return true
	}
	if q.ledger != nil {
		q.ledger.mu.Lock()
		busy := len(q.ledger.busy) != 0
		q.ledger.mu.Unlock()
		if busy {
			return true
		}
	}
	return slices.ContainsFunc(rows, func(t transfer.View) bool { return t.State == transfer.Running || t.State == transfer.Paused })
}

// A close of the WebView never enters this path. A stale idle confirmation
// cannot silently become consent to interrupt a newly started batch.
func (q *windowsSends) prepareExit(confirmed bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.exiting {
		return errExiting
	}
	rows := transfer.Snapshot()
	if !confirmed && q.busyLocked(rows) {
		return errExitBusy
	}
	// If only part of the checkpoint succeeds, a persisted draft must
	// never coexist with a live sender that can still dispatch it.
	defer func() {
		if q.exiting {
			return
		}
		for w, stop := range q.active {
			if w.exitDraft != "" {
				stop(context.Canceled)
				if q.pending == w {
					q.pending = nil
				}
			}
		}
	}()
	// Before handoff there is no POST. Only these selections can become
	// drafts. Keep the original capture/expiry; never reread the clipboard.
	for w := range q.active {
		if !w.draftable || w.draftID != "" || w.exitDraft != "" {
			continue
		}
		if q.drafts == nil {
			return errDraftDisk
		}
		if err := q.drafts.saveAs(w, q.store.Network, &w.exitDraft); err != nil {
			return err
		}
	}
	if q.ledger != nil {
		if err := q.ledger.holdForExit(rows); err != nil {
			return err
		}
	}
	q.exiting = true
	for _, stop := range q.active {
		stop(context.Canceled)
	}
	if q.pending != nil {
		q.pending.stop()
		q.pending = nil
	}
	return nil
}

// Serialize with the write-before-POST transition. The byte snapshot is
// informational only; it is never treated as a receiver bitmap or a receipt.
func (s *deliveryShelf) holdForExit(rows []transfer.View) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.busy {
		d, ok := s.index[id]
		if !ok || d.BatchCancelled || (!d.has(unsentItem) && !d.has(pendingItem)) {
			continue
		}
		d.ExitPaused = true
		d.Items = slices.Clone(d.Items)
		for _, t := range rows {
			if t.Sending && t.Batch == id && t.Index >= 0 && t.Index < len(d.Items) {
				it := &d.Items[t.Index]
				if it.State == pendingItem && t.Size == it.Identity.Size && t.Bytes > 0 && t.Bytes <= t.Size {
					it.ExitBytes = t.Bytes
				}
			}
		}
		if err := s.write(d); err != nil {
			return err
		}
	}
	s.closing = true
	return nil
}
