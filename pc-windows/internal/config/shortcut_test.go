package config

import (
	"encoding/json"
	"runtime"
	"testing"
)

func TestParseShortcutCanonical(t *testing.T) {
	cases := map[string]string{
		"alt+control+s": "Ctrl+Alt+S", "shift+ctrl+arrowleft": "Ctrl+Shift+Left",
		"shift+Home": "Shift+Home", "f12": "F12", "ctrl+,": "Ctrl+Comma",
		"alt+Numpad9": "Alt+Numpad9", "ctrl+numpadadd": "Ctrl+NumpadAdd",
		"ctrl+equal": "Ctrl+Equal", "ctrl+space": "Ctrl+Space",
	}
	for input, want := range cases {
		spec, err := ParseShortcut(input)
		if err != nil || spec.Canonical() != want || spec.VKCode == 0 {
			t.Errorf("%q: got %#v, %v; want %q", input, spec, err, want)
		}
	}
	for _, input := range []string{"", "A", "Shift+A", "Shift+Space", "Shift+Comma", "Ctrl+C", "Ctrl+V", "Ctrl+X", "Ctrl+A", "Ctrl+Z", "Win+A", "Ctrl+MouseLeft", "Ctrl++", "Ctrl+Ctrl+A", "Ctrl+A+B", "F13"} {
		if _, err := ParseShortcut(input); err == nil {
			t.Errorf("%q unexpectedly accepted", input)
		}
	}
}

func TestValidateShortcuts(t *testing.T) {
	f, c, p, err := ValidateShortcuts(" ctrl+alt+s ", "", "f8")
	if err != nil || f != "Ctrl+Alt+S" || c != "" || p != "F8" {
		t.Fatalf("%q %q %q %v", f, c, p, err)
	}
	if _, _, _, err := ValidateShortcuts("ctrl+,", "Ctrl+Comma", ""); err == nil {
		t.Fatal("canonical duplicate accepted")
	}
	if _, _, _, err := ValidateShortcuts("", "", "Ctrl+V"); err == nil {
		t.Fatal("invalid pull shortcut accepted")
	}
}

func TestLegacyShortcutValuesArePreserved(t *testing.T) {
	cfg, _, err := unmarshalConfigWithDefaults([]byte(`{"files_key":"Shift+A","clipboard_key":"Ctrl+C","hotkeys_global":true}`))
	if err != nil || cfg.FilesKey != "Shift+A" || cfg.ClipboardKey != "Ctrl+C" || !cfg.HotkeysGlobal {
		t.Fatalf("legacy bindings were not preserved: %#v %v", cfg, err)
	}
	for _, key := range []string{cfg.FilesKey, cfg.ClipboardKey} {
		if _, err := ParseShortcut(key); err == nil {
			t.Errorf("forbidden legacy binding %q accepted by new parser", key)
		}
	}
	cfg, _, err = unmarshalConfigWithDefaults([]byte(`{"hotkey_enabled":true,"quick_send_hotkey":"Ctrl+Alt+S"}`))
	if err != nil || cfg.ClipboardKey != "Ctrl+Alt+S" || cfg.HotkeyEnabled || cfg.HotkeysGlobal != (runtime.GOOS == "windows") {
		t.Fatalf("legacy quick-send migration: %#v %v", cfg, err)
	}
}

func TestShortcutConfigMigration(t *testing.T) {
	cfg, changed, err := unmarshalConfigWithDefaults([]byte(`{"files_key":"Ctrl+Alt+S"}`))
	if err != nil || !changed || cfg.HotkeysGlobal != (runtime.GOOS == "windows") || cfg.PullKey != "" {
		t.Fatalf("legacy: %#v %v %v", cfg, changed, err)
	}
	cfg, _, err = unmarshalConfigWithDefaults([]byte(`{"files_key":"Ctrl+Alt+S","hotkeys_global":false,"pull_key":"F8"}`))
	if err != nil || cfg.HotkeysGlobal || cfg.PullKey != "F8" {
		t.Fatalf("explicit: %#v %v", cfg, err)
	}
	data, err := json.Marshal(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["hotkeys_global"] != false || got["pull_key"] != "" {
		t.Fatalf("defaults: %s", data)
	}
}
