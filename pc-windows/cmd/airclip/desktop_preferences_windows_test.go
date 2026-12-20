package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/sender"
)

func newDesktopTestHost(t *testing.T) (*config.Store, func(command) (any, error)) {
	t.Helper()
	root := t.TempDir()
	store, err := config.NewStore(filepath.Join(root, "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pair := func() string { return qr.BuildPairURI(store.Network(), "192.168.0.10:18443", "fp") }
	cache, err := newWindowsStaging(root, store.Get())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cache.Close() })
	handler := desktopHandler(ctx, &desktop{cache: cache}, store, root, cache.Root(), &journal{},
		func() []protocol.DeviceInfo { return nil }, nil, nil, nil, pair, nil, func() bool { return true }, sender.New(store.Network), nil)
	return store, handler
}

func TestDesktopPreferencesPersist(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	token := store.Get().Token
	dir := filepath.Join(filepath.Dir(store.Path()), "staging-photos")
	for _, q := range []command{
		{Action: "settings", Value: "https://example.invalid/", Address: dir, Alias: "PC", Flag: true, Token: " "},
		{Action: "keys", Value: "alt+ctrl+s", Alias: "f8", Address: "Alt+MouseRight", Flag: true},
		{Action: "toggle", ID: "dragEnabled", Flag: false},
		{Action: "toggle", ID: "atomic", Flag: false},
		{Action: "toggle", ID: "bitmap", Flag: false},
		{Action: "toggle", ID: "lanOnly", Flag: true},
		{Action: "limits", Value: `{"lanPort":25565,"cacheDays":23,"cacheMB":100,"relayThreads":9}`},
		{Action: "appearance", Value: "dark"},
	} {
		if _, err := handle(q); err != nil {
			t.Fatalf("%s: %v", q.Action, err)
		}
	}
	cfg, err := config.LoadFromPath(store.Path(), "")
	if err != nil || cfg.Token != token || cfg.ReceiveDir != dir || !cfg.Disconnect || cfg.ServerURL != "https://example.invalid" || cfg.DeviceName != "PC" || cfg.Theme != "dark" {
		t.Fatal("base settings did not round-trip", err)
	}
	if !cfg.SendLANOnly || cfg.HotkeyEnabled || cfg.FilesKey != "Ctrl+Alt+S" || cfg.ClipboardKey != "F8" || cfg.QuickSendHotkey != "Alt+MouseRight" || cfg.BatchMode != config.BatchModeImmediate || cfg.SingleImageMode != config.SingleImageFile {
		t.Fatal("shortcuts or toggles changed unexpectedly")
	}
	if cfg.LANPort != 25565 || cfg.CacheRetentionDays != 23 || cfg.CacheMaxMB != 100 || cfg.RelayMaxThreads != 9 {
		t.Fatal("limits did not round-trip")
	}
	v, err := handle(command{Action: "snapshot"})
	b, _ := json.Marshal(v)
	if err != nil || strings.Contains(string(b), token) || v.(objectMap)["online"] != false || v.(objectMap)["theme"] != "dark" {
		t.Fatal("invalid snapshot or secret leaked", err)
	}
	uri, err := handle(command{Action: "pairURI"})
	if err != nil || !strings.Contains(uri.(string), "token="+token) || strings.Contains(uri.(string), "example.invalid") {
		t.Fatal("pairing URI ignored disconnected mode", err)
	}
	png, err := handle(command{Action: "pair"})
	if err != nil || !strings.HasPrefix(png.(string), base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n"))) {
		t.Fatal("invalid embedded QR image", err)
	}
}

