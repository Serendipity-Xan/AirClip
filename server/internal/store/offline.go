package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"airclip/server/internal/protocol"
)

var (
	ErrOfflineSizeMismatch = errors.New("offline payload does not match declared size")
	ErrOfflineTooLarge     = errors.New("offline payload exceeds per-file limit")
	ErrOfflineQuotaFull    = errors.New("offline storage pool quota full")
	ErrOfflineNotFound     = errors.New("offline transfer not found")
	ErrOfflineInProgress   = errors.New("offline transfer is already being pulled")
)

const spoolCopyBufSize = 64 * 1024

type pullLease struct {
	commitRequired bool
	superseded     bool // a newer clipboard text replaced this one during the pull
}

// OfflineStore manages disk-backed offline spool files with per-file, total-pool, and TTL limits.
type OfflineStore struct {
	mu            sync.Mutex
	dir           string
	maxFileBytes  int64
	maxTotalBytes int64
	ttl           time.Duration
	now           func() time.Time
	items         map[string]protocol.TransferMeta
	inFlight      map[string]pullLease
	totalBytes    int64
}

// NewOfflineStore initializes the offline spool directory and restores valid non-expired entries.
func NewOfflineStore(dataDir string, maxFileBytes, maxTotalBytes int64, ttl time.Duration) (*OfflineStore, error) {
	dir := filepath.Join(dataDir, "offline")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create offline spool dir: %w", err)
	}

	s := &OfflineStore{
		dir:           dir,
		maxFileBytes:  maxFileBytes,
		maxTotalBytes: maxTotalBytes,
		ttl:           ttl,
		now:           time.Now,
		items:         make(map[string]protocol.TransferMeta),
		inFlight:      make(map[string]pullLease),
	}

	if err := s.loadAndRecover(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetClock overrides the clock function (intended for deterministic TTL tests).
func (s *OfflineStore) SetClock(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

// Limits returns the current per-file and total offline pool byte limits.
func (s *OfflineStore) Limits() (maxFileBytes, maxTotalBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxFileBytes, s.maxTotalBytes
}

// MaxFileBytes returns the current single-file offline limit in bytes.
func (s *OfflineStore) MaxFileBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxFileBytes
}

// SetLimits updates per-file and total pool offline limits dynamically at runtime.
func (s *OfflineStore) SetLimits(maxFileBytes, maxTotalBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxFileBytes > 0 {
		s.maxFileBytes = maxFileBytes
	}
	if maxTotalBytes > 0 {
		s.maxTotalBytes = maxTotalBytes
	}
	if s.maxTotalBytes < s.maxFileBytes {
		s.maxTotalBytes = s.maxFileBytes
	}
}

func (s *OfflineStore) loadAndRecover() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("read offline spool dir: %w", err)
	}

	validBins := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		fullPath := filepath.Join(s.dir, name)

		// Remove leftover temporary files from interrupted uploads.
		if strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(fullPath)
			continue
		}

		if !strings.HasSuffix(name, ".meta.json") {
			continue
		}

		raw, err := os.ReadFile(fullPath)
		if err != nil {
			_ = os.Remove(fullPath)
			continue
		}
		var meta protocol.TransferMeta
		if err := json.Unmarshal(raw, &meta); err != nil || !protocol.IsSafeID(meta.TransferID) {
			_ = os.Remove(fullPath)
			continue
		}

		binPath := s.binPath(meta.TransferID)
		stat, err := os.Stat(binPath)
		if err != nil || stat.IsDir() || s.isExpiredLocked(meta) {
			_ = os.Remove(fullPath)
			_ = os.Remove(binPath)
			continue
		}

		meta.Size = stat.Size()
		meta.Mode = protocol.ModeOffline
		s.items[meta.TransferID] = meta
		s.totalBytes += meta.Size
		validBins[filepath.Base(binPath)] = struct{}{}
	}

	// Sweep orphan .bin files with no matching metadata.
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".bin") {
			if _, ok := validBins[name]; !ok {
				_ = os.Remove(filepath.Join(s.dir, name))
			}
		}
	}

	return nil
}

