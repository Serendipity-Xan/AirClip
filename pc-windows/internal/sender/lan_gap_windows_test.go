package sender

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestWindowsLANGap(t *testing.T) {
	for _, mode := range []string{"moved", "cancel", "revoke", "pause", "legacy", "disabled", "downgrade", "wrong-target", "lost-post"} {
		t.Run(mode, func(t *testing.T) {
			var first, second, pings, find atomic.Int32
			var next atomic.Pointer[transfer.Task]
			var revoked, verified atomic.Bool
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			handler := func(newAddr bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/lan/control":
						w.WriteHeader(404)
					case "/api/v1/lan/ping":
						if r.Header.Get(protocol.HeaderFilename) != "" || r.Header.Get(protocol.HeaderBatchID) != "" {
							t.Error("leaked file metadata")
						}
						pings.Add(1)
						if mode == "legacy" || mode == "downgrade" && first.Load() > 0 {
							io.WriteString(w, receiptPing)
							return
						}
						if first.Load() > 0 && !newAddr {
							w.WriteHeader(503)
							return
						}
						if newAddr && mode == "wrong-target" {
							io.WriteString(w, strings.Replace(resumePing, "peer", "peer2", 1))
							return
						}
						if newAddr {
							verified.Store(true)
						}
						io.WriteString(w, resumePing)
					case "/api/v1/lan/push":
						io.Copy(io.Discard, r.Body)
						switch r.Header.Get(protocol.HeaderBatchIndex) {
						case "0":
							if newAddr || first.Add(1) != 1 {
								t.Error("first item replayed")
							}
						case "1":
							if second.Add(1) != 1 || !newAddr && mode != "legacy" && mode != "disabled" {
								t.Error("incorrect dispatch")
							}
							if mode == "lost-post" {
								panic(http.ErrAbortHandler)
							}
						default:
							t.Error("wrong item")
						}
						io.WriteString(w, `{"ok":true,"mode":"lan","bytes":1}`)
					default:
						t.Error("unexpected path")
					}
				}
			}
			old := httptest.NewTLSServer(handler(false))
			defer old.Close()
			moved := httptest.NewTLSServer(handler(true))
			defer moved.Close()
			peer := protocol.DeviceInfo{DeviceID: "peer", LANAddrs: []string{old.Listener.Addr().String()}, LANCertFP: lan.CertFingerprintDER(old.Certificate().Raw)}
			s := New(func() config.Config {
				c := config.Config{DeviceID: "local", Token: "synthetic"}
				if revoked.Load() {
					c.ReceiptEpoch++
				}
				return c
			})
			s.OnTask = func(task *transfer.Task, _, _ string) {
				if task.View().Index == 1 {
					next.Store(task)
				}
			}
			if mode != "disabled" {
				s.SetLANRediscovery(func(findCtx context.Context) []protocol.DeviceInfo {
					n := find.Add(1)
					task := next.Load()
					if task.View().Note == "" {
						t.Error("missing waiting notice")
					}
					switch mode {
					case "cancel":
						task.Control(transfer.Cancelled)
						<-findCtx.Done()
					case "revoke":
						revoked.Store(true)
						<-findCtx.Done()
					case "pause":
						task.Control(transfer.Paused)
						revoked.Store(true)
					case "wrong-target":
						if n > 1 {
							cancel()
						}
					}
					candidate := peer
					candidate.LANAddrs = []string{moved.Listener.Addr().String()}
					return []protocol.DeviceInfo{candidate}
				})
			}
			files := []TrackedFile{trackedSample(t, 0, []byte{0}), trackedSample(t, 1, []byte{1})}
			marks := ""
			result, err := s.SendTrackedLAN(ctx, peer, trackedBatch, 2, files, func(i int, state string) error {
				if i == 1 && state == "pending" && !verified.Load() && mode != "legacy" && mode != "disabled" {
					t.Error("marked before verification")
				}
				marks += state
				return nil
			})
			want := "pendingdelivered"
			var sent int32
			switch mode {
			case "moved", "legacy", "disabled":
				want += "pendingdelivered"
				sent = 1
			case "cancel":
				want += "cancelled"
			case "lost-post":
				want += "pending"
				sent = 1
			}
			if first.Load() != 1 || second.Load() != sent || marks != want || (err == nil) != (result.Count == 2) {
				t.Fatalf("marks=%s count=%d error=%v", marks, result.Count, err)
			}
			if (mode == "legacy" || mode == "disabled") && (pings.Load() != 1 || find.Load() != 0) {
				t.Error("unexpected new behavior")
			}
		})
	}
}

type gapClockTransport struct{ online time.Time }

func (tr gapClockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if time.Now().Before(tr.online) {
		return nil, errors.New("offline")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(resumePing))}, nil
}

func TestWindowsLANGapClock(t *testing.T) {
	for _, after := range []time.Duration{16 * time.Second, 120 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			cfg := config.Config{DeviceID: "local", Token: "test"}
			s := New(func() config.Config { return cfg })
			s.SetLANRediscovery(func(context.Context) []protocol.DeviceInfo { return nil })
			ep := receiptEndpoint{addr: "127.0.0.1:1234", peer: protocol.DeviceInfo{DeviceID: "peer"}, s: s, cfg: cfg}
			task := transfer.Begin("clock", 0, 1, "x", "peer", 1, true)
			defer task.Release()
			defer task.Finish(false)
			start := time.Now()
			_, err := ep.waitForNext(t.Context(), &http.Client{Transport: gapClockTransport{start.Add(after)}}, task)
			elapsed := time.Since(start)
			if after < 90*time.Second && (err != nil || elapsed < after) || after > 90*time.Second && (!errors.Is(err, context.DeadlineExceeded) || elapsed != 90*time.Second) {
				t.Fatalf("elapsed=%v err=%v", elapsed, err)
			}
		})
	}
}
