package relay

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const phoneID = "and-test"
const requestID = "cp_0123456789abcdef01234567"

func clipboardClient(t *testing.T, mux *http.ServeMux, pull func(context.Context, string, config.Config) protocol.ClipboardSnapshot) *Client {
	t.Helper()
	fixture, _, _ := newTestSession(t, mux)
	opts := fixture.opts
	opts.GetClipboard = func(string, bool, config.Config) protocol.ClipboardSnapshot {
		t.Error("unexpected legacy callback")
		return protocol.ClipboardSnapshot{}
	}
	mux.HandleFunc("HEAD /api/v1/clipboard/pull/{request_id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("request_id") != requestID || r.Header.Get(protocol.HeaderFromID) != phoneID || r.Header.Get(protocol.HeaderToID) != "mac" || r.Header.Get("Authorization") != "Bearer group" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(204)
	})
	opts.OnClipboardPull = func(ctx context.Context, peer string, cfg config.Config, _ func() bool) protocol.ClipboardSnapshot {
		return pull(ctx, peer, cfg)
	}
	c := NewSessionClient(opts, nil, fixture.allowRelay, fixture.onInvite)
	t.Cleanup(c.Close)
	return c
}

func TestSessionClipboardSocketLifetime(t *testing.T) {
	for _, disconnect := range []bool{true, false} {
		name := "replay"
		if disconnect {
			name = "disconnect"
		}
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			var reads, posts, results atomic.Int32
			started := make(chan struct{}, 5)
			finished := make(chan struct{}, 5)
			c := clipboardClient(t, mux, func(ctx context.Context, peer string, auth config.Config) protocol.ClipboardSnapshot {
				reads.Add(1)
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > clipboardTimeout || peer != phoneID || auth.DeviceID != "mac" || auth.Token != "group" {
					t.Error("wrong request context")
				}
				started <- struct{}{}
				if disconnect {
					<-ctx.Done()
					finished <- struct{}{}
				}
				return protocol.ClipboardSnapshot{Kind: protocol.KindText, Body: []byte("hello")}
			})
			c.opts.OnClipboardSent = func(peer, kind string, size int, err error) {
				results.Add(1)
				if err != nil || size != 5 || peer != phoneID || kind != protocol.KindText {
					t.Errorf("wrong response result %s %s %d %v", peer, kind, size, err)
				}
				finished <- struct{}{}
			}
			mux.HandleFunc("GET /api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
				var upgrader websocket.Upgrader
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				var hello protocol.WSHello
				if conn.ReadJSON(&hello) != nil {
					return
				}
				devices := []protocol.DeviceInfo{{DeviceID: phoneID, Platform: "android", Online: false}, {DeviceID: "other", Platform: protocol.PlatformWindows, Online: true}}
				request := protocol.WSServerMessage{Type: "clipboard_pull_request", RequestID: requestID, FromDeviceID: phoneID}
				for _, msg := range []protocol.WSServerMessage{
					{Type: "clipboard_pull_request", FromDeviceID: phoneID, RequestID: "cp_aaaaaaaaaaaaaaaaaaaaaaaa"},
					{Type: "welcome", Devices: devices, RequestID: requestID, FromDeviceID: phoneID},
					{Type: "clipboard_pull_request", FromDeviceID: "other", RequestID: "cp_bbbbbbbbbbbbbbbbbbbbbbbb"},
					{Type: "clipboard_pull_request", FromDeviceID: phoneID, RequestID: "../wrong"}, request, request,
				} {
					if conn.WriteJSON(msg) != nil {
						return
					}
				}
				if disconnect {
					select {
					case <-started:
					case <-t.Context().Done():
					}
					return
				}
				_, _, _ = conn.ReadMessage()
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				data, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/api/v1/clipboard/pull/"+requestID || string(data) != "hello" || r.Header.Get(protocol.HeaderKind) != "text" {
					t.Error("wrong response")
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			})
			c.Start(t.Context())
			nextControlEvent(t, finished)
			c.Close()
			want := int32(1)
			if disconnect {
				want = 0
			}
			if reads.Load() != 1 || posts.Load() != want || results.Load() != want {
				t.Fatalf("reads=%d posts=%d results=%d", reads.Load(), posts.Load(), results.Load())
			}
		})
	}
}

type clipboardTransport func(*http.Request) (*http.Response, error)

