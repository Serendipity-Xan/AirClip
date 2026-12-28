//go:build windows || darwin

package lan

import (
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	gapHeader      = "X-AirClip-Gap-Id"
	previousHeader = "X-AirClip-Previous-Gap"
	endHeader      = "X-AirClip-Gap-End"
	gapLifetime    = 115 * time.Second // leave a margin before the ordinary 120s partial clipboard timer
)

var gapID = regexp.MustCompile(`^[a-f0-9]{32}$`)

type receiptGap struct {
	item     *lanReceipt
	meta     protocol.TransferMeta
	task     *transfer.Task
	until    atomic.Pointer[time.Time] // renewed under gapMu, read by local control under registry
	timer    *time.Timer
	released bool
}

func (b *receiptBook) pendingGap(c config.Config, m protocol.TransferMeta) *receiptGap {
	for _, g := range b.gaps {
		if g.item.generation == c.GroupGeneration && g.item.epoch == c.ReceiptEpoch && g.item.to == c.DeviceID && g.item.from == m.FromDeviceID && g.meta.BatchID == m.BatchID {
			return g
		}
	}
	return nil
}

// Both helpers are called with gapMu held.
func (b *receiptBook) legacyAllowed(c config.Config, m protocol.TransferMeta, h http.Header) bool {
	return len(h.Values(restartHeader))+len(h.Values(gapHeader))+len(h.Values(previousHeader)) == 0 && b.pendingGap(c, m) == nil
}

func (e *lanReceipt) admitGap(c config.Config, m protocol.TransferMeta, h http.Header) bool {
	predecessor := previousHeader
	if len(h.Values(restartHeader)) != 0 {
		if len(h.Values(previousHeader)) != 0 || m.BatchIndex == 0 {
			return false
		}
		predecessor = restartHeader
	}
	prev, next := h.Get(predecessor), h.Get(gapHeader)
	if len(h.Values(predecessor))+len(h.Values(gapHeader)) == 0 {
		return e.legacyAllowed(c, m, h)
	}
	if m.BatchTotal < 2 || prev == next {
		return false
	}
	for header, required := range map[string]bool{predecessor: m.BatchIndex > 0, gapHeader: m.BatchIndex < m.BatchTotal-1} {
		if required {
			if len(h.Values(header)) != 1 || !gapID.MatchString(h.Get(header)) {
				return false
			}
		} else if len(h.Values(header)) != 0 {
			return false
		}
	}
	g := e.pendingGap(c, m)
	if e.check() != nil || e.gaps[next] != nil {
		return false
	}
	if predecessor == restartHeader {
		if g != nil || !e.verifyRestart(c, m, prev) {
			return false
		}
	} else if prev != "" {
		if g == nil || e.gaps[prev] != g || g.meta.BatchIndex+1 != m.BatchIndex || g.meta.BatchTotal != m.BatchTotal || !g.live() || !g.task.CloseLANGap(true) {
			return false
		}
		g.timer.Stop()
		last := g.meta
		e.lastPublished = &last
		delete(e.gaps, prev)
	} else if g != nil {
		return false
	}
	e.nextGap = next
	return true
}

func (g *receiptGap) live() bool { return time.Now().Before(*g.until.Load()) }
func (g *receiptGap) renew() {
	until := time.Now().Add(gapLifetime)
	g.until.Store(&until)
}

// Caller holds gapMu across confirmation and handoff.
func (e *lanReceipt) openGap(m protocol.TransferMeta) {
	id := e.nextGap
	if e.closed || e.check() != nil || e.gaps[id] != nil || e.pendingGap(e.s.getConfig(), m) != nil || !e.exclusive {
		return
	}
	g := &receiptGap{item: e, meta: m}
	g.renew()
	allowed := func() error {
		if !g.live() {
			return errReceiptRoute
		}
		return e.check()
	}
	t := transfer.NewLANGap(m, id, allowed, func() error { return e.saveCancel(e.cancelPath, m.BatchTotal) })
	if t == nil {
		return
	}
	// Atomically replace the publishing file's admission with the waiting gap.
	e.admission.releaseLocked()
	g.task = t
	e.gaps[id] = g
	// Only a verified control exchange can renew the lease, never discovery.
	g.timer = time.AfterFunc(time.Second, func() {
		e.gapMu.Lock()
		defer e.gapMu.Unlock()
		if e.gaps[id] != g {
			return
		}
		if !g.live() || e.check() != nil {
			e.closeGap(g, true)
			return
		}
		if t.State() == transfer.Cancelled {
			e.closeGap(g, false)
		}
		g.timer.Reset(time.Second)
	})
}

