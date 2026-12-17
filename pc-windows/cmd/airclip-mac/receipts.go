package main

import (
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Kept separately from active uploads: no Task, retry closure, clipboard
// contents, timer or network operation. Only a verified receiver commit (not
// an ACK deleting a spool entry) can resolve it as delivered.
type storedItem struct {
	view                      transfer.View
	generation                uint64
	target, kind, path, batch string
}

func (a *engine) holdStored(id string, row *tracking, v transfer.View) {
	if a.stored == nil {
		a.stored = make(map[string]storedItem)
	}
	a.stored[id] = storedItem{view: v, generation: row.generation, target: row.target, kind: row.kind, path: row.path, batch: row.batch}
}

// This is a local adapter boundary, not a pipe command or server handler.
// Future transports must verify the receipt before resolving the instance.
func (a *engine) confirmStored(id, target, wireID string, generation uint64, bytes int64) bool {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	item, ok := a.stored[id]
	if !ok || a.ctx.Err() != nil || item.target != target || item.view.Receipt.TransferID != wireID || item.generation != generation || generation != a.store.Get().GroupGeneration || bytes != item.view.Bytes {
		return false
	}
	a.finishStored(id, item, true)
	return true
}

func (a *engine) finishStored(id string, item storedItem, confirmed bool) {
	delete(a.stored, id)
	v := item.view
	if !confirmed {
		v.State, v.Note = transfer.Failed, sender.ErrDeliveryUnconfirmed.Error()
	}
	a.emitTransfer(id, &tracking{target: item.target, kind: item.kind, path: item.path, batch: item.batch}, v)
}

// End the local wait before announcing a new group. This never revokes or
// deletes server data and cannot make a pending upload retryable.
func (a *engine) endStoredWaits() {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for _, row := range a.active {
		row.endpointChanged = true
		row.earlyCommit = nil
	}
	for id, item := range a.stored {
		a.finishStored(id, item, false)
	}
}
