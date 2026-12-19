package main

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"

	"airclip/pc-windows/internal/transfer"
)

// Display identities have no role in authorization, receipt or control lookup.
func newDisplayID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return "display_" + hex.EncodeToString(id[:]), nil
}

func (d draftCard) displayKey() string {
	if d.DisplayID != "" {
		return d.DisplayID
	}
	// Pre-Dev8 drafts keep a stable local display identity as well.
	return "draft_" + d.ID
}

type sendPreparation struct {
	DisplayID, Target, Summary, Phase string
}

// Called only after durable tracked-batch handoff and before creating tasks.
func (q *windowsSends) bindDisplay(w *sendSelection, batch string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if w.displayID == "" || batch == "" {
		return
	}
	// The association is one-to-one for each handoff. An inconsistent callback
	// must not link a second batch to an already selected card.
	for id, key := range q.displayBatches {
		if key == w.displayID && id != batch {
			return
		}
	}
	if q.displayBatches == nil {
		q.displayBatches = make(map[string]string)
	}
	if prev, exists := q.displayBatches[batch]; exists && prev != w.displayID {
		return
	}
	q.displayBatches[batch] = w.displayID
}

// Read display stages and the task registry in the same ordering interval as
// the handoff. The actual batch ID can never be replaced by a display ID.
func (q *windowsSends) transferDisplay() (tasks []transfer.View, wait *sendOffer, drafts []draftCard, preparations []sendPreparation, bindings map[string]string) {
	if q == nil {
		return transfer.Snapshot(), nil, nil, nil, nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	tasks = transfer.Snapshot()
	c := q.store.Network()
	wait = q.waitingLocked()
	if q.drafts != nil {
		drafts = q.drafts.cards(c)
	}
	displayed := make(map[string]bool)
	outgoing := make(map[string]bool)
	incoming := make(map[string]bool)
	for _, t := range tasks {
		if t.Sending {
			outgoing[t.Batch] = true
		} else {
			incoming[t.Batch] = true
		}
	}
	bindings = make(map[string]string)
	for batch, key := range q.displayBatches {
		if outgoing[batch] && !incoming[batch] {
			bindings[batch] = key
			displayed[key] = true
			continue
		}
		// A binding can precede the first task. Keep it while its owner is alive.
		alive := false
		for w := range q.active {
			if w.displayID == key && w.displayPhase != "" {
				alive = true
				break
			}
		}
		if !alive {
			delete(q.displayBatches, batch)
		}
	}
	if wait != nil {
		displayed[wait.DisplayID] = true
	}
	add := func(p sendPreparation) {
		if p.DisplayID == "" || displayed[p.DisplayID] {
			return
		}
		displayed[p.DisplayID] = true
		preparations = append(preparations, p)
	}
	// Restore lookup may be slow; keep its original draft card identity while
	// the bytes are checked, with all action buttons removed.
	for i := range drafts {
		d := &drafts[i]
		d.DisplayID = d.displayKey()
		if d.ID == q.restoring {
			// Prefer the live wait/preparation once it exists.
			live := false
			for w := range q.active {
				if w.displayID == d.DisplayID && w.displayPhase != "" {
					live = true
					break
				}
			}
			if !live {
				add(sendPreparation{d.DisplayID, d.Target, d.Summary, "正在核对未发送任务"})
			}
		}
	}
	drafts = slices.DeleteFunc(drafts, func(d draftCard) bool { return d.ID == q.restoring })
	for _, d := range drafts {
		displayed[d.DisplayID] = true
	}
	for w := range q.active {
		if w.displayPhase == "" || !w.valid(c) {
			continue
		}
		target := w.offer.Target
		if target == "" {
			target = c.Aliases[w.peer]
			if target == "" {
				target = c.Routes[w.peer].Name
			}
			if target == "" {
				target = "设备"
			}
		}
		phase := w.displayPhase
		if q.pending == w && w.expired() {
			phase = "正在保存未发送任务"
		}
		add(sendPreparation{w.displayID, target, w.summary(), phase})
	}
	slices.SortFunc(preparations, func(a, b sendPreparation) int { return strings.Compare(a.DisplayID, b.DisplayID) })
	return
}
