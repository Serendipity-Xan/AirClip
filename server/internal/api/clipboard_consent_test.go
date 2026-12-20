package api_test

import (
	"airclip/server/internal/protocol"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDev21RelayPrompt(t *testing.T) {
	for _, opt := range []bool{true, false} {
		t.Run(strconv.FormatBool(opt), func(t *testing.T) {
			e := newTestEnv(t, nil)
			phone, _ := e.connectDeviceWS("phone", "Phone", "android", nil, "")
			url := e.ts.URL + "/api/v1/clipboard/pull"
			request := func(method, path, from, to, body string) *http.Request {
				r, _ := http.NewRequestWithContext(t.Context(), method, url+path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set(protocol.HeaderFromID, from)
				r.Header.Set(protocol.HeaderToID, to)
				return r
			}
			req := request("POST", "", "pc", "phone", `{"from_device_id":"pc","to_device_id":"phone"}`)
			if opt {
				req.Header.Set("X-AirClip-Consent-Ms", "30000")
			}
			events := make(chan bool, 4)
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
				events <- code == 102 && h.Get("X-AirClip-Pull-State") == "pending" && h.Get(protocol.HeaderFromID) == "phone" && h.Get(protocol.HeaderToID) == "pc"
				return nil
			}}))
			result := make(chan bool, 1)
			go func() {
				resp, err := e.client.Do(req)
				if err != nil {
					result <- false
					return
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				result <- err == nil && resp.StatusCode == 200 && resp.Header.Get("X-AirClip-Pull-State") == "" && string(body) == "ok"
			}()
			_ = phone.SetReadDeadline(time.Now().Add(3 * time.Second))
			var ws protocol.WSClipboardPullRequestMessage
			if err := phone.ReadJSON(&ws); err != nil || ws.RequestID == "" || (ws.ConsentMS == 30000) != opt {
				t.Fatal(err, ws)
			}
			check := func(from string, want int) {
				h := request("HEAD", "/"+ws.RequestID, from, "phone", "")
				h.Header.Set("X-AirClip-Pull-State", "pending")
				resp, err := e.client.Do(h)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != want {
					t.Fatal(resp.StatusCode)
				}
				if want == 204 {
					ms, _ := strconv.Atoi(resp.Header.Get("X-AirClip-Pull-Remaining-Ms"))
					if ms <= 0 || ms > 40000 || (ms > 30000) != opt {
						t.Fatal(ms)
					}
				}
			}
			check("wrong", 404)
			check("pc", 204)
			check("pc", 204)
			if opt {
				select {
				case ok := <-events:
					if !ok {
						t.Fatal("wrong prompt")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("missing 102")
				}
			}
			post := request("POST", "/"+ws.RequestID, "phone", "pc", "ok")
			post.Header.Set(protocol.HeaderKind, "text")
			resp, err := e.client.Do(post)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 || !<-result || len(events) != 0 {
				t.Fatal("duplicate event or missing reply")
			}
			check("pc", 404)
		})
	}
}
