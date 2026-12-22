package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDropUnreadableRoot(t *testing.T) {
	for _, kind := range []string{"file", "folder"} {
		t.Run(kind, func(t *testing.T) {
			q := qaSetup(t)
			base := t.TempDir()
			first := qaFile(t, filepath.Join(base, "first"), "readable")
			blocked := filepath.Join(base, "blocked")
			if kind == "folder" {
				if err := os.Mkdir(blocked, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				qaFile(t, blocked, "private")
			}
			if err := os.Chmod(blocked, 0); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(blocked, 0700)
			if f, err := os.Open(blocked); err == nil {
				f.Close()
				t.Skip("permission checks unavailable for this account")
			} else if !os.IsPermission(err) {
				t.Fatal(err)
			}
			q.drop(first, blocked)
			q.a.workers.Wait()
			if q.a.waiting != nil || q.a.sending {
				t.Fatal("unreadable selection entered wait")
			}
			for range 2 {
				if q.out.next(t, "transfer")["phase"] != "failed" {
					t.Fatal("partial acceptance")
				}
			}
			if !strings.Contains(q.out.next(t, "error")["message"].(string), "读取") {
				t.Fatal("missing read error")
			}
			q.online()
			if phases := q.phases(); len(q.bodies) != 0 || len(phases) != 0 {
				t.Fatal("readable prefix was sent")
			}
		})
	}
}
