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

func localBatch(id, peer string, v transfer.View) string {
	if v.Batch == "" || v.Total <= 1 {
		return id
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%s:%t:%q:%q", batchSalt, v.Sending, peer, v.Batch))
	return fmt.Sprintf("%x", key[:16])
}

type tracking struct {
	task                     *transfer.Task
	target, kind, path, text string
	batch, failure           string
	last                     transfer.View
	autoCopy, duplicate      bool
}

func (a *engine) OnIncoming(meta protocol.TransferMeta, task *transfer.Task, group string) bool {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	c := a.store.Get()
	if a.ctx.Err() != nil || group != c.Token || (meta.GroupGeneration != nil && *meta.GroupGeneration != c.GroupGeneration) || (meta.ToDeviceID != "" && meta.ToDeviceID != c.DeviceID) || c.Hidden(meta.FromDeviceID) {
		return false
	}
	a.track(meta.TransferID, task, meta.FromDeviceID, meta.Kind, "")
	return true
}

func (a *engine) track(id string, task *transfer.Task, target, kind, path string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if a.ctx.Err() != nil {
		task.Control(transfer.Cancelled)
		return
	}
	if a.active == nil {
		a.active = make(map[string]*tracking)
	}
	row := &tracking{task: task, target: target, kind: kind, path: path, batch: localBatch(id, target, task.View())}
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
	v.IdleSeconds = 0 // speed already reflects stalls, avoid identical idle events
	if !force && v == row.last {
		return
	}
	row.last = v
	a.emitTransfer(id, row, v)
	if v.State != transfer.Running && v.State != transfer.Paused {
		row.task.Release()
		delete(a.active, id)
	}
}

// Never forward a raw network, filesystem or peer error to the journal.
func failureMessage(note string, sending bool) string {
	switch {
	case note == sender.ErrNoAllowedRoute.Error():
		return blockedRoute
	case note == sender.ErrDeliveryUnconfirmed.Error():
		return sender.ErrDeliveryUnconfirmed.Error()
	case strings.Contains(note, "超时"), strings.Contains(note, "timeout"), strings.Contains(note, "deadline exceeded"):
		return "传输超时，请确认对方在线后重试"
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
		if row.failure != "" {
			msg = row.failure
		}
	case v.State == transfer.Cancelled:
		msg = "已取消传输"
	}
	e := event{"event": "transfer", "id": id, "direction": direction, "name": name,
		"device": v.Peer, "target": row.target, "kind": kind, "size": v.Size, "done": v.Bytes,
		"speed": v.Speed, "phase": phase, "path": row.path, "message": msg,
		"batch": row.batch, "index": v.Index, "total": max(1, v.Total), "route": v.Route,
		"cancellable": live, "pausable": live && (!v.RemotePaused || v.State == transfer.Paused),
		"remotePaused": v.RemotePaused, "localPaused": live && v.State == transfer.Paused, "wholePaused": live && v.WholePaused}
	if phase == "success" && !v.Sending {
		e["auto"] = row.autoCopy
		e["awaitDelivery"] = true
	}
	if phase == "success" && row.text != "" {
		e["text"] = row.text
	}
	_ = a.emit(e)
}

func (a *engine) duplicate(m protocol.TransferMeta) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if row := a.active[m.TransferID]; row != nil {
		row.duplicate = true
	}
}

func (a *engine) published(m protocol.TransferMeta, path, text string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if row := a.active[m.TransferID]; row != nil {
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
	for _, id := range ids {
		if row := a.active[id]; row != nil {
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
		row.task.Control(transfer.Cancelled)
	}
	clear(a.active)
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
	for _, path := range req.Paths {
		if filepath.IsAbs(path) {
			a.emitTransfer(transferID(), &tracking{target: req.Target, kind: protocol.KindFile, path: path, failure: msg},
				transfer.View{Sending: true, State: transfer.Failed, Name: filepath.Base(path), Peer: peer, Size: -1})
		}
	}
	a.notice("error", msg)
}
