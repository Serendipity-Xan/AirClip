package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"golang.org/x/sys/windows"
)

// Isolated fixtures with fixed settings. The running tray uses store.Get.
func newWindowsStaging(home string, cfg config.Config) (*receiver.Staging, error) {
	return openWindowsStaging(home, func() config.Config { return cfg })
}

func ageCacheTree(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	if err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, when, when)
	}); err != nil {
		t.Fatal(err)
	}
}

func cacheFixture(t *testing.T, root string, age time.Duration, active bool) string {
	t.Helper()
	run, err := receiver.NewStaging(root)
	if err != nil {
		t.Fatal(err)
	}
	path, err := run.SaveBytes("batch", "sample.txt", []byte("sample"))
	if active {
		t.Cleanup(func() { run.Close() })
	} else if err := run.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	ageCacheTree(t, run.Root(), age)
	return path
}

func TestWindowsCacheManualOwnership(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	home := filepath.Dir(store.Path())
	root := filepath.Join(home, "staging")
	old := cacheFixture(t, root, 2*time.Hour, false)
	active := cacheFixture(t, root, 3*time.Hour, true)
	recent := cacheFixture(t, root, 30*time.Minute, false)
	legacy := filepath.Join(root, "run-123456")
	received := filepath.Join(home, "Received")
	for _, dir := range []string{legacy, received} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
		ageCacheTree(t, dir, 30*24*time.Hour)
	}
	v, err := handle(command{Action: "clean"})
	if err != nil {
		t.Fatal(err)
	}
	if stats := v.(receiver.CleanupStats); stats.RemovedDirs != 1 || stats.FreedBytes != 6 {
		t.Errorf("incorrect cleanup totals: %+v", stats)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("inactive session not removed")
	}
	for _, path := range []string{active, recent, filepath.Join(legacy, "sample.txt"), filepath.Join(received, "sample.txt")} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "sample" {
			t.Errorf("protected file changed: %s", path)
		}
	}
}

func TestWindowsCacheApplyAfterSave(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	root := filepath.Join(filepath.Dir(store.Path()), "staging")
	old := cacheFixture(t, root, 48*time.Hour, false)
	fresh := cacheFixture(t, root, 4*time.Hour, false)
	q := command{Action: "limits", Value: `{"lanPort":65535,"cacheDays":1,"cacheMB":64,"relayThreads":6}`}
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(q); err == nil {
		t.Fatal("failed save not reported")
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("failed save evicted cache")
	}
	if err := os.Remove(store.Path() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(q); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("saving retention did not evict expired run")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("saving limits acted like a manual cleanup")
	}
}

func TestWindowsCacheCapacity(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	root := filepath.Join(filepath.Dir(store.Path()), "staging")
	old := cacheFixture(t, root, 6*time.Hour, false)
	newer := cacheFixture(t, root, 3*time.Hour, false)
	if err := os.Truncate(newer, 64<<20); err != nil {
		t.Fatal(err)
	}
	ageCacheTree(t, filepath.Dir(filepath.Dir(newer)), 3*time.Hour)
	q := command{Action: "limits", Value: `{"lanPort":1,"cacheDays":365,"cacheMB":64,"relayThreads":6}`}
	if _, err := handle(q); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("over capacity but oldest run survived")
	}
	if info, err := os.Stat(newer); err != nil || info.Size() != 64<<20 {
		t.Fatal("exactly-at-capacity run was not retained")
	}
}

type storageClipboard struct {
	clipboard.Writer
	paths []string
}

func (c *storageClipboard) WriteFiles(paths []string) error {
	c.paths = paths
	return nil
}

