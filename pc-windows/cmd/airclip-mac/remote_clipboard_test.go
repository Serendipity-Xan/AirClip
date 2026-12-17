package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

// Exercise the phone's public HTTP and WS contracts against the real loopback
// service. The receiving peer is a Go adapter, not an Android runtime.
func phoneSession(t *testing.T, s *macRelayServer, b *engine, peer string, mask int) {
	t.Helper()
	cfg, err := b.store.Update(func(c *config.Config) {
		c.DeviceName = "same"
		c.Token = s.token
		c.ServerURL = s.base
		c.SendLANOnly = false
		c.SetRoute(peer, mask, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	listen(t, b)
	b.stunServers = []string{}
	b.includeLoopback = true
	ctx, cancel := context.WithCancel(t.Context())
	b.netState.ctx = ctx
	cl := b.signalingClient(ctx, relay.Options{Platform: "android", GetConfig: func() config.Config { return cfg }, GetLANAddrs: func() []string { return nil }, OnStatusChange: func(st relay.Status) { b.acceptStatus(ctx, st) }})
	b.netState.client = cl
	cl.Start(ctx)
	t.Cleanup(func() { cancel(); cl.Close(); b.workers.Wait() })
	networkEventually(t, "phone connection", func() bool { b.peerMu.Lock(); defer b.peerMu.Unlock(); return b.netState.connected })
}
func pullFromMac(t *testing.T, s *macRelayServer, a *engine, out events, peer string, native command, wantKind string) []byte {
	t.Helper()
	payload, _ := json.Marshal(event{"from_device_id": peer, "to_device_id": a.store.Get().DeviceID})
	req, err := http.NewRequestWithContext(t.Context(), "POST", s.base+"/api/v1/clipboard/pull", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	type result struct {
		resp *http.Response
		err  error
	}
	ch := make(chan result, 1)
	go func() { resp, err := s.client.Do(req); ch <- result{resp, err} }()
	timeout := time.After(4 * time.Second)
	read := false
	for {
		select {
		case e := <-out:
			if e["event"] == "read" {
				if read {
					t.Fatal("duplicate clipboard read")
				}
				read = true
				native.ID = e["id"].(string)
				a.reply(native)
			} else if e["event"] == "error" || e["phase"] == "failed" || e["phase"] == "stored" {
				t.Fatal(e)
			}
		case v := <-ch:
			if v.err != nil {
				t.Fatal(v.err)
			}
			defer v.resp.Body.Close()
			body, err := io.ReadAll(v.resp.Body)
			if !read || err != nil || v.resp.StatusCode != 200 || v.resp.Header.Get(protocol.HeaderKind) != wantKind || v.resp.Header.Get(protocol.HeaderFromID) != a.store.Get().DeviceID {
				t.Fatalf("clipboard want=%s got=%s read=%t status=%d", wantKind, v.resp.Header.Get(protocol.HeaderKind), read, v.resp.StatusCode)
			}
			return body
		case <-timeout:
			t.Fatal("phone request timed out")
		}
	}
}
func TestRemoteClipboardLive(t *testing.T) {
	s := newMacRelayServer(t)
	a, out := testEngine(t)
	peer := "and-request"
	registerPhone(t, s, peer)
	registerPhone(t, s, "and-default")
	isolatedPeer(t, a, s.token, s.base, peer, config.Relay)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		native command
		kind   string
		data   []byte
	}{
		{command{Kind: "text", Text: "airclip://pair?token=synthetic"}, "empty", nil},
		{command{Kind: "error", Reason: "permission"}, "error", nil},
		{command{Kind: "files", Paths: []string{t.TempDir()}}, "error", nil},
		{command{Kind: "text", Text: "回环🔒"}, "text", []byte("回环🔒")},
		{command{Kind: "image", PNG: img.Bytes()}, "image", img.Bytes()},
	} {
		body := pullFromMac(t, s, a, out, peer, tc.native, tc.kind)
		if !bytes.Equal(body, tc.data) {
			t.Fatal("response mismatch")
		}
		if len(body) > 0 {
			t.Logf("live %s bytes=%d SHA256=%x", tc.kind, len(body), sha256.Sum256(body))
		}
	}
}
func TestRemoteClipboardDirectOnly(t *testing.T) {
	s := newMacRelayServer(t)
	a, left := testEngine(t)
	b, right := testEngine(t)
	src, dst := a.store.Get().DeviceID, b.store.Get().DeviceID
	isolatedPeer(t, a, s.token, s.base, dst, config.Direct)
	phoneSession(t, s, b, src, config.Direct)
	networkEventually(t, "direct phone", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return a.netState.devices[dst].Online })
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 17, 12))); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []command{{Kind: "text", Text: "仅直连"}, {Kind: "image", PNG: img.Bytes()}} {
		body := pullFromMac(t, s, a, left, dst, entry, "queued")
		if len(body) != 0 {
			t.Fatal("relay body")
		}
		pub := waitForEvent(t, right, func(e event) bool { return e["event"] == "publish" })
		end := waitForEvent(t, right, func(e event) bool { return e["phase"] == "success" })
		if end["route"] != "p2p" || end["target"] != src {
			t.Fatal(end)
		}
		if entry.Kind == "text" {
			if pub["text"] != entry.Text {
				t.Fatal(pub)
			}
		} else {
			data, err := os.ReadFile(end["path"].(string))
			if err != nil || !bytes.Equal(data, entry.PNG) {
				t.Fatal(err, end)
			}
		}
		networkEventually(t, "direct done", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return !a.sending })
	}
}

