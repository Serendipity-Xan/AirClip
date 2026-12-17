package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

// Wire IDs are only used inside the authenticated session. A choice accepts
// exactly the currently visible members, never a future file in the batch.
type relayInvitation struct {
	meta      protocol.TransferMeta
	id, batch string
	expires   time.Time
}

// May run under the aggregator's commit lock. Never acquire peerMu here.
func relayAllowed(c, auth config.Config, m protocol.TransferMeta) bool {
	return c.ServerURL != "" && c.ServerURL == auth.ServerURL && c.DeviceID == auth.DeviceID && c.Token == auth.Token && c.GroupGeneration == auth.GroupGeneration &&
		(m.GroupGeneration == nil || *m.GroupGeneration == c.GroupGeneration) && m.ToDeviceID == c.DeviceID && canStore(c, m.FromDeviceID) &&
		(m.Mode == protocol.ModeOffline || m.Mode == protocol.ModeStream) && m.TransferID != "" && len(m.TransferID) <= 128 && !strings.ContainsAny(m.TransferID, `/\`) && m.TransferID != "." && m.TransferID != ".." &&
		m.BatchID != "" && m.BatchIndex >= 0 && m.BatchIndex < m.BatchTotal && m.Size >= -1
}

func (a *engine) inviteRelay(ctx context.Context, m protocol.TransferMeta) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	if batch := a.addInviteLocked(ctx, m); batch != "" {
		a.emitInvitesLocked(batch)
	}
}

func (a *engine) addInviteLocked(ctx context.Context, m protocol.TransferMeta) string {
	n := &a.netState
	c := a.store.Network()
	if ctx.Err() != nil || n.ctx != ctx || !n.connected || !relayAllowed(c, c, m) || n.invitations[m.TransferID] != nil {
		return ""
	}
	if n.invitations == nil {
		n.invitations = make(map[string]*relayInvitation)
	}
	id := transferID()
	batch := localBatch(id, m.FromDeviceID, c.GroupGeneration, transfer.View{Batch: m.BatchID, Total: m.BatchTotal})
	for _, prev := range n.invitations {
		if prev.batch == batch && (prev.meta.BatchIndex == m.BatchIndex || prev.meta.BatchTotal != m.BatchTotal) {
			return ""
		}
	}
	var expires time.Time
	if m.Mode == protocol.ModeStream {
		ttl := 20 * time.Second
		if m.RelayV == 2 {
			ttl = 90 * time.Second
		}
		expires = time.Now().Add(ttl)
	}
	n.invitations[m.TransferID] = &relayInvitation{meta: m, id: id, batch: batch, expires: expires}
	return batch
}

func (a *engine) clearInvitesLocked() {
	n := &a.netState
	if n.lists.request != nil {
		n.lists.request()
	}
	if n.lists.expiry != nil {
		n.lists.expiry.Stop()
	}
	n.lists = relayLists{revision: n.lists.revision + 1}
	if n.inviteTimer != nil {
		n.inviteTimer.Stop()
		n.inviteTimer = nil
	}
	if len(n.invitations) > 0 {
		clear(n.invitations)
		a.emitInvitesLocked("")
	}
}

func (a *engine) pruneInvitesLocked(c config.Config) {
	n := &a.netState
	changed := false
	for wire, item := range n.invitations {
		if !relayAllowed(c, c, item.meta) || (!item.expires.IsZero() && !time.Now().Before(item.expires)) {
			delete(n.invitations, wire)
			changed = true
		}
	}
	if changed {
		a.emitInvitesLocked("*")
	}
}

func (a *engine) emitInvitesLocked(rotate string) {
	n := &a.netState
	n.lists.revision++
	ctx := n.ctx
	var next time.Time
	if n.inviteTimer != nil {
		n.inviteTimer.Stop()
		n.inviteTimer = nil
	}
	rows := make([]event, 0, len(n.invitations))
	for _, item := range n.invitations {
		if item.batch == rotate || rotate == "*" {
			item.id = transferID()
		}
		m := item.meta
		if !item.expires.IsZero() && (next.IsZero() || item.expires.Before(next)) {
			next = item.expires
		}
		name := receiver.SanitizeFilename(m.Filename)
		if m.Kind == protocol.KindText {
			name = "剪贴板文本"
		}
		rows = append(rows, event{"id": item.id, "name": name, "target": m.FromDeviceID, "device": m.FromDeviceName, "kind": m.Kind, "size": m.Size, "route": m.Mode, "batch": item.batch, "index": m.BatchIndex, "total": m.BatchTotal})
	}
	slices.SortFunc(rows, func(x, y event) int {
		if x["batch"] == y["batch"] {
			return x["index"].(int) - y["index"].(int)
		}
		return strings.Compare(x["batch"].(string), y["batch"].(string))
	})
	if ctx == nil || ctx.Err() != nil {
		return
	}
	_ = a.emit(event{"event": "relayInvites", "items": rows, "session": n.session, "groupEpoch": a.groupEpoch})
	if !next.IsZero() {
		n.inviteTimer = time.AfterFunc(time.Until(next), func() {
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if ctx == a.netState.ctx && ctx.Err() == nil {
				a.pruneInvitesLocked(a.store.Network())
			}
		})
	}
}

func (a *engine) chooseRelay(req command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	n := &a.netState
	ctx, client := n.ctx, n.client
	if ctx == nil || ctx.Err() != nil || !n.connected || req.ID == "" || (req.Op != "receiveRelay" && req.Op != "ignoreRelay") {
		return
	}
	a.pruneInvitesLocked(a.store.Network())
	var batch string
	for _, x := range n.invitations {
		if x.id == req.ID {
			batch = x.batch
			break
		}
	}
	if batch == "" {
		return
	}
	var selected []protocol.TransferMeta
	for wire, x := range n.invitations {
		if x.batch == batch {
			selected = append(selected, x.meta)
			delete(n.invitations, wire)
		}
	}
	a.emitInvitesLocked("")
	if req.Op == "ignoreRelay" || client == nil {
		return
	}
	slices.SortFunc(selected, func(x, y protocol.TransferMeta) int { return x.BatchIndex - y.BatchIndex })
	jobs := make(chan protocol.TransferMeta, len(selected))
	for _, m := range selected {
		jobs <- m
	}
	close(jobs)
	for range min(4, len(selected)) {
		a.workers.Go(func() {
			for meta := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := client.Receive(ctx, meta); err != nil && ctx.Err() == nil && !errors.Is(err, transfer.ErrCancelled) && !errors.Is(err, context.Canceled) {
					a.notice("error", "中转接收未能确认，请查看传输记录并检查通道或有效期")
				}
			}
		})
	}
}

// A list entry disappearing can mean expiry or revocation. Only an explicit
// receiver commit with the complete original identity proves delivery.
func (a *engine) acceptReceipt(ctx context.Context, m protocol.TransferMeta) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	c := a.store.Network()
	if ctx == nil || ctx != a.netState.ctx || ctx.Err() != nil || m.TransferID == "" || m.FromDeviceID != c.DeviceID || m.Mode != protocol.ModeOffline || c.ServerURL == "" {
		return
	}
	if row, ok := a.netState.lists.outgoing[m.TransferID]; ok && row.ToDeviceID == m.ToDeviceID && row.BatchID == m.BatchID && row.BatchIndex == m.BatchIndex && row.BatchTotal == m.BatchTotal && row.Size == m.Size && row.Kind == m.Kind {
		delete(a.netState.lists.outgoing, m.TransferID)
		a.emitOutgoingLocked()
	} else {
		a.netState.lists.revision++
	}
	a.report(false)
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	// A fast receiver can commit before the upload request returns its wire ID.
	// Keep only an exact candidate on that task until FinishUpload validates it.
	for _, row := range a.active {
		v := row.last
		if v.Sending && !row.endpointChanged && row.endpoint == c.ServerURL && row.generation == c.GroupGeneration && row.target == m.ToDeviceID && row.kind == m.Kind && v.Batch == m.BatchID && v.Index == m.BatchIndex && v.Total == m.BatchTotal && v.Size == m.Size {
			row.earlyCommit = &m
		}
	}
	for id, item := range a.stored {
		v := item.view
		if item.generation == c.GroupGeneration && item.target == m.ToDeviceID && v.Batch == m.BatchID && v.Index == m.BatchIndex && v.Total == m.BatchTotal && v.Bytes == m.Size && v.Receipt.TransferID == m.TransferID && item.kind == m.Kind {
			a.finishStored(id, item, true)
			return
		}
	}
}
