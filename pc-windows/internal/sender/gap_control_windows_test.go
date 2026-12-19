package sender

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestWindowsGapControl(t *testing.T) {
	for _, mode := range []string{"remoteCancel", "localCancel", "resumeWhole", "badReply", "lostAck", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			var pushes, ends, polls atomic.Int32
			var first atomic.Value
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h := r.Header
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					if mode == "legacy" {
						io.WriteString(w, resumePing)
						return
					}
					io.WriteString(w, `{"ok":true,"device_id":"peer","receipt_version":1,"resume_version":1,"gap_version":1}`)
				case "/api/v1/lan/push":
					io.Copy(io.Discard, r.Body)
					n := pushes.Add(1)
					if mode == "legacy" {
						if h.Get("X-AirClip-Gap-Id") != "" || h.Get("X-AirClip-Previous-Gap") != "" {
							t.Error("new headers to old peer")
						}
					} else if n == 1 {
						id := h.Get("X-AirClip-Gap-Id")
						if len(id) != 32 {
							t.Error("missing slot")
						}
						first.Store("gap:" + id)
						if mode == "lostAck" {
							panic(http.ErrAbortHandler)
						}
					} else if n == 2 && "gap:"+h.Get("X-AirClip-Previous-Gap") != first.Load() {
						t.Error("wrong predecessor")
					}
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":1}`)
				case "/api/v1/lan/control":
					key := h.Get("X-AirClip-Task")
					if !strings.HasPrefix(key, "gap:") {
						w.WriteHeader(404)
						return
					}
					if mode == "legacy" || h.Get(protocol.HeaderFilename) != "" || h.Get(digestHeader) != "" || h.Get(protocol.HeaderFromID) != "local" || h.Get(protocol.HeaderToID) != "peer" {
						t.Error("unexpected control metadata")
					}
					if h.Get("X-AirClip-Gap-End") == "1" {
						if key == first.Load() {
							ends.Add(1)
						}
						return
					}
					n := polls.Add(1)
					frame := map[string]any{"task": key, "state": "running", "control_version": 1}
					switch mode {
					case "badReply":
						frame["task"] = "old"
					case "remoteCancel":
						frame["state"] = "cancelled"
					case "resumeWhole":
						if n == 1 {
							if h.Get("X-AirClip-State") != "paused" || len(h.Get("X-AirClip-Pause-Id")) != 32 {
								t.Error("missing pause")
							}
							frame["resume_id"] = h.Get("X-AirClip-Pause-Id")
						}
					}
					json.NewEncoder(w).Encode(frame)
				default:
					t.Error("unexpected route")
				}
			}))
			defer srv.Close()
			s := New(func() config.Config { return config.Config{DeviceID: "local", Token: "fixture"} })
			s.SetLANRediscovery(func(context.Context) []protocol.DeviceInfo { return nil })
			peer := protocol.DeviceInfo{DeviceID: "peer", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
			var states [3]string
			files := []TrackedFile{trackedSample(t, 0, []byte{1}), trackedSample(t, 1, []byte{2}), trackedSample(t, 2, []byte{3})}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			_, err := s.SendTrackedLAN(ctx, peer, trackedBatch, 3, files, func(i int, state string) error {
				states[i] = state
				if i == 0 && state == "delivered" {
					ids := []string{transfer.Key(trackedBatch, 1), transfer.Key(trackedBatch, 2)}
					if mode == "localCancel" {
						transfer.Apply(ids, transfer.Cancelled, true)
					}
					if mode == "resumeWhole" {
						transfer.Apply(ids, transfer.Paused, true)
					}
				}
				return nil
			})
			if mode == "legacy" || mode == "resumeWhole" {
				if err != nil || pushes.Load() != 3 || ends.Load() != 0 || mode == "resumeWhole" && polls.Load() < 3 {
					t.Fatalf("resume: %v %v", states, err)
				}
				return
			}
			want := [3]string{"delivered", "", ""}
			if mode == "remoteCancel" || mode == "localCancel" {
				want[1], want[2] = "cancelled", "cancelled"
			}
			if mode == "lostAck" {
				want[0] = "pending"
			}
			if err == nil || pushes.Load() != 1 || ends.Load() != 1 || want != states || ctx.Err() != nil {
				t.Fatalf("states=%v ends=%d pushes=%d err=%v", states, ends.Load(), pushes.Load(), err)
			}
		})
	}
}
