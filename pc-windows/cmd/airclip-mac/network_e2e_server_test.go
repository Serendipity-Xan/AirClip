package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"github.com/gorilla/websocket"
)

const testPrefix = "/test/mac"

// Only the Mac goes through the recorder. The peer and the test's independent
// observations go straight to the real server, including the offline fixture.
type macRelayServer struct {
	t                                              *testing.T
	exe, dir, addr, token, wrongToken, base, proxy string
	cmd                                            *exec.Cmd
	client                                         *http.Client
	mu                                             sync.Mutex
	counts                                         map[string]int
}

func networkEventually(t *testing.T, label string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", label)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func newMacRelayServer(t *testing.T) *macRelayServer {
	t.Helper()
	exe := os.Getenv("AIRCLIP_RELAY_TEST")
	if exe == "" {
		t.Skip("set AIRCLIP_RELAY_TEST to locally built server")
	}
	exe, err := filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	s := &macRelayServer{t: t, exe: exe, dir: t.TempDir(), addr: addr, token: config.GenerateToken(), wrongToken: config.GenerateToken(),
		base: "http://" + addr + testPrefix, counts: make(map[string]int), client: &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}}
	t.Cleanup(s.stop)
	t.Cleanup(s.client.CloseIdleConnections)
	s.start()
	target, _ := url.Parse("http://" + addr)
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.ErrorLog = log.New(io.Discard, "", 0)
	rp.Transport = s.client.Transport
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record("requests")
		path, ok := strings.CutPrefix(r.URL.Path, testPrefix+"/api/v1/")
		auth := r.Header.Get("Authorization")
		if !ok || r.URL.RawQuery != "" || (auth != "Bearer "+s.token && auth != "Bearer "+s.wrongToken) {
			t.Error("invalid helper subpath, query or authorization")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := r.Method + " " + path
		switch key {
		case "GET ws":
			s.record(key)
			s.socket(w, r)
		case "POST routes", "GET server/config", "PUT server/config":
			if key == "POST routes" {
				body, err := io.ReadAll(r.Body)
				_ = r.Body.Close()
				if err != nil || bytes.Contains(body, []byte("local-alias")) || bytes.Contains(body, []byte(`"address"`)) || bytes.Contains(body, []byte(`"fingerprint"`)) {
					t.Error("private device fields in route sync")
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			s.record(key)
			rp.ServeHTTP(w, r)
		default:
			t.Error("helper sent a request outside the control API")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(proxy.Close)
	s.proxy = proxy.URL + testPrefix
	return s
}

func (s *macRelayServer) record(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[key]++
}

func (s *macRelayServer) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[key]
}

func (s *macRelayServer) start() {
	s.t.Helper()
	s.cmd = exec.Command(s.exe, "-listen", s.addr, "-base-path", testPrefix, "-data-dir", filepath.Join(s.dir, "data"), "-max-offline-mb", "50", "-offline-ttl", "2h")
	s.cmd.Dir = s.dir
	s.cmd.Env = append(isolatedEnv(s.dir), "AIRCLIP_TOKEN="+s.token)
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	networkEventually(s.t, "authenticated server ready", func() bool {
		req, _ := http.NewRequest("GET", s.base+"/api/v1/devices", nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, err := s.client.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
}

func (s *macRelayServer) stop() {
	if s.cmd != nil && s.cmd.Process != nil {
		if err := s.cmd.Process.Kill(); err != nil {
			s.t.Error(err)
		}
		s.cmd.Wait()
		s.cmd = nil
	}
}

func (s *macRelayServer) api(path string, dst any, fromTo ...string) {
	s.t.Helper()
	method, body, status := "GET", io.Reader(nil), http.StatusOK
	if len(fromTo) > 0 {
		method, body, status = "POST", strings.NewReader("fixture"), http.StatusAccepted
	}
	req, err := http.NewRequestWithContext(s.t.Context(), method, s.base+"/api/v1/"+path, body)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	if len(fromTo) > 0 {
		req.Header.Set(protocol.HeaderFromID, fromTo[0])
		req.Header.Set(protocol.HeaderToID, fromTo[1])
		// This offline fixture belongs to the test peer. The helper's own
		// recorder still rejects all content and grant endpoints.
		req.Header.Set(protocol.HeaderBatchID, transferID())
		req.Header.Set(protocol.HeaderBatchIndex, "0")
		req.Header.Set(protocol.HeaderBatchTotal, "1")
		req.Header.Set(protocol.HeaderKind, protocol.KindFile)
		req.Header.Set(protocol.HeaderSize, "7")
		pre, err := http.NewRequestWithContext(s.t.Context(), "POST", s.base+"/api/v1/relay/authorize", nil)
		if err != nil {
			s.t.Fatal(err)
		}
		pre.Header = req.Header.Clone()
		pre.Header.Set("X-AirClip-Storage", "allow")
		grant, err := s.client.Do(pre)
		if err != nil {
			s.t.Fatal(err)
		}
		defer grant.Body.Close()
		var auth struct {
			OK     bool
			Permit string
		}
		if grant.StatusCode != 200 || json.NewDecoder(grant.Body).Decode(&auth) != nil || !auth.OK || auth.Permit == "" {
			s.t.Fatal("offline fixture permit rejected", grant.StatusCode)
		}
		req.Header.Set("X-AirClip-Permit", auth.Permit)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		s.t.Fatalf("%s: HTTP %d", path, resp.StatusCode)
	}
	if err = json.NewDecoder(resp.Body).Decode(dst); err != nil {
		s.t.Fatal(err)
	}
}

func (s *macRelayServer) device(id string, online bool) protocol.DeviceInfo {
	s.t.Helper()
	var match protocol.DeviceInfo
	networkEventually(s.t, "server presence for "+id, func() bool {
		var got protocol.DevicesResponse
		s.api("devices", &got)
		for _, d := range got.Devices {
			if d.DeviceID == id && d.Online == online {
				match = d
				return true
			}
		}
		return false
	})
	return match
}

// Record WebSocket traffic as well as HTTP so that a P2P answer or a
// clipboard response cannot silently pass the HTTP allowlist. Preserve real
// hello/welcome and peer updates. Trigger a heartbeat without waiting for
// the production ping interval.
func (s *macRelayServer) socket(w http.ResponseWriter, r *http.Request) {
	d := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	headers := http.Header{}
	for _, key := range []string{"Authorization", "X-AirClip-Relay"} {
		headers.Set(key, r.Header.Get(key))
	}
	upstream, resp, err := d.DialContext(r.Context(), "ws://"+s.addr+r.URL.Path, headers)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			s.record("unauthorized")
			w.WriteHeader(resp.StatusCode)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var upgrader websocket.Upgrader
	mac, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		upstream.Close()
		return
	}
	mac.SetPongHandler(func(data string) error {
		if data == "probe" {
			s.record("pong")
		}
		return nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer upstream.Close()
		for {
			kind, b, err := mac.ReadMessage()
			if err != nil {
				return
			}
			var msg struct{ Type string }
			if json.Unmarshal(b, &msg) != nil || (msg.Type != "hello" && msg.Type != "update_lan" && msg.Type != "ping") {
				s.t.Error("unexpected helper WebSocket data message")
				return
			}
			if upstream.WriteMessage(kind, b) != nil {
				return
			}
		}
	}()
	defer func() { mac.Close(); upstream.Close(); <-done }()
	for {
		kind, b, err := upstream.ReadMessage()
		if err != nil || mac.WriteMessage(kind, b) != nil {
			return
		}
		var msg protocol.WSServerMessage
		if json.Unmarshal(b, &msg) != nil {
			s.t.Error("invalid server frame")
			return
		}
		if msg.Type == "welcome" {
			if len(msg.PendingItems) > 0 {
				s.record("pending welcome")
			}
			if mac.WriteControl(websocket.PingMessage, []byte("probe"), time.Now().Add(2*time.Second)) != nil {
				return
			}
		}
		s.record("received " + msg.Type)
	}
}

// Ask the real server to send a live notification. Cancel the sender as
// soon as the recorder sees the frame rather than waiting for a 20s timeout.
func (s *macRelayServer) notify(path, kind, from, to string) {
	s.t.Helper()
	body := "fixture"
	if path != "relay/push" {
		b, _ := json.Marshal(event{"from_device_id": from, "to_device_id": to, "session_id": "test-session", "candidates": []string{}})
		body = string(b)
	}
	ctx, cancel := context.WithCancel(s.t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", s.base+"/api/v1/"+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set(protocol.HeaderFromID, from)
	req.Header.Set(protocol.HeaderToID, to)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, _ := s.client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
	}()
	networkEventually(s.t, kind, func() bool { return s.count("received "+kind) > 0 })
	cancel()
	<-done
}
