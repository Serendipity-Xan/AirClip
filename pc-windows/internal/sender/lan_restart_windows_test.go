package sender

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/protocol"
)

func TestWindowsRestartRequiresManualProof(t *testing.T) {
	for _, mode := range []string{"manual", "missing", "ambiguous", "malformed", "wrong-peer", "wrong-index", "cancelled", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			prior := trackedSample(t, 0, []byte("a"))
			next := trackedSample(t, 1, []byte("b"))
			next.PreviousDigest, next.PreviousSize = prior.Digest, 1
			nonce := strings.Repeat("a", 32)
			var pushes atomic.Int32
			s, p := trackedLoopback(t, `{"ok":true,"device_id":"peer","receipt_version":1,"resume_version":1,"gap_version":1}`, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/receipt":
					if r.Header.Get("X-AirClip-Restart-After") != "" || r.Header.Get(protocol.HeaderBatchIndex) != "0" {
						t.Error("unexpected query")
					}
					proof := map[string]any{"ok": true, "state": "delivered", "batch_id": trackedBatch, "from_id": "local", "to_id": "peer", "bytes": 1, "sha256": prior.Digest, "batch_index": 0, "batch_total": 2, "restart_id": nonce}
					switch mode {
					case "missing":
						delete(proof, "restart_id")
					case "ambiguous":
						proof["gap_id"] = strings.Repeat("b", 32)
					case "malformed":
						proof["restart_id"] = strings.ToUpper(nonce)
					case "wrong-peer":
						proof["to_id"] = "other"
					case "wrong-index":
						proof["batch_index"] = 1
					case "cancelled":
						proof["gap_cancelled"] = true
					case "unconfirmed":
						proof["gap_cancel_unconfirmed"] = true
					}
					json.NewEncoder(w).Encode(proof)
				case "/api/v1/lan/push":
					pushes.Add(1)
					b, _ := io.ReadAll(r.Body)
					if string(b) != "b" || r.Header.Get("X-AirClip-Restart-After") != nonce || r.Header.Get("X-AirClip-Previous-Gap") != "" || r.Header.Get("X-AirClip-Gap-Id") != "" {
						t.Error("wrong handoff")
					}
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":1}`)
				default:
					t.Error("unexpected path")
				}
			})
			s.SetLANRediscovery(func(context.Context) []protocol.DeviceInfo { return nil })
			var states []string
			_, err := s.SendTrackedLANWithCancel(t.Context(), p, trackedBatch, 2, []TrackedFile{next}, func(i int, state string) error { states = append(states, state); return nil }, LANBatchHooks{RequireGap: true})
			if mode == "manual" {
				if err != nil || pushes.Load() != 1 || strings.Join(states, ",") != "pending,delivered" {
					t.Fatal(err, states)
				}
			} else if err == nil || pushes.Load() != 0 || len(states) != 0 {
				t.Fatal("dispatched on missing or invalid handoff")
			}
		})
	}
}
