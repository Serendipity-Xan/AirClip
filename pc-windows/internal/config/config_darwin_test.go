package config

import (
	"path/filepath"
	"testing"
)

func TestMacDefaultPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "windows"))
	if got, err := DefaultConfigPath(); err != nil || got != filepath.Join(home, "Library", "Application Support", "AirClip", "config.json") {
		t.Fatalf("unexpected config path %q, err=%v", got, err)
	}
	if got, err := DefaultCacheDir(); err != nil || got != filepath.Join(home, "Library", "Caches", "AirClip") {
		t.Fatalf("unexpected cache path %q, err=%v", got, err)
	}
}
