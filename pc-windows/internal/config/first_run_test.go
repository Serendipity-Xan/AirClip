package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFirstRunDefaultsOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	primary, portable := filepath.Join(dir, "installed.json"), filepath.Join(dir, "portable.json")
	s, fresh, err := OpenStore(primary, portable)
	if err != nil || !fresh {
		t.Fatalf("new install: fresh=%t err=%v", fresh, err)
	}
	cfg := s.Get()
	if !cfg.SendLANOnly || cfg.BatchMode != BatchModeAtomic || cfg.SingleImageMode != SingleImageBitmap {
		t.Fatal("new install must use LAN-only, atomic batches and bitmap images")
	}
	_, err = s.Update(func(c *Config) {
		c.SendLANOnly = false
		c.BatchMode = BatchModeImmediate
		c.SingleImageMode = SingleImageFile
		c.Theme = "light"
	})
	if err != nil {
		t.Fatal(err)
	}
	s, fresh, err = OpenStore(primary, portable)
	if err != nil || fresh {
		t.Fatalf("restart: fresh=%t err=%v", fresh, err)
	}
	cfg = s.Get()
	if cfg.SendLANOnly || cfg.BatchMode != BatchModeImmediate || cfg.SingleImageMode != SingleImageFile || cfg.Theme != "light" {
		t.Fatal("existing choices changed on restart")
	}
}

func TestLegacyConfigDoesNotTriggerFirstRun(t *testing.T) {
	for _, file := range []string{"installed.json", "portable.json"} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			// Previous versions omit send_lan_only when disabled.
			if err := os.WriteFile(filepath.Join(dir, file), []byte(`{"device_id":"existing"}`), 0600); err != nil {
				t.Fatal(err)
			}
			s, fresh, err := OpenStore(filepath.Join(dir, "installed.json"), filepath.Join(dir, "portable.json"))
			if err != nil || fresh || s.Get().DeviceID != "existing" || s.Get().SendLANOnly {
				t.Fatalf("legacy config lost: fresh=%t err=%v", fresh, err)
			}
		})
	}
}
