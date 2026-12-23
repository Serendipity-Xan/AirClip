package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

const sendFailure = "发送未完成，请检查设备、局域网连接和源文件后重试"

// Wire keys (batch:index) can be reused by retries. Only the local, random
// instance ID travels through the AppKit control pipe and history.
func transferID() string { return rand.Text() }

// Group sequential arrivals without keeping a map of expired batches or
// exposing a peer-supplied wire key to the web view. Never control by batch.
var batchSalt = rand.Text()

func localBatch(id, peer string, generation uint64, v transfer.View) string {
	if v.Batch == "" || v.Total <= 1 {
		return id
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%s:%d:%t:%q:%q", batchSalt, generation, v.Sending, peer, v.Batch))
	return fmt.Sprintf("%x", key[:16])
}

const lanResumeNote = "局域网交付未确认，请在记录中核对并续传；若分片已过期，请先确认对方未收到，再重新发送"

type tracking struct {
	lanResume                              string
	lanPreflight                           error // non-nil until a fresh send has a durable checkpoint
	legacyLAN                              bool
	task                                   *transfer.Task
	target, kind, path, text               string
	batch, failure, endpoint               string
	earlyCommit                            *protocol.TransferMeta
	endpointChanged                        bool
	last                                   transfer.View
	autoCopy, duplicate, committed, queued bool
	generation                             uint64
}

// For transports whose IDs come from a peer/server, keep the wire metadata
// for the network ACK and give only this local copy to the aggregator. The
// caller must authenticate and authorize its route before creating a task.
func (a *engine) beginIncoming(meta protocol.TransferMeta, group string) (protocol.TransferMeta, *transfer.Task) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	return a.beginIncomingLocked(meta, group)
}

func (a *engine) beginIncomingLocked(meta protocol.TransferMeta, group string) (protocol.TransferMeta, *transfer.Task) {
	meta.TransferID = transferID()
	task := a.admitIncomingLocked(meta, group)
	if task == nil {
		return protocol.TransferMeta{}, nil
	}
	return meta, task
}

// LAN already assigns a local random ID before invoking this observer.
func (a *engine) OnIncoming(meta protocol.TransferMeta, group string) *transfer.Task {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	return a.admitIncomingLocked(meta, group)
}

func (a *engine) admitIncomingLocked(meta protocol.TransferMeta, group string) *transfer.Task {
	c := a.store.Get()
	if group == "" || group != c.Token || meta.GroupGeneration == nil || *meta.GroupGeneration != c.GroupGeneration ||
		(meta.ToDeviceID != "" && meta.ToDeviceID != c.DeviceID) || c.Hidden(meta.FromDeviceID) ||
		(meta.Mode != protocol.ModeLAN && (!otherDevice(&c, meta.FromDeviceID) || meta.ToDeviceID != c.DeviceID)) {
		return nil
	}
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.ctx.Err() != nil || !a.availableID(meta.TransferID) {
		return nil
	}
	task := transfer.Incoming(meta)
	a.registerLocked(meta.TransferID, &tracking{task: task, target: meta.FromDeviceID, kind: meta.Kind, generation: c.GroupGeneration})
	return task
}

func (a *engine) track(id string, task *transfer.Task, target, kind, path string) {
	a.register(id, &tracking{task: task, target: target, kind: kind, path: path})
}

func (a *engine) register(id string, row *tracking) bool {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.ctx.Err() != nil {
		row.task.Control(transfer.Cancelled)
		return false
	}
	if !a.availableID(id) {
		return false
	}
	row.generation = a.store.Get().GroupGeneration
	a.registerLocked(id, row)
	return true
}

func (a *engine) availableID(id string) bool {
	_, stored := a.stored[id]
	return id != "" && a.active[id] == nil && !stored
}

func (a *engine) registerLocked(id string, row *tracking) {
	if a.active == nil {
		a.active = make(map[string]*tracking)
	}
	row.batch = localBatch(id, row.target, row.generation, row.task.View())
	a.active[id] = row
	a.update(id, row, true)
	// One coalesced timer for all active tasks, no idle polling or per-read IPC.
	if a.monitor == nil {
		a.monitor = time.AfterFunc(250*time.Millisecond, a.tick)
	}
}

