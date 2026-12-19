package main

import (
	"airclip/pc-windows/assets"
	"airclip/pc-windows/internal/version"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDesktopDocument(t *testing.T) {
	const key = "test-window-key"
	page := desktopDocument(key)
	for _, marker := range []string{"__ICON__", "__KEY__", "__VERSION__", "/*SHARED*/", "/*APP*/"} {
		if strings.Contains(page, marker) {
			t.Errorf("unresolved template marker %s", marker)
		}
	}
	if !strings.Contains(page, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(assets.IconPNG256)) {
		t.Error("desktop must use the original AirClip icon")
	}
	if !strings.Contains(page, desktopSharedCSS) || !strings.Contains(page, desktopSharedJS) {
		t.Error("shared desktop components missing")
	}
	if !strings.Contains(page, desktopSettings) || !strings.Contains(page, `const appVersion = "`+version.String()+`"`) {
		t.Error("desktop settings or release version missing")
	}
	if !strings.Contains(page, strings.NewReplacer("__KEY__", key, "__VERSION__", version.String()).Replace(desktopJS)) {
		t.Error("desktop bridge script missing or altered")
	}
}

// An opt-in smoke test runs the real WebView with an isolated local profile
// and a synthetic host. It never starts discovery or reads the user's settings.
func TestDesktopRenderer(t *testing.T) {
	exe := os.Getenv("AIRCLIP_RENDER_TEST")
	if exe == "" {
		t.Skip("set AIRCLIP_RENDER_TEST to a built desktop executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--desktop-ui")
	profile := t.TempDir()
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+profile, "APPDATA="+profile)
	// WebView2 helper processes may briefly retain the metrics file after
	// the host exits. Only retry cleanup of this test's own profile.
	t.Cleanup(func() {
		deadline := time.Now().Add(4 * time.Second)
		for {
			err := os.RemoveAll(profile)
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Error(err)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	input, _ := cmd.StdinPipe()
	output, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer cmd.Wait()
	defer input.Close()
	dec, enc := json.NewDecoder(output), json.NewEncoder(input)
	pages := []string{"home", "live", "devices", "settings"}
	focus := 0
	for focus < len(pages) {
		var q command
		if err := dec.Decode(&q); err != nil {
			t.Fatal(err)
		}
		t.Log(q.Action)
		if q.Action == "nativeWindow" {
			if q.Seq != 0 || q.Version == 0 {
				t.Fatal("invalid native window registration")
			}
			continue // one-way notification, never a WebView request
		}
		var v any
		switch q.Action {
		case "snapshot":
			v = objectMap{"name": "PC", "devices": []objectMap{{"name": "Phone", "id": "peer1", "available": true, "mask": 7}}, "page": pages[focus], "version": 0, "tasks": []objectMap{{"Batch": "test", "ID": "test:0", "Size": 100, "Bytes": 35, "State": "running", "Route": "lan", "Name": "example.jpg", "Peer": "Phone", "Speed": 1, "Total": 1}}}
		case "history":
			v = objectMap{"list": []any{}, "version": 0}
		case "visible":
			if q.Flag != (focus == 0) {
				t.Errorf("drop target visibility on %s: %v", pages[focus], q.Flag)
			}
			focus++
		}
		if e := enc.Encode(response{Seq: q.Seq, Data: v}); e != nil {
			t.Fatal(e)
		}
	}
}
