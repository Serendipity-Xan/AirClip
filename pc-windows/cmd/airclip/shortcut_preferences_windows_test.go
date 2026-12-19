package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestWindowsShortcutSettingsTransaction(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	original := store.Get()
	var installed config.Config
	desk := &desktop{}
	desk.shortcutApply = func(next config.Config, persist func() error) error {
		previous := installed
		installed = next
		if err := persist(); err != nil {
			installed = previous
			return err
		}
		return nil
	}
	apply := func(body string) error { return desk.saveShortcuts(store, body) }
	fail := `{"files":"Ctrl+Up","clipboard":"Ctrl+Down","pull":"Ctrl+Space","global":true,"confirmed":false}`
	if apply(fail) == nil || !reflect.DeepEqual(store.Get(), original) {
		t.Fatal("global change without consent")
	}
	good := `{"files":"Ctrl+Up","clipboard":"Ctrl+Down","pull":"Ctrl+Space","global":true,"confirmed":true}`
	if err := apply(good); err != nil {
		t.Fatal(err)
	}
	saved := store.Get()
	if saved.FilesKey != "Ctrl+Up" || saved.ClipboardKey != "Ctrl+Down" || saved.PullKey != "Ctrl+Space" || !saved.HotkeysGlobal {
		t.Fatal("missing settings")
	}
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	modified := `{"files":"Alt+Up","clipboard":"Ctrl+Down","pull":"Ctrl+Space","global":true,"confirmed":true}`
	if err := apply(modified); err == nil || !reflect.DeepEqual(store.Get(), saved) || !reflect.DeepEqual(installed, saved) {
		t.Fatal("failed disk write did not restore previous bindings")
	}
	if err := os.Remove(store.Path() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	desk.shortcutApply = func(config.Config, func() error) error { return errors.New("occupied") }
	if apply(modified) == nil || !reflect.DeepEqual(store.Get(), saved) {
		t.Fatal("registration failure persisted")
	}
}
func TestWindowsShortcutSettingsRejectInvalid(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	desk := &desktop{shortcutApply: func(_ config.Config, persist func() error) error { called++; return persist() }}
	before := store.Get()
	for _, raw := range []string{`{}`, `null`, `{"files":null,"clipboard":"","pull":"","global":false,"confirmed":false}`, `{"files":"Ctrl+C","clipboard":"","pull":"","global":false,"confirmed":false}`, `{"files":"F1","clipboard":"F1","pull":"","global":false,"confirmed":false}`, `{"files":"F2","clipboard":"","pull":"","global":false,"confirmed":false,"unexpected":1}`} {
		if desk.saveShortcuts(store, raw) == nil {
			t.Fatalf("invalid accepted: %s", raw)
		}
	}
	if called != 0 || !reflect.DeepEqual(before, store.Get()) {
		t.Fatal("invalid update reached system or changed config")
	}
}
func TestWindowsShortcutSettingsStaleChange(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	desk := &desktop{shortcutApply: func(_ config.Config, persist func() error) error {
		if _, err := store.Update(func(c *config.Config) { c.FilesKey = "Alt+F4" }); err != nil {
			t.Fatal(err)
		}
		return persist()
	}}
	err = desk.saveShortcuts(store, `{"files":"F2","clipboard":"","pull":"","global":false,"confirmed":false}`)
	if err == nil || store.Get().FilesKey != "Alt+F4" {
		t.Fatal("stale save replaced a concurrent setting")
	}
}
func TestWindowsShortcutSettingsDoesNotTouchDrag(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	before := store.Get()
	desk := &desktop{shortcutApply: func(_ config.Config, persist func() error) error { return persist() }}
	if err := desk.saveShortcuts(store, `{"files":"F2","clipboard":"","pull":"","global":false,"confirmed":false}`); err != nil {
		t.Fatal(err)
	}
	if got := store.Get(); got.QuickSendHotkey != before.QuickSendHotkey || got.HotkeyEnabled != before.HotkeyEnabled {
		t.Fatal("shortcut save changed drag")
	}
	if err := setDesktopPreference(store, command{Action: "dragSettings", Value: "Alt+MouseRight", Flag: true}); err != nil {
		t.Fatal(err)
	}
	if got := store.Get(); got.FilesKey != "F2" || got.QuickSendHotkey != "Alt+MouseRight" {
		t.Fatal("drag save changed keyboard")
	}
}