func (a *engine) tick() {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for id, row := range a.active {
		a.update(id, row, false)
	}
	if len(a.active) == 0 || a.ctx.Err() != nil {
		a.monitor = nil
	} else {
		a.monitor.Reset(250 * time.Millisecond)
	}
}

func (a *engine) report(force bool) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for id, row := range a.active {
		a.update(id, row, force)
	}
}

func (a *engine) update(id string, row *tracking, force bool) {
	v := row.task.View()
	// Do not retire the row before the sender can classify a lost receipt.
	if v.State == transfer.Cancelled && v.DeliveryPending {
		return
	}
	v.IdleSeconds = 0 // speed already reflects stalls, avoid identical idle events
	if !force && v == row.last {
		return
	}
	row.last = v
	if v.State == transfer.Done && v.Sending && !v.Receipt.PeerConfirmed {
		switch {
		case v.Receipt.Mode == protocol.ModeOffline || v.Route == protocol.ModeOffline:
			v.Route = protocol.ModeOffline
			if v.Receipt.TransferID != "" && !row.endpointChanged && (row.endpoint == "" || row.endpoint == a.store.Get().ServerURL) {
				if m := row.earlyCommit; m == nil || m.TransferID != v.Receipt.TransferID || m.Size != v.Bytes {
					a.holdStored(id, row, v)
					v.State = "stored"
				}
			} else {
				v.State, v.Note = transfer.Failed, sender.ErrDeliveryUnconfirmed.Error()
			}
		case v.Route == protocol.ModeStream:
			// V1 only confirms a pipe flush, not a receiver commit.
			v.State, v.Note = transfer.Failed, sender.ErrDeliveryUnconfirmed.Error()
		}
	}
	// Publication is irreversible even if a final transport ACK is lost.
	if !v.Sending && (row.committed || row.duplicate) && (v.State == transfer.Failed || v.State == transfer.Cancelled) {
		v.State = transfer.Done
	}
	// Only a fresh send still behind the checkpoint gate is known not to
	// have uploaded. Stopping a verification cannot undo a previous attempt.
	if v.Sending && row.lanResume != "" {
		if row.lanPreflight != nil && v.State == transfer.Failed {
			row.lanResume, row.failure = "", row.lanPreflight.Error()
		} else if row.lanPreflight == nil && v.State == transfer.Cancelled {
			v.State = transfer.Failed // journal offers verification, not resend
		}
	}
	a.emitTransfer(id, row, v)
	if v.State != transfer.Running && v.State != transfer.Paused {
		row.task.Release()
		delete(a.active, id)
	}
}

// Never forward a raw network, filesystem or peer error to the journal.
func failureMessage(note string, sending bool) string {
	switch {
	case note == sender.ErrStorageDenied.Error(), note == sender.ErrStorageUnavailable.Error(), note == sender.ErrDirectDenied.Error():
		return note
	case note == sender.ErrNoAllowedRoute.Error():
		return blockedRoute
	case note == sender.ErrDeliveryUnconfirmed.Error():
		return sender.ErrDeliveryUnconfirmed.Error()
	case strings.Contains(note, "超时"), strings.Contains(note, "timeout"), strings.Contains(note, "deadline exceeded"):
		return "传输超时，请确认对方在线后重试"
	case strings.Contains(note, "暂存空间已满"):
		return "服务器暂存空间已满，请收取或撤回待收项"
	case strings.Contains(note, "不暂存服务器"):
		return "文件超过服务器暂存上限，请等对方上线后再发送"
	case strings.Contains(note, "空间"), strings.Contains(note, "no space left"):
		return "存储空间不足，请清理空间后重试"
	case strings.Contains(note, "证书"), strings.Contains(note, "安全连接"), strings.Contains(note, "不可达"):
		return "无法建立局域网安全连接，请检查设备组和网络"
	case strings.Contains(note, "permission denied"), strings.Contains(note, "权限"):
		return "没有文件访问权限，请检查源文件与接收目录"
	case sending:
		return sendFailure
	default:
		return "接收未完成，请检查网络、接收目录和磁盘空间"
	}
}

