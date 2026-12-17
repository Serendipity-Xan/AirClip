package receiver

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	streamCopyBufSize = 512 * 1024
	maxFilenameRunes  = 180
)

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// CleanupStats summarizes a cache cleanup run.
type CleanupStats struct {
	RemovedDirs int
	FreedBytes  int64
}

// CacheManager handles saving incoming files under %LOCALAPPDATA%\AirClip\cache\<batch_id>\
// and enforcing retention / size limits.
type CacheManager struct {
	root     string
	fileMu   sync.Mutex
	sessions *os.Root // Only staging caches own a parent directory of private runs.
	pruneMu  sync.Mutex

	// Optional platform guards, set before starting the receiver. Resolve the
	// destination on every publication and check live settings before pruning.
	PrepareReceiveDir func(string) (string, error)
	BeforePrune       func() error
}

// NewCacheManager creates a CacheManager rooted at dir.
func NewCacheManager(root string) (*CacheManager, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve cache root: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create cache dir %s: %w", absRoot, err)
	}
	return &CacheManager{root: absRoot}, nil
}

// Root returns the absolute path of the cache root directory.
func (c *CacheManager) Root() string {
	return c.root
}

// SanitizeBatchID turns an untrusted batch_id into a safe single directory name.
func SanitizeBatchID(batchID string) string {
	batchID = strings.TrimSpace(batchID)
	var b strings.Builder
	for _, r := range batchID {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._ ")
	if out == "" || out == "." || out == ".." {
		out = fmt.Sprintf("b_%d", time.Now().UnixNano())
	}
	if len(out) > 80 {
		out = out[:80]
	}
	if _, reserved := windowsReservedNames[strings.ToUpper(out)]; reserved {
		out = "b_" + out
	}
	return out
}

// SanitizeFilename produces a safe Windows filename without path traversal or illegal characters.
func SanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = strings.TrimSpace(name)
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}

	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(b.String())
	clean = strings.TrimRight(clean, ". ")
	if clean == "" || clean == "." || clean == ".." {
		return "file.bin"
	}

	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	if stem == "" {
		stem = "file"
	}
	if _, reserved := windowsReservedNames[strings.ToUpper(stem)]; reserved {
		stem = "_" + stem
	}

	if utf8.RuneCountInString(stem)+utf8.RuneCountInString(ext) > maxFilenameRunes {
		extRunes := []rune(ext)
		if len(extRunes) > 24 {
			extRunes = extRunes[:24]
		}
		maxStem := maxFilenameRunes - len(extRunes)
		if maxStem < 8 {
			maxStem = 8
		}
		stemRunes := []rune(stem)
		if len(stemRunes) > maxStem {
			stemRunes = stemRunes[:maxStem]
		}
		stem = strings.TrimRight(string(stemRunes), ". ")
		ext = string(extRunes)
		if stem == "" {
			stem = "file"
		}
	}

	return stem + ext
}

// CreateFile creates a unique empty file under <root>/<batch_id>/<filename> for streaming writes
// (e.g. direct P2P UDP chunk assembly) and returns the open file handle and its absolute path.
func (c *CacheManager) CreateFile(batchID, filename string) (*os.File, string, error) {
	batchDir := filepath.Join(c.root, SanitizeBatchID(batchID))
	if err := os.MkdirAll(batchDir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create batch dir: %w", err)
	}

	safeName := SanitizeFilename(filename)
	f, targetPath, err := c.createUniqueFile(batchDir, safeName)
	if err != nil {
		return nil, "", err
	}
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		absPath = targetPath
	}
	return f, absPath, nil
}

// SaveStream streams r directly to disk under <root>/<batch_id>/<filename> using a 512 KiB buffer
// and a 512 KiB bufio.Writer to coalesce small network reads into large disk writes.
// Duplicate filenames within the same batch folder get a " (N)" suffix safely.
func (c *CacheManager) SaveStream(batchID, filename string, r io.Reader) (string, int64, error) {
	batchDir := filepath.Join(c.root, SanitizeBatchID(batchID))
	if err := os.MkdirAll(batchDir, 0o700); err != nil {
		return "", 0, fmt.Errorf("create batch dir: %w", err)
	}

	safeName := SanitizeFilename(filename)
	f, targetPath, err := c.createUniqueFile(batchDir, safeName)
	if err != nil {
		return "", 0, err
	}

	bw := bufio.NewWriterSize(f, streamCopyBufSize)
	buf := make([]byte, streamCopyBufSize)
	written, copyErr := io.CopyBuffer(bw, r, buf)
	var flushErr error
	if copyErr == nil {
		flushErr = bw.Flush()
	}
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(targetPath)
		return "", written, fmt.Errorf("stream write %s: %w", safeName, copyErr)
	}
	if flushErr != nil {
		_ = os.Remove(targetPath)
		return "", written, fmt.Errorf("flush %s: %w", safeName, flushErr)
	}
	if closeErr != nil {
		_ = os.Remove(targetPath)
		return "", written, fmt.Errorf("close %s: %w", safeName, closeErr)
	}

	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		absPath = targetPath
	}
	return absPath, written, nil
}

