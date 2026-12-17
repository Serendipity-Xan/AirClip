package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func nextControlEvent[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for control event")
	}
	var zero T
	return zero
}

func TestControlClientPresenceOnly(t *testing.T) {
	const addr = "127.0.0.1:18443"
	const token = "control-test-token"
	var requests, snapshots, frames atomic.Int32
	hello := make(chan protocol.WSHello, 1)
	pong := make(chan string, 1)
	closed := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/prefix/api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing auth")
		}
		if r.Header.Get("X-AirClip-Relay") != "" {
			t.Error("advertised relay v2")
		}
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		defer func() { closed <- struct{}{} }()
		var h protocol.WSHello
		if err := conn.ReadJSON(&h); err != nil {
			t.Error(err)
			return
		}
		hello <- h
		conn.SetPongHandler(func(data string) error { pong <- data; return nil })
		devices := []protocol.DeviceInfo{
			{DeviceID: h.DeviceID, Name: h.Name, Online: true},
			{DeviceID: "other", Name: h.Name, Online: true, LANAddrs: []string{addr}, LANCertFP: "peer-cert"},
		}
		offline := protocol.TransferMeta{
			TransferID: "offline", BatchID: "batch", BatchTotal: 1, Kind: protocol.KindFile,
			Filename: "test.bin", Size: 1, FromDeviceID: "other", ToDeviceID: h.DeviceID, Mode: protocol.ModeOffline,
		}
		stream := offline
		stream.TransferID, stream.Mode = "stream", protocol.ModeStream
		v2 := stream
		v2.TransferID, v2.RelayV, v2.ChunkSize = "streamv2", 2, relayChunkSize
		for _, msg := range []protocol.WSServerMessage{
			{Type: "welcome", Devices: devices, PendingItems: []protocol.TransferMeta{offline}},
			{Type: "incoming_transfer", Transfer: &stream},
			{Type: "incoming_transfer", Transfer: &v2},
			{Type: "p2p_offer", FromDeviceID: "other", SessionID: "s", Candidates: []string{"127.0.0.1:45678"}},
			{Type: "clipboard_pull_request", FromDeviceID: "other", RequestID: "clipboard"},
		} {
			if err := conn.WriteJSON(msg); err != nil {
				t.Error(err)
				return
			}
		}
		devices[1].Online = false
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "devices_updated", Devices: devices})
		_ = conn.WriteMessage(websocket.PingMessage, []byte("ping"))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			frames.Add(1)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		t.Errorf("unexpected content request %s %s", r.Method, r.URL.Path)
		_, _ = w.Write([]byte("x"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cfg := config.Config{DeviceID: "mac-test", DeviceName: "same", ServerURL: srv.URL + "/prefix/", Token: token}
	statuses := make(chan Status, 8)
	ing := &recordingIngestor{ch: make(chan struct{}, 4)}
	client := NewControlClient(Options{
		Platform:    protocol.PlatformMacOS,
		GetConfig:   func() config.Config { return cfg },
		GetLANAddrs: func() []string { return []string{addr} }, CertFP: "self-cert",
		OnStatusChange:     func(s Status) { statuses <- s },
		Ingestor:           ing,
		P2PSTUNServers:     []string{},
		P2PIncludeLoopback: true,
		P2PPunchTimeout:    100 * time.Millisecond,
		GetClipboard: func(string, bool, config.Config) protocol.ClipboardSnapshot {
			snapshots.Add(1)
			return protocol.ClipboardSnapshot{Kind: protocol.KindText, Body: []byte("x")}
		},
	})
	client.Start(t.Context())
	defer client.Close()
	if h := nextControlEvent(t, hello); h.Type != "hello" || h.Platform != protocol.PlatformMacOS || h.DeviceID != cfg.DeviceID || h.Name != cfg.DeviceName || h.LANCertFP != "self-cert" || len(h.LANAddrs) != 1 || h.LANAddrs[0] != addr {
		t.Errorf("wrong registration %+v", h)
	}
	if s := nextControlEvent(t, statuses); !s.Configured || !s.Connected || s.OnlinePeers != 1 || len(s.Devices) != 2 || s.Devices[1].LANCertFP != "peer-cert" {
		t.Errorf("wrong welcome %+v", s)
	}
	s := nextControlEvent(t, statuses)
	if !s.Connected || s.OnlinePeers != 0 || len(s.Devices) != 2 || s.Devices[1].Online || len(s.Devices[1].LANAddrs) != 1 {
		t.Fatalf("wrong update %+v", s)
	}
	if v := nextControlEvent(t, pong); v != "ping" {
		t.Errorf("unexpected pong %q", v)
	}
	s.Devices[1].LANAddrs[0] = "changed"
	snapshot := client.Status()
	if len(snapshot.Devices) != 2 || snapshot.Devices[1].LANAddrs[0] != addr {
		t.Fatal("status aliases callback")
	}
	snapshot.Devices[1].LANAddrs[0] = "changed"
	if client.Status().Devices[1].LANAddrs[0] != addr {
		t.Error("status aliases previous snapshot")
	}
	select {
	case <-ing.ch:
		t.Error("content ingested")
	case <-time.After(150 * time.Millisecond):
	}
	client.Close()
	nextControlEvent(t, closed)
	if requests.Load() != 0 || snapshots.Load() != 0 || frames.Load() != 0 {
		t.Errorf("content HTTP=%d clipboard=%d frames=%d", requests.Load(), snapshots.Load(), frames.Load())
	}
	if s := client.Status(); s.Connected || len(s.Devices) > 0 {
		t.Errorf("closed client still online %+v", s)
	}
}

func TestControlClientCancelStalledUpgrade(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	c := NewControlClient(Options{GetConfig: func() config.Config { return config.Config{ServerURL: srv.URL, Token: "test"} }})
	c.Start(t.Context())
	nextControlEvent(t, entered)
	done := make(chan struct{})
	go func() { c.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close blocked reading Upgrade response")
	}
}

func TestControlClientReconnect(t *testing.T) {
	const token = "control-test-secret"
	var attempts atomic.Int32
	statuses := make(chan Status, 8)
	logs := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var h protocol.WSHello
		if err := conn.ReadJSON(&h); err != nil {
			t.Error(err)
			return
		}
		n := attempts.Add(1)
		// Updates before the mandatory welcome cannot establish a connection.
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "devices_updated"})
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "welcome", Devices: []protocol.DeviceInfo{{DeviceID: fmt.Sprintf("peer%d", n), Online: true}}})
		if n == 1 {
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, token))
			return
		}
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	c := NewControlClient(Options{
		GetConfig:      func() config.Config { return config.Config{DeviceID: "mac", ServerURL: srv.URL, Token: token} },
		OnStatusChange: func(s Status) { statuses <- s },
		Logf:           func(format string, args ...any) { logs <- fmt.Sprintf(format, args...) },
	})
	c.Start(t.Context())
	defer c.Close()
	if s := nextControlEvent(t, statuses); !s.Connected || len(s.Devices) != 1 || s.Devices[0].DeviceID != "peer1" {
		t.Fatalf("unexpected first connection %+v", s)
	}
	if s := nextControlEvent(t, statuses); s.Connected || !s.Configured || s.OnlinePeers != 0 || len(s.Devices) != 0 || s.LastError == "" || strings.Contains(s.LastError, token) {
		t.Fatal("stale status or unsafe error after disconnect")
	}
	if strings.Contains(nextControlEvent(t, logs), token) {
		t.Fatal("logged server-supplied close text")
	}
	if s := nextControlEvent(t, statuses); !s.Connected || len(s.Devices) != 1 || s.Devices[0].DeviceID != "peer2" || s.LastError != "" {
		t.Fatalf("unexpected reconnect %+v", s)
	}
}