func TestWindowsCacheRetargetedInbox(t *testing.T) {
	home := t.TempDir()
	store, err := config.NewStore(filepath.Join(home, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	cache, err := openWindowsStaging(home, store.Get)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	handle := desktopHandler(t.Context(), &desktop{cache: cache}, store, home, cache.Root(), &journal{},
		nil, nil, nil, nil, nil, nil, nil, nil, nil)
	inbox := filepath.Join(home, "inbox")
	if _, err := handle(command{Action: "settings", State: "local", Address: inbox}); err != nil {
		t.Fatal(err)
	}
	old := cacheFixture(t, filepath.Join(home, "staging"), 2*time.Hour, false)
	run := filepath.Dir(filepath.Dir(old))
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	mk := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "inbox", filepath.Join("staging", filepath.Base(run)))
	mk.Dir = home
	if err := mk.Run(); err != nil {
		t.Skipf("directory junction unavailable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inbox, ".airclip-staging-v1")); err != nil {
		t.Fatal(err)
	}
	clip := &storageClipboard{}
	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		Cache: cache.CacheManager, GetConfig: store.Get,
		Clipboard: clip, EchoGuard: clipboard.NewEchoGuard(0),
	})
	defer agg.Close()
	meta := protocol.TransferMeta{Kind: protocol.KindFile, BatchID: "test", Filename: "receipt.bin"}
	ingest := func() error {
		_, err := agg.Ingest(meta, strings.NewReader("synthetic"))
		return err
	}
	if err := ingest(); err == nil || len(clip.paths) != 0 {
		t.Errorf("published through junction: err=%v paths=%v", err, clip.paths)
	}
	receipt := filepath.Join(run, meta.Filename)
	if data, err := os.ReadFile(receipt); !os.IsNotExist(err) {
		t.Errorf("receipt in expired run: %q, %v", data, err)
	}
	// Simulate a file already delivered by a previous version.
	if err := os.WriteFile(filepath.Join(run, "keep.txt"), []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(48 * time.Hour)
	if stats, err := cache.PruneStaging(1, 64, later); err == nil || stats.RemovedDirs != 0 {
		t.Errorf("unsafe retention prune: %+v, %v", stats, err)
	}
	ageCacheTree(t, run, 48*time.Hour)
	if _, err := handle(command{Action: "clean"}); err == nil {
		t.Error("manual cleanup accepted unsafe inbox")
	}
	if b, err := os.ReadFile(filepath.Join(run, "keep.txt")); err != nil || string(b) != "saved" {
		t.Errorf("saved receipt lost: %v", err)
	}
	if err := os.Remove(inbox); err != nil {
		t.Fatal(err)
	}
	// Repointing to a safe directory must allow a retry of the same batch.
	safe := filepath.Join(home, "safe")
	if err := os.Mkdir(safe, 0700); err != nil {
		t.Fatal(err)
	}
	mk = exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "inbox", "safe")
	mk.Dir = home
	if err := mk.Run(); err != nil {
		t.Fatal(err)
	}
	if err := ingest(); err != nil {
		t.Fatal(err)
	}
	// TEMP itself may use an 8.3 alias or a junction. Resolve the known
	// destination independently, keeping the published path untouched so
	// returning a retargetable inbox path still fails this assertion.
	resolvedSafe, err := finalWindowsPath(safe)
	if err != nil {
		t.Fatal(err)
	}
	if len(resolvedSafe) < windows.MAX_PATH && !strings.HasPrefix(safe, `\\?\`) {
		if unc, ok := strings.CutPrefix(resolvedSafe, `\\?\UNC\`); ok {
			resolvedSafe = `\\` + unc
		} else {
			resolvedSafe = strings.TrimPrefix(resolvedSafe, `\\?\`)
		}
	}
	want := filepath.Join(resolvedSafe, meta.Filename)
	if len(clip.paths) != 1 || !strings.EqualFold(clip.paths[0], want) {
		t.Fatalf("did not publish the resolved path: got %v, want %q", clip.paths, want)
	}
	if b, err := os.ReadFile(filepath.Join(safe, meta.Filename)); err != nil || string(b) != "synthetic" {
		t.Fatalf("retry after repairing inbox: %q %v", b, err)
	}
}

func TestWindowsCacheDestination(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	home := filepath.Dir(store.Path())
	missing := filepath.Join(home, "staging-photos", "inbox")
	cache, err := newWindowsStaging(home, config.Config{ReceiveDir: missing})
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("startup created an absent destination")
	}
	if unsafe, err := newWindowsStaging(home, config.Config{ReceiveDir: cache.Root()}); err == nil {
		unsafe.Close()
		t.Fatal("startup accepted staging as a receive location")
	}
	if _, err := handle(command{Action: "settings", State: "local", Address: missing}); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(missing); err != nil || len(files) != 0 {
		t.Fatal("save did not create a clean destination")
	}
	reject := func(t *testing.T, path string) {
		t.Helper()
		if _, err := handle(command{Action: "settings", State: "local", Address: path}); err == nil || store.Get().ReceiveDir != missing {
			t.Fatal("accepted or saved unsafe directory")
		}
	}
	reject(t, store.Path())
	reject(t, filepath.Join(home, "STAGING", "child"))
	reject(t, filepath.Join(home, "staging.", "child"))
	t.Run("junction", func(t *testing.T) {
		// Only generated, relative arguments go through cmd. Both the
		// junction and its target live inside the isolated test home.
		mk := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "inbox-link", filepath.Join("staging", filepath.Base(cache.Root())))
		mk.Dir = home
		if err := mk.Run(); err != nil {
			t.Skipf("directory junction unavailable: %v", err)
		}
		alias := filepath.Join(home, "inbox-link")
		if _, err := os.Stat(filepath.Join(alias, ".airclip-staging-v1")); err != nil {
			t.Fatal("junction not connected to test run", err)
		}
		reject(t, filepath.Join(alias, "child"))
		if _, err := os.Stat(filepath.Join(cache.Root(), "child")); !os.IsNotExist(err) {
			t.Fatal("created a child through the junction")
		}
	})
	t.Run("alias", func(t *testing.T) {
		alias := filepath.Join(home, "alias")
		if err := os.Symlink(cache.Root(), alias); err != nil {
			t.Skip(err)
		}
		reject(t, filepath.Join(alias, "child"))
		if _, err := os.Stat(filepath.Join(cache.Root(), "child")); !os.IsNotExist(err) {
			t.Fatal("created a child through the alias")
		}
	})
}
