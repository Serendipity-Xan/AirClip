package phoneclip

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDev21PromptEvidence(t *testing.T) {
	for _, mode := range []string{"legacy", "relay", "lan", "wrong", "duplicate-id", "cancel", "copy", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			c, p := fixture()
			var reads, notices, sent atomic.Int32
			copied := errors.New("copy changed")
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					io.WriteString(w, `{"ok":true,"device_id":"and-test"}`)
					return
				}
				reads.Add(1)
				if r.Header.Get("X-AirClip-Consent-Ms") != "30000" {
					t.Error("no opt-in")
				}
				if mode == "lan" && r.Header.Get(lan.PullIDHeader) == "" {
					t.Error("missing ticket")
				}
				if mode == "timeout" {
					w.WriteHeader(504)
					return
				}
				if mode != "legacy" {
					w.Header().Set(protocol.HeaderFromID, p.DeviceID)
					w.Header().Set(protocol.HeaderToID, c.DeviceID)
					w.Header().Set("X-AirClip-Pull-State", "pending")
					if mode == "wrong" {
						w.Header().Set(protocol.HeaderToID, "other")
					}
					if mode == "duplicate-id" {
						w.Header().Add(protocol.HeaderToID, c.DeviceID)
					}
					w.WriteHeader(102)
					w.WriteHeader(102)
					w.Header().Del("X-AirClip-Pull-State")
				}
				if mode == "copy" {
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
					}
					return
				}
				if mode == "cancel" {
					w.Header().Set(protocol.HeaderKind, "error")
					w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue("手机已取消本次拉取"))
					w.WriteHeader(200)
					return
				}
				text(w, p.DeviceID, "ok")
			})
			if mode == "lan" {
				s := httptest.NewTLSServer(handler)
				defer s.Close()
				p.LANAddrs = []string{strings.TrimPrefix(s.URL, "https://")}
				p.LANCertFP = lan.CertFingerprintDER(s.Certificate().Raw)
			} else {
				s := httptest.NewServer(handler)
				defer s.Close()
				c.ServerURL = s.URL
			}
			opts := LiveOptions{RelayOnly: mode != "lan", Stage: func(string, int64, io.Reader) error { return errors.New("unexpected file") }, Progress: func(pending bool) {
				if pending {
					notices.Add(1)
				} else {
					sent.Add(1)
				}
			}, Waiting: func() error {
				if mode == "copy" && notices.Load() > 0 {
					return copied
				}
				return nil
			}}
			got, err := PullLive(t.Context(), func() config.Config { return c }, c, p, opts)
			valid := mode == "legacy" || mode == "relay" || mode == "lan"
			expect := int32(1)
			if mode == "legacy" || mode == "wrong" || mode == "duplicate-id" || mode == "timeout" {
				expect = 0
			}
			if (err == nil) != valid || valid && string(got.Body) != "ok" || !valid && got.Body != nil || reads.Load() != 1 || notices.Load() != expect || sent.Load() > 1 {
				t.Fatal(err, reads.Load(), notices.Load(), sent.Load())
			}
			if mode == "copy" && !errors.Is(err, copied) || mode == "cancel" && err.Error() != "手机已取消本次拉取" {
				t.Fatal(err)
			}
		})
	}
}