func TestControlClientSilentPeerExpires(t *testing.T) {
	// A live TCP connection and outbound LAN updates do not prove the server is responsive.
	const local = "127.0.0.1:19345"
	updates := make(chan protocol.WSUpdateLAN, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var h protocol.WSHello
		if conn.ReadJSON(&h) != nil {
			return
		}
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "welcome", Devices: []protocol.DeviceInfo{{DeviceID: "peer", Online: true}}})
		var update protocol.WSUpdateLAN
		if conn.ReadJSON(&update) == nil {
			updates <- update
		}
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	statuses := make(chan Status, 8)
	var reads atomic.Int32
	c := NewControlClient(Options{
		GetConfig: func() config.Config { return config.Config{DeviceID: "mac", ServerURL: srv.URL, Token: "test"} },
		CertFP:    "self-cert",
		GetLANAddrs: func() []string {
			if reads.Add(1) == 1 {
				return nil
			}
			return []string{local}
		},
		OnStatusChange: func(s Status) { statuses <- s },
	})
	c.readTimeout = time.Second
	c.lanInterval = 50 * time.Millisecond
	c.Start(t.Context())
	defer c.Close()
	if s := nextControlEvent(t, statuses); !s.Connected || s.OnlinePeers != 1 {
		t.Fatalf("unexpected welcome %+v", s)
	}
	if u := nextControlEvent(t, updates); u.Type != "update_lan" || u.LANCertFP != "self-cert" || len(u.LANAddrs) != 1 || u.LANAddrs[0] != local {
		t.Fatalf("unexpected LAN update %+v", u)
	}
	if s := nextControlEvent(t, statuses); s.Connected || s.LastError == "" || len(s.Devices) != 0 || s.OnlinePeers != 0 {
		t.Fatalf("stale status after heartbeat expired %+v", s)
	}
}

