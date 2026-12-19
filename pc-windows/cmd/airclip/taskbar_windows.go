package main

import (
	"airclip/pc-windows/internal/transfer"
	"airclip/pc-windows/internal/tray"
)

// Unlike transferDisplay, this timer never reads drafts, opens a picker,
// expires a lease, or waits behind an in-progress manifest write.
func (q *windowsSends) taskbarFrame() (tray.TaskbarFrame, bool) {
	if !q.mu.TryLock() {
		return tray.TaskbarFrame{}, false
	}
	defer q.mu.Unlock()
	if q.exiting {
		return tray.TaskbarFrame{}, true
	}
	rows, ok := transfer.TaskbarSnapshot()
	if !ok {
		return tray.TaskbarFrame{}, false
	}
	waiting := q.pending != nil && !q.pending.expired()
	if !waiting {
		for w := range q.active {
			if w.displayPhase == "正在建立传输" {
				waiting = true
				break
			}
		}
	}
	if len(rows) == 0 && !waiting {
		return tray.TaskbarFrame{}, true
	}
	scope, color, ok := q.store.TaskbarOptions()
	if !ok {
		return tray.TaskbarFrame{}, false
	}
	return tray.TaskbarProgress(rows, waiting, scope, color), true
}
