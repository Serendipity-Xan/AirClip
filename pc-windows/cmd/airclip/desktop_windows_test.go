package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"
)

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
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+t.TempDir(), "APPDATA="+t.TempDir())
	input, _ := cmd.StdinPipe()
	output, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer cmd.Wait()
	defer input.Close()
	dec, enc := json.NewDecoder(output), json.NewEncoder(input)
	defer cancel()
	pages := []string{"home", "live", "devices", "settings"}
	focus := 0
	for focus < len(pages) {
		var q command
		if err := dec.Decode(&q); err != nil {
			t.Fatal(err)
		}
		t.Log(q.Action)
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
