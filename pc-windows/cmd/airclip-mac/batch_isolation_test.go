package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
)

// Extend the audit's A0/B1 and old-group cases through successful completion
// and verify the exact source of each item sent to the native writer.
func TestBatchIsolation(t *testing.T) {
	for _, tc := range []string{"peer", "switch", "switch-back", "same-group", "timeout", "replay"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, out := testEngine(t)
				agg := clipboardReceiver(t, a)
				defer agg.Close()
				c := a.store.Get()
				batch := transferID()
				give := func(peer, id string, index int) {
					t.Helper()
					m := protocol.TransferMeta{Kind: protocol.KindFile, Filename: "same.bin", BatchID: batch, BatchTotal: 2, BatchIndex: index, FromDeviceID: peer, FromDeviceName: "name-" + peer, TransferID: id}
					if n, err := agg.Ingest(m, strings.NewReader(id)); err != nil || n != int64(len(id)) {
						t.Fatalf("%s n=%d err=%v", id, n, err)
					}
				}
				pair := func(token string) {
					t.Helper()
					next := config.DefaultConfig()
					next.DeviceID = "win-demo"
					next.Token = token
					if err := a.configure(command{Op: "pair", URI: qr.BuildPairURI(next, "", "")}); err != nil {
						t.Fatal(err)
					}
					out.next(t, "paired")
					out.next(t, "devices")
					out.next(t, "status")
				}
				check := func(peer string, ids ...string) {
					t.Helper()
					ev := out.next(t, "publish")
					paths, transfers := ev["paths"].([]any), ev["ids"].([]any)
					if len(paths) != len(ids) || len(transfers) != len(ids) || !strings.Contains(ev["message"].(string), "name-"+peer) {
						t.Fatalf("unexpected publication: %v", ev)
					}
					for i, id := range ids {
						data, err := os.ReadFile(paths[i].(string))
						if err != nil || len(data) != len(id) || sha256.Sum256(data) != sha256.Sum256([]byte(id)) || transfers[i] != id {
							t.Fatalf("source mismatch: %s %s (%v)", peer, id, err)
						}
						t.Logf("peer=%s id=%s bytes=%d SHA256=%x", peer, id, len(data), sha256.Sum256(data))
					}
					if len(ids) == 1 {
						out.next(t, "error")
					} else {
						out.next(t, "status")
					}
				}
				quiet := func() {
					t.Helper()
					if len(out) != 0 {
						t.Fatalf("unexpected event: %v", <-out)
					}
				}
				count := 2
				give("A", "A0", 0)
				quiet()
				switch tc {
				case "peer":
					give("B", "B1", 1)
					quiet()
					give("A", "A1", 1)
					check("A", "A0", "A1")
					give("B", "B0", 0)
					check("B", "B0", "B1")
					count = 4
				case "switch", "switch-back":
					pair(config.GenerateToken())
					if tc == "switch-back" {
						pair(c.Token)
					}
					time.Sleep(16 * time.Second)
					quiet()
					give("A", "new-A1", 1)
					quiet()
					give("A", "new-A0", 0)
					check("A", "new-A0", "new-A1")
					count = 3
				case "same-group":
					pair(c.Token)
					give("A", "A1", 1)
					check("A", "A0", "A1")
				case "timeout":
					pair(c.Token)
					time.Sleep(16 * time.Second)
					check("A", "A0")
					give("A", "A0", 0)
					quiet()
					give("A", "late", 1)
					quiet()
					time.Sleep(16 * time.Second)
					check("A", "late")
					give("A", "late", 1)
				case "replay":
					give("A", "A0", 0)
					quiet()
					give("A", "A1", 1)
					check("A", "A0", "A1")
					give("A", "A1", 1)
				}
				time.Sleep(32 * time.Second)
				quiet()
				data, err := os.ReadFile(filepath.Join(c.ReceiveDir, "same.bin"))
				if err != nil || string(data) != "A0" {
					t.Fatalf("original changed: %q %v", data, err)
				}
				files, err := os.ReadDir(c.ReceiveDir)
				if err != nil || len(files) != count {
					t.Fatalf("got %d files, want %d, %v", len(files), count, err)
				}
			})
		})
	}
}