func TestRemoteClipboardFiles(t *testing.T) {
	for _, route := range []string{"p2p", "stream"} {
		t.Run(route, func(t *testing.T) {
			s := newMacRelayServer(t)
			a, left := testEngine(t)
			b, right := testEngine(t)
			src, dst := a.store.Get().DeviceID, b.store.Get().DeviceID
			mask := config.Direct
			if route == "stream" {
				mask = config.Relay
			}
			registerPhone(t, s, "and-default")
			isolatedPeer(t, a, s.token, s.base, dst, mask)
			phoneSession(t, s, b, src, mask)
			networkEventually(t, "phone presence", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return a.netState.devices[dst].Online })
			contents := map[string]string{"a.bin": strings.Repeat("alpha", 21003), "b.bin": strings.Repeat("bravo", 7004)}
			dir := t.TempDir()
			var paths []string
			for name, value := range contents {
				paths = append(paths, qaFile(t, filepath.Join(dir, name), value))
			}
			if body := pullFromMac(t, s, a, left, dst, command{Kind: "files", Paths: []string{paths[0], dir}}, "error"); len(body) != 0 {
				t.Fatal("mixed batch disclosed")
			}
			if body := pullFromMac(t, s, a, left, dst, command{Kind: "files", Paths: paths}, "queued"); len(body) != 0 {
				t.Fatal("file sent in HTTP response")
			}
			if route == "stream" {
				for len(contents) > 0 {
					e := waitForEvent(t, right, func(e event) bool { return e["event"] == "relayInvites" && len(e["items"].([]any)) != 0 })
					items := e["items"].([]any)
					b.chooseRelay(command{Op: "receiveRelay", ID: items[0].(map[string]any)["id"].(string)})
					for _, row := range items {
						delete(contents, row.(map[string]any)["name"].(string))
					}
				}
			}
			networkEventually(t, "reverse transfer completed", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return !a.sending })
			entries, err := os.ReadDir(b.store.Get().ReceiveDir)
			if err != nil || len(entries) != 2 {
				t.Fatal("receive count", len(entries), err)
			}
			for _, p := range paths {
				data, err := os.ReadFile(filepath.Join(b.store.Get().ReceiveDir, filepath.Base(p)))
				want, _ := os.ReadFile(p)
				if err != nil || !bytes.Equal(want, data) {
					t.Fatal("payload mismatch", err)
				}
				t.Logf("reverse %s bytes=%d SHA256=%x", route, len(data), sha256.Sum256(data))
			}
			for _, id := range []string{dst, "and-default"} {
				var list struct{ Items []protocol.TransferMeta }
				s.api("relay/pending?device_id="+id, &list)
				if len(list.Items) > 0 {
					t.Fatal("unexpected storage")
				}
			}
		})
	}
}