func (a *engine) emitTransfer(id string, row *tracking, v transfer.View) {
	direction, phase, msg := "receive", v.State, ""
	if v.Sending {
		direction = "send"
	}
	kind, name := row.kind, receiver.SanitizeFilename(v.Name)
	switch kind {
	case protocol.KindText:
		name = "剪贴板文本"
	case protocol.KindImage:
		if v.Name == "" {
			name = "剪贴板图片"
		}
	default:
		kind = protocol.KindFile
	}
	live := v.State == transfer.Running || v.State == transfer.Paused
	switch {
	case v.RemotePaused && v.State == transfer.Paused:
		phase, msg = transfer.Paused, "双方已暂停"
	case v.RemotePaused && live:
		phase, msg = transfer.Paused, "对方已暂停"
	case v.State == transfer.Running && row.queued && v.Route == "":
		phase, msg = "queued", "请求已接纳，尚未交付"
	case v.State == "responded":
		msg = "已响应手机拉取，手机端写入结果未知"
	case v.State == "stored":
		msg = "服务器暂存，等待对端接收"
	case v.State == transfer.Done && row.duplicate:
		phase = "duplicate"
	case v.State == transfer.Done:
		phase = "success"
		if v.Size < 0 {
			v.Size = v.Bytes
		}
		if elapsed := v.Finished.Sub(v.Started); elapsed > 0 && v.Bytes > 0 {
			v.Speed = int64(float64(v.Bytes) / elapsed.Seconds())
		}
	case v.State == transfer.Failed:
		msg = failureMessage(v.Note, v.Sending)
		if msg == sendFailure {
			switch v.Route {
			case protocol.ModeP2P:
				msg = directFailure
			case protocol.ModeStream, protocol.ModeOffline:
				msg = storageFailure
			}
		}
		if row.failure != "" {
			msg = row.failure
		}
	case v.State == transfer.Cancelled:
		msg = "已取消传输"
		if v.Receipt.Mode == protocol.ModeOffline {
			msg = "已撤回服务器暂存"
		}
	}
	e := event{"event": "transfer", "id": id, "direction": direction, "name": name,
		"device": v.Peer, "target": row.target, "kind": kind, "size": v.Size, "done": v.Bytes,
		"speed": v.Speed, "phase": phase, "path": row.path, "message": msg,
		"batch": row.batch, "index": v.Index, "total": max(1, v.Total), "route": v.Route,
		"cancellable": live, "pausable": live && phase != "queued" && (!v.RemotePaused || v.State == transfer.Paused),
		"remotePaused": v.RemotePaused, "localPaused": live && v.State == transfer.Paused, "wholePaused": live && v.WholePaused}
	if phase == transfer.Cancelled && v.Receipt.Mode == protocol.ModeOffline || phase == transfer.Failed && v.Note == sender.ErrDeliveryUnconfirmed.Error() {
		e["unconfirmed"] = true
	}
	if row.lanResume != "" && v.Sending && (live || phase == transfer.Failed) {
		e["lanResume"] = row.lanResume
		if live && row.lanPreflight != nil {
			e["lanPreflight"] = true
		}
		if !live {
			e["message"] = lanResumeNote
			e["unconfirmed"] = true
		}
		if live && v.Note == "等待局域网恢复，正在重试未确认的分片" {
			e["message"] = v.Note
		}
	}
	if row.legacyLAN && phase == transfer.Failed && v.Note != sender.ErrDeliveryUnconfirmed.Error() {
		e["message"] = errLegacyLAN.Error()
	}
	if phase == "success" && !v.Sending {
		e["auto"] = row.autoCopy
		e["awaitDelivery"] = true
	}
	if phase == "success" && row.text != "" {
		e["text"] = row.text
	}
	_ = a.emit(e)
}

// The first committed outcome owns the path. Never resolve by wire key or display name.
func (a *engine) pendingReceive(m protocol.TransferMeta) *tracking {
	row := a.active[m.TransferID]
	if row == nil || row.committed || row.duplicate || row.last.Sending || row.target != m.FromDeviceID ||
		row.last.Batch != m.BatchID || row.last.Index != m.BatchIndex || row.last.Total != m.BatchTotal || row.kind != m.Kind ||
		m.GroupGeneration == nil || *m.GroupGeneration != row.generation {
		return nil
	}
	c := a.store.Get()
	if c.GroupGeneration != row.generation || (m.ToDeviceID != "" && m.ToDeviceID != c.DeviceID) {
		return nil
	}
	return row
}