func TestDesktopAppearance(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	check := func(theme, accent string) {
		t.Helper()
		v, err := handle(command{Action: "snapshot"})
		if err != nil || v.(objectMap)["theme"] != theme || v.(objectMap)["accent"] != accent {
			t.Fatalf("expected snapshot theme=%q accent=%q: %v", theme, accent, err)
		}
		cfg, err := config.LoadFromPath(store.Path(), "")
		if err != nil || cfg.Theme != theme || cfg.Accent != accent {
			t.Fatalf("reloaded theme=%q accent=%q: %v", cfg.Theme, cfg.Accent, err)
		}
	}
	check(store.Get().Theme, "indigo")
	for _, accent := range []string{"violet", "teal", "green", "rose", "indigo", "amber"} {
		if _, err := handle(command{Action: "appearance", Value: "system", State: accent}); err != nil {
			t.Fatal(err)
		}
		check("system", accent)
	}
	if _, err := handle(command{Action: "appearance", Value: "light"}); err != nil {
		t.Fatal(err)
	}
	check("light", "amber")

	// Block the temporary file to simulate a failed save without changing the original.
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(command{Action: "appearance", Value: "dark", State: "teal"}); err == nil {
		t.Fatal("save failure not reported")
	}
	check("light", "amber")
}

func TestDesktopToggleDisconnect(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	before, err := store.Update(func(c *config.Config) { c.ServerURL = "https://example.invalid" })
	if err != nil {
		t.Fatal(err)
	}
	for _, disconnect := range []bool{true, false} {
		if _, err := handle(command{Action: "toggle", ID: "disconnect", Flag: disconnect}); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadFromPath(store.Path(), "")
		if err != nil || cfg.Disconnect != disconnect || cfg.ServerURL != before.ServerURL || cfg.Token != before.Token {
			t.Fatal("disconnect changed saved connection settings", err)
		}
		v, err := handle(command{Action: "snapshot"})
		if err != nil || v.(objectMap)["disconnect"] != disconnect || v.(objectMap)["online"] != !disconnect {
			t.Fatal("disconnect not reflected in snapshot", err)
		}
	}
}

func TestDesktopIndependentPanels(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	initial := store.Get()
	if _, err := handle(command{Action: "settings", State: "network", Value: "https://example.invalid", Address: "unavailable", Alias: "ignored", Flag: true}); err != nil {
		t.Fatal(err)
	}
	if c := store.Get(); c.DeviceName != initial.DeviceName || c.ReceiveDir != initial.ReceiveDir {
		t.Fatal("network settings modified local preferences")
	}
	if _, err := handle(command{Action: "settings", State: "local", Address: t.TempDir(), Value: "invalid", Token: "ignored"}); err != nil {
		t.Fatal(err)
	}
	if c := store.Get(); c.ServerURL != "https://example.invalid" || c.Token != initial.Token || !c.Disconnect {
		t.Fatal("local settings modified network preferences")
	}
}

func TestDesktopDev22SeparateSettings(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	before := store.Get()
	dir := t.TempDir()
	for _, q := range []command{
		{Action: "settings", State: "directory", Address: dir, Token: "ignore", Alias: "ignore"},
		{Action: "settings", State: "rename", Alias: "Work PC", Address: "ignore", Token: "ignore"},
		{Action: "port", Mask: 22122},
		{Action: "threads", Mask: 11},
		{Action: "limits", State: "storage", Value: `{"cacheDays":30,"cacheMB":199,"lanPort":2,"relayThreads":1}`},
		{Action: "appearance", Value: "light"},
		{Action: "appearance", State: "rose"},
		{Action: "toggle", ID: "disconnect", Flag: true},
		{Action: "settings", State: "connection", Value: "https://example.invalid/", Address: before.ServerURL},
	} {
		if _, err := handle(q); err != nil {
			t.Fatalf("%s %s: %v", q.Action, q.State, err)
		}
	}
	cfg, err := config.LoadFromPath(store.Path(), "")
	if err != nil || cfg.DeviceName != "Work PC" || cfg.ReceiveDir != dir || cfg.ServerURL != "https://example.invalid" || cfg.Token != before.Token || !cfg.Disconnect || cfg.Theme != "light" || cfg.Accent != "rose" {
		t.Fatal("saved a stale or unrelated panel", err)
	}
	if cfg.LANPort != 22122 || cfg.RelayMaxThreads != 11 || cfg.CacheRetentionDays != 30 || cfg.CacheMaxMB != 199 {
		t.Fatal("storage changed network limits")
	}
	current := store.Get()
	for _, q := range []command{
		{Action: "port", Mask: 0}, {Action: "port", Mask: 65536},
		{Action: "threads", Mask: 0}, {Action: "threads", Mask: 13},
		{Action: "limits", State: "storage", Value: `{"cacheDays":366,"cacheMB":64}`},
		{Action: "settings", State: "rename", Alias: " "},
		{Action: "settings", State: "directory", Address: "relative"},
		{Action: "settings", State: "connection", Address: before.ServerURL, Token: "stale"},
		{Action: "settings", State: "connection", Address: cfg.ServerURL, Version: 42, Token: "stale"},
		{Action: "token", State: "connection", Address: cfg.ServerURL, Version: 42},
	} {
		if value, err := handle(q); err == nil || value != nil || !reflect.DeepEqual(current, store.Get()) {
			t.Fatalf("accepted invalid %s %s or changed unrelated preference", q.Action, q.State)
		}
	}
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(command{Action: "limits", State: "storage", Value: `{"cacheDays":1,"cacheMB":64}`}); err == nil || !reflect.DeepEqual(current, store.Get()) {
		t.Fatal("failed storage save altered the active policy")
	}
}

