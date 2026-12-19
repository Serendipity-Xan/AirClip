package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func (s *deliveryShelf) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, id)
}
func (s *deliveryShelf) mark(id string, index int, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	if !ok || !s.busy[id] || index < 0 || index >= len(d.Items) {
		return errSendChanged
	}
	prev := d.Items[index].State
	switch state {
	case pendingItem:
		if s.closing || d.BatchCancelled || prev != unsentItem {
			return errInterrupted
		}
	case savedItem:
		if prev != pendingItem {
			return errInterrupted
		}
	case stoppedItem:
		// Cancellation after dispatch cannot prove it wasn't received. It is
		// permanently ineligible for replay, but still eligible for a read-only check.
		if prev != unsentItem && (prev != pendingItem || !d.Items[index].AllowPartial) {
			return nil
		}
	default:
		return errLedger
	}
	d.Items = slices.Clone(d.Items)
	d.Items[index].Partial = nil
	if state == stoppedItem {
		d.Items[index].stop()
	} else {
		d.Items[index].State = state
	}
	err := s.write(d)
	if err != nil && state == stoppedItem {
		s.index[id] = d
	}
	return err
}
func (q *windowsSends) initDelivery(ctx context.Context, w *sendSelection, p protocol.DeviceInfo, client *sender.Sender) (sender.PushResult, error) {
	d, err := prepareDelivery(w, p)
	if err != nil {
		return sender.PushResult{}, err
	}
	q.mu.Lock()
	if q.exiting {
		q.mu.Unlock()
		return sender.PushResult{}, context.Canceled
	}
	s := q.ledger
	s.mu.Lock()
	w.draftable = false
	q.mu.Unlock()
	if s.closing || ctx.Err() != nil || !w.valid(q.store.Network()) || (w.draftID != "" && !time.Now().Before(w.expires)) {
		s.mu.Unlock()
		return sender.PushResult{}, errSendChanged
	}
	if err = s.write(d); err != nil {
		s.mu.Unlock()
		return sender.PushResult{}, err
	}
	// Handoff in this order so a crash leaves at least one record. On startup
	// an intact draft wins over its not-yet-dispatched counterpart.
	if d.DraftID != "" {
		if err = q.drafts.discard(d.DraftID); err != nil {
			_ = s.remove(d.ID)
			delete(s.index, d.ID)
			s.mu.Unlock()
			return sender.PushResult{}, err
		}
	}
	s.busy[d.ID] = true
	s.mu.Unlock()
	defer s.release(d.ID)
	q.bindDisplay(w, d.ID)
	w.notice.track(d.ID, client)
	if d.DraftID != "" {
		q.mu.Lock()
		if q.restoring == d.DraftID {
			q.restoring = ""
		}
		q.mu.Unlock()
	}
	files := make([]sender.TrackedFile, len(d.Items))
	for i, it := range d.Items {
		files[i] = sender.TrackedFile{Index: i, Path: it.Path, Info: w.approved[i], Digest: it.Identity.Digest}
	}
	result, err := q.dispatchTracked(ctx, client, p, d, files)
	w.notice.capture(s, d.ID)
	if err == nil {
		s.mu.Lock()
		if current, ok := s.index[d.ID]; ok && !current.has(stoppedItem) {
			err = s.remove(d.ID)
		}
		s.mu.Unlock()
	}
	return result, err
}
func (q *windowsSends) dispatchTracked(ctx context.Context, client *sender.Sender, p protocol.DeviceInfo, d delivery, files []sender.TrackedFile) (sender.PushResult, error) {
	if q.discover != nil || q.local != nil {
		client.SetLANRediscovery(q.recoveryCandidates(q.store.Network(), d))
	}
	mark := func(i int, state string) error { return q.ledger.mark(d.ID, i, state) }
	hooks := sender.LANBatchHooks{RequireGap: d.RequireGap, Negotiated: func() error { return q.ledger.requireGap(d.ID) }}
	hooks.Stop = func(i int, whole bool) error {
		if whole {
			return q.ledger.cancelBatch(d.ID)
		}
		return mark(i, stoppedItem)
	}
	result, err := client.SendTrackedLANWithCancel(ctx, p, d.ID, len(d.Items), files, mark, hooks)
	if errors.Is(err, sender.ErrLANBatchCancelled) {
		if e := q.ledger.cancelBatch(d.ID); e != nil {
			return result, e
		}
		return result, sender.ErrLANBatchCancelled
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	q.ledger.mu.Lock()
	current, ok := q.ledger.index[d.ID]
	q.ledger.mu.Unlock()
	if !ok || !current.valid(q.store.Network()) {
		return result, errSendChanged
	}
	if errors.Is(err, errLedger) {
		return result, errLedger
	}
	if errors.Is(err, sender.ErrLANHandoffMissing) || errors.Is(err, sender.ErrLANCancelUnconfirmed) {
		return result, err
	}
	if current.has(pendingItem) {
		// A resumed item may have left the receiver's partial table while it
		// is still being verified and published. Never replay a body here.
		lateIndex := -1
		if errors.Is(err, sender.ErrDeliveryUnconfirmed) && !current.BatchCancelled && result.Count < len(files) && files[result.Count].Resume {
			lateIndex = files[result.Count].Index
		}
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if e := q.lookupAfterSend(probe, client, p, current, lateIndex); e != nil {
			if current.BatchCancelled && (errors.Is(e, errInterrupted) || errors.Is(e, errNotAvailable)) {
				return result, errStoppedPending
			}
			return result, e
		}
		q.ledger.mu.Lock()
		current, ok = q.ledger.index[d.ID]
		q.ledger.mu.Unlock()
		if !ok {
			return result, errSendChanged
		}
		if current.BatchCancelled {
			return result, errStoppedBatch
		}
		if !current.has(unsentItem) && !current.has(stoppedItem) {
			return sender.PushResult{Mode: protocol.ModeLAN, Count: len(files), BatchID: d.ID, TargetName: p.DisplayName()}, nil
		}
	}
	if current.BatchCancelled {
		return result, errStoppedBatch
	}
	if current.has(unsentItem) || current.has(stoppedItem) {
		return result, errInterrupted
	}
	return result, err
}
func (q *windowsSends) lookup(ctx context.Context, client *sender.Sender, p protocol.DeviceInfo, d delivery) error {
	return q.lookupAfterSend(ctx, client, p, d, -1)
}

func (q *windowsSends) lookupAfterSend(ctx context.Context, client *sender.Sender, p protocol.DeviceInfo, d delivery, lateIndex int) error {
	var unresolved, batchCancelled, checkFailed bool
	for i, it := range d.Items {
		if it.State != pendingItem {
			continue
		}
		query := func() (bool, *sender.LANPartial, bool, error) {
			return client.LANReceiptStatus(ctx, p, d.ID, i, len(d.Items), it.Identity.Size, it.Identity.Digest)
		}
		ok, part, cancelled, err := query()
		if i == lateIndex && it.AllowPartial && !batchCancelled && !ok && part == nil && !cancelled && err == nil {
			ok, part, cancelled, err = awaitResumeReceipt(ctx, query)
		}
		if ok && err != nil {
			// The exact delivery stays true even when saving the peer's stop
			// failed. Recheck the saved predecessor before any later dispatch.
			if e := q.ledger.mark(d.ID, i, savedItem); e != nil {
				return e
			}
			q.notices.recovered(d, i)
			return err
		}
		if err == nil && cancelled {
			if err := q.ledger.cancelBatch(d.ID); err != nil {
				return err
			}
			batchCancelled = true
		}
		if errors.Is(err, sender.ErrLANCancelUnconfirmed) {
			q.ledger.partialHint(d.ID, i, nil)
			return err
		}
		if err != nil || !ok {
			checkFailed = checkFailed || err != nil
			var n *int64
			if err == nil && part != nil {
				n = &part.ReceivedBytes
			}
			q.ledger.partialHint(d.ID, i, n)
			unresolved = true
			continue
		}
		if err = q.ledger.mark(d.ID, i, savedItem); err != nil {
			return err
		}
		q.notices.recovered(d, i)
	}
	if batchCancelled {
		return sender.ErrLANBatchCancelled
	}
	if checkFailed {
		return errNotAvailable
	}
	if unresolved {
		return errInterrupted
	}
	return nil
}

// Only a bare unknown warrants waiting. Keep the original four-second
// reconciliation budget, reserving time for the last query. Each GET
// revalidates the route, identity, certificate and exact item proof.
func awaitResumeReceipt(ctx context.Context, query func() (bool, *sender.LANPartial, bool, error)) (bool, *sender.LANPartial, bool, error) {
	for _, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond} {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay+250*time.Millisecond {
			return false, nil, false, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return false, nil, false, ctx.Err()
		case <-time.After(delay):
		}
		if ctx.Err() != nil {
			return false, nil, false, ctx.Err()
		}
		ok, part, cancelled, err := query()
		if ok || part != nil || cancelled || err != nil {
			return ok, part, cancelled, err
		}
	}
	return false, nil, false, nil
}

