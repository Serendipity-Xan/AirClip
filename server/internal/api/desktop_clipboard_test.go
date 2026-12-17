package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

func TestDesktopPullRequiresMatchingPhoneReply(t *testing.T) {
	env := newTestEnv(t, nil)
	conn, _ := env.connectDeviceWS("phone", "phone", "android", nil, "")
	post := func(path, from, to, body string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), "POST", env.ts.URL+"/api/v1/clipboard/pull"+path, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		if from != "" {
			req.Header.Set(protocol.HeaderFromID, from)
		}
		if to != "" {
			req.Header.Set(protocol.HeaderToID, to)
		}
		if path != "" {
			req.Header.Set(protocol.HeaderKind, "text")
			req.Header.Set(protocol.HeaderMime, "text/plain")
		}
		return env.client.Do(req)
	}
	done := make(chan string, 1)
	go func() {
		resp, err := post("", "desk", "phone", `{"from_device_id":"desk","to_device_id":"phone"}`)
		if err != nil {
			done <- "error"
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		done <- resp.Header.Get(protocol.HeaderFromID) + "/" + resp.Header.Get(protocol.HeaderToID) + "/" + string(b)
	}()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var msg map[string]string
	if err := conn.ReadJSON(&msg); err != nil || msg["from_device_id"] != "desk" || msg["to_device_id"] != "phone" || msg["request_id"] == "" {
		t.Fatalf("request %v %v", msg, err)
	}
	for _, pair := range [][2]string{{"", ""}, {"other", "desk"}, {"phone", "other"}, {"desk", "phone"}, {"phone", "desk"}} {
		resp, err := post("/"+msg["request_id"], pair[0], pair[1], "sample")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if (resp.StatusCode == 200) != (pair[0] == "phone" && pair[1] == "desk") {
			t.Fatalf("unexpected response %v %d", pair, resp.StatusCode)
		}
	}
	if got := <-done; got != "phone/desk/sample" {
		t.Fatal(got)
	}
}