func TestDesktopRejectsInvalidPreferences(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	before := store.Get()
	for _, q := range []command{
		{Action: "keys", Value: "Ctrl+S", Alias: "CTRL+s"},
		{Action: "keys", Address: "Ctrl+S", Flag: true},
		{Action: "keys", Flag: true},
		{Action: "limits", Value: `{"lanPort":0,"cacheDays":23,"cacheMB":100,"relayThreads":9}`},
		{Action: "limits", Value: `{"lanPort":80,"cacheDays":-1,"cacheMB":100,"relayThreads":9}`},
		{Action: "limits", Value: `{"lanPort":80,"cacheDays":1,"cacheMB":1,"relayThreads":9}`},
		{Action: "limits", Value: `{"lanPort":80,"cacheDays":1,"cacheMB":100,"relayThreads":100}`},
		{Action: "appearance", Value: "unknown", State: "rose"},
		{Action: "appearance", Value: "dark", State: "unknown"},
		{Action: "hide", ID: before.DeviceID, Flag: true},
		{Action: "settings", Address: filepath.Join(filepath.Dir(store.Path()), "STAGING", "files")},
		{Action: "settings", Address: filepath.Dir(store.Path()), Value: "ftp://example.invalid"},
	} {
		if _, err := handle(q); err == nil || !reflect.DeepEqual(before, store.Get()) {
			t.Fatalf("invalid %s accepted or partially applied", q.Action)
		}
	}
	if saved, err := config.LoadFromPath(store.Path(), ""); err != nil || !reflect.DeepEqual(before, saved) {
		t.Fatal("invalid preference changed saved configuration", err)
	}
}

