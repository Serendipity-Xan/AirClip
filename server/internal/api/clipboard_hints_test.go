package api_test

import (
	"io"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

func TestDev22RelayHints(t *testing.T) {
	for _, mode := range []string{"dev22", "dev21", "duplicate-opt-in"} {
		t.Run(mode, func(t *testing.T) {
			e := newTestEnv(t, nil)
			e.client.Timeout = 5 * time.Second
			phone, _ := e.connectDeviceWS("phone", "Phone", "android", nil, "")
			request := func(method, suffix, from, to, body string) *http.Request {
				r, err := http.NewRequestWithContext(t.Context(), method, e.ts.URL+"/api/v1/clipboard/pull"+suffix, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set(protocol.HeaderFromID, from)
				r.Header.Set(protocol.HeaderToID, to)
				return r
			}
			r := request("POST", "", "pc", "phone", `{"from_device_id":"pc","to_device_id":"phone"}`)
			r.Header.Set("X-AirClip-Consent-Ms", "30000")
			if mode != "dev21" {
				r.Header.Set("X-AirClip-Pull-Hints", "1")
			}
			if mode == "duplicate-opt-in" {
				r.Header.Add("X-AirClip-Pull-Hints", "1")
			}
			events := make(chan string, 16)
			r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
				if code != 102 || h.Get("X-AirClip-Pull-State") != "pending" || h.Get(protocol.HeaderFromID) != "phone" || h.Get(protocol.HeaderToID) != "pc" {
					t.Error("unbound status")
				}
				events <- h.Get("X-AirClip-Pull-Hint")
				return nil
			}}))
			result := make(chan bool, 1)
			go func() {
				resp, err := e.client.Do(r)
				if err != nil {
					result <- false
					return
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				result <- err == nil && resp.StatusCode == 200 && string(body) == "ok" && resp.Header.Get("X-AirClip-Pull-Hint") == "" && resp.Header.Get("X-AirClip-Pull-State") == ""
			}()
			var ws protocol.WSClipboardPullRequestMessage
			if err := phone.ReadJSON(&ws); err != nil || ws.RequestID == "" || ws.ConsentMS != 30000 {
				t.Fatal("wrong capability", err)
			}
			path := "/" + ws.RequestID
			lastMS := 40000
			head := func(from, state string, wantCode int, hints ...string) {
				t.Helper()
				q := request("HEAD", path, from, "phone", "")
				if state != "" {
					q.Header.Set("X-AirClip-Pull-State", state)
				}
				for _, hint := range hints {
					q.Header.Add("X-AirClip-Pull-Hint", hint)
				}
				resp, err := e.client.Do(q)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != wantCode {
					t.Fatal(resp.StatusCode)
				}
				if wantCode == 204 {
					ms, _ := strconv.Atoi(resp.Header.Get("X-AirClip-Pull-Remaining-Ms"))
					if ms <= 0 || ms > lastMS {
						t.Fatal("lease extended or lost", ms)
					}
					lastMS = ms
				}
			}
			expect := func(want string) {
				t.Helper()
				select {
				case got := <-events:
					if got != want {
						t.Fatalf("got hint %q want %q", got, want)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("missing status")
				}
			}
			head("other", "pending", 404, "confirm")
			head("pc", "confirm", 404, "confirm")
			head("pc", "", 204, "confirm") // unaccompanied hints are ignored
			head("pc", "pending", 204, "locked")
			if mode == "dev22" {
				expect("locked")
			} else {
				expect("")
			}
			head("pc", "pending", 204, "locked")
			head("pc", "pending", 204, "open")
			head("pc", "pending", 204, "untrusted")
			head("pc", "pending", 204, "confirm", "confirm")
			head("pc", "pending", 204, "confirm")
			if mode == "dev22" {
				expect("open")
				expect("")
				expect("confirm")
			}
			post := request("POST", path, "phone", "pc", "ok")
			post.Header.Set(protocol.HeaderKind, "text")
			resp, err := e.client.Do(post)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 || !<-result || len(events) != 0 {
				t.Fatal("duplicate event or invalid reply")
			}
			head("pc", "pending", 404, "confirm")
		})
	}
}
