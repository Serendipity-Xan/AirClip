package relay_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	"airclip/server/internal/api"
	"airclip/server/internal/config"
	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
)

func TestClipboardWaiterIdentity(t *testing.T) {
	h := relay.NewHub()
	if _, err := h.RegisterClipboardPull(t.Context(), "request", "phone", "mac"); err != nil {
		t.Fatal(err)
	}
	for _, triple := range [][3]string{{"unknown", "phone", "mac"}, {"request", "mac", "phone"}, {"request", "default", "mac"}, {"request", "phone", "other"}} {
		if h.PendingClipboardPull(triple[0], triple[1], triple[2]) {
			t.Fatal("unrelated request")
		}
	}
	if !h.PendingClipboardPull("request", "phone", "mac") || !h.DeliverClipboardPull("request", relay.ClipboardPullPayload{Kind: "empty"}) || h.PendingClipboardPull("request", "phone", "mac") {
		t.Fatal("not consumed once")
	}
	if _, err := h.RegisterClipboardPull(t.Context(), "expired", "phone", "mac"); err != nil {
		t.Fatal(err)
	}
	h.CancelClipboardPull("expired")
	if h.PendingClipboardPull("expired", "phone", "mac") {
		t.Fatal("revived")
	}
}

// Simulate reaching the deadline before the timer goroutine closes Done.
type clipboardDeadline struct {
	context.Context
	at time.Time
}

func (c clipboardDeadline) Deadline() (time.Time, bool) { return c.at, true }

func TestClipboardWaiterLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, scenario := range []string{"cancel", "deadline"} {
			h := relay.NewHub()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wait := clipboardDeadline{ctx, time.Now().Add(time.Second)}
			for _, id := range []string{"head", "post"} {
				if _, err := h.RegisterClipboardPull(wait, id, "phone", "mac"); err != nil {
					t.Fatal(err)
				}
				if !h.PendingClipboardPull(id, "phone", "mac") {
					t.Fatal("live request missing")
				}
			}
			if scenario == "cancel" {
				cancel()
			} else {
				time.Sleep(time.Second) // Virtual clock, exactly at the deadline.
			}
			if h.PendingClipboardPull("head", "phone", "mac") {
				t.Errorf("%s: expired request still pending", scenario)
			}
			if h.DeliverClipboardPull("post", relay.ClipboardPullPayload{Kind: "empty"}) {
				t.Errorf("%s: late response accepted without HEAD", scenario)
			}
		}
	})
}

type clipboardTimeoutWriter struct {
	*httptest.ResponseRecorder
	onTimeout func()
}

func (w clipboardTimeoutWriter) WriteHeader(code int) {
	w.ResponseRecorder.WriteHeader(code)
	if code == http.StatusGatewayTimeout {
		w.onTimeout()
	}
}

func TestClipboardTimeoutInvalidatesBeforeWriteReturns(t *testing.T) {
	s, err := api.NewServer(&config.Config{DataDir: t.TempDir(), Token: "group", OfflineTTL: config.DefaultOfflineTTL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	// Keep the loopback socket outside the fake clock. Only the HTTP waiter
	// needs virtual time. Capture the real random request ID from the hub.
	ready := make(chan struct{})
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var u websocket.Upgrader
		conn, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		client := relay.NewClient("mac", conn, false)
		s.Hub().RegisterClient(client)
		close(ready)
		s.Hub().RunWriter(client)
	}))
	defer ws.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ws.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-ready
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	synctest.Test(t, func(t *testing.T) {
		const path = "/api/v1/clipboard/pull"
		w := clipboardTimeoutWriter{httptest.NewRecorder(), func() {
			var msg protocol.WSClipboardPullRequestMessage
			if err := conn.ReadJSON(&msg); err != nil || msg.RequestID == "" {
				t.Fatalf("missing clipboard request: %v", err)
			}
			for _, method := range []string{http.MethodHead, http.MethodPost} {
				r := httptest.NewRequest(method, path+"/"+msg.RequestID, nil)
				r.Header.Set("Authorization", "Bearer group")
				r.Header.Set(protocol.HeaderFromID, "phone")
				r.Header.Set(protocol.HeaderToID, "mac")
				resp := httptest.NewRecorder()
				s.Handler().ServeHTTP(resp, r)
				if resp.Code != http.StatusNotFound {
					t.Errorf("%s during 504 write = %d, want 404", method, resp.Code)
				}
			}
		}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"from_device_id":"phone","to_device_id":"mac"}`))
		r.Header.Set("Authorization", "Bearer group")
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusGatewayTimeout {
			t.Fatalf("pull = %d, want 504", w.Code)
		}
	})
}
