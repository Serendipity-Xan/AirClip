package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/tray"
	"golang.org/x/sys/windows"
)

const noticeSwitch = "--airclip-notice"
const noticeURI = "airclip-notice://open/"

// Even malformed/mixed activation arguments are reserved. They cannot be
// treated as files, and are never forwarded to older SendTo listeners.
func parseNoticeArgs(args []string) (key string, reserved bool) {
	for _, arg := range args {
		s := strings.ToLower(strings.TrimSpace(arg))
		if strings.HasPrefix(s, noticeSwitch) || strings.HasPrefix(s, "airclip-notice:") {
			reserved = true
		}
	}
	if len(args) == 2 && args[0] == noticeSwitch {
		if k, ok := strings.CutPrefix(args[1], noticeURI); ok && noticeKey(k) {
			return k, true
		}
	}
	return "", reserved
}
func noticeEndpoint() *uint16 {
	var session uint32
	if windows.ProcessIdToSessionId(uint32(os.Getpid()), &session) != nil {
		return nil
	}
	p, _ := windows.UTF16PtrFromString(`\\.\pipe\AirClip.Notice.v1.` + fmt.Sprint(session))
	return p
}
func (q *windowsSends) activateNotice(ctx context.Context, desk *desktop, args []string) {
	key, _ := parseNoticeArgs(args)
	c := q.store.Network()
	l, ok := q.notices.find(key, c)
	if !ok {
		return
	}
	target := sendNoticeTarget{Group: c.GroupGeneration}
	if len(l.Refs) > 1 || l.Scene == noticeDelivered || l.Scene == noticeStored {
		for _, r := range l.Refs {
			if r.Batch == "" {
				return
			}
			target.History = append(target.History, r.Batch)
		}
	} else {
		r := l.Refs[0]
		target.Batch = r.Batch
		if r.Tracked {
			target.DeliveryID = r.Batch
		}
		if r.Batch == "" {
			q.mu.Lock()
			if w := q.pending; w != nil && w.peer == r.Peer && w.notice.id() == r.Key && w.valid(c) && !w.expired() {
				target.WaitID = w.offer.ID
			}
			q.mu.Unlock()
			if q.drafts != nil {
				q.drafts.mu.Lock()
				for id, d := range q.drafts.index {
					if d.NoticeID == r.Key && d.Peer == r.Peer && d.valid(c) && d.Card.Expires > q.drafts.now().Unix() {
						target.DraftID = id
						break
					}
				}
				q.drafts.mu.Unlock()
			}
		}
	}
	if target.valid() {
		desk.openSendNotice(ctx, target)
	}
}

// A cold activation must not start normal tray initialization (e.g. downloads,
// LAN discovery, clipboard access, first-run defaults or autostart). Use a
// standalone read-only local detail dialog; never interpret a URI as a path.
func coldNoticeDetail(root, key string) string {
	if !noticeKey(key) {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		return ""
	}
	defer clear(raw)
	var c config.Config
	if json.Unmarshal(raw, &c) != nil {
		return ""
	}
	if c.Disconnect {
		c.ServerURL = ""
	}
	h := openNoticeHub(root, func() config.Config { return c }, nil, nil)
	l, ok := h.find(key, c)
	if !ok {
		return ""
	}
	rows, _ := openHistoryWithDays(root, c.CacheRetentionDays).snapshot()
	var out strings.Builder
	for _, r := range l.Refs {
		if r.Batch == "" {
			continue
		}
		var count int
		var size int64
		for _, row := range rows {
			if row.Sending && row.Batch == r.Batch {
				count++
				size += row.Size
			}
		}
		if count == 0 {
			continue
		}
		status := "发送记录"
		if l.Scene == noticeDelivered {
			status = "已送达"
		} else if l.Scene == noticeStored {
			status = "已暂存，等待对方领取"
		}
		fmt.Fprintf(&out, "%s · %s · %d 项 · %d 字节\n", noticeDevice(c, r.Peer), status, count, size)
	}
	return out.String()
}
func launchNotice(args []string, key string) {
	if key == "" {
		return
	}
	if forwardToPipe(noticeEndpoint(), args) {
		return
	}
	// Retry only this dedicated listener while the tray is starting.
	name, _ := windows.UTF16PtrFromString(singleInstanceMutexName)
	if handle, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name); err == nil {
		windows.CloseHandle(handle)
		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if forwardToPipe(noticeEndpoint(), args) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if root, err := config.AppDataDir(); err == nil {
		if text := coldNoticeDetail(root, key); text != "" {
			tray.ShowMessageBox("AirClip · 发送记录", text, false)
		}
	}
}
