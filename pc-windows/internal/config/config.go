package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const (
	DefaultAccent             = "indigo"
	DefaultTaskbarScope       = "all"
	DefaultTaskbarColor       = "#FF8A1F"
	DefaultLANPort            = 18443
	DefaultBatchMode          = BatchModeAtomic
	DefaultSingleImageMode    = SingleImageBitmap
	DefaultCacheRetentionDays = 7
	DefaultCacheMaxMB         = 2048
	MinRelayMaxThreads        = 1
	DefaultRelayMaxThreads    = 6
	MaxRelayMaxThreads        = 12

	BatchModeAtomic    = "atomic"
	BatchModeImmediate = "immediate"

	SingleImageBitmap = "bitmap"
	SingleImageFile   = "file"
)

// Config represents the persistent desktop client configuration.
type Config struct {
	MacNetworkInitialized  bool              `json:"mac_network_initialized,omitempty"` // Distinguishes an intentional omitted false from a pre-server Mac install.
	MacLANPeerVersions     map[string]uint64 `json:"mac_lan_peer_versions,omitempty"`
	MacRemovedDeviceIDs    map[string]bool   `json:"mac_removed_device_ids,omitempty"` // Current Mac group only; not a transport blocklist.
	Routes                 map[string]Route  `json:"routes,omitempty"`
	Disconnect             bool              `json:"disconnect,omitempty"`
	DisableClipboardWrite  bool              `json:"disable_clipboard_write,omitempty"`
	GroupGeneration        uint64            `json:"-"`                               // Process-local generation for authenticated, in-flight work.
	ReceiptEpoch           uint64            `json:"windows_receipt_epoch,omitempty"` // Desktop LAN ledger epoch. Keep the original JSON key.
	JoinedGroup            bool              `json:"joined_group,omitempty"`
	ReceiveDir             string            `json:"receive_dir,omitempty"`
	Theme                  string            `json:"theme,omitempty"`
	DropPosition           DropPosition      `json:"windows_drop_position,omitzero"`
	Accent                 string            `json:"accent,omitempty"`
	TaskbarScope           string            `json:"taskbar_scope,omitempty"`
	TaskbarColor           string            `json:"taskbar_color,omitempty"`
	DeviceID               string            `json:"device_id"`
	DeviceName             string            `json:"device_name"`
	ServerURL              string            `json:"server_url"`
	Token                  string            `json:"token"`
	LANPort                int               `json:"lan_port"`
	BatchMode              string            `json:"batch_mode"`
	SingleImageMode        string            `json:"single_image_mode"`
	CacheRetentionDays     int               `json:"cache_retention_days"`
	CacheMaxMB             int               `json:"cache_max_mb"`
	DefaultTargetID        string            `json:"default_target_id,omitempty"`
	DefaultPullID          string            `json:"default_pull_id,omitempty"`
	PullBinding            string            `json:"pull_binding,omitempty"`
	PullFingerprint        string            `json:"pull_fingerprint,omitempty"`
	SendLANOnly            bool              `json:"send_lan_only,omitempty"`
	HiddenDeviceIDs        []string          `json:"hidden_device_ids,omitempty"`
	Aliases                map[string]string `json:"device_aliases,omitempty"`
	Pinned                 map[string]bool   `json:"pinned_devices,omitempty"`
	FilesKey               string            `json:"files_key,omitempty"`
	ClipboardKey           string            `json:"clipboard_key,omitempty"`
	PullKey                string            `json:"pull_key"`
	HotkeysGlobal          bool              `json:"hotkeys_global"`
	AutoSyncClipboardText  bool              `json:"auto_sync_clipboard_text"`
	AutoSyncClipboardImage bool              `json:"auto_sync_clipboard_image"`
	HotkeyEnabled          bool              `json:"hotkey_enabled"`
	QuickSendHotkey        string            `json:"quick_send_hotkey"`
	RelayMaxThreads        int               `json:"relay_max_threads"`

	WindowsSendNotices *SendNoticePreferences `json:"windows_send_notices,omitempty"`
	WindowsPeers       map[string]PeerState   `json:"windows_peers,omitempty"`
	WindowsListVersion uint64                 `json:"windows_list_version,omitempty"`
	WindowsConfirm     uint64                 `json:"windows_confirm,omitempty"`
	WindowsGroup       string                 `json:"windows_group,omitempty"`
	WindowsGroups      map[string]peerGroup   `json:"windows_groups,omitempty"`
}

