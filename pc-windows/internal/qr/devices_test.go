package qr

import (
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestRecordedKeys(t *testing.T) {
	f, c, d, e := ValidateKeys("Ctrl+Alt+S", "F8", "Alt+MouseLeft")
	if e != nil || f != "Ctrl+Alt+S" || c != "F8" || d != "Alt+MouseLeft" {
		t.Fatal(f, c, d, e)
	}
	for _, v := range [][3]string{{"F1", "F1", ""}, {"Alt+MouseLeft", "", ""}, {"", "", "Alt+S"}, {"", "", "Alt+MouseMiddle"}} {
		if _, _, _, err := ValidateKeys(v[0], v[1], v[2]); err == nil {
			t.Fatal(v)
		}
	}
}

func TestDevicePreferences(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	ui := NewWebUI(store, nil, "")
	const id = "android-12345678"
	ui.SetDevicesProvider(func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: id, Name: "phone", LANFound: true}}
	})
	post := func(form url.Values) string {
		r := httptest.NewRequest("POST", "/config", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		ui.handleConfig(w, r)
		return w.Body.String()
	}
	group := store.Get().Token
	body := post(url.Values{"default_target_id": {"absent-000000"}, "send_policy": {"1"}, "send_lan_only": {"on"}})
	if !strings.Contains(body, "…000000 · 暂未发现") || !strings.Contains(body, "…345678") || !strings.Contains(body, "局域网已发现") {
		t.Fatal("missing default or device presence not shown")
	}
	body = post(url.Values{"default_target_id": {id}, "hide_device": {id}})
	c := store.Get()
	if c.Token != group {
		t.Fatal("editing device preferences switched the group")
	}
	if !c.SendLANOnly || c.DefaultTargetID != "" || !c.Hidden(id) || !strings.Contains(body, "恢复显示 …345678") {
		t.Fatal("hidden default was not cleared")
	}
	c.HiddenDeviceIDs[0] = "changed"
	if !store.Get().Hidden(id) {
		t.Fatal("snapshot mutated store")
	}
	reloaded, err := config.LoadFromPath(store.Path(), "")
	if err != nil || !reloaded.Hidden(id) || !reloaded.SendLANOnly {
		t.Fatal("preferences not persisted")
	}
	post(url.Values{"restore_device": {id}, "send_policy": {"1"}})
	if store.Get().Hidden(id) || store.Get().SendLANOnly {
		t.Fatal("restore failed")
	}
}
