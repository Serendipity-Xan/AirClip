package main

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/receiver"
)

func TestOccupiedPortPublishesActualEndpoint(t *testing.T) {
	a, ch := testEngine(t)
	busy, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	if _, err = a.store.Update(func(c *config.Config) { c.LANPort = port }); err != nil {
		t.Fatal(err)
	}
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, err := receiver.NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agg := a.newReceiver(cache)
	defer agg.Close()
	a.server, err = lan.StartServer(port, cert, a.store.Get, agg, a.store)
	if err != nil {
		t.Fatal(err)
	}
	defer a.server.Close(context.Background())
	a.state()
	state := ch.next(t, "state")
	actual := a.server.Port()
	if actual == port || actual == 0 || int(state["lanPort"].(float64)) != port || int(state["activePort"].(float64)) != actual {
		t.Fatal("wrong active or configured port")
	}
	raw, ready := a.pairURI(a.store.Get())
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("invalid pair URI")
	}
	if ready && !strings.HasSuffix(u.Query().Get("lan"), ":"+strconv.Itoa(actual)) {
		t.Fatal("QR advertised occupied port")
	}
}

func TestStorageLimitsValidateBeforeSaving(t *testing.T) {
	a, ch := testEngine(t)
	before := a.store.Get()
	cache, err := newStaging(filepath.Dir(a.store.Path()), before.ReceiveDir)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	for _, v := range [][3]int{{0, 2, 100}, {65536, 2, 100}, {80, 0, 100}, {80, 366, 100}, {80, 2, 63}, {80, 2, 102401}} {
		a.storage(command{Op: "limits", LANPort: v[0], CacheDays: v[1], CacheMB: v[2]}, cache)
		ch.next(t, "error")
		if c := a.store.Get(); c.LANPort != before.LANPort || c.CacheRetentionDays != before.CacheRetentionDays || c.CacheMaxMB != before.CacheMaxMB {
			t.Fatalf("partial write for %v", v)
		}
	}
	for _, v := range [][3]int{{1, 1, 64}, {65535, 365, 102400}} {
		a.storage(command{Op: "limits", LANPort: v[0], CacheDays: v[1], CacheMB: v[2]}, cache)
		if msg := ch.next(t, "status")["message"].(string); !strings.Contains(msg, "重启") {
			t.Fatal("missing restart notice")
		}
		reloaded, err := config.NewStore(a.store.Path(), "")
		if err != nil {
			t.Fatal(err)
		}
		if c := reloaded.Get(); c.LANPort != v[0] || c.CacheRetentionDays != v[1] || c.CacheMaxMB != v[2] || c.Token != before.Token || c.ReceiveDir != before.ReceiveDir {
			t.Fatalf("bad persisted limits for %v", v)
		}
	}
	saved := filepath.Join(before.ReceiveDir, "keep.txt")
	if err := os.WriteFile(saved, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	a.storage(command{Op: "clean", Dir: before.ReceiveDir}, cache)
	ch.next(t, "status")
	if b, err := os.ReadFile(saved); err != nil || string(b) != "ok" {
		t.Fatal("clean removed published file")
	}
}

func TestIndependentReceiveSettings(t *testing.T) {
	a, _ := testEngine(t)
	old := a.store.Get().ReceiveDir
	// An unplugged destination must not block or be recreated by a clipboard toggle.
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		var req command
		if err := json.Unmarshal([]byte(`{"op":"settings","auto":`+strconv.FormatBool(enabled)+`}`), &req); err != nil {
			t.Fatal(err)
		}
		if err := a.configure(req); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) || a.store.Get().ReceiveDir != old || a.store.Get().DisableClipboardWrite == enabled {
			t.Fatal("clipboard toggle changed the destination or was ignored")
		}
	}
	if err := a.configure(command{Op: "settings", Dir: t.TempDir()}); err != nil || a.store.Get().DisableClipboardWrite {
		t.Fatal("changing the destination overwrote the clipboard setting", err)
	}
}

func TestReceiveDirSafetyAndOfflineVolume(t *testing.T) {
	a, ch := testEngine(t)
	home := filepath.Dir(a.store.Path())
	missing := filepath.Join(t.TempDir(), "external", "inbox")
	cache, err := newStaging(home, missing)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("startup should not create a disconnected destination")
	}
	before := a.store.Get().ReceiveDir
	if err := a.configure(command{Op: "settings", Dir: cache.Root()}); err == nil || a.store.Get().ReceiveDir != before {
		t.Fatal("accepted private staging directory")
	}
	if err := checkReceiveDir(a.store.Path(), a.store.Path()); err == nil {
		t.Fatal("accepted a regular file")
	}
	if err := a.configure(command{Op: "settings", Dir: missing}); err != nil {
		t.Fatal(err)
	}
	ch.next(t, "status")
	if files, err := os.ReadDir(missing); err != nil || len(files) != 0 {
		t.Fatal("write probe leaked")
	}
	t.Run("alias", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(cache.Root(), alias); err != nil {
			t.Skip(err)
		}
		if err := checkReceiveDir(a.store.Path(), alias); err == nil {
			t.Fatal("accepted alias of staging")
		}
	})
}
