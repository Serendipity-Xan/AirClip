package main

import (
	"encoding/json"
	"errors"
	"strings"

	"airclip/pc-windows/internal/config"
)

// Persist only after the native keyboard layer has accepted the complete new
// set. A conflict or failed disk write restores the previous active bindings.
func (d *desktop) saveShortcuts(store *config.Store, raw string) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil || len(fields) != 5 {
		return errors.New("无效的快捷键设置")
	}
	for _, name := range []string{"files", "clipboard", "pull", "global", "confirmed"} {
		if len(fields[name]) == 0 || string(fields[name]) == "null" {
			return errors.New("无效的快捷键设置")
		}
	}
	var v struct {
		Files     string `json:"files"`
		Clipboard string `json:"clipboard"`
		Pull      string `json:"pull"`
		Global    bool   `json:"global"`
		Confirmed bool   `json:"confirmed"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil {
		return errors.New("无效的快捷键设置")
	}
	files, clip, pull, err := config.ValidateShortcuts(v.Files, v.Clipboard, v.Pull)
	if err != nil {
		return err
	}
	if d.shortcutApply == nil {
		return errors.New("快捷键服务不可用")
	}
	d.shortcutMu.Lock()
	defer d.shortcutMu.Unlock()
	old := store.Get()
	next := old
	next.FilesKey, next.ClipboardKey, next.PullKey, next.HotkeysGlobal = files, clip, pull, v.Global
	if v.Global && (!old.HotkeysGlobal || old.FilesKey != files || old.ClipboardKey != clip || old.PullKey != pull) && !v.Confirmed {
		return errors.New("请先确认全局快捷键可能冲突或误发送")
	}
	return d.shortcutApply(next, func() error {
		stale := false
		_, err := store.Update(func(c *config.Config) {
			if c.FilesKey != old.FilesKey || c.ClipboardKey != old.ClipboardKey || c.PullKey != old.PullKey || c.HotkeysGlobal != old.HotkeysGlobal {
				stale = true
				return
			}
			c.FilesKey, c.ClipboardKey, c.PullKey, c.HotkeysGlobal = files, clip, pull, v.Global
		})
		if err != nil {
			return errors.New("无法保存快捷键设置，请检查配置文件权限")
		}
		if stale {
			return errors.New("快捷键设置已变化，请重新打开设置")
		}
		return nil
	})
}
