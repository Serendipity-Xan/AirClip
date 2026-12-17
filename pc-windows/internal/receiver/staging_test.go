package receiver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
)

func closedRun(t *testing.T, root string, when time.Time, size int) string {
	t.Helper()
	run, err := NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.SaveBytes("batch", "payload", make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err := run.Close(); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(run.Root(), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, when, when)
	}); err != nil {
		t.Fatal(err)
	}
	return run.Root()
}

func TestPruneStagingKeepsLiveAndUnownedData(t *testing.T) {
	root := t.TempDir()
	current, err := NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	live, err := NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	partial, err := live.SaveBytes("batch", "in-progress", []byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(root, "run-legacy")
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(48 * time.Hour)
	old := closedRun(t, root, now.Add(-3*time.Hour), 23)
	recent := closedRun(t, root, now.Add(-30*time.Minute), 17)
	stats, err := current.PruneStaging(0, 0, now)
	if err != nil || stats.RemovedDirs != 1 || stats.FreedBytes != 23 {
		t.Fatalf("prune = %+v, %v", stats, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old run survived")
	}
	for _, path := range []string{current.Root(), partial, legacy, recent} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPruneStagingReportsInaccessibleMarker(t *testing.T) {
	root := t.TempDir()
	current, err := NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	now := time.Now().Add(48 * time.Hour)
	blocked := closedRun(t, root, time.Now(), 31)
	cleanable := closedRun(t, root, time.Now(), 17)
	marker := filepath.Join(blocked, runMarker)
	if err := os.Chmod(marker, 0400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(marker, 0600)
	if f, err := os.OpenFile(marker, os.O_RDWR, 0); err == nil {
		f.Close()
		t.Skip("test account can write read-only files")
	}
	stats, err := current.PruneStaging(0, 0, now)
	if !errors.Is(err, os.ErrPermission) || stats.RemovedDirs != 1 || stats.FreedBytes != 17 {
		t.Fatalf("expected partial success and permission error, got %+v %v", stats, err)
	}
	if _, err := os.Stat(cleanable); !os.IsNotExist(err) {
		t.Fatalf("eligible run still present: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(blocked, "batch", "payload")); err != nil || len(body) != 31 {
		t.Fatalf("inaccessible run modified: %v", err)
	}
}

func TestInactiveRunReportsStatFailure(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if inactive, err := inactiveRun(root, "run-unavailable"); inactive || err == nil {
		t.Fatal("unavailable staging root was silently ignored")
	}
}

func TestStagingRetentionAndOldestFirst(t *testing.T) {
	root := t.TempDir()
	current, err := NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	now := time.Now()
	closedRun(t, root, now.Add(-8*24*time.Hour), 1)
	closedRun(t, root, now.Add(-4*time.Hour), 700000)
	newest := closedRun(t, root, now.Add(-2*time.Hour), 600000)
	stats, err := current.PruneStaging(7, 1, now)
	if err != nil || stats.RemovedDirs != 2 || stats.FreedBytes != 700001 {
		t.Fatalf("wrong eviction order %+v %v", stats, err)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Fatal(err)
	}
	older := closedRun(t, root, now.Add(-8*24*time.Hour), 10)
	called := make(chan struct{}, 1)
	dir := t.TempDir()
	agg := NewAggregator(AggregatorOptions{Cache: current.CacheManager, GetConfig: func() config.Config {
		called <- struct{}{}
		return config.Config{ReceiveDir: dir, CacheRetentionDays: 7, CacheMaxMB: 64}
	}})
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("startup cleanup was not scheduled")
	}
	agg.Close()
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Fatal("explicit destination disabled cleanup of expired sessions")
	}
}
