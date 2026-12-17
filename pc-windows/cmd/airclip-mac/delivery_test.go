package main

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Replay both slots over HTTPS. A successful retry confirms the original
// receipt, but must not manufacture an empty history row or a second copy.
func TestLANBatchPublicationAndReplay(t *testing.T) {
	for _, mode := range []string{"normal", "disable", "enable"} {
		t.Run(mode, func(t *testing.T) {
			a, out := testEngine(t)
			self, client := listen(t, a)
			out.next(t, "state")
			cfg := a.store.Get()
			batch := transferID()
			toggle := func(disabled bool) {
				t.Helper()
				if _, err := a.store.Update(func(c *config.Config) { c.DisableClipboardWrite = disabled }); err != nil {
					t.Fatal(err)
				}
			}
			toggle(mode == "enable")
			var ids []string
			for step, index := range []int{0, 0, 1, 1} {
				if step == 2 {
					toggle(mode == "disable")
				}
				data := "lane-" + strconv.Itoa(index)
				req, err := http.NewRequestWithContext(t.Context(), "POST", "https://"+self.LANAddrs[0]+"/api/v1/lan/push", strings.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				for k, v := range map[string]string{"Authorization": "Bearer " + cfg.Token, protocol.HeaderFromID: "and-test", protocol.HeaderToID: cfg.DeviceID, protocol.HeaderBatchID: batch, protocol.HeaderBatchIndex: strconv.Itoa(index), protocol.HeaderBatchTotal: "2", protocol.HeaderKind: protocol.KindFile, protocol.HeaderSize: strconv.Itoa(len(data)), protocol.HeaderFilename: data + ".bin"} {
					req.Header.Set(k, v)
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				var receipt protocol.LANPushResponse
				err = json.NewDecoder(res.Body).Decode(&receipt)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 || !receipt.OK || receipt.Mode != "lan" || receipt.Bytes != int64(len(data)) {
					t.Fatal("bad replay receipt", receipt, err)
				}
				a.report(false)
				id := out.phase(t, "running")["id"]
				replay := step%2 != 0
				if !replay {
					ids = append(ids, id.(string))
				}
				if step == 2 {
					if mode != "disable" {
						pub := out.next(t, "publish")
						checkDeliveryIDs(t, pub, ids)
					}
					status := out.next(t, "status")
					checkDeliveryIDs(t, status, ids)
					if status["auto"] != (mode != "disable") {
						t.Error("no explicit clipboard outcome for batch", status)
					}
				}
				phase := "success"
				if replay {
					phase = "duplicate"
				}
				end := out.phase(t, phase)
				if end["id"] != id || end["route"] != "lan" || len(out) != 0 {
					t.Fatal("extra or misdirected event", end)
				}
				if !replay && end["awaitDelivery"] != true {
					t.Error("missing delivery association")
				}
			}
			files, err := os.ReadDir(cfg.ReceiveDir)
			if err != nil || len(files) != 2 {
				t.Fatalf("copies=%d err=%v", len(files), err)
			}
			for i, f := range files {
				body, err := os.ReadFile(filepath.Join(cfg.ReceiveDir, f.Name()))
				want := []byte("lane-" + strconv.Itoa(i))
				if err != nil || len(body) != len(want) || sha256.Sum256(body) != sha256.Sum256(want) {
					t.Fatal("content mismatch")
				}
			}
		})
	}
}
func checkDeliveryIDs(t *testing.T, ev event, ids []string) {
	t.Helper()
	list, ok := ev["ids"].([]any)
	if !ok || len(list) != len(ids) {
		t.Fatal("missing publication IDs", ev)
	}
	for i, id := range ids {
		if list[i] != id {
			t.Fatal("wrong publication IDs", list)
		}
	}
}