// AppDataDir uses LocalAppData on Windows and Application Support on macOS.
func AppDataDir() (string, error) {
	if runtime.GOOS == "windows" {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return filepath.Join(local, "AirClip"), nil
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(base, "AirClip"), nil
}

// DefaultConfigPath returns the config.json path in the app data directory.
func DefaultConfigPath() (string, error) {
	dir, err := AppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// DefaultCacheDir uses the user's Library/Caches on macOS.
func DefaultCacheDir() (string, error) {
	if runtime.GOOS == "darwin" {
		base, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("resolve user cache dir: %w", err)
		}
		return filepath.Join(base, "AirClip"), nil
	}
	dir, err := AppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cache"), nil
}

// PortableConfigPath returns the path to an adjacent config.json next to the current executable.
func PortableConfigPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "config.json")
}

// GenerateDeviceID generates a desktop identifier with eight random hex digits.
func GenerateDeviceID() string {
	prefix := "win-"
	if runtime.GOOS == "darwin" {
		prefix = "mac-"
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "00000000"
	}
	return prefix + hex.EncodeToString(b[:])
}

// GenerateToken generates a 32-character URL-safe random token
// (24 cryptographically random bytes encoded with base64.RawURLEncoding).
func GenerateToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "airclip-fallback-token-000000000"
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func defaultDeviceName() string {
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	if runtime.GOOS == "darwin" {
		return "Mac"
	}
	return "Windows-PC"
}

// DefaultConfig creates a fresh config with sensible defaults.
func DefaultConfig() Config {
	cfg := Config{
		Accent:             DefaultAccent,
		DeviceID:           GenerateDeviceID(),
		DeviceName:         defaultDeviceName(),
		ServerURL:          "",
		Token:              GenerateToken(),
		LANPort:            DefaultLANPort,
		BatchMode:          DefaultBatchMode,
		SingleImageMode:    DefaultSingleImageMode,
		CacheRetentionDays: DefaultCacheRetentionDays,
		CacheMaxMB:         DefaultCacheMaxMB,
		DefaultTargetID:    "",
		// Legacy configs omit false. Only fresh installs opt in to LAN-only sending.
		SendLANOnly:            true,
		AutoSyncClipboardText:  false,
		AutoSyncClipboardImage: false,
		HotkeyEnabled:          true,
		QuickSendHotkey:        DefaultQuickSendHotkey,
		RelayMaxThreads:        DefaultRelayMaxThreads,
	}
	cfg.normalizeDropPosition()
	cfg.normalizeTaskbar()
	cfg.normalizeSendNotices()
	return cfg
}

func validTaskbarScope(scope string) bool {
	return scope == DefaultTaskbarScope || scope == "send" || scope == "receive"
}

func validTaskbarColor(color string) bool {
	if len(color) != 7 || color[0] != '#' {
		return false
	}
	_, err := hex.DecodeString(color[1:])
	return err == nil
}

// ValidTaskbarSettings checks both values without trimming or applying defaults.
func ValidTaskbarSettings(scope, color string) bool {
	return validTaskbarScope(scope) && validTaskbarColor(color)
}

func (c *Config) normalizeTaskbar() {
	if runtime.GOOS != "windows" {
		return
	}
	if !validTaskbarScope(c.TaskbarScope) {
		c.TaskbarScope = DefaultTaskbarScope
	}
	if !validTaskbarColor(c.TaskbarColor) {
		c.TaskbarColor = DefaultTaskbarColor
	}
}

// ValidAccent reports whether the desktop supports this accent ID.
func ValidAccent(id string) bool {
	switch id {
	case DefaultAccent, "violet", "teal", "green", "rose", "amber":
		return true
	}
	return false
}

