package sender

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestPushReceipt(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		lan                     bool
		status                  int
		payload, body, wantMode string
	}{
		{"valid", true, 200, "sample", `{"ok":true,"bytes":6}`, "lan"},
		{"empty", true, 200, "sample", ``, ""},
		{"negative", true, 200, "sample", `{"ok":false,"bytes":2}`, ""},
		{"negativeExact", true, 200, "sample", `{"ok":false,"bytes":6}`, ""},
		{"short", true, 200, "sample", `{"ok":true,"bytes":2}`, ""},
		{"missingOK", true, 200, "sample", `{"bytes":6}`, ""},
		{"tooMany", true, 200, "sample", `{"ok":true,"bytes":7}`, ""},
		{"truncated", true, 200, "sample", `{"ok":true,"bytes":6`, ""},
		{"trailing", true, 200, "sample", `{"ok":true,"bytes":6}{}`, ""},
		{"oversize", true, 200, "sample", `{"ok":true,"bytes":6}` + strings.Repeat(" ", 64<<10), ""},
		{"lan202", true, 202, "sample", `{"ok":true,"bytes":6}`, ""},
		{"wrongMode", true, 200, "sample", `{"ok":true,"bytes":6,"mode":"offline"}`, ""},
		{"androidEmptyFile", true, 200, "", `{"ok":true,"mode":"lan","bytes":0}`, "lan"},
		{"missingZero", true, 200, "", `{"ok":true}`, ""},
		{"nullZero", true, 200, "", `{"ok":true,"bytes":null}`, ""},
		{"stream", false, 200, "sample", `{"ok":true,"bytes":6,"transfer_id":"id","mode":"stream"}`, "stream"},
		{"offline", false, 202, "", `{"ok":true,"bytes":0,"transfer_id":"id","mode":"offline"}`, "offline"},
		{"relayBadSize", false, 202, "sample", `{"ok":true,"bytes":0}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil || string(b) != tc.payload || r.ContentLength != int64(len(tc.payload)) {
					t.Errorf("unexpected stream: len=%d err=%v", r.ContentLength, err)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			cfg := config.DefaultConfig()
			s := New(func() config.Config { return cfg })
			size := int64(len(tc.payload))
			item := uploadItem{task: transfer.Begin(t.Name(), 0, 1, "a.bin", "test", size, true), size: size,
				openBody: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(tc.payload)), nil }}
			res, err := s.doPush(t.Context(), cfg, protocol.DeviceInfo{DeviceID: "and-demo"}, srv.URL, srv.Client(), item, tc.lan)
			item.task.Finish(err == nil)
			if tc.wantMode == "" {
				if !errors.Is(err, ErrDeliveryUnconfirmed) || res != (PushResult{}) {
					t.Fatalf("unexpected result %+v %v", res, err)
				}
			} else if err != nil || res.Bytes != size || res.Mode != tc.wantMode {
				t.Fatalf("valid receipt rejected: %+v %v", res, err)
			}
		})
	}
}

func TestCompleteReceipt(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lan            bool
		status         int
		body, wantMode string
	}{
		{"android", true, 200, `{"ok":true,"bytes":6,"transfer_id":"id","mode":"lan"}`, "lan"},
		{"stream", false, 200, `{"ok":true,"bytes":6,"transfer_id":"id","mode":"stream"}`, "stream"},
		{"offline", false, 202, `{"ok":true,"bytes":6,"transfer_id":"id","mode":"offline"}`, "offline"},
		{"empty", true, 200, ``, ""},
		{"false", true, 200, `{"ok":false,"bytes":6,"transfer_id":"id"}`, ""},
		{"short", true, 200, `{"ok":true,"bytes":2,"transfer_id":"id"}`, ""},
		{"wrongID", true, 200, `{"ok":true,"bytes":6,"transfer_id":"other"}`, ""},
		{"gateway", false, 502, "Bad Gateway", ""},
		{"proxy-timeout", false, 504, "", ""},
		{"drain-timeout", false, 504, `{"ok":false,"code":"RECEIVER_TIMEOUT"}`, ""},
		{"missingID", false, 200, `{"ok":true,"bytes":6}`, ""},
		{"overshoot", false, 202, `{"ok":true,"bytes":7,"transfer_id":"id"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var complete atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/init"):
					_, _ = io.WriteString(w, `{"ok":true,"transfer_id":"id","chunk_size":3}`)
				case r.Method == http.MethodPut:
					_, _ = io.Copy(io.Discard, r.Body)
					_, _ = io.WriteString(w, `{"ok":true,"bytes":3}`)
				case strings.HasSuffix(r.URL.Path, "/id/complete"):
					complete.Add(1)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config.DefaultConfig()
			cfg.ServerURL = srv.URL
			s := New(func() config.Config { return cfg })
			s.relayClient = srv.Client()
			peer := protocol.DeviceInfo{DeviceID: "and-demo"}
			item := uploadItem{task: transfer.Begin(t.Name(), 0, 1, "a.bin", "test", 6, true), size: 6,
				openRange: func(off, n int64) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("sample"[off : off+n])), nil
				}}
			var res PushResult
			var err error
			if tc.lan {
				res, err = s.pushLANMultipart(t.Context(), cfg, peer, srv.Listener.Addr().String(), srv.Client(), item, 2)
			} else {
				res, err = s.pushMultipart(t.Context(), cfg, peer, item, 2)
			}
			item.task.Finish(err == nil)
			if complete.Load() != 1 {
				t.Fatalf("expected one completion, got %d", complete.Load())
			}
			if tc.wantMode == "" {
				if !errors.Is(err, ErrDeliveryUnconfirmed) || res != (PushResult{}) {
					t.Fatalf("unexpected result %+v %v", res, err)
				}
			} else if err != nil || res.Bytes != 6 || res.TransferID != "id" || res.Mode != tc.wantMode {
				t.Fatalf("valid receipt rejected: %+v %v", res, err)
			}
		})
	}
}