func TestControlClientCancelDropsBufferedEvents(t *testing.T) {
	sent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var h protocol.WSHello
		if conn.ReadJSON(&h) != nil {
			return
		}
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "welcome"})
		_ = conn.WriteJSON(protocol.WSServerMessage{Type: "devices_updated", Devices: []protocol.DeviceInfo{{DeviceID: "stale", Online: true}}})
		close(sent)
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	c := NewControlClient(Options{
		GetConfig: func() config.Config { return config.Config{DeviceID: "mac", ServerURL: srv.URL, Token: "old"} },
		OnStatusChange: func(Status) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.Start(ctx)
	defer c.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	nextControlEvent(t, entered)
	nextControlEvent(t, sent)
	cancel()
	unblock()
	c.Close()
	if calls.Load() != 1 || c.Status().Connected {
		t.Fatal("cancelled session delivered a buffered update")
	}
}

func TestControlClientDisconnectedAndUnauthorized(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "wrong key", http.StatusUnauthorized)
	}))
	defer srv.Close()
	var disconnected atomic.Bool
	disconnected.Store(true)
	statuses := make(chan Status, 8)
	c := NewControlClient(Options{
		GetConfig: func() config.Config {
			return config.Config{ServerURL: srv.URL, Token: "bad", Disconnect: disconnected.Load()}
		},
		OnStatusChange: func(s Status) { statuses <- s },
	})
	c.Start(t.Context())
	defer c.Close()
	if s := nextControlEvent(t, statuses); s.Connected || s.Configured || requests.Load() != 0 {
		t.Fatal("accessed server while disconnected")
	}
	disconnected.Store(false)
	c.NotifyConfigChanged()
	if s := nextControlEvent(t, statuses); s.Connected || !s.Configured || !strings.Contains(s.LastError, "认证失败") {
		t.Fatalf("unexpected authentication status %+v", s)
	}
	disconnected.Store(true)
	c.NotifyConfigChanged()
	if s := nextControlEvent(t, statuses); s.Connected || s.Configured || s.LastError != "" {
		t.Fatal("stale error after disconnect")
	}
	time.Sleep(initialBackoff + 100*time.Millisecond)
	if requests.Load() != 1 {
		t.Fatalf("disconnected client retried: %d requests", requests.Load())
	}
}
