package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// A sendAttempt belongs to one dispatch (or one explicit check/continue).
// The local reference survives a draft; it never replaces the wire batch ID.
type sendAttempt struct {
	mu                       sync.Mutex
	hub                      *sendNoticeHub
	ref                      noticeRef
	label                    string
	total                    int
	started, closed, invalid bool
	waitForUpload            bool
	tasks                    map[int]*transfer.Task
	lost                     map[int]bool
	unsent                   map[int]bool
	ledger                   *noticeCounts
}

type noticeCounts struct{ Delivered, Stored, Unknown, Unsent, Stopped int }

func countDelivery(d delivery) noticeCounts {
	var n noticeCounts
	for _, it := range d.Items {
		switch it.State {
		case savedItem:
			n.Delivered++
		case stoppedItem:
			n.Stopped++
		case unsentItem:
			n.Unsent++
		default:
			n.Unknown++
		}
	}
	return n
}
func (n noticeCounts) String() string {
	s := fmt.Sprintf("已送达 %d · 待确认 %d · 未发送 %d", n.Delivered, n.Unknown, n.Unsent)
	if n.Stored > 0 {
		s += fmt.Sprintf(" · 已暂存 %d", n.Stored)
	}
	if n.Stopped > 0 {
		s += fmt.Sprintf(" · 已取消 %d", n.Stopped)
	}
	return s
}

// Never use DisplayName (can fall back to a raw ID), task names, summaries,
// error strings, transfer IDs or clipboard previews as notification text.
func noticeDevice(c config.Config, peer string) string {
	name := strings.TrimSpace(c.Aliases[peer])
	if name == "" {
		name = strings.TrimSpace(c.Routes[peer].Name)
	}
	if name == "" || name == peer || name == c.DeviceID || len([]rune(name)) > 40 || strings.ContainsAny(name, `/\:`) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return "对方设备"
	}
	return name
}
func (h *sendNoticeHub) begin(c config.Config, peer string, content clipboard.Content, key string, resumed bool) *sendAttempt {
	if h == nil {
		return nil
	}
	if !noticeKey(key) {
		key = randomNoticeKey()
	}
	a := &sendAttempt{hub: h, ref: makeNoticeRef(c, peer, key), label: "文本", total: 1, started: resumed, tasks: map[int]*transfer.Task{}, lost: map[int]bool{}}
	switch content.Kind {
	case clipboard.ContentFiles:
		a.label = "文件"
		a.total = len(content.Files)
	case clipboard.ContentImage:
		a.label = "图片"
	}
	return a
}
func (h *sendNoticeHub) resume(c config.Config, d delivery) *sendAttempt {
	a := h.begin(c, d.Scope.Peer, clipboard.Content{Kind: clipboard.ContentFiles}, d.NoticeID, true)
	if a != nil {
		a.total = len(d.Items)
		a.ref.Batch = d.ID
		a.ref.Tracked = true
	}
	return a
}
func (a *sendAttempt) id() string {
	if a == nil {
		return ""
	}
	return a.ref.Key
}
func (a *sendAttempt) start(wait bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.startLocked(wait)
}
func (a *sendAttempt) startLocked(wait bool) {
	if a.started || a.closed {
		return
	}
	a.started = true
	title := "正在发送"
	if wait {
		title = "已创建任务，正在等待设备"
	}
	a.emit(noticeStart, title, "")
}
func (a *sendAttempt) emit(scene noticeScene, title, status string) {
	a.hub.enqueue(noticeEvent{ref: a.ref, scene: scene, title: title, status: status, kind: a.label, total: a.total})
}
func (a *sendAttempt) track(batch string, client *sender.Sender) {
	if a == nil {
		return
	}
	a.ref.Batch = batch
	a.ref.Tracked = true
	a.observe(client)
}
func (a *sendAttempt) markUnsent(index int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unsent == nil {
		a.unsent = make(map[int]bool)
	}
	a.unsent[index] = true
}

