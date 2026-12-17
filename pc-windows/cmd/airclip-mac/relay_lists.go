package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

type outgoingRow struct {
	protocol.TransferMeta
	ExpiresAt int64 `json:"expires_at"`
	InFlight  bool  `json:"in_flight"`
	handle    string
}

type relayLists struct {
	outgoing map[string]outgoingRow
	request  context.CancelFunc
	busy     bool
	revision uint64
	expiry   *time.Timer
}

var safeWireID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var errRelayList = errors.New("未能核对服务器暂存状态，请刷新后重试")

// Only user actions reach this API. Do not follow even same-host redirects:
// the configured base path and the selected item are part of the operation.
func relayListRequest(ctx context.Context, c config.Config, method, path string, result any) error {
	endpoint := strings.TrimRight(c.ServerURL, "/") + "/api/v1/relay/" + path + "?device_id=" + url.QueryEscape(c.DeviceID)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return errRelayList
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return errRelayList
	}
	defer res.Body.Close()
	if method == http.MethodDelete {
		switch res.StatusCode {
		case 409:
			return errors.New("对方正在领取，无法撤回。请稍后刷新")
		case 404:
			return errors.New("暂存已不存在，请刷新查看最新状态")
		}
	}
	if res.StatusCode != 200 {
		return errRelayList
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, result) != nil {
		return errRelayList
	}
	return nil
}

type relaySnapshot struct {
	pending []protocol.TransferMeta
	sent    map[string]outgoingRow
}

func loadLists(ctx context.Context, c config.Config) (relaySnapshot, error) {
	var inbox struct {
		OK    bool
		Items []protocol.TransferMeta
	}
	var sent struct{ Items []outgoingRow }
	var snapshot relaySnapshot
	if relayListRequest(ctx, c, "GET", "pending", &inbox) != nil || !inbox.OK || inbox.Items == nil || relayListRequest(ctx, c, "GET", "outgoing", &sent) != nil || sent.Items == nil {
		return snapshot, errRelayList
	}
	snapshot.sent = make(map[string]outgoingRow, len(sent.Items))
	for _, row := range sent.Items {
		_, exists := snapshot.sent[row.TransferID]
		if exists || !safeWireID.MatchString(row.TransferID) || row.FromDeviceID != c.DeviceID || !otherDevice(&c, row.ToDeviceID) || row.Mode != protocol.ModeOffline || row.ExpiresAt <= 0 || row.ExpiresAt > 253402300799 || row.Size < 0 || row.BatchID == "" || row.BatchIndex < 0 || row.BatchIndex >= row.BatchTotal {
			return snapshot, errRelayList
		}
		row.handle = transferID()
		snapshot.sent[row.TransferID] = row
	}
	for _, m := range inbox.Items {
		if m.Mode != protocol.ModeOffline || m.ToDeviceID != c.DeviceID || !safeWireID.MatchString(m.TransferID) || m.Size < 0 {
			return snapshot, errRelayList
		}
	}
	snapshot.pending = inbox.Items
	return snapshot, nil
}