func (a *engine) duplicate(m protocol.TransferMeta) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if row := a.pendingReceive(m); row != nil {
		row.duplicate = true
	}
}

func (a *engine) published(m protocol.TransferMeta, path, text string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if row := a.pendingReceive(m); row != nil {
		row.committed = true
		row.path = path
		row.autoCopy = !a.store.Get().DisableClipboardWrite
		if m.BatchTotal == 1 && len(text) <= 64<<10 && !containsPairLink(text) && row.autoCopy {
			row.text = text
		}
	}
}

func (a *engine) batchActive(peer, batch string) bool {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for _, row := range a.active {
		if !row.last.Sending && row.target == peer && row.last.Batch == batch {
			return true
		}
	}
	return false
}

func (a *engine) control(req command) {
	state := map[string]string{"pause": transfer.Paused, "resume": transfer.Running, "cancel": transfer.Cancelled}[req.Op]
	if state == "" || (req.ID != "" && (len(req.IDs) != 0 || req.Whole)) {
		return
	}
	ids := req.IDs
	if req.ID != "" {
		ids = []string{req.ID}
	}
	a.taskMu.Lock()
	jobs := make(map[string]*transfer.Task)
	var batch string
	for _, id := range ids {
		if row := a.active[id]; row != nil {
			// Multiple explicit selections are sent as separate commands. Never
			// apply one whole-batch operation to unrelated local instances.
			if batch != "" && batch != row.batch {
				a.taskMu.Unlock()
				return
			}
			batch = row.batch
			if row.committed || row.duplicate {
				continue
			}
			if row.queued && row.last.Route == "" && state != transfer.Cancelled {
				continue
			}
			jobs[id] = row.task
		}
	}
	transfer.ApplyInstances(jobs, state, req.Whole)
	for id := range jobs {
		a.update(id, a.active[id], false)
	}
	a.taskMu.Unlock()
	if state == transfer.Cancelled && len(jobs) != 0 && a.server != nil {
		a.server.SweepMultipart()
	}
}

func (a *engine) stopTransfers() {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.monitor != nil {
		a.monitor.Stop()
	}
	for _, row := range a.active {
		// The cancelled engine context stops workers. An explicit Cancelled
		// control would destroy the remote staging needed after a restart.
		if row.lanResume != "" && a.ctx.Err() != nil {
			continue
		}
		row.task.Control(transfer.Cancelled)
	}
	clear(a.active)
	clear(a.stored)
}

func (a *engine) OnClipboardSent(peer, kind string, size int, err error) {
	a.peerMu.Lock()
	p, ok := a.peers[peer]
	a.peerMu.Unlock()
	v := transfer.View{Peer: peer, Sending: true, Size: int64(size), State: transfer.Failed, Route: protocol.ModeLAN}
	if ok {
		v.Peer = p.DisplayName()
	}
	if err == nil {
		v.State, v.Bytes = transfer.Done, v.Size
	}
	a.emitTransfer(transferID(), &tracking{kind: kind, target: peer}, v)
}

// Failures before sender creates a task should also be retryable in history.
func (a *engine) rejected(req command, peer, msg string) {
	if req.ID != "" {
		// Before a replacement task exists, retain the original history row.
		_ = a.emit(event{"event": "retryRejected", "id": req.ID})
		a.notice("error", msg)
		return
	}
	// A rejected multi-file request has no sender batch yet. Give just this
	// selection an opaque local handle, never derived from the paths.
	var paths []string
	for _, path := range req.Paths {
		if filepath.IsAbs(path) {
			paths = append(paths, path)
		}
	}
	batch := transferID()
	for i, path := range paths {
		// A blocked or failed Finder preflight has not approved a local
		// retry path. Keep only the display name in its failure record.
		retryPath := path
		if req.isDrop() && len(req.approved) == 0 {
			retryPath = ""
		}
		a.emitTransfer(transferID(), &tracking{target: req.Target, kind: protocol.KindFile, path: retryPath, failure: msg, batch: batch},
			transfer.View{Sending: true, State: transfer.Failed, Name: filepath.Base(path), Peer: peer, Size: -1, Index: i, Total: len(paths)})
	}
	a.notice("error", msg)
}
