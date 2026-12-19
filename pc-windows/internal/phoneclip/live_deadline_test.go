package phoneclip

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// Use the actual product budget and TLS transport, including any client timeout.
func TestLivePullStartDeadline(t *testing.T) {
	for _, stage := range []string{"waiting", "streaming"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			cfg, peer := fixture()
			peer.LANOnly = true
			var reads atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "device_id": peer.DeviceID})
					return
				}
				ms, _ := strconv.Atoi(r.Header.Get("X-AirClip-Pull-Timeout-Ms"))
				if ms <= 0 || ms > 15000 {
					t.Error("bad start budget")
				}
				reads.Add(1)
				if stage == "streaming" {
					w.Header().Set(protocol.HeaderToID, cfg.DeviceID)
					text(w, peer.DeviceID, "A")
					w.(http.Flusher).Flush()
				}
				select {
				case <-r.Context().Done():
				case <-time.After(15500 * time.Millisecond):
					if stage == "waiting" {
						text(w, peer.DeviceID, "late")
					} else {
						_, _ = w.Write([]byte("B"))
					}
				}
			}))
			defer srv.Close()
			peer.LANAddrs = []string{strings.TrimPrefix(srv.URL, "https://")}
			peer.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
			began := time.Now()
			result, err := PullLive(t.Context(), func() config.Config { return cfg }, cfg, peer, LiveOptions{})
			elapsed := time.Since(began)
			if reads.Load() != 1 || elapsed < 15*time.Second {
				t.Fatalf("attempts=%d elapsed=%s", reads.Load(), elapsed)
			}
			if stage == "waiting" && (!errors.Is(err, context.DeadlineExceeded) || len(result.Body) > 0) {
				t.Fatalf("late read accepted: %v", err)
			}
			if stage == "streaming" && (err != nil || string(result.Body) != "AB") {
				t.Fatalf("stream cut off: %v", err)
			}
			t.Logf("phase=%s elapsedMs=%d attempts=1 bytes=%d", stage, elapsed.Milliseconds(), len(result.Body))
		})
	}
}