func (f clipboardTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSessionClipboardRevokeDuringPost(t *testing.T) {
	for _, scenario := range []string{"hidden", "direct-only", "unchanged"} {
		t.Run(scenario, func(t *testing.T) {
			const size = 2 << 20
			c := clipboardClient(t, http.NewServeMux(), func(context.Context, string, config.Config) protocol.ClipboardSnapshot {
				return protocol.ClipboardSnapshot{Kind: protocol.KindImage, Body: make([]byte, size)}
			})
			c.publishDevices("mac", []protocol.DeviceInfo{{DeviceID: phoneID, Platform: "android"}})
			var posts, results int
			transport := c.httpClient.Transport
			c.httpClient.Transport = clipboardTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodHead {
					return transport.RoundTrip(r)
				}
				defer r.Body.Close()
				posts++
				buf := make([]byte, 4096)
				if n, err := r.Body.Read(buf); n != len(buf) || err != nil || r.ContentLength != size {
					t.Errorf("first read = %d, %v, length = %d", n, err, r.ContentLength)
				}
				ack := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}
				if scenario == "unchanged" {
					if n, err := io.Copy(io.Discard, r.Body); n != int64(size-len(buf)) || err != nil {
						t.Errorf("remaining image = %d bytes, err = %v", n, err)
					}
					return ack, nil
				}
				_, err := c.opts.Store.Update(func(cfg *config.Config) {
					if scenario == "hidden" {
						cfg.HiddenDeviceIDs = []string{phoneID}
					} else {
						cfg.SetRoute(phoneID, config.Direct, "")
					}
				})
				if err != nil {
					t.Errorf("revoke: %v", err)
					return nil, err
				}
				if n, err := io.Copy(io.Discard, r.Body); n != 0 || err == nil {
					t.Errorf("after revocation read %d bytes, err = %v", n, err)
				}
				// A replay must not bypass the guard via bytes.Reader's GetBody.
				if r.GetBody != nil {
					t.Error("unexpected replayable clipboard body")
				}
				// Even an early positive response must not record a partial upload.
				return ack, nil
			})
			c.opts.OnClipboardSent = func(_ string, _ string, _ int, err error) {
				results++
				if (err == nil) != (scenario == "unchanged") {
					t.Errorf("unexpected upload result: %v", err)
				}
			}
			c.requestClipboard(t.Context(), c.opts.GetConfig(), requestID, phoneID)
			c.wg.Wait()
			if posts != 1 || results != 1 {
				t.Fatalf("posts=%d results=%d", posts, results)
			}
		})
	}
}

func TestSessionClipboardGuards(t *testing.T) {
	for _, tc := range []struct {
		scenario, kind     string
		reads, posts, sent int
	}{
		{"image", "image", 1, 1, 1}, {"expired", "image", 1, 1, 1}, {"no-ack", "image", 1, 1, 1},
		{"oversized", "error", 1, 1, 0}, {"direct-queue", "queued", 1, 1, 0}, {"direct-content", "", 1, 0, 0},
		{"file-body", "", 1, 0, 0}, {"queue-body", "", 1, 0, 0}, {"device-removed", "", 1, 0, 0},
		{"changed-group", "", 1, 0, 0}, {"revoked", "", 1, 0, 0}, {"hidden", "", 0, 0, 0},
		{"no-wan", "", 0, 0, 0}, {"unknown", "", 0, 0, 0}, {"duplicate-device", "", 0, 0, 0}, {"unsolicited", "", 0, 0, 0},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			mux := http.NewServeMux()
			var reads, posts, sent atomic.Int32
			var c *Client
			update := func(fn func(*config.Config)) {
				if _, err := c.opts.Store.Update(fn); err != nil {
					t.Error(err)
				}
			}
			c = clipboardClient(t, mux, func(ctx context.Context, peer string, auth config.Config) protocol.ClipboardSnapshot {
				reads.Add(1)
				s := protocol.ClipboardSnapshot{Kind: protocol.KindImage, Body: []byte("PNG"), MimeType: "image/png", Filename: "测试.png"}
				switch tc.scenario {
				case "oversized":
					s.Body = make([]byte, clipboardLimit+1)
				case "file-body":
					s.Kind = protocol.KindFile
				case "queue-body":
					s.Kind = "queued"
				case "direct-queue":
					s.Kind = "queued"
					s.Body = nil
				case "revoked":
					update(func(cfg *config.Config) { cfg.HiddenDeviceIDs = []string{phoneID} })
				case "changed-group":
					for _, token := range []string{"other", "group"} {
						update(func(cfg *config.Config) { cfg.Token = token })
					}
				case "device-removed":
					c.publishDevices("mac", nil)
				}
				return s
			})
			c.opts.OnClipboardSent = func(peer, kind string, n int, err error) {
				sent.Add(1)
				if peer != phoneID || kind != protocol.KindImage || n != 3 || (err == nil) != (tc.scenario == "image") {
					t.Errorf("invalid entity result %v", err)
				}
			}
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.Header.Get(protocol.HeaderKind) != tc.kind || (tc.kind == "image" && string(body) != "PNG") || (tc.kind != "image" && (len(body) != 0 || r.Header.Get(protocol.HeaderFilename) != "")) {
					t.Error("wrong body or metadata")
				}
				switch tc.scenario {
				case "expired":
					w.WriteHeader(404)
				case "no-ack":
					_, _ = io.WriteString(w, `{"ok":false}`)
				default:
					_, _ = io.WriteString(w, `{"ok":true}`)
				}
			})
			devices := []protocol.DeviceInfo{{DeviceID: phoneID, Platform: "android", Online: true}}
			switch tc.scenario {
			case "unknown":
				devices = nil
			case "duplicate-device":
				devices = append(devices, devices[0])
			case "hidden":
				update(func(cfg *config.Config) { cfg.HiddenDeviceIDs = []string{phoneID} })
			case "direct-content", "direct-queue":
				update(func(cfg *config.Config) { cfg.SetRoute(phoneID, config.Direct, "") })
			case "no-wan":
				update(func(cfg *config.Config) { cfg.SetRoute(phoneID, config.Local, "") })
			}
			c.publishDevices("mac", devices)
			for range 2 {
				id := requestID
				if tc.scenario == "unsolicited" {
					id = "cp_bbbbbbbbbbbbbbbbbbbbbbbb"
				}
				c.requestClipboard(t.Context(), c.opts.GetConfig(), id, phoneID)
				c.wg.Wait()
			}
			if int(reads.Load()) != tc.reads || int(posts.Load()) != tc.posts || int(sent.Load()) != tc.sent {
				t.Fatalf("reads=%d posts=%d sent=%d", reads.Load(), posts.Load(), sent.Load())
			}
		})
	}
}
