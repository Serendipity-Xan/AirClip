package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

func TestLoadDefaultsAndPersist(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "config.json")

	cfg, err := LoadFromPath(primary, "")
	if err != nil {
		t.Fatalf("LoadFromPath failed: %v", err)
	}

	prefix := "win-"
	if runtime.GOOS == "darwin" {
		prefix = "mac-"
	}
	if ok, _ := regexp.MatchString(`^`+prefix+`[0-9a-f]{8}$`, cfg.DeviceID); !ok {
		t.Fatalf("unexpected device_id format: %q", cfg.DeviceID)
	}
	if cfg.LANPort != DefaultLANPort {
		t.Fatalf("expected LANPort %d, got %d", DefaultLANPort, cfg.LANPort)
	}
	if cfg.BatchMode != BatchModeAtomic {
		t.Fatalf("expected BatchMode %q, got %q", BatchModeAtomic, cfg.BatchMode)
	}
	if cfg.SingleImageMode != SingleImageBitmap {
		t.Fatalf("expected SingleImageMode %q, got %q", SingleImageBitmap, cfg.SingleImageMode)
	}
	if cfg.CacheRetentionDays != DefaultCacheRetentionDays {
		t.Fatalf("expected CacheRetentionDays %d, got %d", DefaultCacheRetentionDays, cfg.CacheRetentionDays)
	}
	if cfg.CacheMaxMB != DefaultCacheMaxMB {
		t.Fatalf("expected CacheMaxMB %d, got %d", DefaultCacheMaxMB, cfg.CacheMaxMB)
	}

	// Reloading should preserve generated DeviceID.
	reloaded, err := LoadFromPath(primary, "")
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded.DeviceID != cfg.DeviceID {
		t.Fatalf("device_id changed on reload: %q vs %q", cfg.DeviceID, reloaded.DeviceID)
	}
}

func TestOptionalDesktopFlags(t *testing.T) {
	cfg := DefaultConfig()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disable_clipboard_write", "joined_group"} {
		if _, ok := fields[key]; ok {
			t.Errorf("unexpected default field %s", key)
		}
	}
	cfg.DisableClipboardWrite, cfg.JoinedGroup = true, true
	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveToPath(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFromPath(path, "")
	if err != nil || !loaded.DisableClipboardWrite || !loaded.JoinedGroup {
		t.Fatalf("desktop flags not preserved on reload, err=%v", err)
	}
}

func TestPortableConfigFallback(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "appdata", "config.json")
	portable := filepath.Join(dir, "portable", "config.json")
	if err := os.MkdirAll(filepath.Dir(portable), 0o700); err != nil {
		t.Fatal(err)
	}

	seed := map[string]any{
		"server_url": "https://clip.example.com/airclip/",
		"token":      "secret-token-12345678901234567890123456",
		"batch_mode": "immediate",
	}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(portable, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFromPath(primary, portable)
	if err != nil {
		t.Fatalf("LoadFromPath with portable fallback failed: %v", err)
	}
	if cfg.ServerURL != "https://clip.example.com/airclip" {
		t.Fatalf("expected trailing slash trimmed, got %q", cfg.ServerURL)
	}
	if cfg.Token != "secret-token-12345678901234567890123456" {
		t.Fatalf("unexpected token: %q", cfg.Token)
	}
	if cfg.BatchMode != BatchModeImmediate {
		t.Fatalf("expected immediate batch_mode, got %q", cfg.BatchMode)
	}
	if _, err := os.Stat(primary); err != nil {
		t.Fatalf("expected imported config persisted to primary path %s: %v", primary, err)
	}
}

