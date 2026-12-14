package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"airclip/server/internal/protocol"
)

// DeviceStore manages the cluster's device registry with JSON disk persistence.
type DeviceStore struct {
	mu       sync.RWMutex
	filePath string
	devices  map[string]protocol.DeviceInfo
	now      func() time.Time
}

// NewDeviceStore loads or initializes devices.json inside dataDir.
func NewDeviceStore(dataDir string) (*DeviceStore, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	s := &DeviceStore{
		filePath: filepath.Join(dataDir, "devices.json"),
		devices:  make(map[string]protocol.DeviceInfo),
		now:      time.Now,
	}

	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *DeviceStore) load() error {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read devices registry: %w", err)
	}
	if len(data) == 0 {
		return nil
	}

	var list []protocol.DeviceInfo
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("parse devices registry: %w", err)
	}

	for _, d := range list {
		if d.DeviceID == "" {
			continue
		}
		// No WebSocket sessions are active on startup.
		d.Online = false
		if d.LanAddrs == nil {
			d.LanAddrs = []string{}
		}
		s.devices[d.DeviceID] = d
	}
	return nil
}

func (s *DeviceStore) saveLocked() error {
	list := s.listLocked()
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal devices registry: %w", err)
	}

	tmpPath := s.filePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return fmt.Errorf("write temp devices registry: %w", err)
	}
	if err := os.Rename(tmpPath, s.filePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit devices registry: %w", err)
	}
	return nil
}

// Register upserts a device via HTTP register without overriding an active WS online flag.
func (s *DeviceStore) Register(req protocol.RegisterDeviceRequest) (protocol.DeviceInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, exists := s.devices[req.DeviceID]
	online := false
	if exists {
		online = existing.Online
	}

	addrs := cloneStrings(req.LanAddrs)
	name := req.Name
	if name == "" {
		if exists && existing.Name != "" {
			name = existing.Name
		} else {
			name = req.DeviceID
		}
	}
	platform := req.Platform
	if platform == "" && exists {
		platform = existing.Platform
	}

	info := protocol.DeviceInfo{
		DeviceID:  req.DeviceID,
		Name:      name,
		Platform:  platform,
		Online:    online,
		LanAddrs:  addrs,
		LanCertFP: req.LanCertFP,
		LastSeen:  s.now().Unix(),
	}
	s.devices[req.DeviceID] = info

	if err := s.saveLocked(); err != nil {
		return protocol.DeviceInfo{}, err
	}
	return cloneDevice(info), nil
}

// SetOnline registers/updates a device and marks it online (called on WS hello).
func (s *DeviceStore) SetOnline(info protocol.DeviceInfo) (protocol.DeviceInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if info.Name == "" {
		if existing, ok := s.devices[info.DeviceID]; ok && existing.Name != "" {
			info.Name = existing.Name
		} else {
			info.Name = info.DeviceID
		}
	}
	info.Online = true
	info.LanAddrs = cloneStrings(info.LanAddrs)
	info.LastSeen = s.now().Unix()
	s.devices[info.DeviceID] = info

	if err := s.saveLocked(); err != nil {
		return protocol.DeviceInfo{}, err
	}
	return cloneDevice(info), nil
}

// SetOffline marks a device offline (called when active WS disconnects).
func (s *DeviceStore) SetOffline(deviceID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, ok := s.devices[deviceID]
	if !ok {
		return false, nil
	}
	changed := d.Online
	d.Online = false
	d.LastSeen = s.now().Unix()
	s.devices[deviceID] = d

	if err := s.saveLocked(); err != nil {
		return changed, err
	}
	return changed, nil
}

// UpdateLAN updates a device's LAN addresses and certificate fingerprint.
func (s *DeviceStore) UpdateLAN(deviceID string, lanAddrs []string, lanCertFP string) (protocol.DeviceInfo, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, ok := s.devices[deviceID]
	if !ok {
		return protocol.DeviceInfo{}, false, nil
	}
	d.LanAddrs = cloneStrings(lanAddrs)
	if lanCertFP != "" {
		d.LanCertFP = lanCertFP
	}
	d.LastSeen = s.now().Unix()
	s.devices[deviceID] = d

	if err := s.saveLocked(); err != nil {
		return protocol.DeviceInfo{}, true, err
	}
	return cloneDevice(d), true, nil
}

// Get returns a copy of the device info if registered.
func (s *DeviceStore) Get(deviceID string) (protocol.DeviceInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	d, ok := s.devices[deviceID]
	if !ok {
		return protocol.DeviceInfo{}, false
	}
	return cloneDevice(d), true
}

// List returns all registered devices sorted deterministically.
func (s *DeviceStore) List() []protocol.DeviceInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listLocked()
}

func (s *DeviceStore) listLocked() []protocol.DeviceInfo {
	out := make([]protocol.DeviceInfo, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, cloneDevice(d))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	return out
}

func cloneDevice(d protocol.DeviceInfo) protocol.DeviceInfo {
	d.LanAddrs = cloneStrings(d.LanAddrs)
	return d
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
