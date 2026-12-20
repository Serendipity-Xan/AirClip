package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func receiveDir(appDir string, c config.Config) string {
	if c.ReceiveDir != "" {
		return c.ReceiveDir
	}
	return filepath.Join(appDir, "Received")
}

type entry struct {
	Batch, Name, Peer, Route, Path string
	Fallback                       string `json:",omitempty"`
	Size                           int64
	Sending                        bool
	Ordinal                        int `json:",omitempty"`
	At                             time.Time
	TextID                         string `json:",omitempty"`
	SealedPreview                  []byte `json:",omitempty"`
	preview                        string
	expiredOnDiskError             bool
}
type journal struct {
	sync.Mutex
	path           string
	entries        []entry
	version        int64
	warning        string
	unreadable     bool
	lifetime       time.Duration
	cleanupPending bool
	pendingReview  *cleanupReview
}

func openHistory(root string) *journal {
	return openHistoryWithDays(root, config.DefaultCacheRetentionDays)
}

func openHistoryWithDays(root string, days int) *journal {
	h := &journal{path: filepath.Join(root, "history.json"), lifetime: historyLifetime(days)}
	// A transient read failure must never turn an existing journal into an empty one.
	for _, name := range []string{"history.json", "history-recovered.json"} {
		h.path = filepath.Join(root, name)
		b, err := os.ReadFile(h.path)
		if errors.Is(err, os.ErrNotExist) || (err == nil && json.Unmarshal(b, &h.entries) == nil) {
			h.expireLocked(time.Now())
			h.sweepOrphans()
			return h
		}
		h.entries = nil
		h.warning = "历史文件无法读取，原文件已保留"
		if err != nil || name == "history-recovered.json" {
			h.unreadable = true
			break
		}
	}
	return h
}
func (h *journal) replaceLocked(next []entry) error {
	if h.unreadable {
		return errHistoryWrite
	}
	b, e := json.Marshal(next)
	if e != nil {
		return e
	}
	if e = os.WriteFile(h.path+".tmp", b, 0600); e != nil {
		return e
	}
	if err := os.Rename(h.path+".tmp", h.path); err != nil {
		_ = os.Remove(h.path + ".tmp")
		return err
	}
	h.entries = next
	h.version++
	h.warning = ""
	return nil
}
func (h *journal) add(items ...entry) {
	h.Lock()
	defer h.Unlock()
	if err := h.replaceLocked(append(h.entries, items...)); err != nil {
		h.warnLocked()
		log.Printf("history: %v", err)
	}
}
func (h *journal) sent(v transfer.View) {
	h.Lock()
	defer h.Unlock()
	for _, old := range h.entries {
		if old.Sending && old.Batch == v.Batch && old.Ordinal == v.Index+1 {
			return
		}
	}
	h.appendLocked(entry{Ordinal: v.Index + 1, Batch: v.Batch, Name: v.Name, Peer: v.Peer, Route: v.Route, Fallback: v.Fallback, Size: v.Size, Sending: true, At: time.Now()}, v.Receipt.HistoryText)
}
func (h *journal) received(ev receiver.DeliveryEvent) {
	row := entry{Batch: ev.BatchID, Peer: ev.FromDeviceName, Route: ev.Mode, At: time.Now()}
	if ev.HistoryText != "" {
		row.Name = "剪贴板文本"
		if len(ev.Paths) == 1 {
			row.Path = ev.Paths[0]
		}
		h.Lock()
		defer h.Unlock()
		h.appendLocked(row, ev.HistoryText)
		return
	}
	if len(ev.Paths) == 0 {
		row.Name = "剪贴板文本"
		h.add(row)
		return
	}
	var rows []entry
	for _, path := range ev.Paths {
		row.Name = filepath.Base(path)
		row.Path = path
		row.Size = 0
		if info, e := os.Stat(path); e == nil {
			row.Size = info.Size()
		}
		rows = append(rows, row)
	}
	h.add(rows...)
}
func (h *journal) snapshot() ([]entry, int64) {
	h.Lock()
	defer h.Unlock()
	now := time.Now()
	h.expireLocked(now)
	var rows []entry
	for i, e := range h.entries {
		if h.expired(e, now) {
			continue
		}
		if e.TextID != "" {
			if e.preview == "" {
				if plain, err := draftCrypt(e.SealedPreview, false); err == nil {
					e.preview = string(plain)
					h.entries[i].preview = e.preview
				}
			}
			if e.preview != "" {
				e.Name = e.preview
			}
			e.SealedPreview = nil
		}
		rows = append(rows, e)
	}
	return rows, h.version
}
func (h *journal) clearLocked(version int64) error {
	if version != h.version {
		return errors.New("记录已更新，请重新确认")
	}
	old := h.entries
	if len(old) != 0 {
		if err := h.replaceLocked(nil); err != nil {
			return errHistoryWrite
		}
		for _, e := range old {
			h.deleteText(e)
		}
	}
	return nil
}