func TestUnconfirmedLANDoesNotReplay(t *testing.T) {
	for _, fault := range []string{"invalid", "lost"} {
		t.Run(fault, func(t *testing.T) {
			var pushes, relays atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					_, _ = io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
				case "/api/v1/lan/push":
					_, _ = io.Copy(io.Discard, r.Body)
					pushes.Add(1)
					if fault == "lost" {
						panic(http.ErrAbortHandler)
					}
					_, _ = io.WriteString(w, `{"ok":false,"bytes":6,"code":"ROUTE_DISABLED"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				relays.Add(1)
				http.NotFound(w, r)
			}))
			defer relay.Close()
			cfg := config.DefaultConfig()
			cfg.ServerURL, cfg.SendLANOnly, cfg.Disconnect = relay.URL, false, false
			s := New(func() config.Config { return cfg })
			var task *transfer.Task
			s.OnTask = func(job *transfer.Task, _, _ string) { task = job }
			peer := protocol.DeviceInfo{DeviceID: "phone", LANAddrs: []string{srv.Listener.Addr().String()}, LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw)}
			_, err := s.SendText(t.Context(), peer, "sample", protocol.SyncSourceShare)
			if !errors.Is(err, ErrDeliveryUnconfirmed) || routeRejected(err) || pushes.Load() != 1 || relays.Load() != 0 {
				t.Fatalf("LAN=%d relay=%d err=%v", pushes.Load(), relays.Load(), err)
			}
			if task.State() != transfer.Failed || task.View().Retryable || task.View().Note != FriendlyError(err) {
				t.Fatalf("unexpected task: %+v", task.View())
			}
		})
	}
}

func TestNoAllowedRoute(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.SetRoute("phone", config.Relay, "")
	cfg.Disconnect = true
	s := New(func() config.Config { return cfg })
	_, err := s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "phone"}, "sample", protocol.SyncSourceShare)
	if !errors.Is(err, ErrNoAllowedRoute) || FriendlyError(err) != "已断开服务器，所选通道不可用" {
		t.Fatal(err)
	}
}
