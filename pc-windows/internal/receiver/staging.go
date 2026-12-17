package receiver

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Staging owns one private run. Its OS lock also disappears on a crash.
// A marker distinguishes these runs from legacy batches and user directories.
type Staging struct {
	*CacheManager
	lease *os.File
}

const runMarker = ".airclip-staging-v1"

func NewStaging(root string) (*Staging, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid staging root")
	}
	sessions, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	name := "run-" + rand.Text()
	if err := sessions.Mkdir(name, 0700); err != nil {
		sessions.Close()
		return nil, err
	}
	marker := filepath.Join(name, runMarker)
	lease, err := sessions.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		err = lockRun(lease)
		if err != nil {
			lease.Close()
			sessions.Remove(marker)
		}
	}
	if err != nil {
		sessions.Remove(name)
		sessions.Close()
		return nil, err
	}
	return &Staging{CacheManager: &CacheManager{root: filepath.Join(root, name), sessions: sessions}, lease: lease}, nil
}

func (s *Staging) Close() error {
	return errors.Join(s.lease.Close(), s.sessions.Close())
}

// Missing or non-regular markers do not identify a managed run. A busy lock
// means another instance is live. Other failures must reach the cleanup UI.
func inactiveRun(root *os.Root, name string) (bool, error) {
	marker := filepath.Join(name, runMarker)
	info, err := root.Lstat(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	lease, err := root.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	err = lockRun(lease)
	closeErr := lease.Close() // An exited run is never reopened for writes.
	if errors.Is(err, errRunBusy) {
		return false, closeErr
	}
	return err == nil && closeErr == nil, errors.Join(err, closeErr)
}

// PruneStaging operates only on inactive runs older than an hour. Both limits
// zero requests a manual sweep. Keep the newest runs within the configured cap.
func (c *CacheManager) PruneStaging(days, mb int, now time.Time) (CleanupStats, error) {
	var stats CleanupStats
	root := c.sessions
	if root == nil || days < 0 || days > 365 || mb < 0 || mb > 102400 {
		return stats, os.ErrInvalid
	}
	c.pruneMu.Lock()
	defer c.pruneMu.Unlock()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return stats, err
	}
	var runs []batchDirEntry
	var failures []error
	var total int64
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(name, "run-") || name == filepath.Base(c.root) {
			continue
		}
		inactive, err := inactiveRun(root, name)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !inactive {
			continue
		}
		run := batchDirEntry{path: name}
		err = fs.WalkDir(root.FS(), name, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.ModTime().After(run.modTime) {
				run.modTime = info.ModTime()
			}
			if info.Mode().IsRegular() {
				run.size += info.Size()
			}
			return nil
		})
		if err != nil {
			failures = append(failures, err)
			continue
		}
		total += run.size
		if now.Sub(run.modTime) >= time.Hour {
			runs = append(runs, run)
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].modTime.Before(runs[j].modTime) })
	for _, run := range runs {
		expired := days > 0 && now.Sub(run.modTime) > time.Duration(days)*24*time.Hour
		over := mb > 0 && total > int64(mb)<<20
		if !expired && !over && (days != 0 || mb != 0) {
			break
		}
		if c.BeforePrune != nil {
			if err := c.BeforePrune(); err != nil {
				failures = append(failures, err)
				break
			}
		}
		if err := root.RemoveAll(run.path); err != nil {
			failures = append(failures, err)
			// The directory may be partially removed. Do not evict newer
			// data based on a stale byte count.
			break
		}
		stats.RemovedDirs++
		stats.FreedBytes += run.size
		total -= run.size
	}
	return stats, errors.Join(failures...)
}