// Save streams body into an offline spool file, enforcing per-file limit, total pool cap, and atomic commit.
func (s *OfflineStore) Save(ctx context.Context, meta protocol.TransferMeta, body io.Reader) (protocol.TransferMeta, error) {
	if !protocol.IsSafeID(meta.TransferID) {
		return protocol.TransferMeta{}, fmt.Errorf("invalid transfer_id %q", meta.TransferID)
	}

	// 1. Snapshot limits, evict expired entries, and fast-fail known-size checks.
	s.mu.Lock()
	maxFileBytes := s.maxFileBytes
	maxTotalBytes := s.maxTotalBytes
	s.evictExpiredLocked()
	_, isDup := s.findDuplicateLocked(meta)
	if meta.Size > maxFileBytes {
		s.mu.Unlock()
		return protocol.TransferMeta{}, ErrOfflineTooLarge
	}
	if !isDup && meta.Size >= 0 && s.totalBytes+meta.Size > maxTotalBytes {
		s.mu.Unlock()
		return protocol.TransferMeta{}, ErrOfflineQuotaFull
	}
	s.mu.Unlock()

	// 2. Stream body to a temporary file with strict byte cap (maxFileBytes + 1).
	tmpBinPath := s.binPath(meta.TransferID) + ".tmp"
	f, err := os.OpenFile(tmpBinPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return protocol.TransferMeta{}, fmt.Errorf("create temp offline file: %w", err)
	}

	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpBinPath)
	}

	limited := io.LimitReader(body, maxFileBytes+1)
	buf := make([]byte, spoolCopyBufSize)
	var written int64

	for {
		if err := ctx.Err(); err != nil {
			cleanupTmp()
			return protocol.TransferMeta{}, err
		}

		nr, readErr := limited.Read(buf)
		if nr > 0 {
			if written+int64(nr) > maxFileBytes {
				cleanupTmp()
				return protocol.TransferMeta{}, ErrOfflineTooLarge
			}
			if meta.Size >= 0 && written+int64(nr) > meta.Size {
				cleanupTmp()
				return protocol.TransferMeta{}, ErrOfflineSizeMismatch
			}
			nw, writeErr := f.Write(buf[:nr])
			written += int64(nw)
			if writeErr != nil {
				cleanupTmp()
				return protocol.TransferMeta{}, fmt.Errorf("write offline temp file: %w", writeErr)
			}
			if nw != nr {
				cleanupTmp()
				return protocol.TransferMeta{}, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			cleanupTmp()
			return protocol.TransferMeta{}, fmt.Errorf("read upload body: %w", readErr)
		}
	}

	if err := f.Close(); err != nil {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("close offline temp file: %w", err)
	}

	// 4. Commit atomically under lock after checking total pool cap.
	return s.CommitTempFile(meta, tmpBinPath, written)
}

// CheckQuota validates declaredSize against per-file and total offline pool limits.
func (s *OfflineStore) CheckQuota(declaredSize int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if declaredSize > s.maxFileBytes {
		return ErrOfflineTooLarge
	}
	s.evictExpiredLocked()
	if declaredSize >= 0 && s.totalBytes+declaredSize > s.maxTotalBytes {
		return ErrOfflineQuotaFull
	}
	return nil
}

// CreateTempFile creates a writable temporary spool file in the offline directory
// for parallel multipart chunk writes.
func (s *OfflineStore) CreateTempFile(transferID string) (string, *os.File, error) {
	if !protocol.IsSafeID(transferID) {
		return "", nil, fmt.Errorf("invalid transfer_id %q", transferID)
	}
	tmpBinPath := s.binPath(transferID) + ".tmp"
	f, err := os.OpenFile(tmpBinPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return "", nil, fmt.Errorf("create temp offline file: %w", err)
	}
	return tmpBinPath, f, nil
}

