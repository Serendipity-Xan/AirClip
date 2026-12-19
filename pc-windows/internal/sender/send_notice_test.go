package sender

import (
	"net/http"
	"slices"
	"testing"
	"testing/synctest"

	"airclip/pc-windows/internal/transfer"
)

func noticeTask(t *testing.T) (*transfer.Task, *[]bool) {
	task := transfer.BeginForPeer(t.Name(), 0, 1, "x", "peer", 1, true, "peer", "local")
	t.Cleanup(func() { task.Finish(false); task.Release() })
	var events []bool
	task.ObserveReconnect(func(retrying bool) { events = append(events, retrying) })
	return task, &events
}

func TestSendNoticeRelay(t *testing.T) {
	for _, mode := range []string{"init", "status", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				task, got := noticeTask(t)
				attempts := 0
				s, peer := relayTestSender(t, 1, func(r *http.Request) *http.Response {
					attempts++
					if attempts <= 2 {
						return relayResponse(503, "")
					}
					if mode == "invalid" {
						return relayState(2, true)
					}
					return relayState(1, true)
				})
				u := relayUpload{sender: s, cfg: s.getConfig(), target: peer, count: 1, item: uploadItem{task: task, size: 1}}
				if mode != "init" {
					u.id = "example"
				}
				_, err := u.run(t.Context())
				want := []bool{true, false}
				if mode == "invalid" {
					want = []bool{true}
				}
				if (err != nil) != (mode == "invalid") || !slices.Equal(*got, want) {
					t.Fatalf("events=%v err=%v", *got, err)
				}
			})
		})
	}
}