func (a *sendAttempt) observe(client *sender.Sender) {
	if a == nil {
		return
	}
	prev := client.OnTask
	client.OnTask = func(t *transfer.Task, kind, path string) {
		if prev != nil {
			prev(t, kind, path)
		}
		a.attach(t)
	}
}
func (a *sendAttempt) attach(t *transfer.Task) {
	v := t.View()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	if !v.Sending || v.Batch == "" || v.Total != a.total || v.Index < 0 || v.Index >= a.total || a.tasks[v.Index] != nil || a.ref.Batch != "" && a.ref.Batch != v.Batch {
		a.invalid = true
		a.mu.Unlock()
		return
	}
	a.ref.Batch = v.Batch
	if len(a.tasks) == 0 {
		a.hub.enqueue(noticeEvent{ref: a.ref, scene: noticeBind})
		if !a.waitForUpload {
			a.startLocked(false)
		}
	}
	a.tasks[v.Index] = t
	a.mu.Unlock()
	index := v.Index
	t.ObserveReconnect(func(lost bool) { a.reconnect(index, lost) })
}
func (a *sendAttempt) reconnect(index int, lost bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.invalid {
		return
	}
	if !lost {
		delete(a.lost, index)
		return
	}
	first := len(a.lost) == 0
	a.lost[index] = true
	if first {
		a.emit(noticeFailure, "传输中断，正在自动重连", "")
	}
}
func (a *sendAttempt) capture(s *deliveryShelf, id string) {
	if a == nil {
		return
	}
	s.mu.Lock()
	d, ok := s.index[id]
	s.mu.Unlock()
	if ok && d.ID == a.ref.Batch && len(d.Items) == a.total {
		n := countDelivery(d)
		a.ledger = &n
	}
}
func (a *sendAttempt) counts() noticeCounts {
	if a.invalid {
		return noticeCounts{Unknown: a.total}
	}
	if a.ledger != nil {
		return *a.ledger
	}
	if a.ref.Tracked {
		return noticeCounts{Unknown: a.total}
	}
	if len(a.tasks) == 0 {
		return noticeCounts{Unsent: a.total}
	}
	n := noticeCounts{Unknown: a.total}
	for i, t := range a.tasks {
		v := t.View()
		r := v.Receipt
		if !v.Sending || v.Batch != a.ref.Batch || v.Index != i || v.Total != a.total {
			continue
		}
		if v.State != transfer.Done {
			if v.State == transfer.Failed && a.unsent[i] {
				n.Unsent++
				n.Unknown--
			}
			continue
		}
		switch {
		case r.PeerConfirmed && (r.Mode == protocol.ModeLAN || r.Mode == protocol.ModeP2P || r.Mode == protocol.ModeStream):
			n.Delivered++
		case r.Mode == protocol.ModeOffline && !r.PeerConfirmed:
			n.Stored++
		default:
			continue
		}
		n.Unknown--
	}
	return n
}
func silentSendEnd(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, errSendMerged) || errors.Is(err, errExiting)
}
func (a *sendAttempt) finish(err error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	reconnecting := len(a.lost) > 0
	a.mu.Unlock()
	// Sender has returned and all workers have joined. Only read task views here,
	// never from the reconnect callback or a transfer registry critical section.
	defer func() { a.tasks = nil }()
	if silentSendEnd(err) {
		return
	}
	n := a.counts()
	if !a.invalid && !a.ref.Tracked && directOfflineBeforeUpload(err) && n.Unknown == a.total {
		n = noticeCounts{Unsent: a.total}
	}
	if a.total > 0 && a.ref.Batch != "" && n.Delivered == a.total && !errors.Is(err, sender.ErrLANCancelUnconfirmed) && !errors.Is(err, errLedger) {
		a.emit(noticeDelivered, "已送达", "")
		return
	}
	if err == nil && n.Stored > 0 && n.Stored+n.Delivered == a.total {
		status := ""
		if n.Delivered > 0 {
			status = n.String()
		}
		a.emit(noticeStored, "已暂存，等待对方领取", status)
		return
	}
	title := "发送未完成，请核对结果"
	switch {
	case sendReason(err) != "":
		title = sendReason(err)
	case errors.Is(err, sender.ErrLANCancelUnconfirmed):
		title = "取消未确认，请核对结果"
	case errors.Is(err, errLedger):
		title = "传输记录保存失败，请核对结果"
	case errors.Is(err, errDraftSaved):
		title = "等待超时，任务已保留"
	case errors.Is(err, errDraftSource):
		title = "源文件已变化或不可读取"
	case errors.Is(err, errDraftDisk):
		title = "未能保存待发任务"
	case errors.Is(err, errStoppedBatch) || errors.Is(err, errStoppedPending) || errors.Is(err, sender.ErrLANBatchCancelled) || errors.Is(err, transfer.ErrCancelled):
		title = "发送已停止"
	case reconnecting:
		title = "自动重连已停止，请手动处理"
	case n.Unknown > 0:
		title = "发送结果待确认"
	case n.Unsent == a.total:
		title = "未发送"
	}
	a.emit(noticeFailure, title, n.String())
}
func (q *windowsSends) noticeError(err error) {
	if err == nil || silentSendEnd(err) {
		return
	}
	if errors.Is(err, errSendOffline) {
		if q.noOnline != nil {
			q.noOnline()
		} else {
			showNoOnlineDevices()
		}
		return
	}
	message := sendReason(err)
	if message == "" {
		message = "未发送，请检查设备和所选内容"
	}
	if q.notices != nil {
		q.notices.enqueue(noticeEvent{scene: noticeFailure, title: "发送失败", status: message})
	} else if q.notify != nil {
		q.notify("AirClip 发送失败", message)
	}
}

// A successful read-only receipt query can close a hole with no FinishUpload
// callback. Add only that exact ordinal to history, never the whole batch.
func (h *sendNoticeHub) recovered(d delivery, i int) {
	if h == nil || h.history == nil || !d.valid(h.current()) {
		return
	}
	it := d.Items[i]
	h.history.sent(transfer.View{Sending: true, Batch: d.ID, Index: i, Total: len(d.Items), Route: protocol.ModeLAN, Name: filepath.Base(it.Path), Size: it.Identity.Size, Peer: noticeDevice(h.current(), d.Scope.Peer)})
}
