package phoneclip

import (
	"context"
	"errors"
	"io"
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

func TestDev20PullOnlyKnownHints(t *testing.T) {
	for _, hint := range []string{"拉取通知不可用，请解锁手机并打开 AirClip 后重试", "无法核实请求设备，请在手机刷新设备列表并检查局域网连接", "untrusted-content"} {
		h := http.Header{}
		h.Set(protocol.HeaderKind, "error")
		h.Set(protocol.HeaderMessage, hint)
		_, err := decode(h, strings.NewReader(""))
		if err == nil || (err.Error() == hint) == (hint == "untrusted-content") {
			t.Fatal("wrong error mapping")
		}
	}
}

func TestDev20PullTraceAndBudget(t *testing.T) {
	for _, mode := range []string{"ok", "refused", "short_parent", "wrong_peer"} {
		t.Run(mode, func(t *testing.T) {
			c, d := fixture()
			var reads atomic.Int32
			id := make(chan string, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					time.Sleep(200 * time.Millisecond)
					_, _ = io.WriteString(w, `{"ok":true,"device_id":"and-test"}`)
					return
				}
				if reads.Add(1) > 1 {
					t.Error("repeated GET")
					return
				}
				id <- r.Header.Get(lan.PullIDHeader)
				ms, _ := strconv.Atoi(r.Header.Get("X-AirClip-Pull-Timeout-Ms"))
				if ms <= 0 || ms > 15000 || mode != "short_parent" && ms < 14900 || mode == "short_parent" && ms > 1800 {
					t.Errorf("unexpected budget %d", ms)
				}
				if mode == "refused" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set(protocol.HeaderToID, c.DeviceID)
				from := d.DeviceID
				if mode == "wrong_peer" {
					from = "other"
				}
				text(w, from, "private-synthetic-payload")
			}))
			defer srv.Close()
			d.LANAddrs = []string{strings.TrimPrefix(srv.URL, "https://")}
			d.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
			var log strings.Builder
			trace := NewTrace(42, d.DeviceID, func(s string) { log.WriteString(s + "\n") })
			ctx := t.Context()
			if mode == "short_parent" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			result, err := PullLive(ctx, func() config.Config { return c }, c, d, LiveOptions{Trace: trace, Stage: func(string, int64, io.Reader) error { return errors.New("unexpected file") }})
			if reads.Load() != 1 || (err == nil) != (mode == "ok" || mode == "short_parent") || err != nil && result.Body != nil {
				t.Fatal(err, reads.Load())
			}
			ticket := <-id
			if len(ticket) != 32 || !strings.Contains(log.String(), "request="+digest(ticket)) || !strings.Contains(log.String(), "via=lan stage=headers") || mode == "refused" && !strings.Contains(log.String(), "first=headers/403") {
				t.Fatal("missing trace")
			}
			for _, secret := range []string{ticket, d.DeviceID, c.DeviceID, c.Token, d.LANAddrs[0], d.LANCertFP, "private-synthetic-payload"} {
				if strings.Contains(log.String(), secret) {
					t.Fatal("unredacted trace")
				}
			}
		})
	}
}