// Normalize enforces defaults and strips accidental trailing slashes/whitespace.
func (c *Config) Normalize() {
	c.normalizeDropPosition()
	c.normalizeTaskbar()
	c.normalizeSendNotices()
	if !ValidAccent(c.Accent) {
		c.Accent = DefaultAccent
	}
	c.DeviceID = strings.TrimSpace(c.DeviceID)
	if c.DeviceID == "" {
		c.DeviceID = GenerateDeviceID()
	}
	c.DeviceName = strings.TrimSpace(c.DeviceName)
	if c.DeviceName == "" {
		c.DeviceName = defaultDeviceName()
	}
	if runtime.GOOS != "windows" || ValidServerURL(c.ServerURL) {
		c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	}
	c.Token = strings.TrimSpace(c.Token)
	if c.Token == "" {
		c.Token = GenerateToken()
	}
	if runtime.GOOS == "windows" {
		c.bindWindowsGroup()
		c.validatePullSource()
	}
	c.DefaultTargetID = strings.TrimSpace(c.DefaultTargetID)
	if c.Hidden(c.DefaultTargetID) || c.WindowsRemoved(c.DefaultTargetID) {
		c.DefaultTargetID = ""
	}

	if c.LANPort <= 0 || c.LANPort > 65535 {
		c.LANPort = DefaultLANPort
	}
	if c.BatchMode != BatchModeAtomic && c.BatchMode != BatchModeImmediate {
		c.BatchMode = DefaultBatchMode
	}
	if c.SingleImageMode != SingleImageBitmap && c.SingleImageMode != SingleImageFile {
		c.SingleImageMode = DefaultSingleImageMode
	}
	if c.CacheRetentionDays <= 0 {
		c.CacheRetentionDays = DefaultCacheRetentionDays
	}
	if c.CacheMaxMB <= 0 {
		c.CacheMaxMB = DefaultCacheMaxMB
	}
	c.QuickSendHotkey = NormalizeHotkey(c.QuickSendHotkey)
	if spec, e := ParseHotkey(c.QuickSendHotkey); e == nil && !spec.IsDragTrigger() {
		if c.HotkeyEnabled && !spec.IsMouse() && c.ClipboardKey == "" {
			c.ClipboardKey = spec.Canonical()
		}
		c.HotkeyEnabled = false
		c.QuickSendHotkey = DefaultQuickSendHotkey
	}
	if c.RelayMaxThreads <= 0 {
		c.RelayMaxThreads = DefaultRelayMaxThreads
	} else if c.RelayMaxThreads < MinRelayMaxThreads {
		c.RelayMaxThreads = MinRelayMaxThreads
	} else if c.RelayMaxThreads > MaxRelayMaxThreads {
		c.RelayMaxThreads = MaxRelayMaxThreads
	}
}

// unmarshalConfigWithDefaults populates v1.1 boolean defaults before unmarshaling so
// legacy config.json files missing those keys receive sensible defaults, while explicit
// false values in existing configs are preserved.
func unmarshalConfigWithDefaults(data []byte) (Config, bool, error) {
	cfg := Config{
		Accent:                 DefaultAccent,
		LANPort:                DefaultLANPort,
		BatchMode:              DefaultBatchMode,
		SingleImageMode:        DefaultSingleImageMode,
		CacheRetentionDays:     DefaultCacheRetentionDays,
		CacheMaxMB:             DefaultCacheMaxMB,
		AutoSyncClipboardText:  false,
		AutoSyncClipboardImage: false,
		HotkeyEnabled:          true,
		QuickSendHotkey:        DefaultQuickSendHotkey,
		RelayMaxThreads:        DefaultRelayMaxThreads,
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, false, err
	}
	var rawMap map[string]any
	_ = json.Unmarshal(data, &rawMap)
	_, hasHotkey := rawMap["hotkey_enabled"]
	_, hasQuickHotkey := rawMap["quick_send_hotkey"]
	_, hasRelayThreads := rawMap["relay_max_threads"]
	_, hasHotkeysGlobal := rawMap["hotkeys_global"]

	before := cfg
	cfg.Normalize()
	// Previously only Windows registered these non-empty keys globally. Infer that
	// state after legacy quick-send migration; never override an explicit choice.
	if !hasHotkeysGlobal && runtime.GOOS == "windows" {
		cfg.HotkeysGlobal = cfg.FilesKey != "" || cfg.ClipboardKey != ""
	}
	changed := !reflect.DeepEqual(cfg, before) || !hasHotkey || !hasQuickHotkey || !hasRelayThreads || !hasHotkeysGlobal
	return cfg, changed, nil
}

// LoadFromPath loads config from primaryPath. If primaryPath does not exist and portablePath exists,
// it imports the portable config and persists it to primaryPath. Otherwise it creates and saves defaults.
func LoadFromPath(primaryPath, portablePath string) (Config, error) {
	cfg, _, err := loadConfig(primaryPath, portablePath)
	return cfg, err
}

// created is true only after successfully persisting a brand new configuration.
// Importing an existing portable config is an upgrade, even on its first run here.
func loadConfig(primaryPath, portablePath string) (cfg Config, created bool, err error) {
	if data, err := os.ReadFile(primaryPath); err == nil {
		cfg, changed, err := unmarshalConfigWithDefaults(data)
		if err != nil {
			return Config{}, false, fmt.Errorf("parse config %s: %w", primaryPath, err)
		}
		if changed {
			_ = SaveToPath(primaryPath, cfg)
		}
		return cfg, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Config{}, false, fmt.Errorf("read config %s: %w", primaryPath, err)
	}

	if portablePath != "" && portablePath != primaryPath {
		if data, err := os.ReadFile(portablePath); err == nil {
			cfg, _, err := unmarshalConfigWithDefaults(data)
			if err != nil {
				return Config{}, false, fmt.Errorf("parse portable config %s: %w", portablePath, err)
			}
			if err := SaveToPath(primaryPath, cfg); err != nil {
				return Config{}, false, fmt.Errorf("persist imported config to %s: %w", primaryPath, err)
			}
			return cfg, false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return Config{}, false, fmt.Errorf("read portable config %s: %w", portablePath, err)
		}
	}

	cfg = DefaultConfig()
	cfg.Normalize()
	if err := SaveToPath(primaryPath, cfg); err != nil {
		return Config{}, false, fmt.Errorf("save default config to %s: %w", primaryPath, err)
	}
	return cfg, true, nil
}