func TestStoreUpdateNotifiesListeners(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "config.json")

	store, err := NewStore(primary, "")
	if err != nil {
		t.Fatal(err)
	}

	var notified Config
	store.OnChange(func(c Config) {
		notified = c
	})

	updated, err := store.Update(func(c *Config) {
		c.ServerURL = "https://example.com/airclip/"
		c.Token = "tok-abc"
		c.SingleImageMode = SingleImageFile
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.ServerURL != "https://example.com/airclip" {
		t.Fatalf("ServerURL not normalized: %q", updated.ServerURL)
	}
	if notified.SingleImageMode != SingleImageFile || notified.Token != "tok-abc" {
		t.Fatalf("listener did not receive updated config: %+v", notified)
	}
}

func TestLegacyConfigBackwardCompatDefaults(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "config.json")

	// Simulate an existing v1.0 config.json without v1.1 fields.
	legacy := map[string]any{
		"device_id":            "win-11223344",
		"device_name":          "Legacy-PC",
		"server_url":           "https://clip.example.com/airclip",
		"token":                "legacy-secret-token-1234567890123456",
		"lan_port":             18443,
		"batch_mode":           "atomic",
		"single_image_mode":    "bitmap",
		"cache_retention_days": 7,
		"cache_max_mb":         2048,
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(primary, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFromPath(primary, "")
	if err != nil {
		t.Fatalf("LoadFromPath legacy failed: %v", err)
	}
	if cfg.AutoSyncClipboardText {
		t.Fatal("expected AutoSyncClipboardText default false in v1.3 on-demand clipboard mode")
	}
	if cfg.AutoSyncClipboardImage {
		t.Fatal("expected AutoSyncClipboardImage default false for legacy config")
	}
	if !cfg.HotkeyEnabled {
		t.Fatal("expected HotkeyEnabled default true for legacy config")
	}
	if cfg.QuickSendHotkey != DefaultQuickSendHotkey {
		t.Fatalf("expected QuickSendHotkey default %q, got %q", DefaultQuickSendHotkey, cfg.QuickSendHotkey)
	}
	if cfg.RelayMaxThreads != DefaultRelayMaxThreads {
		t.Fatalf("expected RelayMaxThreads default %d for legacy config, got %d", DefaultRelayMaxThreads, cfg.RelayMaxThreads)
	}

	// Verify custom hotkey parsing (mouse L/M/R + keyboard)
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"ctrl+shift+left", "Ctrl+Shift+MouseLeft"},
		{"Alt+MouseRight", "Alt+MouseRight"},
		{"ctrl+shift+鼠标中键", "Ctrl+Shift+MouseMiddle"},
		{"ctrl+alt+s", "Ctrl+Alt+S"},
		{"F9", "F9"},
	} {
		spec, err := ParseHotkey(tc.in)
		if err != nil {
			t.Fatalf("ParseHotkey(%q) failed: %v", tc.in, err)
		}
		if spec.Canonical() != tc.want {
			t.Fatalf("ParseHotkey(%q) = %q, want %q", tc.in, spec.Canonical(), tc.want)
		}
	}
	if _, err := ParseHotkey("MouseLeft"); err == nil {
		t.Fatal("expected bare MouseLeft without modifier to be rejected")
	}

	// Verify clamping into [1..12]
	cfg.RelayMaxThreads = 99
	cfg.Normalize()
	if cfg.RelayMaxThreads != MaxRelayMaxThreads {
		t.Fatalf("expected RelayMaxThreads clamped to %d, got %d", MaxRelayMaxThreads, cfg.RelayMaxThreads)
	}
	cfg.RelayMaxThreads = 10
	cfg.Normalize()
	if cfg.RelayMaxThreads != 10 {
		t.Fatalf("expected RelayMaxThreads 10, got %d", cfg.RelayMaxThreads)
	}

	// Explicitly disable both and verify reload preserves explicit false values.
	cfg.AutoSyncClipboardText = false
	cfg.HotkeyEnabled = false
	cfg.DefaultTargetID = "and-99887766"
	if err := SaveToPath(primary, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadFromPath(primary, "")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.AutoSyncClipboardText || reloaded.HotkeyEnabled {
		t.Fatalf("explicit false values were overwritten on reload: %+v", reloaded)
	}
	if reloaded.DefaultTargetID != "and-99887766" {
		t.Fatalf("DefaultTargetID mismatch: got %q", reloaded.DefaultTargetID)
	}
}
