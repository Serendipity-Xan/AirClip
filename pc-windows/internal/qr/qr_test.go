package qr

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestBuildPairURIAndEncodePNG(t *testing.T) {
	cfg := config.Config{
		DeviceID:   "win-a1b2c3d4",
		DeviceName: "My PC",
		ServerURL:  "https://clip.example.com/airclip/",
		Token:      "tok_12345",
	}
	uri := BuildPairURI(cfg, "192.168.1.105:18443", "deadbeef")
	if !strings.HasPrefix(uri, "airclip://pair?") {
		t.Fatalf("unexpected URI prefix: %q", uri)
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse URI failed: %v", err)
	}
	q := parsed.Query()
	if q.Get("url") != "https://clip.example.com/airclip" ||
		q.Get("token") != "tok_12345" ||
		q.Get("target_id") != "win-a1b2c3d4" ||
		q.Get("target_name") != "My PC" ||
		q.Get("lan") != "192.168.1.105:18443" ||
		q.Get("fp") != "deadbeef" {
		t.Fatalf("unexpected query params: %v", q)
	}

	pngBytes, err := EncodePNG(uri, 256)
	if err != nil {
		t.Fatalf("EncodePNG failed: %v", err)
	}
	if !bytes.HasPrefix(pngBytes, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("expected valid PNG signature")
	}
}

func TestWebUISecretProtection(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	ui := NewWebUI(store, func() []string { return []string{"192.168.1.2:18443"} }, "0123456789abcdef")
	defer ui.Close(context.Background())

	pairURL, err := ui.PairURL()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(pairURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authorized pair URL, got %d", resp.StatusCode)
	}

	// Missing secret must return 403.
	u, _ := url.Parse(pairURL)
	u.RawQuery = ""
	resp2, err := http.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without secret, got %d", resp2.StatusCode)
	}

	// Config GET & POST with v1.1 fields
	cfgURL, err := ui.ConfigURL()
	if err != nil {
		t.Fatal(err)
	}
	getResp, err := http.Get(cfgURL)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for GET config, got %d", getResp.StatusCode)
	}

	form := url.Values{
		"server_url":         {"https://clip.example.com/airclip"},
		"token":              {"secret-token-12345678901234567890123456"},
		"device_name":        {"My-Desktop"},
		"default_target_id":  {"and-11223344"},
		"hotkey_enabled":     {"on"},
		"hk_ctrl":            {"on"},
		"hk_alt":             {"on"},
		"hk_trigger":         {"MouseRight"},
		"batch_mode":         {"atomic"},
		"single_image_mode":  {"bitmap"},
		"lan_port":           {"18443"},
		"cache_retention_days": {"7"},
		"cache_max_mb":       {"2048"},
	}
	postResp, err := http.PostForm(cfgURL, form)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for POST config, got %d", postResp.StatusCode)
	}
	saved := store.Get()
	if saved.DefaultTargetID != "and-11223344" || !saved.HotkeyEnabled || saved.QuickSendHotkey != "Ctrl+Alt+MouseRight" {
		t.Fatalf("unexpected saved v1.3 fields: %+v", saved)
	}

	// Favicon endpoints should serve embedded ICO & PNG icons cleanly.
	baseURL, _ := url.Parse(pairURL)
	baseURL.Path = "/favicon.ico"
	baseURL.RawQuery = ""
	favResp, err := http.Get(baseURL.String())
	if err != nil {
		t.Fatal(err)
	}
	favBody, _ := io.ReadAll(favResp.Body)
	favResp.Body.Close()
	if favResp.StatusCode != http.StatusOK || !bytes.HasPrefix(favBody, []byte{0x00, 0x00, 0x01, 0x00}) {
		t.Fatalf("unexpected /favicon.ico response: status=%d len=%d", favResp.StatusCode, len(favBody))
	}

	baseURL.Path = "/favicon.png"
	pngResp, err := http.Get(baseURL.String())
	if err != nil {
		t.Fatal(err)
	}
	pngBody, _ := io.ReadAll(pngResp.Body)
	pngResp.Body.Close()
	if pngResp.StatusCode != http.StatusOK || !bytes.HasPrefix(pngBody, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("unexpected /favicon.png response: status=%d len=%d", pngResp.StatusCode, len(pngBody))
	}
}