// SaveBytes writes an in-memory payload into the cache batch directory.
func (c *CacheManager) SaveBytes(batchID, filename string, data []byte) (string, error) {
	batchDir := filepath.Join(c.root, SanitizeBatchID(batchID))
	if err := os.MkdirAll(batchDir, 0o700); err != nil {
		return "", fmt.Errorf("create batch dir: %w", err)
	}

	safeName := SanitizeFilename(filename)
	f, targetPath, err := c.createUniqueFile(batchDir, safeName)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(targetPath)
		return "", werr
	}
	if cerr != nil {
		_ = os.Remove(targetPath)
		return "", cerr
	}
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		absPath = targetPath
	}
	return absPath, nil
}

func (c *CacheManager) createUniqueFile(batchDir, safeName string) (*os.File, string, error) {
	c.fileMu.Lock()
	defer c.fileMu.Unlock()

	ext := filepath.Ext(safeName)
	stem := strings.TrimSuffix(safeName, ext)

	for i := 0; i < 10000; i++ {
		candidate := safeName
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		fullPath := filepath.Join(batchDir, candidate)
		f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return f, fullPath, nil
		}
		if !os.IsExist(err) {
			return nil, "", fmt.Errorf("create cache file %s: %w", fullPath, err)
		}
	}
	return nil, "", fmt.Errorf("too many duplicate filenames for %s", safeName)
}

type batchDirEntry struct {
	path    string
	size    int64
	modTime time.Time
}

// Cleanup deletes batch directories older than retentionDays and evicts oldest folders
// until total cache size is <= maxMB MiB.
func (c *CacheManager) Cleanup(retentionDays int, maxMB int, now time.Time) (CleanupStats, error) {
	var stats CleanupStats
	entries, err := os.ReadDir(c.root)
	if err != nil {
		if os.IsNotExist(err) {
			return stats, nil
		}
		return stats, err
	}

	var dirs []batchDirEntry
	for _, entry := range entries {
		fullPath := filepath.Join(c.root, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if !entry.IsDir() {
			// Clean up any stray top-level file older than retentionDays.
			if retentionDays > 0 && now.Sub(info.ModTime()) > time.Duration(retentionDays)*24*time.Hour {
				if os.Remove(fullPath) == nil {
					stats.FreedBytes += info.Size()
				}
			}
			continue
		}
		size, latest := dirSizeAndModTime(fullPath, info.ModTime())
		dirs = append(dirs, batchDirEntry{
			path:    fullPath,
			size:    size,
			modTime: latest,
		})
	}

	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	var kept []batchDirEntry
	var totalBytes int64

	for _, d := range dirs {
		if retentionDays > 0 && d.modTime.Before(cutoff) {
			if err := os.RemoveAll(d.path); err == nil {
				stats.RemovedDirs++
				stats.FreedBytes += d.size
				continue
			}
		}
		kept = append(kept, d)
		totalBytes += d.size
	}

	maxBytes := int64(maxMB) * 1024 * 1024
	if maxMB > 0 && totalBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].modTime.Before(kept[j].modTime)
		})
		for _, d := range kept {
			if totalBytes <= maxBytes {
				break
			}
			// Avoid deleting a batch directory that is actively being written right now.
			if now.Sub(d.modTime) < 30*time.Second {
				continue
			}
			if err := os.RemoveAll(d.path); err == nil {
				stats.RemovedDirs++
				stats.FreedBytes += d.size
				totalBytes -= d.size
			}
		}
	}

	return stats, nil
}

// ClearAll removes all cached batch directories.
func (c *CacheManager) ClearAll() (CleanupStats, error) {
	var stats CleanupStats
	entries, err := os.ReadDir(c.root)
	if err != nil {
		if os.IsNotExist(err) {
			return stats, nil
		}
		return stats, err
	}
	for _, entry := range entries {
		fullPath := filepath.Join(c.root, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		var sz int64
		if entry.IsDir() {
			sz, _ = dirSizeAndModTime(fullPath, info.ModTime())
		} else {
			sz = info.Size()
		}
		if err := os.RemoveAll(fullPath); err == nil {
			stats.RemovedDirs++
			stats.FreedBytes += sz
		}
	}
	return stats, nil
}

func dirSizeAndModTime(dir string, baseMod time.Time) (int64, time.Time) {
	var total int64
	latest := baseMod
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		if !d.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total, latest
}
