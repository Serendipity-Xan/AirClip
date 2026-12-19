package main

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

// Resolved in the tray, never parsed from a page name or an activation token
// in the WebView. IDs refer to existing snapshot rows, not control requests.
// Group is the current process's generation, not a persistent group identity.
type sendNoticeTarget struct {
	Group                              uint64
	Batch, WaitID, DraftID, DeliveryID string
	History                            []string
}

// Invalid or absent targets still open a read-only unavailable view. Never
// truncate an ID, or widen an empty history filter to all outgoing records.
func (d *desktop) openSendNotice(ctx context.Context, target sendNoticeTarget) {
	if target.valid() {
		target.History = slices.Clone(target.History)
	} else {
		target = sendNoticeTarget{}
	}
	d.navigate(ctx, "", &target)
}

func (t sendNoticeTarget) valid() bool {
	if len(t.History) > 256 {
		return false
	}
	validID := func(id string) bool {
		return id != "" && len(id) <= 256 && utf8.ValidString(id) && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\x00\r\n")
	}
	for _, id := range []string{t.Batch, t.WaitID, t.DraftID, t.DeliveryID} {
		if id != "" && !validID(id) {
			return false
		}
	}
	for _, batch := range t.History {
		if !validID(batch) {
			return false
		}
	}
	return t.Batch != "" || t.WaitID != "" || t.DraftID != "" || t.DeliveryID != "" || len(t.History) > 0
}

// A single slot shared with ordinary navigation. The latest click wins before
// the next snapshot, including a taskbar click that must clear any filter.
func (d *desktop) takePage() any {
	d.Lock()
	defer d.Unlock()
	page, notice := d.page, d.sendNotice
	d.page, d.sendNotice = "", nil
	if notice != nil {
		return struct{ SendNotice sendNoticeTarget }{*notice}
	}
	return page
}