func (a *engine) relayCommand(req command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	n := &a.netState
	c := a.store.Network()
	ctx := n.ctx
	if ctx == nil || ctx.Err() != nil || !n.connected || req.GroupEpoch != a.groupEpoch || req.Session != n.session || n.lists.busy || c.Token == "" || c.ServerURL == "" {
		return
	}
	var selected outgoingRow
	switch req.Op {
	case "revokeRelay":
		for _, row := range n.lists.outgoing {
			if row.handle == req.ID {
				selected = row
				break
			}
		}
		if selected.handle == "" || selected.InFlight || selected.ExpiresAt <= time.Now().Unix() || selected.FromDeviceID != c.DeviceID {
			return
		}
	case "refreshRelay":
	default:
		return
	}
	// Reconcile only rows that existed before this read. A later upload may
	// legitimately be missing from the snapshot. Never infer delivery here.
	a.taskMu.Lock()
	before := make(map[string]string, len(a.stored))
	for id, item := range a.stored {
		before[id] = item.view.Receipt.TransferID
	}
	a.taskMu.Unlock()
	n.lists.busy = true
	revision := n.lists.revision
	request, stop := context.WithCancel(ctx)
	n.lists.request = stop
	a.workers.Go(func() {
		defer stop()
		var result relaySnapshot
		var err error
		if req.Op == "refreshRelay" {
			result, err = loadLists(request, c)
		} else {
			var ack struct{ OK bool }
			err = relayListRequest(request, c, "DELETE", "outgoing/"+selected.TransferID, &ack)
			if err == nil && !ack.OK {
				err = errRelayList
			}
		}
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		current := a.store.Network()
		if n.ctx != ctx || request.Err() != nil || !n.connected || req.Session != n.session || req.GroupEpoch != a.groupEpoch {
			return
		}
		n.lists.request = nil
		n.lists.busy = false
		if current.Token != c.Token || current.GroupGeneration != c.GroupGeneration || current.DeviceID != c.DeviceID || current.ServerURL != c.ServerURL {
			return
		}
		if err != nil {
			a.notice("error", err.Error())
			return
		}
		if req.Op == "revokeRelay" {
			delete(n.lists.outgoing, selected.TransferID)
			a.reconcileStored(before, selected.TransferID)
			a.emitOutgoingLocked()
			a.notice("status", "已撤回服务器暂存，保留本地文件")
			return
		}
		if revision != n.lists.revision {
			a.notice("status", "待收或暂存状态已变化，请重新刷新")
			return
		}
		n.lists.outgoing = result.sent
		a.reconcileStored(before, "")
		for wire, x := range n.invitations {
			if x.meta.Mode == protocol.ModeOffline {
				delete(n.invitations, wire)
			}
		}
		for _, m := range result.pending {
			a.addInviteLocked(ctx, m)
		}
		a.emitInvitesLocked("*")
		a.emitOutgoingLocked()
	})
}

func (a *engine) reconcileStored(before map[string]string, revoked string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for id, wire := range before {
		item, ok := a.stored[id]
		if !ok || item.view.Receipt.TransferID != wire {
			continue
		}
		if revoked != "" {
			if wire != revoked {
				continue
			}
			delete(a.stored, id)
			v := item.view
			v.State = transfer.Cancelled
			a.emitTransfer(id, &tracking{target: item.target, kind: item.kind, path: item.path, batch: item.batch}, v)
		} else if _, exists := a.netState.lists.outgoing[wire]; !exists {
			a.finishStored(id, item, false)
		}
	}
}

func (a *engine) emitOutgoingLocked() {
	n := &a.netState
	ctx := n.ctx
	l := &n.lists
	if l.expiry != nil {
		l.expiry.Stop()
		l.expiry = nil
	}
	l.revision++
	rows := make([]event, 0, len(l.outgoing))
	c := a.store.Get()
	known := a.knownDevices(&c)
	var next time.Time
	for wire, row := range l.outgoing {
		deadline := time.Unix(row.ExpiresAt, 0)
		if !deadline.After(time.Now()) {
			delete(l.outgoing, wire)
			a.taskMu.Lock()
			for id, item := range a.stored {
				if item.view.Receipt.TransferID == wire {
					a.finishStored(id, item, false)
				}
			}
			a.taskMu.Unlock()
			continue
		}
		if next.IsZero() || deadline.Before(next) {
			next = deadline
		}
		name := receiver.SanitizeFilename(row.Filename)
		if row.Kind == protocol.KindText {
			name = "剪贴板文本"
		}
		device := known[row.ToDeviceID].DisplayName()
		if alias := c.Aliases[row.ToDeviceID]; alias != "" {
			device = alias
		}
		batch := localBatch(row.handle, row.ToDeviceID, c.GroupGeneration, transfer.View{Sending: true, Batch: row.BatchID, Total: row.BatchTotal})
		rows = append(rows, event{"id": row.handle, "target": row.ToDeviceID, "device": device, "name": name, "size": row.Size, "kind": row.Kind, "route": row.Mode, "batch": batch, "index": row.BatchIndex, "total": row.BatchTotal, "expiresAtMs": deadline.UnixMilli(), "inFlight": row.InFlight})
	}
	slices.SortFunc(rows, func(x, y event) int {
		if x["batch"] == y["batch"] {
			return x["index"].(int) - y["index"].(int)
		}
		return strings.Compare(x["batch"].(string), y["batch"].(string))
	})
	_ = a.emit(event{"event": "relayOutgoing", "session": n.session, "groupEpoch": a.groupEpoch, "outgoing": rows})
	if !next.IsZero() {
		l.expiry = time.AfterFunc(time.Until(next), func() {
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if ctx == n.ctx && ctx.Err() == nil && n.connected {
				a.emitOutgoingLocked()
			}
		})
	}
}
