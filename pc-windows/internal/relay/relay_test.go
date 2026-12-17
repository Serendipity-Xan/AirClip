package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

type recordingIngestor struct {
	mu    sync.Mutex
	items []struct {
		meta protocol.TransferMeta
		body string
	}
	ch chan struct{}
}

func (r *recordingIngestor) Ingest(meta protocol.TransferMeta, body io.Reader) (int64, error) {
	b, err := io.ReadAll(body)
	if err != nil {
		return int64(len(b)), err
	}
	r.mu.Lock()
	r.items = append(r.items, struct {
		meta protocol.TransferMeta
		body string
	}{meta: meta, body: string(b)})
	r.mu.Unlock()
	select {
	case r.ch <- struct{}{}:
	default:
	}
	return int64(len(b)), nil
}

func TestBuildWSURL(t *testing.T) {
	u, err := BuildWSURL("https://clip.example.com/airclip/")
	if err != nil || u != "wss://clip.example.com/airclip/api/v1/ws" {
		t.Fatalf("got %q err=%v", u, err)
	}
	u, err = BuildWSURL("http://127.0.0.1:18080")
	if err != nil || u != "ws://127.0.0.1:18080/api/v1/ws" {
		t.Fatalf("got %q err=%v", u, err)
	}
}

func TestRelayClientWelcomeOfflineAckAndIncomingStream(t *testing.T) {
	const token = "relay-test-token-0123456789abcdef"

	var ackMu sync.Mutex
	ackedIDs := make(map[string]bool)
	helloCh := make(chan protocol.WSHello, 1)

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-AirClip-Relay") != "2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		var hello protocol.WSHello
		if err := conn.ReadJSON(&hello); err != nil {
			return
		}
		helloCh <- hello

		// Send welcome with 1 offline pending item.
		_ = conn.WriteJSON(protocol.WSServerMessage{
			Type: "welcome",
			Devices: []protocol.DeviceInfo{
				{DeviceID: hello.DeviceID, Name: hello.Name, Platform: "windows", Online: true},
				{DeviceID: "and-1111", Name: "Xiaomi 14", Platform: "android", Online: true},
			},
			PendingItems: []protocol.TransferMeta{
				{
					TransferID:     "tr_off_1",
					BatchID:        "b_off_1",
					BatchIndex:     0,
					BatchTotal:     1,
					FromDeviceName: "Xiaomi 14",
					Kind:           protocol.KindText,
					Filename:       "clipboard.txt",
					Mode:           protocol.ModeOffline,
				},
			},
		})

		// Push an incoming stream transfer.
		_ = conn.WriteJSON(protocol.WSServerMessage{
			Type: "incoming_transfer",
			Transfer: &protocol.TransferMeta{
				TransferID:     "tr_stream_1",
				BatchID:        "b_stream_1",
				BatchIndex:     0,
				BatchTotal:     1,
				FromDeviceName: "Xiaomi 14",
				Kind:           protocol.KindText,
				Filename:       "clipboard.txt",
				Mode:           protocol.ModeStream,
			},
		})

		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})

	mux.HandleFunc("/api/v1/relay/pull/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/relay/pull/")
		switch id {
		case "tr_off_1":
			_, _ = w.Write([]byte("offline-hello"))
		case "tr_stream_1":
			_, _ = w.Write([]byte("stream-hello"))
		default:
			http.NotFound(w, r)
		}
	})

	mux.HandleFunc("/api/v1/relay/ack/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/relay/ack/")
		ackMu.Lock()
		ackedIDs[id] = true
		ackMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-abcd1234"
	cfg.DeviceName = "Test-PC"
	cfg.ServerURL = ts.URL
	cfg.Token = token

	ing := &recordingIngestor{ch: make(chan struct{}, 4)}
	client := NewClient(Options{
		GetConfig:   func() config.Config { return cfg },
		GetLANAddrs: func() []string { return []string{"192.168.1.50:18443"} },
		CertFP:      "abcdef0123456789",
		Ingestor:    ing,
	})

	ctx, cancel := context.WithCancel(context.Background())
	client.Start(ctx)
	defer func() {
		cancel()
		client.Close()
	}()

	select {
	case h := <-helloCh:
		if h.Type != "hello" || h.Platform != protocol.PlatformWindows || h.DeviceID != cfg.DeviceID || len(h.LANAddrs) != 1 || h.LANCertFP != "abcdef0123456789" {
			t.Fatalf("unexpected hello frame: %+v", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WS hello")
	}

	// Wait for both transfers to be ingested.
	deadline := time.After(3 * time.Second)
	for {
		ing.mu.Lock()
		n := len(ing.items)
		ing.mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-ing.ch:
		case <-deadline:
			t.Fatalf("timed out waiting for 2 relay pulls, got %d", n)
		}
	}

	// Wait briefly for offline ack request to complete.
	time.Sleep(150 * time.Millisecond)
	ackMu.Lock()
	offAcked := ackedIDs["tr_off_1"]
	streamAcked := ackedIDs["tr_stream_1"]
	ackMu.Unlock()

	if !offAcked {
		t.Fatal("expected offline transfer tr_off_1 to be acked")
	}
	if streamAcked {
		t.Fatal("stream transfer tr_stream_1 must not be acked")
	}
	if st := client.Status(); !st.Connected || st.OnlinePeers != 1 {
		t.Fatalf("unexpected relay status: %+v", st)
	}
}

func TestRelayClientHandlesP2POfferAndSendsAnswer(t *testing.T) {
	const token = "relay-p2p-offer-token-0123456789abcdef"

	answerCh := make(chan protocol.WSP2PAnswer, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		var hello protocol.WSHello
		if err := conn.ReadJSON(&hello); err != nil {
			return
		}
		_ = conn.WriteJSON(protocol.WSServerMessage{
			Type: "welcome",
			Devices: []protocol.DeviceInfo{
				{DeviceID: hello.DeviceID, Name: hello.Name, Platform: "windows", Online: true},
			},
		})

		// Push a p2p_offer frame over WS.
		_ = conn.WriteJSON(protocol.WSServerMessage{
			Type:         "p2p_offer",
			SessionID:    "p2p_ws_test_01",
			FromDeviceID: "and-sender-1",
			Candidates:   []string{"127.0.0.1:45678"},
		})

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var ans protocol.WSP2PAnswer
			if json.Unmarshal(raw, &ans) == nil && ans.Type == "p2p_answer" {
				answerCh <- ans
			}
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-p2p-recv"
	cfg.DeviceName = "Test-PC"
	cfg.ServerURL = ts.URL
	cfg.Token = token

	client := NewClient(Options{
		GetConfig:          func() config.Config { return cfg },
		GetLANAddrs:        func() []string { return nil },
		CertFP:             "abcdef",
		Ingestor:           &recordingIngestor{ch: make(chan struct{}, 2)},
		P2PSTUNServers:     []string{},
		P2PIncludeLoopback: true,
		P2PPunchTimeout:    250 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	client.Start(ctx)
	defer func() {
		cancel()
		client.Close()
	}()

	select {
	case ans := <-answerCh:
		if ans.SessionID != "p2p_ws_test_01" || len(ans.Candidates) == 0 {
			t.Fatalf("unexpected WSP2PAnswer: %+v", ans)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WSP2PAnswer")
	}
}
