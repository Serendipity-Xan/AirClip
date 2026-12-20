package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

// No OS hotkey, native prompt, clipboard or notification is used here.
func TestDev22PullShortcutProgress(t *testing.T) {
	var calls atomic.Int32
	ack := make(chan struct{}, 8)
	d, store, writer, peers := phoneTestHost(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 || r.Header.Get("X-AirClip-Pull-Hints") != "1" {
			t.Error("unexpected request")
		}
		w.Header().Set(protocol.HeaderFromID, "and-test")
		w.Header().Set(protocol.HeaderToID, "win-test")
		w.Header().Set("X-AirClip-Pull-State", "pending")
		for _, hint := range []string{"locked", "open", "confirm", ""} {
			if hint != "" {
				w.Header().Set("X-AirClip-Pull-Hint", hint)
			} else {
				w.Header().Del("X-AirClip-Pull-Hint")
			}
			w.WriteHeader(http.StatusProcessing)
			select {
			case <-ack:
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
				t.Error("hint not observed")
				return
			}
		}
		w.Header().Del("X-AirClip-Pull-State")
		w.Header().Set(protocol.HeaderKind, "error")
		w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue("手机已取消本次拉取"))
		w.WriteHeader(200)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prior := phonePullStatus{ID: 9, Message: "prior"}
	d.phone.state = prior
	var messages []string
	d.phone.shortcut(ctx, store, func() []protocol.DeviceInfo { return peers()[1:2] }, func(peer protocol.DeviceInfo) bool { return peer.DeviceID == "and-test" }, func(message string) {
		if d.phone.status() != prior {
			t.Error("shortcut changed WebView session")
		}
		if message == pullSentMessage {
			return
		}
		messages = append(messages, message)
		ack <- struct{}{}
	})
	want := []string{"请先解锁手机，再确认拉取", "请打开手机 AirClip 确认", "请在手机弹窗中确认拉取", "请在手机上确认拉取", "手机已取消本次拉取"}
	if len(messages) != len(want) || d.phone.status() != prior || calls.Load() != 1 || writer.writes != 0 {
		t.Fatal(messages, calls.Load(), writer.writes)
	}
	for i, message := range messages {
		if message != want[i] {
			t.Fatal(messages)
		}
	}
}
