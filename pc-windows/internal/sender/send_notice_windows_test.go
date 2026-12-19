package sender

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func noticeEndpoint() receiptEndpoint {
	cfg := config.Config{DeviceID: "local", Token: "test"}
	s := New(func() config.Config { return cfg })
	s.SetLANRediscovery(func(context.Context) []protocol.DeviceInfo { return nil })
	return receiptEndpoint{s: s, cfg: cfg, addr: "peer.invalid:1234", peer: protocol.DeviceInfo{DeviceID: "peer"}}
}

func TestSendNoticeLANRetry(t *testing.T) {
	for _, mode := range []string{"ack", "invalid", "rejoin"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				task, got := noticeTask(t)
				ep := noticeEndpoint()
				item := uploadItem{task: task, size: 1, openRange: func(int64, int64) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("x")), nil
				}}
				u := windowsLANSession{item: item, s: ep.s, cfg: ep.cfg, peer: ep.peer.DeviceID}
				puts := 0
				tr := trackedTransport{endpoint: ep, next: relayTransportFunc(func(r *http.Request) (*http.Response, error) {
					puts++
					if puts == 1 {
						return nil, io.EOF
					}
					if mode == "invalid" {
						return relayResponse(200, `{}`), nil
					}
					return relayResponse(200, `{"ok":true,"chunk_index":0,"bytes":1}`), nil
				})}
				if mode == "rejoin" {
					// Model a sibling's fresh verified bitmap during the 250ms backoff.
					r := &lanRejoin{ep: ep, item: item, id: "active", count: 1, gate: make(chan struct{}, 1)}
					r.gate <- struct{}{}
					time.AfterFunc(100*time.Millisecond, func() {
						r.started, r.finished = time.Now(), time.Now()
						r.proof = &LANPartial{bitmap: []byte{1}}
						<-r.gate
					})
					tr.rejoin = r
				}
				err := u.put(t.Context(), &http.Client{Transport: tr}, "https://peer.invalid/chunk", 0, 0, 1)
				want := []bool{true, false}
				if mode == "invalid" {
					want = []bool{true}
				}
				if (err != nil) != (mode == "invalid") || (puts == 1) != (mode == "rejoin") || !slices.Equal(*got, want) {
					t.Fatalf("events=%v puts=%d err=%v", *got, puts, err)
				}
			})
		})
	}
}

func TestSendNoticeLANOverlappingRetries(t *testing.T) {
	task, got := noticeTask(t)
	u := windowsLANSession{item: uploadItem{task: task}}
	u.beginRetry()
	u.beginRetry()
	u.endRetry(true)
	if !slices.Equal(*got, []bool{true}) {
		t.Fatal(*got)
	}
	u.endRetry(true)
	u.beginRetry()
	u.beginRetry()
	u.endRetry(false)
	u.endRetry(true)
	if !slices.Equal(*got, []bool{true, false, true}) {
		t.Fatal(*got)
	}
}

func TestSendNoticeLANGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, got := noticeTask(t)
		ep := noticeEndpoint()
		attempts := 0
		client := &http.Client{Transport: relayTransportFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			switch attempts {
			case 1:
				task.Control(transfer.Paused)
				time.AfterFunc(time.Second, func() { task.Control(transfer.Running) })
			case 2:
				if len(*got) != 0 {
					t.Fatal("discarding a ping during pause isn't a disconnect")
				}
				return nil, io.EOF
			}
			return relayResponse(200, resumePing), nil
		})}
		_, err := ep.waitForNext(t.Context(), client, task)
		if err != nil || !slices.Equal(*got, []bool{true, false}) {
			t.Fatalf("events=%v err=%v", *got, err)
		}
	})
}

func TestSendNoticeGapControl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task, got := noticeTask(t)
		ep := noticeEndpoint()
		ep.previousGap = "test"
		task.EnableLANControl()
		ctrl := task.StartGapControl(ep.previousGap)
		defer ctrl.Close()
		controls := 0
		client := &http.Client{Transport: relayTransportFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				return relayResponse(200, strings.TrimSuffix(resumePing, "}")+`,"gap_version":1}`), nil
			}
			controls++
			switch controls {
			case 1:
				return relayResponse(503, ""), nil
			case 2:
				if !slices.Equal(*got, []bool{true}) {
					t.Fatal("ping alone is not recovery", *got)
				}
				return relayResponse(200, `{"control_version":1,"task":"gap:test","state":"paused","pause_id":"11111111111111111111111111111111"}`), nil
			default:
				if !slices.Equal(*got, []bool{true, false}) {
					t.Fatal("verified paused peer is online", *got)
				}
				return relayResponse(200, `{"control_version":1,"task":"gap:test","state":"running"}`), nil
			}
		})}
		if err := ep.awaitGap(t.Context(), client, task, ctrl); err != nil || controls != 3 || len(*got) != 2 {
			t.Fatalf("events=%v controls=%d err=%v", *got, controls, err)
		}
	})
}
