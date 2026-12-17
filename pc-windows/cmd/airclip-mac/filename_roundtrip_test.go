package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLANFilenameRoundTrip(t *testing.T) {
	left, right, out, in, l, r := pairedEngines(t)
	for _, tc := range []struct {
		name, body string
	}{
		{"a +b.txt", "sample"},
		{"a+b.txt", "sample"},
		{"space here.txt", ""},
		{"字面%20%2B 100%.txt", "原样保留百分号和中文"},
		{"中文+ 空格 100%.bin", strings.Repeat("\x00\xff#", 3<<20) + "tail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := qaFile(t, filepath.Join(t.TempDir(), tc.name), tc.body)
			want := sha256.Sum256([]byte(tc.body))
			for _, direction := range []struct {
				from           *engine
				peer           string
				sent, received events
			}{{left, r.DeviceID, out, in}, {right, l.DeviceID, in, out}} {
				direction.from.send(command{Op: "send", Target: direction.peer, Kind: "files", Paths: []string{path}})
				_, sent := direction.sent.completed(t, "send", 1)
				_, received := direction.received.completed(t, "receive", 1)
				direction.from.workers.Wait()
				for _, ev := range []event{sent[0], received[0]} {
					if ev["route"] != "lan" || ev["size"] != float64(len(tc.body)) {
						t.Fatalf("unexpected route or size: %v", ev)
					}
				}
				// Send the received copy back, including its on-disk name.
				path = received[0]["path"].(string)
				data, err := os.ReadFile(path)
				if err != nil || filepath.Base(path) != tc.name || len(data) != len(tc.body) || sha256.Sum256(data) != want {
					t.Fatalf("got %q, bytes=%d SHA256=%x err=%v", filepath.Base(path), len(data), sha256.Sum256(data), err)
				}
				t.Logf("LAN %q bytes=%d SHA256=%x", filepath.Base(path), len(data), want)
			}
		})
	}
}
