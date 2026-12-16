package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/receiver"
)

type events chan event

func (e events) Write(p []byte) (int, error) {
	var v event
	if err := json.Unmarshal(p, &v); err != nil {
		return 0, err
	}
	e <- v
	return len(p), nil
}
func (e events) next(t *testing.T, kind string) event {
	t.Helper()
	select {
	case v := <-e:
		if v["event"] != kind {
			t.Fatalf("expected %s, got %s (%v)", kind, v["event"], v["message"])
		}
		return v
	case <-time.After(6 * time.Second):
		t.Fatalf("timeout waiting for %s", kind)
		return nil
	}
}
func testEngine(t *testing.T) (*engine, events) {
	t.Helper()
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err = store.Update(func(c *config.Config) {
		c.ReceiveDir = dir
		c.BatchMode = config.BatchModeAtomic
		c.SingleImageMode = config.SingleImageBitmap
	}); err != nil {
		t.Fatal(err)
	}
	ch := make(events, 32)
	return &engine{bridge: &bridge{out: json.NewEncoder(ch)}, store: store, ctx: t.Context(), refresh: make(chan struct{}, 1), pending: make(map[string]chan command)}, ch
}
func TestExistingGroupPreservesIdentityAndLANOnly(t *testing.T) {
	a, _ := testEngine(t)
	before := a.store.Get()
	win := config.DefaultConfig()
	win.ServerURL = "https://relay.example.org"
	win.DeviceID = "win-abcd"
	win.Token = config.GenerateToken() + "+/="
	uri := qr.BuildPairURI(win, "192.168.1.12:18443", "fp")
	if err := a.configure(command{Op: "pair", URI: uri}); err != nil {
		t.Fatal(err)
	}
	stored, err := config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	c := stored.Get()
	if !c.JoinedGroup || c.DeviceID != before.DeviceID || c.Token != win.Token || !c.SendLANOnly || c.ServerURL != "" || c.ReceiveDir != before.ReceiveDir || c.DefaultTargetID != "" {
		t.Fatal("did not preserve the local identity and LAN-only settings")
	}
	for _, bad := range []string{uri + "&token=other", strings.Replace(uri, "airclip:", "https:", 1), "airclip://pair?token=x", "airclip://pair?target_id=a&token=%0a"} {
		if err := a.configure(command{Op: "pair", URI: bad}); err == nil || a.store.Get().Token != win.Token {
			t.Fatal("accepted bad link or modified existing settings")
		}
	}
}
func TestPullOnlyByRequest(t *testing.T) {
	a, ch := testEngine(t)
	if a.snapshot("", true).Kind != "error" || a.snapshot("phone", false).Kind != "error" {
		t.Fatal("unexpected clipboard request")
	}
	for _, kind := range []string{"text", "image", "empty"} {
		done := make(chan protocol.ClipboardSnapshot, 1)
		go func() { done <- a.snapshot("phone", true) }()
		id := ch.next(t, "read")["id"].(string)
		a.reply(command{ID: "wrong", Kind: "text", Text: "wrong"})
		a.reply(command{ID: id, Kind: kind, Text: "hello", PNG: []byte("png")})
		s := <-done
		if s.Kind != kind || (kind == "text" && string(s.Body) != "hello") || (kind == "image" && string(s.Body) != "png") || (kind == "empty" && len(s.Body) > 0) {
			t.Fatal("wrong clipboard response")
		}
	}
}
func TestClipboardDisabledKeepsText(t *testing.T) {
	a, ch := testEngine(t)
	dir := t.TempDir()
	if err := a.configure(command{Op: "settings", Dir: dir, Auto: false}); err != nil {
		t.Fatal(err)
	}
	ch.next(t, "status")
	if err := a.WriteText("你好\nworld"); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteFiles([]string{"a"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || len(ch) != 0 {
		t.Fatal("expected one saved file without pasteboard writes")
	}
	body, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || string(body) != "你好\nworld" {
		t.Fatal("text did not round trip")
	}
}

// Exercise the shared HTTPS transport, peer policy exchange, batch publishing
// and the native bridge together. No server, discovery broadcast or real phone.
func TestLANRoundTrip(t *testing.T) {
	left, out := testEngine(t)
	right, in := testEngine(t)
	if _, err := right.store.Update(func(c *config.Config) { c.Token = left.store.Get().Token }); err != nil {
		t.Fatal(err)
	}
	listen := func(a *engine) protocol.DeviceInfo {
		cert, err := lan.LoadOrCreateCert(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cache, err := receiver.NewCacheManager(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		agg := receiver.NewAggregator(receiver.AggregatorOptions{Cache: cache, Clipboard: a, GetConfig: a.store.Get, EchoGuard: clipboard.NewEchoGuard(clipboard.DefaultEchoTTL), OnDelivered: a.delivered})
		t.Cleanup(agg.Close)
		srv, err := lan.StartServer(0, cert, a.store.Get, agg, a.store)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = srv.Close(context.Background()) })
		a.server = srv
		a.state()
		cfg := a.store.Get()
		return protocol.DeviceInfo{DeviceID: cfg.DeviceID, Name: cfg.DeviceName, LANCertFP: cert.Fingerprint, LANAddrs: []string{fmt.Sprintf("127.0.0.1:%d", srv.Port())}}
	}
	l, r := listen(left), listen(right)
	left.updatePeers([]protocol.DeviceInfo{l, r})
	right.updatePeers([]protocol.DeviceInfo{l, r})
	for _, ch := range []events{out, in} {
		if ch.next(t, "state")["qr"] == "" || len(ch.next(t, "devices")["devices"].([]any)) != 1 {
			t.Fatal("bad initial state")
		}
	}
	left.send(command{Target: r.DeviceID, Kind: "text", Text: "来自 Mac"})
	out.next(t, "status")
	out.next(t, "status")
	if in.next(t, "publish")["text"] != "来自 Mac" {
		t.Fatal("unexpected text")
	}
	in.next(t, "status")
	data := []byte("image payload")
	right.send(command{Target: l.DeviceID, Kind: "image", PNG: data})
	in.next(t, "status")
	in.next(t, "status")
	ev := out.next(t, "publish")
	out.next(t, "status")
	if ev["kind"] != "image" {
		t.Fatal("expected single image")
	}
	p := ev["paths"].([]any)[0].(string)
	received, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(received, data) {
		t.Fatal("image mismatch")
	}
	paths := []string{filepath.Join(t.TempDir(), "同名.bin"), filepath.Join(t.TempDir(), "同名.bin")}
	for i, path := range paths {
		if err := os.WriteFile(path, bytes.Repeat([]byte{byte(i)}, 8192), 0600); err != nil {
			t.Fatal(err)
		}
	}
	left.send(command{Target: r.DeviceID, Kind: "files", Paths: paths})
	out.next(t, "status")
	out.next(t, "status")
	files := in.next(t, "publish")["paths"].([]any)
	in.next(t, "status")
	if len(files) != 2 || files[0] == files[1] {
		t.Fatal("batch missing or file overwritten")
	}
	for i, path := range files {
		body, err := os.ReadFile(path.(string))
		if err != nil || !bytes.Equal(body, bytes.Repeat([]byte{byte(i)}, 8192)) {
			t.Fatal("file content mismatch")
		}
	}
}
