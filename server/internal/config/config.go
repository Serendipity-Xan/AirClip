package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultListen               = "127.0.0.1:18080"
	DefaultDataDir              = "./data"
	MinOfflineMB                = int64(50)
	MinOfflineFileBytes         = MinOfflineMB * 1024 * 1024 // 50 MiB minimum user-configurable buffer
	DefaultMaxOfflineFileBytes  = int64(50 * 1024 * 1024)    // 50 MiB
	DefaultMaxOfflineTotalBytes = int64(200 * 1024 * 1024)   // 200 MiB
	DefaultOfflineTTL           = 24 * time.Hour
)

// Config holds runtime configuration for airclip-server.
type Config struct {
	Listen               string
	Token                string
	TokenGenerated       bool
	DataDir              string
	MaxOfflineFileBytes  int64
	MaxOfflineTotalBytes int64
	OfflineTTL           time.Duration
	BasePath             string
}

// Load reads configuration from environment variables and overrides them with CLI flags.
func Load(args []string) (*Config, error) {
	cfg := &Config{
		Listen:               envString("AIRCLIP_LISTEN", DefaultListen),
		Token:                strings.TrimSpace(os.Getenv("AIRCLIP_TOKEN")),
		DataDir:              envString("AIRCLIP_DATA_DIR", DefaultDataDir),
		MaxOfflineFileBytes:  DefaultMaxOfflineFileBytes,
		MaxOfflineTotalBytes: DefaultMaxOfflineTotalBytes,
		OfflineTTL:           DefaultOfflineTTL,
		BasePath:             strings.TrimSpace(os.Getenv("AIRCLIP_BASE_PATH")),
	}

	var maxOfflineMB int64
	if v := strings.TrimSpace(os.Getenv("AIRCLIP_MAX_OFFLINE_MB")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid AIRCLIP_MAX_OFFLINE_MB %q: %w", v, err)
		}
		maxOfflineMB = n
	}

	if v := strings.TrimSpace(os.Getenv("AIRCLIP_MAX_OFFLINE_FILE_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid AIRCLIP_MAX_OFFLINE_FILE_BYTES %q: %w", v, err)
		}
		cfg.MaxOfflineFileBytes = n
	}

	if v := strings.TrimSpace(os.Getenv("AIRCLIP_MAX_OFFLINE_TOTAL_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid AIRCLIP_MAX_OFFLINE_TOTAL_BYTES %q: %w", v, err)
		}
		cfg.MaxOfflineTotalBytes = n
	}

	if v := strings.TrimSpace(os.Getenv("AIRCLIP_OFFLINE_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("invalid AIRCLIP_OFFLINE_TTL %q: %w", v, err)
		}
		cfg.OfflineTTL = d
	}

	fs := flag.NewFlagSet("airclip-server", flag.ContinueOnError)
	fs.StringVar(&cfg.Listen, "listen", cfg.Listen, "HTTP listen address (env: AIRCLIP_LISTEN)")
	fs.StringVar(&cfg.Token, "token", cfg.Token, "Shared cluster bearer token (env: AIRCLIP_TOKEN)")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Directory for device registry and offline spool (env: AIRCLIP_DATA_DIR)")
	fs.Int64Var(&maxOfflineMB, "max-offline-mb", maxOfflineMB, "Max single offline file size in MiB, min 50, no upper cap (env: AIRCLIP_MAX_OFFLINE_MB)")
	fs.Int64Var(&cfg.MaxOfflineFileBytes, "max-offline-file-bytes", cfg.MaxOfflineFileBytes, "Max single offline file size in bytes (env: AIRCLIP_MAX_OFFLINE_FILE_BYTES)")
	fs.Int64Var(&cfg.MaxOfflineTotalBytes, "max-offline-total-bytes", cfg.MaxOfflineTotalBytes, "Max total offline pool size in bytes (env: AIRCLIP_MAX_OFFLINE_TOTAL_BYTES)")
	fs.DurationVar(&cfg.OfflineTTL, "offline-ttl", cfg.OfflineTTL, "TTL for offline spooled files (env: AIRCLIP_OFFLINE_TTL)")
	fs.StringVar(&cfg.BasePath, "base-path", cfg.BasePath, "Optional URL base path prefix, e.g. /airclip (env: AIRCLIP_BASE_PATH)")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	if maxOfflineMB > 0 {
		if maxOfflineMB < MinOfflineMB {
			maxOfflineMB = MinOfflineMB
		}
		cfg.MaxOfflineFileBytes = maxOfflineMB * 1024 * 1024
		if cfg.MaxOfflineTotalBytes < cfg.MaxOfflineFileBytes {
			cfg.MaxOfflineTotalBytes = ComputeDefaultTotalBytes(cfg.MaxOfflineFileBytes)
		}
	} else if cfg.MaxOfflineTotalBytes < cfg.MaxOfflineFileBytes {
		cfg.MaxOfflineTotalBytes = ComputeDefaultTotalBytes(cfg.MaxOfflineFileBytes)
	}

	cfg.Listen = strings.TrimSpace(cfg.Listen)
	cfg.Token = strings.TrimSpace(cfg.Token)
	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	cfg.BasePath = NormalizeBasePath(cfg.BasePath)

	if cfg.Listen == "" {
		return nil, errors.New("listen address must not be empty")
	}
	if cfg.DataDir == "" {
		return nil, errors.New("data-dir must not be empty")
	}
	if cfg.MaxOfflineFileBytes <= 0 {
		return nil, errors.New("max-offline-file-bytes must be positive")
	}
	if cfg.MaxOfflineTotalBytes <= 0 {
		return nil, errors.New("max-offline-total-bytes must be positive")
	}
	if cfg.OfflineTTL <= 0 {
		return nil, errors.New("offline-ttl must be positive")
	}

	if cfg.Token == "" {
		tok, err := generateToken(32)
		if err != nil {
			return nil, fmt.Errorf("failed to auto-generate token: %w", err)
		}
		cfg.Token = tok
		cfg.TokenGenerated = true
	}

	return cfg, nil
}

// ComputeDefaultTotalBytes returns an appropriate offline pool cap (>= 4x single-file limit, min 200 MiB)
// without overflowing int64 for arbitrarily large user-configured buffer sizes.
func ComputeDefaultTotalBytes(maxFileBytes int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	var total int64
	if maxFileBytes > maxInt64/4 {
		total = maxInt64
	} else {
		total = maxFileBytes * 4
	}
	if total < DefaultMaxOfflineTotalBytes {
		total = DefaultMaxOfflineTotalBytes
	}
	if total < maxFileBytes {
		total = maxFileBytes
	}
	return total
}

// NormalizeBasePath normalizes a URL base path prefix (e.g. "airclip/" -> "/airclip", "/" -> "").
func NormalizeBasePath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimRight(p, "/")
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func generateToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
