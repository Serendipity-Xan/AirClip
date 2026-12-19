package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const dev12NoticeFixture = `{"device_id":"fixture","device_name":"sample","token":"fixture",
	"hotkey_enabled":false,"quick_send_hotkey":"` + DefaultQuickSendHotkey + `","relay_max_threads":4,
	"taskbar_scope":"receive","taskbar_color":"#123ABC","disable_clipboard_write":true}`

func TestSendNoticeMigration(t *testing.T) {
	want := SendNoticePreferences{Enabled: true, Failure: true, Success: true, Sound: true}
	var zero Config
	if zero.SendNotices() != want {
		t.Fatal("missing section should select the defaults")
	}
	cfg, changed, err := unmarshalConfigWithDefaults([]byte(dev12NoticeFixture))
	if err != nil || !changed || cfg.WindowsSendNotices == nil || cfg.SendNotices() != want {
		t.Fatalf("legacy defaults: %+v changed=%v err=%v", cfg.SendNotices(), changed, err)
	}
	if cfg.SendLANOnly || cfg.HotkeyEnabled || cfg.TaskbarScope != "receive" || !cfg.DisableClipboardWrite {
		t.Fatal("migration altered unrelated settings")
	}
	partial := `{"windows_send_notices":{"enabled":false,"start":true,"sound":false}}`
	var loaded Config
	if err := json.Unmarshal([]byte(partial), &loaded); err != nil {
		t.Fatal(err)
	}
	want.Enabled, want.Start, want.Sound = false, true, false
	if loaded.SendNotices() != want {
		t.Fatal("partial defaults overwrote explicit settings")
	}
}

func noticeStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(dev12NoticeFixture), 0600); err != nil {
		t.Fatal(err)
	}
	store, created, err := OpenStore(path, "")
	if err != nil || created {
		t.Fatalf("upgrade: created=%v err=%v", created, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := unmarshalConfigWithDefaults(data); changed || err != nil {
		t.Fatalf("upgrade was not persisted: changed=%v err=%v", changed, err)
	}
	return store
}

func TestSendNoticeRoundTrip(t *testing.T) {
	store := noticeStore(t)
	for bits := range 32 {
		want := SendNoticePreferences{bits&1 != 0, bits&2 != 0, bits&4 != 0, bits&8 != 0, bits&16 != 0}
		value, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := ParseSendNoticeSettings(string(value))
		if !ok || p != want {
			t.Fatalf("form %d: %+v", bits, p)
		}
		if _, err := store.Update(func(c *Config) { c.SetSendNotices(p) }); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadFromPath(store.Path(), "")
		if err != nil || cfg.SendNotices() != want || cfg.TaskbarColor != "#123ABC" || !cfg.DisableClipboardWrite {
			t.Fatalf("reload %d: %+v err=%v", bits, cfg.SendNotices(), err)
		}
	}
}

func TestSendNoticeRollback(t *testing.T) {
	store := noticeStore(t)
	want := store.Get().SendNotices()
	store.Get().WindowsSendNotices.Enabled = false
	if store.Get().SendNotices() != want {
		t.Fatal("snapshot shares live settings")
	}
	store.OnChange(func(Config) { t.Error("failed save notified listeners") })
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	prev, err := store.Update(func(c *Config) { c.WindowsSendNotices.Sound = false })
	if err == nil || prev.SendNotices() != want || store.Get().SendNotices() != want {
		t.Fatal("failed write modified live settings")
	}
	if cfg, err := LoadFromPath(store.Path(), ""); err != nil || cfg.SendNotices() != want {
		t.Fatal("failed write modified saved settings")
	}
}

func TestSendNoticeInvalidSave(t *testing.T) {
	const prefix = `{"enabled":true,"start":false,"failure":false,"success":true`
	for _, value := range []string{"null", "[]", "{", prefix + `}`, prefix + `,"sound":null}`, prefix + `,"sound":1}`,
		prefix + `,"sound":true,"receive":false}`, prefix + `,"other":false}`} {
		if _, ok := ParseSendNoticeSettings(value); ok {
			t.Errorf("accepted invalid form: %s", value)
		}
	}
}
