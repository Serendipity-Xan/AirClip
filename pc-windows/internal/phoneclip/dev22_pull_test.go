package phoneclip

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func TestDev22PullHintTransitions(t *testing.T) {
	for _, mode := range []string{"lan", "relay", "dev21", "legacy", "duplicate", "untrusted", "mismatched", "no-final-destination", "expiry", "short-expiry", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			c, p := fixture()
			var calls atomic.Int32
			terminal := map[string]string{"expiry": "拉取请求已过期，请重新拉取", "short-expiry": "当前中转服务的短时授权已过期，请打开手机 AirClip 后重试", "cancel": "手机已取消本次拉取"}[mode]
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					_, _ = io.WriteString(w, `{"ok":true,"device_id":"and-test"}`)
					return
				}
				if calls.Add(1) != 1 || r.Header.Get("X-AirClip-Consent-Ms") != "30000" || r.Header.Get("X-AirClip-Pull-Hints") != "1" || r.Header.Get(protocol.HeaderFromID) != c.DeviceID || r.Header.Get(protocol.HeaderToID) != p.DeviceID {
					t.Error("wrong peers or negotiation")
				}
				if mode == "lan" {
					ms, _ := strconv.Atoi(r.Header.Get("X-AirClip-Pull-Timeout-Ms"))
					if ms < 1 || ms > 15000 || len(r.Header.Get(lan.PullIDHeader)) != 32 {
						t.Error("wrong legacy budget or ticket")
					}
				}
				w.Header().Set(protocol.HeaderFromID, p.DeviceID)
				w.Header().Set(protocol.HeaderToID, c.DeviceID)
				w.Header().Set("X-AirClip-Pull-State", "pending")
				emit := func(hint string) {
					w.Header().Set("X-AirClip-Pull-Hint", hint)
					w.WriteHeader(http.StatusProcessing)
				}
				switch mode {
				case "legacy", "short-expiry":
					w.Header().Del(protocol.HeaderToID)
				case "dev21":
					w.WriteHeader(http.StatusProcessing)
				case "untrusted":
					emit("private-synthetic-payload")
				case "duplicate":
					w.Header().Add("X-AirClip-Pull-Hint", "confirm")
					w.Header().Add("X-AirClip-Pull-Hint", "open")
					w.WriteHeader(http.StatusProcessing)
				case "mismatched":
					emit("locked")
					w.Header().Set(protocol.HeaderFromID, "other")
					emit("confirm")
				case "no-final-destination":
					emit("open")
					w.Header().Del(protocol.HeaderToID)
				default:
					for _, hint := range []string{"locked", "locked", "open", "confirm", "open"} {
						emit(hint)
					}
				}
				w.Header().Del("X-AirClip-Pull-State")
				w.Header().Del("X-AirClip-Pull-Hint")
				if terminal != "" {
					w.Header().Set(protocol.HeaderKind, "error")
					w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(terminal))
					w.WriteHeader(200)
					return
				}
				text(w, p.DeviceID, "synthetic")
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
			var states []string
			var log strings.Builder
			opts := LiveOptions{RelayOnly: mode != "lan", Stage: func(string, int64, io.Reader) error { return errors.New("unexpected file") }, Trace: NewTrace(1, p.DeviceID, func(s string) { log.WriteString(s) }), ProgressState: func(state string) { states = append(states, state) }}
			got, err := PullLive(t.Context(), func() config.Config { return c }, c, p, opts)
			want := "locked,open,confirm,open"
			switch mode {
			case "legacy", "short-expiry":
				want = ""
			case "dev21", "untrusted", "duplicate":
				want = "pending"
			case "mismatched":
				want = "locked"
			case "no-final-destination":
				want = "open"
			}
			if len(states) != 0 && states[0] == "sent" {
				states = states[1:]
			}
			if calls.Load() != 1 || strings.Join(states, ",") != want || strings.Contains(log.String(), "private-synthetic-payload") {
				t.Fatal("unexpected hints or retry", states, calls.Load())
			}
			if terminal != "" || mode == "mismatched" || mode == "no-final-destination" {
				if err == nil || terminal != "" && err.Error() != terminal || len(got.Body) != 0 {
					t.Fatal("unexpected terminal result", err)
				}
			} else if err != nil || string(got.Body) != "synthetic" {
				t.Fatal("response lost", err)
			}
		})
	}
}