// CommitTempFile validates limits and atomically commits a closed temporary spool file
// into the offline store. On error, tmpBinPath is removed.
func (s *OfflineStore) CommitTempFile(meta protocol.TransferMeta, tmpBinPath string, written int64) (protocol.TransferMeta, error) {
	if !protocol.IsSafeID(meta.TransferID) {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("invalid transfer_id %q", meta.TransferID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if meta.Size >= 0 && written != meta.Size {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, ErrOfflineSizeMismatch
	}
	if written > s.maxFileBytes {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, ErrOfflineTooLarge
	}

	s.evictExpiredLocked()

	// Idempotent deduplication for non-clipboard offline uploads: if an identical
	// (from_device_id, to_device_id, batch_id, batch_index) already exists in the spool,
	// return the existing item instead of duplicating files or consuming extra quota.
	if existing, dup := s.findDuplicateLocked(meta); dup {
		_ = os.Remove(tmpBinPath)
		return existing, nil
	}

	if s.totalBytes+written > s.maxTotalBytes {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, ErrOfflineQuotaFull
	}

	meta.Mode = protocol.ModeOffline
	meta.Size = written
	if meta.CreatedAt == 0 {
		meta.CreatedAt = s.now().Unix()
	}

	finalBinPath := s.binPath(meta.TransferID)
	if err := os.Rename(tmpBinPath, finalBinPath); err != nil {
		_ = os.Remove(tmpBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("commit offline binary: %w", err)
	}

	metaBytes, err := json.Marshal(meta)
	if err != nil {
		_ = os.Remove(finalBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("marshal offline metadata: %w", err)
	}

	tmpMetaPath := s.metaPath(meta.TransferID) + ".tmp"
	if err := os.WriteFile(tmpMetaPath, metaBytes, 0o644); err != nil {
		_ = os.Remove(finalBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("write temp offline metadata: %w", err)
	}
	if err := os.Rename(tmpMetaPath, s.metaPath(meta.TransferID)); err != nil {
		_ = os.Remove(tmpMetaPath)
		_ = os.Remove(finalBinPath)
		return protocol.TransferMeta{}, fmt.Errorf("commit offline metadata: %w", err)
	}

	// Incremental clipboard coalescing: for offline clipboard text items, replace any
	// earlier queued clipboard text for the same target device while preserving all files/shares.
	if meta.Kind == protocol.KindText && meta.SyncSource == protocol.SyncSourceClipboard {
		for id, existing := range s.items {
			if id == meta.TransferID {
				continue
			}
			if existing.ToDeviceID == meta.ToDeviceID &&
				existing.Kind == protocol.KindText &&
				existing.SyncSource == protocol.SyncSourceClipboard {
				if lease, active := s.inFlight[id]; active {
					// Keep the open download and its commit valid. As before,
					// the replaced text must not reappear after a restart.
					lease.superseded = true
					s.inFlight[id] = lease
					_ = os.Remove(s.metaPath(id))
					continue
				}
				s.deleteLocked(id)
			}
		}
	}

	s.items[meta.TransferID] = meta
	s.totalBytes += written
	return meta, nil
}

// Open opens a non-expired offline spool file for streaming to a receiver.
func (s *OfflineStore) Open(transferID string) (protocol.TransferMeta, *os.File, error) {
	if !protocol.IsSafeID(transferID) {
		return protocol.TransferMeta{}, nil, ErrOfflineNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	meta, ok := s.items[transferID]
	if !ok {
		return protocol.TransferMeta{}, nil, ErrOfflineNotFound
	}
	if s.isExpiredLocked(meta) {
		if _, active := s.inFlight[transferID]; !active {
			s.deleteLocked(transferID)
		}
		return protocol.TransferMeta{}, nil, ErrOfflineNotFound
	}

	f, err := os.Open(s.binPath(transferID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.deleteLocked(transferID)
			return protocol.TransferMeta{}, nil, ErrOfflineNotFound
		}
		return protocol.TransferMeta{}, nil, err
	}
	return meta, f, nil
}

// ClaimOpen exclusively claims an active pull lease for an offline spool item and opens
// its file for streaming. Concurrent pulls for the same transferID receive ErrOfflineInProgress
// until the returned release callback is invoked.
func (s *OfflineStore) ClaimOpen(transferID string, commitRequested bool) (protocol.TransferMeta, *os.File, func(), error) {
	if !protocol.IsSafeID(transferID) {
		return protocol.TransferMeta{}, nil, nil, ErrOfflineNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	meta, ok := s.items[transferID]
	if !ok {
		return protocol.TransferMeta{}, nil, nil, ErrOfflineNotFound
	}
	if s.isExpiredLocked(meta) {
		if _, active := s.inFlight[transferID]; !active {
			s.deleteLocked(transferID)
		}
		return protocol.TransferMeta{}, nil, nil, ErrOfflineNotFound
	}
	if _, active := s.inFlight[transferID]; active {
		return protocol.TransferMeta{}, nil, nil, ErrOfflineInProgress
	}

	f, err := os.Open(s.binPath(transferID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.deleteLocked(transferID)
			return protocol.TransferMeta{}, nil, nil, ErrOfflineNotFound
		}
		return protocol.TransferMeta{}, nil, nil, err
	}

	s.inFlight[transferID] = pullLease{commitRequired: commitRequested && meta.FromDeviceID != ""}
	var once sync.Once
	release := func() {
		once.Do(func() {
			s.mu.Lock()
			lease := s.inFlight[transferID]
			delete(s.inFlight, transferID)
			if m, ok := s.items[transferID]; ok && (lease.superseded || s.isExpiredLocked(m)) {
				s.deleteLocked(transferID)
			}
			s.mu.Unlock()
		})
	}
	return meta, f, release, nil
}

// AckLegacy keeps old clients' idempotent ACK, including when their GET
// has sent the last byte but has not returned yet. A newer negotiated pull
// owns the item from ClaimOpen through commit or lease expiry.
func (s *OfflineStore) AckLegacy(transferID string) error {
	if !protocol.IsSafeID(transferID) {
		return ErrOfflineNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight[transferID].commitRequired {
		return ErrOfflineInProgress
	}
	s.deleteLocked(transferID)
	return nil
}

// Delete removes an offline spool item and its disk files immediately.
func (s *OfflineStore) Delete(transferID string) bool {
	if !protocol.IsSafeID(transferID) {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteLocked(transferID)
}

// PendingForDevice returns all non-expired pending offline items for the given device.
func (s *OfflineStore) PendingForDevice(deviceID string) []protocol.TransferMeta {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.evictExpiredLocked()

	out := make([]protocol.TransferMeta, 0)
	for _, meta := range s.items {
		if meta.ToDeviceID == deviceID {
			if _, pulling := s.inFlight[meta.TransferID]; pulling {
				continue
			}
			out = append(out, meta)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		if out[i].BatchID != out[j].BatchID {
			return out[i].BatchID < out[j].BatchID
		}
		if out[i].BatchIndex != out[j].BatchIndex {
			return out[i].BatchIndex < out[j].BatchIndex
		}
		return out[i].TransferID < out[j].TransferID
	})
	return out
}

// CleanExpired deletes all expired offline entries and returns the count removed.
func (s *OfflineStore) CleanExpired() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.evictExpiredLocked()
}

// Stats returns the current item count and total bytes stored in the offline pool.
func (s *OfflineStore) Stats() (count int, totalBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items), s.totalBytes
}

// Dir returns the offline spool directory path.
func (s *OfflineStore) Dir() string {
	return s.dir
}

func (s *OfflineStore) findDuplicateLocked(meta protocol.TransferMeta) (protocol.TransferMeta, bool) {
	if meta.BatchID == "" || (meta.Kind == protocol.KindText && meta.SyncSource == protocol.SyncSourceClipboard) {
		return protocol.TransferMeta{}, false
	}
	for id, existing := range s.items {
		if id == meta.TransferID {
			continue
		}
		if existing.FromDeviceID == meta.FromDeviceID &&
			existing.ToDeviceID == meta.ToDeviceID &&
			existing.BatchID == meta.BatchID &&
			existing.BatchIndex == meta.BatchIndex {
			return existing, true
		}
	}
	return protocol.TransferMeta{}, false
}

func (s *OfflineStore) evictExpiredLocked() int {
	removed := 0
	for id, meta := range s.items {
		if _, active := s.inFlight[id]; !active && s.isExpiredLocked(meta) {
			s.deleteLocked(id)
			removed++
		}
	}
	return removed
}

func (s *OfflineStore) isExpiredLocked(meta protocol.TransferMeta) bool {
	if meta.CreatedAt <= 0 {
		return false
	}
	age := s.now().Sub(time.Unix(meta.CreatedAt, 0))
	return age >= s.ttl
}

func (s *OfflineStore) deleteLocked(transferID string) bool {
	meta, ok := s.items[transferID]
	delete(s.inFlight, transferID)
	if ok {
		delete(s.items, transferID)
		s.totalBytes -= meta.Size
		if s.totalBytes < 0 {
			s.totalBytes = 0
		}
	}
	_ = os.Remove(s.binPath(transferID))
	_ = os.Remove(s.metaPath(transferID))
	return ok
}

func (s *OfflineStore) TTL() time.Duration { s.mu.Lock(); defer s.mu.Unlock(); return s.ttl }
func (s *OfflineStore) SetTTL(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d > 0 {
		s.ttl = d
		s.evictExpiredLocked()
	}
}

type Outgoing struct {
	protocol.TransferMeta
	ExpiresAt int64 `json:"expires_at"`
	InFlight  bool  `json:"in_flight"`
}

func (s *OfflineStore) OutgoingFor(id string) []Outgoing {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked()
	out := []Outgoing{}
	for _, m := range s.items {
		if m.FromDeviceID == id && !s.isExpiredLocked(m) {
			_, active := s.inFlight[m.TransferID]
			out = append(out, Outgoing{TransferMeta: m, ExpiresAt: m.CreatedAt + int64(s.ttl/time.Second), InFlight: active})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt < out[j].ExpiresAt })
	return out
}

// Revoke and ClaimOpen share one lock. Only an unclaimed, unexpired item
// owned by the declared sender may be removed. An active lease also covers
// the gap between streaming a negotiated GET and its application commit.
func (s *OfflineStore) Revoke(id, owner string) (protocol.TransferMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.items[id]
	if !ok || m.FromDeviceID != owner {
		return protocol.TransferMeta{}, ErrOfflineNotFound
	}
	if _, active := s.inFlight[id]; active {
		return protocol.TransferMeta{}, ErrOfflineInProgress
	}
	if s.isExpiredLocked(m) {
		s.deleteLocked(id)
		return protocol.TransferMeta{}, ErrOfflineNotFound
	}
	s.deleteLocked(id)
	return m, nil
}

func (s *OfflineStore) ExpiredPull(batch string, index int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.inFlight {
		m := s.items[id]
		if m.BatchID == batch && m.BatchIndex == index {
			return s.isExpiredLocked(m)
		}
	}
	return false
}

func (s *OfflineStore) binPath(transferID string) string {
	return filepath.Join(s.dir, transferID+".bin")
}

func (s *OfflineStore) metaPath(transferID string) string {
	return filepath.Join(s.dir, transferID+".meta.json")
}