// Called under gapMu. Cancelled jobs can still answer a lost poll; no subsequent
// file can consume them. Never clear a newer batch's clipboard timer.
func (b *receiptBook) closeGap(g *receiptGap, forget bool) {
	if forget {
		g.timer.Stop()
		delete(b.gaps, g.item.nextGap)
		g.task.CloseLANGap(false)
	}
	if !g.released {
		g.released = true
		if sink, ok := b.s.ingestor.(interface{ EndLANReceiptBatch(protocol.TransferMeta) }); ok {
			sink.EndLANReceiptBatch(g.meta)
		}
	}
}

func (b *receiptBook) describeCancellation(e *lanReceipt, total int, result map[string]any) (stopped bool, err error) {
	cancelledTotal, err := b.cancelled(e.cancelPath)
	if err != nil {
		result["gap_cancel_unconfirmed"] = true
	} else if cancelledTotal == total {
		result["gap_cancelled"] = true
	}
	return err != nil || cancelledTotal != 0, err
}

// A read-only receipt query may locate the exact live successor after sender
// restart. It cannot extend a lease, clear a pause or grant dispatch.
func (b *receiptBook) describeGap(c config.Config, e *lanReceipt, m protocol.TransferMeta, sequenced bool, result map[string]any) {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	stopped, err := b.describeCancellation(e, m.BatchTotal, result)
	if err != nil {
		return
	}
	for id, g := range b.gaps {
		if g.item.fingerprint == e.fingerprint && g.item.check() == nil && g.live() {
			result["gap_id"] = id
			if !stopped {
				result["gap_cancelled"] = false
			}
			return
		}
	}
	if sequenced && !stopped {
		e.offerRestart(c, m, result)
	}
}

func (b *receiptBook) shutdownGaps() {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	b.closed = true
	for _, g := range b.gaps {
		b.closeGap(g, true)
	}
}

func (b *receiptBook) controlGap(w http.ResponseWriter, r *http.Request, c config.Config) {
	h := r.Header
	id, ok := strings.CutPrefix(h.Get("X-AirClip-Task"), "gap:")
	end := len(h.Values(endHeader)) != 0
	if !ok || !gapID.MatchString(id) || len(h.Values("Authorization")) != 1 || h.Get(protocol.HeaderToID) != c.DeviceID || (end && (len(h.Values(endHeader)) != 1 || h.Get(endHeader) != "1" || h.Get("X-AirClip-State") == transfer.Paused || len(h.Values("X-AirClip-Resume-Id")) != 0)) {
		w.WriteHeader(400)
		return
	}
	var reply any
	status := 404
	b.gapMu.Lock()
	g := b.gaps[id]
	if g == nil || g.item.from != h.Get(protocol.HeaderFromID) || g.item.to != c.DeviceID {
		status = 404
	} else if !g.live() || g.item.check() != nil {
		b.closeGap(g, true)
		status = 409
	} else {
		_, cancelErr := b.cancelled(g.item.cancelPath)
		if cancelErr != nil && !(end && h.Get("X-AirClip-State") == transfer.Cancelled) {
			status = 500
		} else {
			reply, status = g.task.PollLANGap(r, end)
		}
		if status == 200 {
			if g.task.State() == transfer.Cancelled {
				b.closeGap(g, false)
			} else if end {
				b.closeGap(g, true)
			} else {
				g.renew()
				if sink, ok := b.s.ingestor.(interface{ HoldLANReceiptBatch(protocol.TransferMeta) }); ok {
					sink.HoldLANReceiptBatch(g.meta)
				}
			}
		}
	}
	b.gapMu.Unlock()
	if status == 500 {
		writeJSON(w, 500, protocol.ErrorResponse{Code: "CANCEL_UNCONFIRMED", Error: errCancelUnconfirmed.Error()})
		return
	}
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, reply)
}
