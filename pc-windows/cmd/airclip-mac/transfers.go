package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

const sendFailure = "发送未完成，请检查设备、局域网连接和源文件后重试"

// Wire keys (batch:index) can be reused by retries. Only the local, random
// instance ID travels through the AppKit control pipe and history.
func transferID() string { return rand.Text() }

type tracking struct {
	task                     *transfer.Task
	target, kind, path, text string
	last                     transfer.View
}

func validateFiles(paths []string) error {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() {
			return errors.New("源文件不可用")
		}
	}
	return nil
}

func (a *engine) OnIncoming(meta protocol.TransferMeta, task *transfer.Task, group string) bool {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	c := a.store.Get()
	if a.ctx.Err() != nil || group != c.Token || (meta.ToDeviceID != "" && meta.ToDeviceID != c.DeviceID) || c.Hidden(meta.FromDeviceID) {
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
	row := &tracking{task: task, target: target, kind: kind, path: path}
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
	case v.RemotePaused:
		phase, msg = transfer.Paused, "对方已暂停"
	case v.State == transfer.Done:
		phase = "success"
		if v.Size < 0 {
			v.Size = v.Bytes
		}
		if elapsed := v.Finished.Sub(v.Started); elapsed > 0 && v.Bytes > 0 {
			v.Speed = int64(float64(v.Bytes) / elapsed.Seconds())
		}
	case v.State == transfer.Failed:
		msg = "接收未完成，请检查网络、接收目录和磁盘空间"
		if v.Sending {
			msg = sendFailure
		}
	case v.State == transfer.Cancelled:
		msg = "已取消传输"
	}
	e := event{"event": "transfer", "id": id, "direction": direction, "name": name,
		"device": v.Peer, "target": row.target, "kind": kind, "size": v.Size, "done": v.Bytes,
		"speed": v.Speed, "phase": phase, "path": row.path, "message": msg,
		"cancellable": live, "pausable": live && !v.RemotePaused, "remotePaused": v.RemotePaused}
	if phase == "success" && row.text != "" {
		e["text"] = row.text
	}
	_ = a.emit(e)
}

func (a *engine) published(m protocol.TransferMeta, path, text string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	if row := a.active[m.TransferID]; row != nil {
		row.path = path
		if m.BatchTotal == 1 && len(text) <= 64<<10 && !a.store.Get().DisableClipboardWrite {
			row.text = text
		}
	}
}

func (a *engine) batchActive(batch string) bool {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for _, row := range a.active {
		if !row.last.Sending && row.last.Batch == batch {
			return true
		}
	}
	return false
}

func (a *engine) control(req command) {
	state := map[string]string{"pause": transfer.Paused, "resume": transfer.Running, "cancel": transfer.Cancelled}[req.Op]
	a.taskMu.Lock()
	row := a.active[req.ID]
	if row != nil {
		row.task.Control(state)
		a.update(req.ID, row, false)
	}
	a.taskMu.Unlock()
	if state == transfer.Cancelled && row != nil && a.server != nil {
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
	v := transfer.View{Peer: peer, Sending: true, Size: int64(size), State: transfer.Failed}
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
	for _, path := range req.Paths {
		if filepath.IsAbs(path) {
			a.emitTransfer(transferID(), &tracking{target: req.Target, kind: protocol.KindFile, path: path},
				transfer.View{Sending: true, State: transfer.Failed, Name: filepath.Base(path), Peer: peer, Size: -1})
		}
	}
	a.notice("error", msg)
}
