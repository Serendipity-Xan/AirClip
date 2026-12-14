package config

import (
	"testing"
	"time"
)

func TestLoadDefaultsAndAutoToken(t *testing.T) {
	t.Setenv("AIRCLIP_LISTEN", "")
	t.Setenv("AIRCLIP_TOKEN", "")
	t.Setenv("AIRCLIP_DATA_DIR", "")
	t.Setenv("AIRCLIP_MAX_OFFLINE_FILE_BYTES", "")
	t.Setenv("AIRCLIP_MAX_OFFLINE_TOTAL_BYTES", "")
	t.Setenv("AIRCLIP_OFFLINE_TTL", "")
	t.Setenv("AIRCLIP_BASE_PATH", "")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.Listen != DefaultListen {
		t.Errorf("Listen = %q, want %q", cfg.Listen, DefaultListen)
	}
	if !cfg.TokenGenerated || len(cfg.Token) < 32 {
		t.Errorf("expected auto-generated token >=32 chars, got generated=%v len=%d", cfg.TokenGenerated, len(cfg.Token))
	}
	if cfg.MaxOfflineFileBytes != DefaultMaxOfflineFileBytes {
		t.Errorf("MaxOfflineFileBytes = %d, want %d", cfg.MaxOfflineFileBytes, DefaultMaxOfflineFileBytes)
	}
	if cfg.MaxOfflineTotalBytes != DefaultMaxOfflineTotalBytes {
		t.Errorf("MaxOfflineTotalBytes = %d, want %d", cfg.MaxOfflineTotalBytes, DefaultMaxOfflineTotalBytes)
	}
	if cfg.OfflineTTL != DefaultOfflineTTL {
		t.Errorf("OfflineTTL = %v, want %v", cfg.OfflineTTL, DefaultOfflineTTL)
	}
}

func TestLoadEnvAndFlags(t *testing.T) {
	t.Setenv("AIRCLIP_LISTEN", "0.0.0.0:19090")
	t.Setenv("AIRCLIP_TOKEN", "env-secret-token-12345678901234567890")
	t.Setenv("AIRCLIP_BASE_PATH", "airclip/")
	t.Setenv("AIRCLIP_OFFLINE_TTL", "12h")

	cfg, err := Load([]string{"-data-dir", "/tmp/airclip-test", "-max-offline-file-bytes", "1048576"})
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.TokenGenerated {
		t.Errorf("expected TokenGenerated=false when AIRCLIP_TOKEN is set")
	}
	if cfg.Listen != "0.0.0.0:19090" {
		t.Errorf("Listen = %q, want 0.0.0.0:19090", cfg.Listen)
	}
	if cfg.DataDir != "/tmp/airclip-test" {
		t.Errorf("DataDir = %q, want /tmp/airclip-test", cfg.DataDir)
	}
	if cfg.BasePath != "/airclip" {
		t.Errorf("BasePath = %q, want /airclip", cfg.BasePath)
	}
	if cfg.OfflineTTL != 12*time.Hour {
		t.Errorf("OfflineTTL = %v, want 12h", cfg.OfflineTTL)
	}
	if cfg.MaxOfflineFileBytes != 1048576 {
		t.Errorf("MaxOfflineFileBytes = %d, want 1048576", cfg.MaxOfflineFileBytes)
	}
}
