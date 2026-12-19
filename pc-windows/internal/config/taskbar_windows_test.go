package config

import (
	"encoding/json"
	"testing"
)

func TestTaskbarSettingsValidation(t *testing.T) {
	for _, scope := range []string{"all", "send", "receive"} {
		for _, color := range []string{"#FF8A1F", "#000000", "#ffffff", "#aB0c9D"} {
			if !ValidTaskbarSettings(scope, color) {
				t.Errorf("rejected %q, %q", scope, color)
			}
		}
	}
	for _, scope := range []string{"", "ALL", "send ", " receive", "both", "send\x00"} {
		if ValidTaskbarSettings(scope, "#FF8A1F") {
			t.Errorf("accepted scope %q", scope)
		}
	}
	for _, color := range []string{"", "#fff", "FF8A1F", "#12345678", "#12345g", "#+12345", "#１２３", " #123456", "#123456\n"} {
		if ValidTaskbarSettings("all", color) {
			t.Errorf("accepted color %q", color)
		}
	}
}

func TestTaskbarMigration(t *testing.T) {
	// Include the other migration keys so only the taskbar settings trigger a rewrite.
	const legacy = `{"device_id":"test", "device_name":"fixture", "token":"sample", "accent":"teal",
		"hotkey_enabled":false, "quick_send_hotkey":"` + DefaultQuickSendHotkey + `", "relay_max_threads":4}`
	cfg, changed, err := unmarshalConfigWithDefaults([]byte(legacy))
	if err != nil || !changed || cfg.TaskbarScope != "all" || cfg.TaskbarColor != "#FF8A1F" {
		t.Fatalf("migration: scope=%q color=%q changed=%t err=%v", cfg.TaskbarScope, cfg.TaskbarColor, changed, err)
	}
	if cfg.Accent != "teal" || cfg.HotkeyEnabled || cfg.SendLANOnly || cfg.RelayMaxThreads != 4 {
		t.Fatal("migration changed unrelated settings")
	}
	cfg.TaskbarScope, cfg.TaskbarColor = "receive", "#123ABC"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, changed, err := unmarshalConfigWithDefaults(data)
	if err != nil || changed || reloaded.TaskbarScope != "receive" || reloaded.TaskbarColor != "#123ABC" {
		t.Fatalf("round trip: scope=%q color=%q changed=%t err=%v", reloaded.TaskbarScope, reloaded.TaskbarColor, changed, err)
	}
}

func TestTaskbarIndependentDefaults(t *testing.T) {
	cfg := Config{DeviceID: "test", DeviceName: "fixture", Token: "sample", TaskbarScope: "send", TaskbarColor: "invalid"}
	cfg.Normalize()
	if cfg.TaskbarScope != "send" || cfg.TaskbarColor != "#FF8A1F" {
		t.Fatal("invalid color should only reset the color")
	}
	cfg.TaskbarScope, cfg.TaskbarColor = "invalid", "#469ADF"
	cfg.Normalize()
	if cfg.TaskbarScope != "all" || cfg.TaskbarColor != "#469ADF" {
		t.Fatal("invalid scope should only reset the scope")
	}
}