func (s *deliveryShelf) partialHint(id string, index int, n *int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	if !ok || !s.busy[id] || !d.Items[index].AllowPartial || d.Items[index].State != pendingItem {
		return
	}
	d.Items = slices.Clone(d.Items)
	d.Items[index].Partial = n
	s.index[id] = d
}
func (q *windowsSends) deliveryAction(ctx context.Context, id, action string) error {
	if q == nil || q.ledger == nil {
		return errDraftUnavailable
	}
	s := q.ledger
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	c := q.store.Network()
	if s.closing || !ok || !d.valid(c) || s.busy[id] {
		return errDraftUnavailable
	}
	switch action {
	case "removeLAN":
		return s.remove(id)
	case "checkLAN":
		if !d.has(pendingItem) {
			return errDraftUnavailable
		}
	case "resumeLAN":
		if d.BatchCancelled || !d.hasPartial() {
			return errDraftUnavailable
		}
	case "continueLAN":
		if d.BatchCancelled || !d.has(unsentItem) || d.hasPartial() || (d.RequireGap && d.has(pendingItem)) {
			return errDraftUnavailable
		}
	default:
		return errDraftUnavailable
	}
	s.busy[id] = true
	go func() {
		resume := action == "continueLAN" || action == "resumeLAN"
		a := q.notices.resume(c, d)
		err := q.reconcileAttempt(ctx, c, d, resume, a)
		a.capture(s, id)
		msg := s.completeAction(id, resume, err)
		if msg != "" && a != nil {
			a.finish(err)
		}
		if q.notify != nil && msg != "" {
			q.notify("AirClip 局域网传输", msg)
		}
	}()
	return nil
}
func (q *windowsSends) reconcile(parent context.Context, c config.Config, d delivery, resume bool) error {
	return q.reconcileAttempt(parent, c, d, resume, nil)
}
func (q *windowsSends) reconcileAttempt(parent context.Context, c config.Config, d delivery, resume bool, a *sendAttempt) error {
	w := &sendSelection{auth: c, peer: d.Scope.Peer}
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)
	q.mu.Lock()
	if q.exiting {
		q.mu.Unlock()
		return errExiting
	}
	if q.active == nil {
		q.active = make(map[*sendSelection]context.CancelCauseFunc)
	}
	q.active[w] = stop
	q.mu.Unlock()
	defer func() { q.mu.Lock(); delete(q.active, w); q.mu.Unlock() }()
	if !d.valid(c) || !w.valid(q.store.Network()) {
		return errSendChanged
	}
	probe, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	p, route := q.probe(probe, w)
	if route != config.Local {
		return errNotAvailable
	}
	if !strings.EqualFold(d.Certificate, p.LANCertFP) {
		return errRecoveryIdentity
	}
	client := lanSendOnly(func() config.Config {
		now := q.store.Network()
		if ctx.Err() != nil || !w.valid(now) || !d.valid(now) {
			return config.Config{}
		}
		return now
	})
	if ok, err := client.SupportsLANRecovery(probe, p, d.RequireGap && resume); err != nil {
		return errNotAvailable
	} else if !ok {
		return errRecoveryCapability
	}
	// Unknown is not proof of non-delivery. Even if it stays unknown, distinct
	// never-dispatched items are safe to send on explicit request.
	err := q.lookup(probe, client, p, d)
	if err != nil && !errors.Is(err, errInterrupted) {
		return err
	}
	q.ledger.mu.Lock()
	fresh, ok := q.ledger.index[d.ID]
	q.ledger.mu.Unlock()
	if !ok || !fresh.valid(q.store.Network()) {
		return errSendChanged
	}
	if fresh.BatchCancelled && resume {
		return sender.ErrLANBatchCancelled
	}
	if !resume {
		if fresh.hasPartial() {
			return errRecoveryPartial
		}
		return err
	}
	// Check the last locally confirmed item before opening or sending any
	// source, even when the recovery plan has holes or starts with a partial.
	// Its exact proof can now carry a durable batch cancellation.
	for i := len(fresh.Items) - 1; i >= 0; i-- {
		it := fresh.Items[i]
		if it.State != savedItem {
			continue
		}
		if e := client.RecheckLANBatch(probe, p, fresh.ID, i, len(fresh.Items), it.Identity.Size, it.Identity.Digest); e != nil {
			if errors.Is(e, sender.ErrLANBatchCancelled) {
				if e := q.ledger.cancelBatch(fresh.ID); e != nil {
					return e
				}
				return sender.ErrLANBatchCancelled
			}
			if errors.Is(e, sender.ErrLANCancelUnconfirmed) {
				return e
			}
			return errRecoveryProof
		}
		break
	}
	var files []sender.TrackedFile
	for i, it := range fresh.Items {
		// The user may have clicked 'unsent only'. Do not expand that scope
		// to newly discovered partials until a separate explicit action.
		partial := it.State == pendingItem && it.AllowPartial && it.Partial != nil && d.Items[i].Partial != nil
		if it.State != unsentItem && !partial {
			continue
		}
		info, e := clipboard.ApproveFiles([]string{it.Path})
		if e != nil {
			return errRecoverySource
		}
		stamp, e := draftIdentity(it.Path, info[0])
		if e != nil || stamp != it.Identity {
			return errRecoverySource
		}
		files = append(files, sender.TrackedFile{Index: i, Path: it.Path, Info: info[0], Digest: stamp.Digest, Resume: partial})
	}
	if len(files) == 0 {
		if fresh.has(pendingItem) {
			return errInterrupted
		}
		return nil
	}
	if i := files[0].Index; i > 0 && fresh.Items[i-1].State == savedItem {
		prev := fresh.Items[i-1].Identity
		files[0].PreviousDigest, files[0].PreviousSize = prev.Digest, prev.Size
	}
	if fresh.ExitPaused {
		if err := q.ledger.resumeAfterExit(fresh.ID); err != nil {
			return err
		}
	}
	a.observe(client)
	_, err = q.dispatchTracked(ctx, client, p, fresh, files)
	return err
}
