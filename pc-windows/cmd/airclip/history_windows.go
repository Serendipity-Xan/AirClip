package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func receiveDir(appDir string, c config.Config) string {
	if c.ReceiveDir != "" {
		return c.ReceiveDir
	}
	return filepath.Join(appDir, "Received")
}
func cleanStaging(current string) (receiver.CleanupStats, error) {
	var stats receiver.CleanupStats
	root := filepath.Dir(current)
	runs, err := os.ReadDir(root)
	if err != nil {
		return stats, err
	}
	for _, run := range runs {
		if !run.IsDir() || !strings.HasPrefix(run.Name(), "run-") || run.Name() == filepath.Base(current) {
			continue
		}
		path := filepath.Join(root, run.Name())
		info, err := run.Info()
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		var size int64
		_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, e error) error {
			if e == nil && d.Type().IsRegular() {
				if i, e := d.Info(); e == nil {
					size += i.Size()
				}
			}
			return nil
		})
		if err := os.RemoveAll(path); err != nil {
			return stats, err
		}
		stats.FreedBytes += size
		stats.RemovedDirs++
	}
	return stats, nil
}

type entry struct {
	Batch, Name, Peer, Route, Path, Identity string
	Fallback                                 string `json:",omitempty"`
	Size                                     int64
	Sending                                  bool
	At                                       time.Time
}
type journal struct {
	sync.Mutex
	path    string
	entries []entry
	version int64
}

func openHistory(root string) *journal {
	h := &journal{path: filepath.Join(root, "history.json")}
	if b, e := os.ReadFile(h.path); e == nil {
		if json.Unmarshal(b, &h.entries) != nil {
			h.path = filepath.Join(root, "history-recovered.json")
			h.entries = nil
		}
	}
	return h
}
func identity(path string) string {
	i, e := os.Lstat(path)
	if e != nil || !i.Mode().IsRegular() {
		return ""
	}
	f, e := os.Open(path)
	if e != nil {
		return ""
	}
	defer f.Close()
	var st windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &st) != nil || st.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ""
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x-%x", st.VolumeSerialNumber, st.FileIndexHigh, st.FileIndexLow, st.CreationTime.Nanoseconds(), i.ModTime().UnixNano(), i.Size())
}
func (h *journal) save() error {
	h.version++
	b, e := json.Marshal(h.entries)
	if e != nil {
		return e
	}
	if e = os.WriteFile(h.path+".tmp", b, 0600); e != nil {
		return e
	}
	return os.Rename(h.path+".tmp", h.path)
}
func (h *journal) add(items ...entry) {
	h.Lock()
	defer h.Unlock()
	h.entries = append(h.entries, items...)
	if err := h.save(); err != nil {
		log.Printf("history: %v", err)
	}
}
func (h *journal) sent(v transfer.View) {
	h.add(entry{Batch: v.Batch, Name: v.Name, Peer: v.Peer, Route: v.Route, Fallback: v.Fallback, Size: v.Size, Sending: true, At: time.Now()})
}
func (h *journal) received(ev receiver.DeliveryEvent) {
	row := entry{Batch: ev.BatchID, Peer: ev.FromDeviceName, Route: ev.Mode, At: time.Now()}
	if len(ev.Paths) == 0 {
		row.Name = "剪贴板文本"
		h.add(row)
		return
	}
	var rows []entry
	for _, path := range ev.Paths {
		row.Name = filepath.Base(path)
		row.Path = path
		row.Identity = identity(path)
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
	return append([]entry(nil), h.entries...), h.version
}
func (e entry) owned() bool { return !e.Sending && e.Identity != "" && identity(e.Path) == e.Identity }
func (h *journal) clear(version int64, recycle func(string) error) error {
	h.Lock()
	defer h.Unlock()
	if version != h.version {
		return errors.New("记录已更新，请重新确认")
	}
	var kept []entry
	for _, e := range h.entries {
		if e.owned() && recycle(e.Path) != nil {
			kept = append(kept, e)
		}
	}
	h.entries = kept
	if err := h.save(); err != nil {
		return err
	}
	if len(kept) > 0 {
		return errors.New("部分文件无法移入回收站，已保留相关记录")
	}
	return nil
}
