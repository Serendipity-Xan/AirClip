package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	a := &engine{bridge: &bridge{out: json.NewEncoder(ch)}, store: store, ctx: t.Context(), refresh: make(chan struct{}, 1), pending: make(map[string]chan command)}
	t.Cleanup(a.stopTransfers)
	return a, ch
}
func TestExistingGroupPreservesIdentityAndLANOnly(t *testing.T) {
	a, ch := testEngine(t)
	before := a.store.Get()
	win := config.DefaultConfig()
	win.ServerURL = "https://relay.example.org"
	win.DeviceID = "win-abcd"
	win.Token = config.GenerateToken() + "+/="
	uri := qr.BuildPairURI(win, "192.168.1.12:18443", "fp")
	if err := a.configure(command{Op: "pair", URI: uri}); err != nil {
		t.Fatal(err)
	}
	ch.next(t, "paired")
	if len(ch.next(t, "devices")["devices"].([]any)) != 0 {
		t.Fatal("old peers retained")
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
	if err := a.configure(command{Op: "settings", Dir: dir, Auto: new(bool)}); err != nil {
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
func pairedEngines(t *testing.T) (*engine, *engine, events, events, protocol.DeviceInfo, protocol.DeviceInfo) {
	left, out := testEngine(t)
	right, in := testEngine(t)
	if _, err := right.store.Update(func(c *config.Config) { c.Token = left.store.Get().Token }); err != nil {
		t.Fatal(err)
	}
	l, _ := listen(t, left)
	r, _ := listen(t, right)
	left.updatePeers([]protocol.DeviceInfo{l, r})
	right.updatePeers([]protocol.DeviceInfo{l, r})
	for _, ch := range []events{out, in} {
		state := ch.next(t, "state")
		if state["qr"] != nil || state["version"] != version || state["lanReady"] == nil || len(ch.next(t, "devices")["devices"].([]any)) != 1 {
			t.Fatal("bad initial state")
		}
	}
	return left, right, out, in, l, r
}

func listen(t *testing.T, a *engine) (protocol.DeviceInfo, *http.Client) {
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, err := receiver.NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agg := a.newReceiver(cache)
	t.Cleanup(agg.Close)
	srv, err := lan.StartServer(0, cert, a.store.Get, agg, a.store)
	if err != nil {
		t.Fatal(err)
	}
	return listenClient(t, a, cert, srv)
}

func listenClient(t *testing.T, a *engine, cert *lan.CertBundle, srv *lan.Server) (protocol.DeviceInfo, *http.Client) {
	t.Helper()
	t.Cleanup(func() { a.stopTransfers(); _ = srv.Close(context.Background()) })
	srv.SetAuthenticatedClipboardProvider(a.authenticatedSnapshot)
	a.server = srv
	a.state()
	cfg := a.store.Get()
	leaf, err := x509.ParseCertificate(cert.TLSCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}, Timeout: 8 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	return protocol.DeviceInfo{DeviceID: cfg.DeviceID, Name: cfg.DeviceName, LANCertFP: cert.Fingerprint, LANAddrs: []string{fmt.Sprintf("127.0.0.1:%d", srv.Port())}}, client
}

// The progress timer may interleave with clipboard and status events.
func (ch events) completed(t *testing.T, direction string, count int) (event, []event) {
	t.Helper()
	var publish event
	started := map[any]bool{}
	var done []event
	statuses := 1
	if direction == "send" {
		statuses++
	}
	timeout := time.After(15 * time.Second)
	for statuses > 0 || len(done) < count {
		select {
		case <-timeout:
			t.Fatalf("timed out waiting for %s", direction)
		case ev := <-ch:
			switch ev["event"] {
			case "publish":
				publish = ev
			case "status":
				statuses--
			case "transfer":
				if ev["direction"] != direction || ev["target"] == "" || ev["id"] == "" {
					t.Fatalf("invalid transfer %v", ev)
				}
				switch ev["phase"] {
				case "running", "queued":
					if ev["phase"] == "queued" && (direction != "send" || ev["done"] != float64(0) || ev["pausable"] != false) {
						t.Fatalf("bad queued item %v", ev)
					}
					started[ev["id"]] = true
				case "success":
					if !started[ev["id"]] || ev["size"] != ev["done"] || ev["cancellable"] != false {
						t.Fatalf("unexpected completion %v", ev)
					}
					delete(started, ev["id"])
					done = append(done, ev)
				default:
					t.Fatalf("unexpected transfer %v", ev)
				}
			default:
				t.Fatalf("unexpected event %v", ev)
			}
		}
	}
	if direction == "receive" && publish != nil {
		ids, ok := publish["ids"].([]any)
		if !ok || len(ids) != count {
			t.Fatalf("unbound publication: %v", ids)
		}
		for _, ev := range done {
			index := int(ev["index"].(float64))
			if index < 0 || index >= len(ids) || ids[index] != ev["id"] || ev["auto"] != true {
				t.Fatal("clipboard outcome would attach to the wrong history record")
			}
		}
	}
	return publish, done
}

func TestLANRoundTrip(t *testing.T) {
	left, right, out, in, l, r := pairedEngines(t)
	left.send(command{Target: r.DeviceID, Kind: "text", Text: "来自 Mac"})
	_, sent := out.completed(t, "send", 1)
	published, receivedText := in.completed(t, "receive", 1)
	if published["text"] != "来自 Mac" || sent[0]["text"] != nil || receivedText[0]["text"] != "来自 Mac" {
		t.Fatal("unexpected text")
	}
	data := []byte("image payload")
	right.send(command{Target: l.DeviceID, Kind: "image", PNG: data})
	in.completed(t, "send", 1)
	ev, images := out.completed(t, "receive", 1)
	if ev["kind"] != "image" || images[0]["path"] != ev["paths"].([]any)[0] {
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
	_, sent = out.completed(t, "send", 2)
	published, saved := in.completed(t, "receive", 2)
	files := published["paths"].([]any)
	for i, path := range paths {
		if (sent[0]["path"] != path && sent[1]["path"] != path) || (saved[0]["path"] != files[i] && saved[1]["path"] != files[i]) {
			t.Fatal("unexpected path in history")
		}
	}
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
