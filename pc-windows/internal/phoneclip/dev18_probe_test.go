package phoneclip

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
)

func TestDev18ProbeDeadlineDoesNotCancelAuthorization(t *testing.T) {
	for _, stage := range []string{"unreachable", "authorized", "denied"} {
		t.Run(stage, func(t *testing.T) {
			c, d := fixture()
			d.Online = false
			d.LANOnly = true
			var reads atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					if stage == "unreachable" {
						select {
						case <-r.Context().Done():
						case <-time.After(2 * time.Second):
						}
						return
					}
					_, _ = w.Write([]byte(`{"ok":true,"device_id":"and-test"}`))
					return
				}
				reads.Add(1)
				if stage == "denied" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				time.Sleep(1100 * time.Millisecond)
				text(w, d.DeviceID, "synthetic")
			}))
			defer srv.Close()
			d.LANAddrs = []string{strings.TrimPrefix(srv.URL, "https://")}
			d.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
			start := time.Now()
			opt := LiveOptions{}
			if stage == "unreachable" {
				opt.ProbeDeadline = start.Add(150 * time.Millisecond)
			}
			result, err := PullLive(t.Context(), func() config.Config { return c }, c, d, opt)
			switch stage {
			case "unreachable":
				if !errors.Is(err, ErrUnreachable) || reads.Load() != 0 || time.Since(start) >= time.Second {
					t.Fatalf("probe did not respect remaining budget: %v", err)
				}
			case "authorized":
				if err != nil || reads.Load() != 1 || string(result.Body) != "synthetic" {
					t.Fatalf("cut off live read: %v", err)
				}
			case "denied":
				if err == nil || errors.Is(err, ErrUnreachable) || reads.Load() != 1 {
					t.Fatalf("denial confused with unreachable: %v", err)
				}
			}
		})
	}
	c, d := fixture()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := PullLive(ctx, func() config.Config { return c }, c, d, LiveOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