// SaveToPath writes config atomically with 0600 permissions.
func SaveToPath(path string, cfg Config) error {
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("mkdir config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		// On Windows rename over existing file can occasionally fail if locked; fallback to direct write.
		_ = os.Remove(tmp)
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			return fmt.Errorf("write config %s: %w", path, werr)
		}
	}
	return nil
}

// Store provides thread-safe read/update access to Config with change listeners.
type Store struct {
	// Receivers may hold a read lock across the final generation check and
	// publication. Get is safe there, Update and nested RLock are not.
	GroupLock sync.RWMutex
	mu        sync.RWMutex
	path      string
	cfg       Config
	listeners []func(Config)
}

// NewStore creates a Store backed by primaryPath (with optional portable fallback).
func NewStore(primaryPath, portablePath string) (*Store, error) {
	s, _, err := OpenStore(primaryPath, portablePath)
	return s, err
}

// OpenStore additionally reports whether the caller should apply first-run defaults.
func OpenStore(primaryPath, portablePath string) (*Store, bool, error) {
	cfg, created, err := loadConfig(primaryPath, portablePath)
	if err != nil {
		return nil, false, err
	}
	return &Store{path: primaryPath, cfg: cfg}, created, nil
}

// Path returns the backing config.json path.
func (s *Store) Path() string {
	return s.path
}

func (c Config) Hidden(id string) bool { return id != "" && slices.Contains(c.HiddenDeviceIDs, id) }

func (c Config) clone() Config {
	if c.WindowsSendNotices != nil {
		c.SetSendNotices(*c.WindowsSendNotices)
	}
	c.MacRemovedDeviceIDs = maps.Clone(c.MacRemovedDeviceIDs)
	c.MacLANPeerVersions = maps.Clone(c.MacLANPeerVersions)
	c.WindowsGroups = maps.Clone(c.WindowsGroups)
	for key, group := range c.WindowsGroups {
		c.WindowsGroups[key] = group.clone()
	}
	c.WindowsPeers = maps.Clone(c.WindowsPeers)
	c.HiddenDeviceIDs = slices.Clone(c.HiddenDeviceIDs)
	c.Aliases = maps.Clone(c.Aliases)
	c.Pinned = maps.Clone(c.Pinned)
	c.Routes = maps.Clone(c.Routes)
	return c
}

// Get returns a copy of the current Config.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.clone()
}

// Update mutates the config, persists it to disk, and notifies all listeners.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	return s.updateIf(func(next *Config) bool {
		fn(next)
		return true
	})
}

// A superseded poll must not rewrite the config or notify listeners.
func (s *Store) updateIf(fn func(*Config) bool) (Config, error) {
	s.GroupLock.Lock()
	s.mu.Lock()
	next := s.cfg.clone()
	if !fn(&next) {
		current := s.cfg.clone()
		s.mu.Unlock()
		s.GroupLock.Unlock()
		return current, nil
	}
	next.Normalize()
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		// Save the ledger namespace together with a group switch, not from a
		// later listener: leaving and rejoining a group must not revive old work.
		next.ReceiptEpoch = s.cfg.ReceiptEpoch
		if next.Token != s.cfg.Token || next.DeviceID != s.cfg.DeviceID {
			next.ReceiptEpoch++
			if runtime.GOOS == "darwin" {
				next.MacLANPeerVersions = nil
			}
		} else {
			next.updatePeerVersions(s.cfg)
		}
		if runtime.GOOS == "windows" {
			next.validatePullSource()
		}
	}
	if err := SaveToPath(s.path, next); err != nil {
		previous := s.cfg.clone()
		s.mu.Unlock()
		s.GroupLock.Unlock()
		return previous, err
	}
	next.GroupGeneration = s.cfg.GroupGeneration
	if next.Token != s.cfg.Token || (runtime.GOOS == "windows" && s.cfg.WindowsGroup != "" && next.DeviceID != s.cfg.DeviceID) {
		next.GroupGeneration++
	}
	s.cfg = next.clone()
	listeners := append([]func(Config){}, s.listeners...)
	s.mu.Unlock()
	s.GroupLock.Unlock()

	for _, l := range listeners {
		l(next.clone())
	}
	return next, nil
}

// OnChange registers a callback invoked whenever Update persists a new config.
func (s *Store) OnChange(fn func(Config)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}