func TestDesktopHiddenOfflineAndRouteConflict(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	const id = "phone-1"
	_, err := store.Update(func(c *config.Config) {
		c.DefaultTargetID = id
		c.Routes = map[string]config.Route{id: {Mask: 4, Source: id, Conflict: 3}}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []bool{true, true, false} {
		if _, err := handle(command{Action: "hide", ID: id, Flag: flag, PeerVersion: store.Get().WindowsPeerVersion(id)}); err != nil {
			t.Fatal(err)
		}
		v, err := handle(command{Action: "snapshot"})
		if err != nil {
			t.Fatal(err)
		}
		rows := v.(objectMap)["devices"].([]objectMap)
		if len(rows) != 1 || rows[0]["hidden"] != flag || rows[0]["source"] != id || rows[0]["conflict"] != 3 || rows[0]["mask"] != 4 || store.Get().DefaultTargetID != "" {
			t.Fatal("offline route preference lost", rows)
		}
	}
	edit := command{Action: "device", State: "sync", ID: id, PeerVersion: store.Get().WindowsPeerVersion(id), Value: desktopRouteRevision(store.Get(), id)}
	for _, mask := range []int{0, 2, 3, 4, 5, 6, 7, 8} {
		edit.Mask = mask
		if _, err = handle(edit); err == nil || store.Get().Routes[id].Conflict != 3 {
			t.Fatalf("accepted mask %d without server", mask)
		}
	}
	edit.Mask, edit.Alias, edit.Flag, edit.Address = config.Local, " phone ", true, "10.0.0.1:1234"
	if _, err = handle(edit); err != nil {
		t.Fatal(err)
	}
	c := store.Get()
	r := c.Routes[id]
	if r.Source != c.DeviceID || r.Conflict != 0 || r.Effective() != config.Local || r.Address != "10.0.0.1:1234" || c.Aliases[id] != "phone" || !c.Pinned[id] {
		t.Fatal("resolution was not persisted", r)
	}
}

func TestDesktopRelaySettingsAndRevoke(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	var requests, revoked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/server/config":
			fmt.Fprint(w, `{"max_offline_mb":100,"offline_ttl_seconds":86400}`)
		case "PUT /api/v1/server/config":
			var v protocol.ServerConfigUpdateRequest
			if json.NewDecoder(r.Body).Decode(&v) != nil || v.MaxOfflineMB != 50 || v.OfflineTTLSeconds != 7200 {
				t.Error("invalid server config payload")
			}
			fmt.Fprint(w, `{"max_offline_mb":50,"offline_ttl_seconds":7200}`)
		case "GET /api/v1/relay/outgoing":
			if revoked.Load() == 0 {
				fmt.Fprint(w, `{"items":[{"transfer_id":"a1","filename":"a.txt","expires_at":4102444800},{"transfer_id":"busy","filename":"b.txt","in_flight":true}]}`)
			} else {
				fmt.Fprint(w, `{"items":[]}`)
			}
		case "DELETE /api/v1/relay/outgoing/a1":
			revoked.Add(1)
			fmt.Fprint(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if _, err := store.Update(func(c *config.Config) { c.ServerURL = srv.URL }); err != nil {
		t.Fatal(err)
	}
	for _, q := range []command{{Action: "vps", State: "bound", ID: srv.URL, Version: 12, Value: "50", Address: "2"}, {Action: "vps", State: "bound", ID: "https://example.invalid"}, {Action: "vps", Value: "49", Address: "1"}, {Action: "vps", Value: "50", Address: "9999999999"}, {Action: "revoke"}} {
		if _, err := handle(q); err == nil || requests.Load() != 0 {
			t.Fatal("invalid server request sent")
		}
	}
	for _, tc := range []struct {
		q    command
		want any
	}{
		{command{Action: "vps"}, objectMap{"mb": int64(100), "hours": float64(24)}},
		{command{Action: "vps", State: "bound", ID: srv.URL, Value: "50", Address: "2"}, objectMap{"mb": int64(50), "hours": float64(2)}},
		{command{Action: "pending", Value: "a1"}, []objectMap{{"id": "a1", "name": "a.txt", "expires": int64(4102444800), "inFlight": false}, {"id": "busy", "name": "b.txt", "expires": int64(0), "inFlight": true}}},
	} {
		if got, err := handle(tc.q); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s got %v, %v", tc.q.Action, got, err)
		}
	}
	for _, id := range []string{"busy", "notlisted"} {
		if _, err := handle(command{Action: "revoke", Value: id}); err == nil || requests.Load() != 3 {
			t.Fatal("unavailable item accepted")
		}
	}
	if _, err := handle(command{Action: "revoke", Value: "a1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(command{Action: "revoke", Value: "a1"}); err == nil {
		t.Fatal("duplicate revoke accepted")
	}
	if revoked.Load() != 1 || requests.Load() != 5 {
		t.Fatal("expected exactly one revoke and one list refresh")
	}
	if _, err := store.Update(func(c *config.Config) { c.Disconnect = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(command{Action: "pending"}); err == nil || requests.Load() != 5 {
		t.Fatal("disconnected client sent a request")
	}
}
