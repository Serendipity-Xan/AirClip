package api_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/server/internal/api"
	"airclip/server/internal/config"
	"airclip/server/internal/protocol"
)

const testToken = "test-airclip-token-0123456789abcdef0123456789"

type testEnv struct {
	t      *testing.T
	srv    *api.Server
	ts     *httptest.Server
	cfg    *config.Config
	client *http.Client
}

func newTestEnv(t *testing.T, modifyCfg func(*config.Config)) *testEnv {
	t.Helper()
	cfg := &config.Config{
		Listen:               "127.0.0.1:0",
		Token:                testToken,
		DataDir:              t.TempDir(),
		MaxOfflineFileBytes:  config.DefaultMaxOfflineFileBytes,
		MaxOfflineTotalBytes: config.DefaultMaxOfflineTotalBytes,
		OfflineTTL:           config.DefaultOfflineTTL,
	}
	if modifyCfg != nil {
		modifyCfg(cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := api.NewServer(cfg, logger)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	// net/http stops tracking upgraded connections. Wait for their deferred
	// device-store writes before TempDir removes the isolated data directory.
	var sockets sync.WaitGroup
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			sockets.Add(1)
			defer sockets.Done()
		}
		srv.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		ts.CloseClientConnections()
		srv.Shutdown()
		ts.Close()
		sockets.Wait()
	})
	return &testEnv{
		t:      t,
		srv:    srv,
		ts:     ts,
		cfg:    cfg,
		client: ts.Client(),
	}
}

func (e *testEnv) wsURL(path string) string {
	return "ws" + strings.TrimPrefix(e.ts.URL, "http") + path
}

func (e *testEnv) dialWS(path string, useHeaderAuth bool) (*websocket.Conn, *http.Response, error) {
	u := e.wsURL(path)
	hdr := http.Header{}
	if useHeaderAuth {
		hdr.Set("Authorization", "Bearer "+e.cfg.Token)
	} else {
		if strings.Contains(u, "?") {
			u += "&token=" + url.QueryEscape(e.cfg.Token)
		} else {
			u += "?token=" + url.QueryEscape(e.cfg.Token)
		}
	}
	return websocket.DefaultDialer.Dial(u, hdr)
}

func (e *testEnv) connectDeviceWS(deviceID, name, platform string, lanAddrs []string, fp string) (*websocket.Conn, protocol.WSWelcomeMessage) {
	e.t.Helper()
	conn, resp, err := e.dialWS("/api/v1/ws", true)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		e.t.Fatalf("dialWS(%s) failed (status=%d): %v", deviceID, status, err)
	}
	e.t.Cleanup(func() { _ = conn.Close() })

	hello := protocol.WSClientMessage{
		Type:      "hello",
		DeviceID:  deviceID,
		Name:      name,
		Platform:  platform,
		LanAddrs:  lanAddrs,
		LanCertFP: fp,
	}
	if err := conn.WriteJSON(hello); err != nil {
		e.t.Fatalf("write hello: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var welcome protocol.WSWelcomeMessage
	if err := conn.ReadJSON(&welcome); err != nil {
		e.t.Fatalf("read welcome: %v", err)
	}
	if welcome.Type != "welcome" {
		e.t.Fatalf("expected welcome frame, got %q", welcome.Type)
	}
	return conn, welcome
}

func (e *testEnv) registerHTTPDevice(req protocol.RegisterDeviceRequest) protocol.DevicesResponse {
	e.t.Helper()
	body, _ := json.Marshal(req)
	httpReq, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/api/v1/devices/register", bytes.NewReader(body))
	httpReq.Header.Set("Authorization", "Bearer "+e.cfg.Token)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(httpReq)
	if err != nil {
		e.t.Fatalf("register HTTP device: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		e.t.Fatalf("register status=%d body=%s", resp.StatusCode, string(b))
	}
	var out protocol.DevicesResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		e.t.Fatalf("decode register response: %v", err)
	}
	return out
}

func TestHealthAndAuthRejection(t *testing.T) {
	env := newTestEnv(t, nil)

	// 1. Health check requires no auth.
	resp, err := env.client.Get(env.ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("health GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", resp.StatusCode)
	}
	var health protocol.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if protocol.Version != "1.6.0" {
		t.Fatalf("protocol.Version = %q, want 1.6.0", protocol.Version)
	}
	if !health.OK || health.Version != protocol.Version {
		t.Fatalf("unexpected health response: %+v", health)
	}

	// 2. Protected HTTP endpoints reject missing/wrong tokens with 401.
	protected := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/devices"},
		{http.MethodPost, "/api/v1/devices/register"},
		{http.MethodPost, "/api/v1/p2p/offer"},
		{http.MethodPost, "/api/v1/relay/authorize"},
		{http.MethodPost, "/api/v1/relay/commit/tr_01"},
		{http.MethodPost, "/api/v1/relay/push"},
		{http.MethodPost, "/api/v1/relay/multipart/init"},
		{http.MethodPut, "/api/v1/relay/multipart/tr_abc/0"},
		{http.MethodPost, "/api/v1/relay/multipart/tr_abc/complete"},
		{http.MethodGet, "/api/v1/relay/pending?device_id=and-11223344"},
		{http.MethodGet, "/api/v1/relay/outgoing?device_id=and-11223344"},
		{http.MethodDelete, "/api/v1/relay/outgoing/tr_01?device_id=and-11223344"},
		{http.MethodGet, "/api/v1/relay/pull/tr_abc"},
		{http.MethodDelete, "/api/v1/relay/ack/tr_abc"},
	}
	for _, tc := range protected {
		for _, authHeader := range []string{"", "Bearer wrong-token", "Basic dXNlcjpwYXNz"} {
			req, _ := http.NewRequest(tc.method, env.ts.URL+tc.path, nil)
			if authHeader != "" {
				req.Header.Set("Authorization", authHeader)
			}
			r, err := env.client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.path, err)
			}
			var errResp protocol.ErrorResponse
			_ = json.NewDecoder(r.Body).Decode(&errResp)
			_ = r.Body.Close()
			if r.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s auth=%q status=%d, want 401", tc.method, tc.path, authHeader, r.StatusCode)
			}
			if errResp.OK || errResp.Code != protocol.ErrCodeUnauthorized {
				t.Errorf("%s %s auth=%q errResp=%+v, want UNAUTHORIZED", tc.method, tc.path, authHeader, errResp)
			}
		}
	}

	// 3. WebSocket rejects missing/wrong token with 401.
	_, wsResp, err := websocket.DefaultDialer.Dial(env.wsURL("/api/v1/ws?token=bad"), nil)
	if err == nil {
		t.Fatalf("expected WS dial with bad token to fail")
	}
	if wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected WS 401 status, got %v", wsResp)
	}

	// 4. WebSocket succeeds with query ?token=<token>.
	conn, wsResp, err := env.dialWS("/api/v1/ws", false)
	if err != nil {
		t.Fatalf("expected WS query token auth to succeed, err=%v resp=%v", err, wsResp)
	}
	_ = conn.Close()
}

func TestBasePathStripping(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.BasePath = "/airclip"
	})

	// Works WITH /airclip prefix.
	r1, err := env.client.Get(env.ts.URL + "/airclip/api/v1/health")
	if err != nil || r1.StatusCode != http.StatusOK {
		t.Fatalf("prefixed health failed: err=%v resp=%v", err, r1)
	}
	_ = r1.Body.Close()

	// Works WITHOUT /airclip prefix (when Nginx already stripped it).
	r2, err := env.client.Get(env.ts.URL + "/api/v1/health")
	if err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("unprefixed health failed: err=%v resp=%v", err, r2)
	}
	_ = r2.Body.Close()

	// WS works WITH /airclip prefix.
	conn, _, err := env.dialWS("/airclip/api/v1/ws", true)
	if err != nil {
		t.Fatalf("prefixed WS failed: %v", err)
	}
	_ = conn.Close()
}

func TestDeviceRegistrationAndWSSignaling(t *testing.T) {
	env := newTestEnv(t, nil)

	// Register Android device via HTTP.
	regResp := env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "and-11223344",
		Name:     "Xiaomi 14",
		Platform: "android",
	})
	if !regResp.OK || len(regResp.Devices) != 1 || regResp.Devices[0].Online {
		t.Fatalf("unexpected register response: %+v", regResp)
	}

	// Connect Windows PC #1 via WS -> welcome lists both devices & empty pending_items array.
	pc1, welcome1 := env.connectDeviceWS("win-pc1", "Office-PC", "windows", []string{"192.168.1.10:18443"}, "fp1")
	if len(welcome1.Devices) != 2 {
		t.Fatalf("welcome1 devices = %d, want 2", len(welcome1.Devices))
	}
	if welcome1.PendingItems == nil || len(welcome1.PendingItems) != 0 {
		t.Fatalf("expected non-nil empty pending_items, got %#v", welcome1.PendingItems)
	}

	// Connect Windows PC #2 -> PC #1 receives devices_updated showing PC #2 online.
	pc2, _ := env.connectDeviceWS("win-pc2", "Home-PC", "windows", []string{"192.168.1.20:18443"}, "fp2")

	_ = pc1.SetReadDeadline(time.Now().Add(5 * time.Second))
	var upd1 protocol.WSDevicesUpdatedMessage
	if err := pc1.ReadJSON(&upd1); err != nil {
		t.Fatalf("pc1 read devices_updated on pc2 join: %v", err)
	}
	if upd1.Type != "devices_updated" || len(upd1.Devices) != 3 {
		t.Fatalf("unexpected devices_updated: %+v", upd1)
	}

	// PC #2 sends update_lan -> PC #1 receives updated LAN info.
	if err := pc2.WriteJSON(protocol.WSClientMessage{
		Type:      "update_lan",
		LanAddrs:  []string{"10.0.0.5:18443", "192.168.1.20:18443"},
		LanCertFP: "fp2-new",
	}); err != nil {
		t.Fatalf("pc2 write update_lan: %v", err)
	}

	_ = pc1.SetReadDeadline(time.Now().Add(5 * time.Second))
	var upd2 protocol.WSDevicesUpdatedMessage
	if err := pc1.ReadJSON(&upd2); err != nil {
		t.Fatalf("pc1 read devices_updated on update_lan: %v", err)
	}
	foundUpdated := false
	for _, d := range upd2.Devices {
		if d.DeviceID == "win-pc2" && len(d.LanAddrs) == 2 && d.LanCertFP == "fp2-new" {
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatalf("expected updated LAN info for win-pc2, got %+v", upd2.Devices)
	}

	// PC #2 disconnects -> PC #1 receives devices_updated showing win-pc2 offline.
	_ = pc2.Close()
	_ = pc1.SetReadDeadline(time.Now().Add(5 * time.Second))
	var upd3 protocol.WSDevicesUpdatedMessage
	if err := pc1.ReadJSON(&upd3); err != nil {
		t.Fatalf("pc1 read devices_updated on pc2 disconnect: %v", err)
	}
	for _, d := range upd3.Devices {
		if d.DeviceID == "win-pc2" && d.Online {
			t.Fatalf("expected win-pc2 to be offline after disconnect, got %+v", d)
		}
	}

	// Reconnect replacement safety: open a second connection for win-pc1 while first is still open.
	pc1New, _ := env.connectDeviceWS("win-pc1", "Office-PC", "windows", []string{"192.168.1.10:18443"}, "fp1")
	defer pc1New.Close()

	// Wait briefly for old connection teardown goroutine to run.
	time.Sleep(100 * time.Millisecond)
	d, ok := env.srv.DeviceStore().Get("win-pc1")
	if !ok || !d.Online {
		t.Fatalf("expected win-pc1 to remain online after replacement reconnect, got ok=%v d=%+v", ok, d)
	}
}

func TestOnlineLiveStreamingRelay(t *testing.T) {
	env := newTestEnv(t, nil)

	pcConn, _ := env.connectDeviceWS("win-target", "My-PC", "windows", []string{"192.168.1.105:18443"}, "fp")

	// Prepare a 4 MiB random payload.
	const payloadSize = 4 * 1024 * 1024
	payload := make([]byte, payloadSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	fromName := "小米 14 Pro"
	filename := "截图+100%中文%20.png" // legacy desktop PathEscape leaves '+' intact

	type pushResult struct {
		status int
		resp   protocol.RelayPushResponse
		body   string
		err    error
	}
	pushDone := make(chan pushResult, 1)

	// Start upload in background goroutine (will block until receiver pulls & reads full stream).
	go func() {
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderFromID, "and-11223344")
		req.Header.Set(protocol.HeaderFromName, url.QueryEscape(fromName))
		req.Header.Set(protocol.HeaderToID, "win-target")
		req.Header.Set(protocol.HeaderBatchID, "b_batch_01")
		req.Header.Set(protocol.HeaderBatchIndex, "1")
		req.Header.Set(protocol.HeaderBatchTotal, "3")
		req.Header.Set(protocol.HeaderKind, protocol.KindImage)
		req.Header.Set(protocol.HeaderFilename, url.PathEscape(filename))
		req.Header.Set(protocol.HeaderMime, "image/png")
		req.Header.Set(protocol.HeaderSize, strconv.Itoa(payloadSize))

		resp, err := env.client.Do(req)
		if err != nil {
			pushDone <- pushResult{err: err}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out protocol.RelayPushResponse
		_ = json.Unmarshal(raw, &out)
		pushDone <- pushResult{status: resp.StatusCode, resp: out, body: string(raw)}
	}()

	// Receiver reads incoming_transfer over WS.
	_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var incoming protocol.WSIncomingTransferMessage
	if err := pcConn.ReadJSON(&incoming); err != nil {
		t.Fatalf("read incoming_transfer: %v", err)
	}
	if incoming.Type != "incoming_transfer" {
		t.Fatalf("expected incoming_transfer, got %q", incoming.Type)
	}
	meta := incoming.Transfer
	if meta.Mode != protocol.ModeStream {
		t.Fatalf("mode = %q, want stream", meta.Mode)
	}
	if meta.FromDeviceName != fromName {
		t.Errorf("FromDeviceName = %q, want %q", meta.FromDeviceName, fromName)
	}
	if meta.Filename != filename {
		t.Errorf("Filename = %q, want %q", meta.Filename, filename)
	}
	if meta.BatchID != "b_batch_01" || meta.BatchIndex != 1 || meta.BatchTotal != 3 {
		t.Errorf("unexpected batch meta: %+v", meta)
	}

	// Verify push has NOT returned yet before pull begins.
	select {
	case res := <-pushDone:
		t.Fatalf("push returned prematurely before pull: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}

	// Receiver pulls live stream.
	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+meta.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull GET: %v", err)
	}
	defer pullResp.Body.Close()

	if pullResp.StatusCode != http.StatusOK {
		t.Fatalf("pull status = %d, want 200", pullResp.StatusCode)
	}
	if got := protocol.DecodeHeaderValue(pullResp.Header.Get(protocol.HeaderFilename)); got != filename {
		t.Errorf("pull filename header decoded = %q, want %q", got, filename)
	}
	if got := protocol.DecodeHeaderValue(pullResp.Header.Get(protocol.HeaderFromName)); got != fromName {
		t.Errorf("pull from_name header decoded = %q, want %q", got, fromName)
	}
	if got := pullResp.Header.Get(protocol.HeaderBatchIndex); got != "1" {
		t.Errorf("pull batch_index = %q, want 1", got)
	}
	if got := pullResp.Header.Get(protocol.HeaderBatchTotal); got != "3" {
		t.Errorf("pull batch_total = %q, want 3", got)
	}

	h := sha256.New()
	n, err := io.Copy(h, pullResp.Body)
	if err != nil {
		t.Fatalf("read pulled stream: %v", err)
	}
	if n != payloadSize {
		t.Fatalf("pulled bytes = %d, want %d", n, payloadSize)
	}
	if hex.EncodeToString(h.Sum(nil)) != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("SHA-256 mismatch on streamed payload")
	}

	// Sender now receives 200 OK.
	select {
	case res := <-pushDone:
		if res.err != nil {
			t.Fatalf("push err: %v", res.err)
		}
		if res.status != http.StatusOK {
			t.Fatalf("push status = %d body=%s, want 200", res.status, res.body)
		}
		if !res.resp.OK || res.resp.Mode != protocol.ModeStream || res.resp.Bytes != payloadSize || res.resp.TransferID != meta.TransferID {
			t.Fatalf("unexpected push response: %+v", res.resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for push 200 OK")
	}

	// Zero disk usage verification: offline spool directory must be completely empty.
	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil {
		t.Fatalf("ReadDir offline: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 offline files for live stream, found %d", len(entries))
	}

	// Second pull for the consumed stream must return 404.
	pull2Req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+meta.TransferID, nil)
	pull2Req.Header.Set("Authorization", "Bearer "+testToken)
	pull2Resp, err := env.client.Do(pull2Req)
	if err != nil {
		t.Fatalf("second pull: %v", err)
	}
	_ = pull2Resp.Body.Close()
	if pull2Resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second pull status = %d, want 404", pull2Resp.StatusCode)
	}
}

func TestOfflineSpoolReconnectPullAck(t *testing.T) {
	env := newTestEnv(t, nil)

	// Register target device (offline).
	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "win-offline",
		Name:     "Sleeping-PC",
		Platform: "windows",
	})

	const payloadSize = 2 * 1024 * 1024 // 2 MiB <= 50 MiB
	payload := make([]byte, payloadSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	// Push while target is offline -> 202 Accepted.
	req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.HeaderFromID, "and-phone")
	req.Header.Set(protocol.HeaderFromName, url.QueryEscape("Pixel 9"))
	req.Header.Set(protocol.HeaderToID, "win-offline")
	req.Header.Set(protocol.HeaderBatchID, "b_off_1")
	req.Header.Set(protocol.HeaderBatchIndex, "0")
	req.Header.Set(protocol.HeaderBatchTotal, "1")
	req.Header.Set(protocol.HeaderKind, protocol.KindFile)
	req.Header.Set(protocol.HeaderFilename, url.PathEscape("archive.zip"))
	req.Header.Set(protocol.HeaderMime, "application/zip")
	req.Header.Set(protocol.HeaderSize, strconv.Itoa(payloadSize))
	authorizeStorage(t, env.client, req)

	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("offline push: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("offline push status = %d body=%s, want 202", resp.StatusCode, string(b))
	}
	var pushOut protocol.RelayPushResponse
	if err := json.NewDecoder(resp.Body).Decode(&pushOut); err != nil {
		t.Fatalf("decode offline push response: %v", err)
	}
	if !pushOut.OK || pushOut.Mode != protocol.ModeOffline || pushOut.Bytes != payloadSize {
		t.Fatalf("unexpected offline push response: %+v", pushOut)
	}

	// Verify spool files exist on disk.
	binPath := filepath.Join(env.srv.OfflineStore().Dir(), pushOut.TransferID+".bin")
	metaPath := filepath.Join(env.srv.OfflineStore().Dir(), pushOut.TransferID+".meta.json")
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("expected offline .bin file on disk: %v", err)
	}
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("expected offline .meta.json file on disk: %v", err)
	}

	// Target reconnects via WS -> welcome contains pending_items.
	conn, welcome := env.connectDeviceWS("win-offline", "Sleeping-PC", "windows", nil, "")
	if len(welcome.PendingItems) != 1 {
		t.Fatalf("expected 1 pending item in welcome, got %d", len(welcome.PendingItems))
	}
	item := welcome.PendingItems[0]
	if item.TransferID != pushOut.TransferID || item.Mode != protocol.ModeOffline || item.Size != payloadSize || item.Filename != "archive.zip" {
		t.Fatalf("unexpected pending item: %+v", item)
	}

	// Pull offline file.
	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+item.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull offline: %v", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, pullResp.Body)
	_ = pullResp.Body.Close()
	if err != nil || pullResp.StatusCode != http.StatusOK || n != payloadSize {
		t.Fatalf("pull offline failed: status=%d n=%d err=%v", pullResp.StatusCode, n, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("offline payload SHA-256 mismatch")
	}

	// Acknowledge transfer -> deletes files from disk immediately.
	ackReq, _ := http.NewRequest(http.MethodDelete, env.ts.URL+"/api/v1/relay/ack/"+item.TransferID, nil)
	ackReq.Header.Set("Authorization", "Bearer "+testToken)
	ackResp, err := env.client.Do(ackReq)
	if err != nil {
		t.Fatalf("ack DELETE: %v", err)
	}
	var ackOut protocol.AckResponse
	_ = json.NewDecoder(ackResp.Body).Decode(&ackOut)
	_ = ackResp.Body.Close()
	if ackResp.StatusCode != http.StatusOK || !ackOut.OK {
		t.Fatalf("unexpected ack response: status=%d out=%+v", ackResp.StatusCode, ackOut)
	}

	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Fatalf("expected .bin file deleted after ack, stat err=%v", err)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("expected .meta.json file deleted after ack, stat err=%v", err)
	}

	// Subsequent pull returns 404.
	pull2Req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+item.TransferID, nil)
	pull2Req.Header.Set("Authorization", "Bearer "+testToken)
	pull2Resp, err := env.client.Do(pull2Req)
	if err != nil {
		t.Fatalf("pull after ack: %v", err)
	}
	_ = pull2Resp.Body.Close()
	if pull2Resp.StatusCode != http.StatusNotFound {
		t.Fatalf("pull after ack status = %d, want 404", pull2Resp.StatusCode)
	}

	// Reconnect -> pending_items is empty.
	_ = conn.Close()
	_, welcome2 := env.connectDeviceWS("win-offline", "Sleeping-PC", "windows", nil, "")
	if len(welcome2.PendingItems) != 0 {
		t.Fatalf("expected 0 pending items after ack, got %d", len(welcome2.PendingItems))
	}
}

func TestOfflineTooLargeRejection(t *testing.T) {
	// Use a 1 MiB cap for fast test execution while also testing both header & streaming enforcement.
	const limit = 1 * 1024 * 1024
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.MaxOfflineFileBytes = limit
		cfg.MaxOfflineTotalBytes = 4 * limit
	})

	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "win-offline",
		Name:     "Offline-PC",
		Platform: "windows",
	})

	// Case 1: Declared X-AirClip-Size > limit (fast-fail header check, even with 50MB+ default conceptually).
	req1, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", bytes.NewReader([]byte("small")))
	req1.Header.Set("Authorization", "Bearer "+testToken)
	req1.Header.Set(protocol.HeaderToID, "win-offline")
	req1.Header.Set(protocol.HeaderKind, protocol.KindVideo)
	req1.Header.Set(protocol.HeaderFilename, "big.mp4")
	req1.Header.Set(protocol.HeaderSize, strconv.FormatInt(limit+1, 10))

	authorizeStorage(t, env.client, req1)
	resp1, err := env.client.Do(req1)
	if err != nil {
		t.Fatalf("req1 push: %v", err)
	}
	var errOut1 protocol.ErrorResponse
	_ = json.NewDecoder(resp1.Body).Decode(&errOut1)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusConflict || errOut1.Code != protocol.ErrCodeTargetOfflineTooLarge {
		t.Fatalf("declared oversize: status=%d out=%+v, want 409 TARGET_OFFLINE_TOO_LARGE", resp1.StatusCode, errOut1)
	}

	// Case 2: Unknown size (chunked streaming upload with X-AirClip-Size: -1) exceeding limit -> aborted mid-stream!
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("A"), 64*1024)
		for written := 0; written < limit+256*1024; written += len(chunk) {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		_ = pw.Close()
	}()
	req2, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", pr)
	req2.ContentLength = -1
	req2.Header.Set("Authorization", "Bearer "+testToken)
	req2.Header.Set(protocol.HeaderToID, "win-offline")
	req2.Header.Set(protocol.HeaderKind, protocol.KindVideo)
	req2.Header.Set(protocol.HeaderFilename, "streamed_big.mp4")
	req2.Header.Set(protocol.HeaderSize, "-1")

	authorizeStorage(t, env.client, req2)
	resp2, err := env.client.Do(req2)
	if err != nil {
		t.Fatalf("req2 push: %v", err)
	}
	var errOut2 protocol.ErrorResponse
	_ = json.NewDecoder(resp2.Body).Decode(&errOut2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict || errOut2.Code != protocol.ErrCodeTargetOfflineTooLarge {
		t.Fatalf("chunked oversize: status=%d out=%+v, want 409 TARGET_OFFLINE_TOO_LARGE", resp2.StatusCode, errOut2)
	}

	// Verify zero leftover files in offline directory.
	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil {
		t.Fatalf("ReadDir offline: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 leftover temp/spool files after 409 rejection, got %d", len(entries))
	}
}

func TestOfflineQuotaFullAndTTLEviction(t *testing.T) {
	const fileCap = 512 * 1024
	const poolCap = 1024 * 1024
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.MaxOfflineFileBytes = fileCap
		cfg.MaxOfflineTotalBytes = poolCap
		cfg.OfflineTTL = time.Hour
	})

	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "win-offline",
		Name:     "Offline-PC",
		Platform: "windows",
	})

	pushBytes := func(n int) (*http.Response, error) {
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", bytes.NewReader(bytes.Repeat([]byte("X"), n)))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderToID, "win-offline")
		req.Header.Set(protocol.HeaderKind, protocol.KindFile)
		req.Header.Set(protocol.HeaderFilename, "part.bin")
		req.Header.Set(protocol.HeaderSize, strconv.Itoa(n))
		authorizeStorage(t, env.client, req)
		return env.client.Do(req)
	}

	// Fill pool to 100% (2 * 512 KiB = 1 MiB).
	for i := 0; i < 2; i++ {
		r, err := pushBytes(fileCap)
		if err != nil || r.StatusCode != http.StatusAccepted {
			t.Fatalf("upload %d failed: err=%v resp=%v", i, err, r)
		}
		_ = r.Body.Close()
	}

	// Third upload hits 507 OFFLINE_QUOTA_FULL.
	r3, err := pushBytes(1024)
	if err != nil {
		t.Fatalf("upload 3: %v", err)
	}
	var errOut protocol.ErrorResponse
	_ = json.NewDecoder(r3.Body).Decode(&errOut)
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusInsufficientStorage || errOut.Code != protocol.ErrCodeOfflineQuotaFull {
		t.Fatalf("expected 507 OFFLINE_QUOTA_FULL, got status=%d out=%+v", r3.StatusCode, errOut)
	}

	// Advance OfflineStore clock past TTL -> expired items evicted automatically on next upload.
	future := time.Now().Add(2 * time.Hour)
	env.srv.OfflineStore().SetClock(func() time.Time { return future })

	r4, err := pushBytes(1024)
	if err != nil {
		t.Fatalf("upload 4 after TTL: %v", err)
	}
	_ = r4.Body.Close()
	if r4.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 after TTL eviction, got %d", r4.StatusCode)
	}
}

func TestTargetNotFound(t *testing.T) {
	env := newTestEnv(t, nil)

	req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", strings.NewReader("hello"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.HeaderToID, "does-not-exist")
	req.Header.Set(protocol.HeaderKind, protocol.KindText)
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("push to unknown target: %v", err)
	}
	var errOut protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&errOut)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || errOut.Code != protocol.ErrCodeTargetNotFound {
		t.Fatalf("expected 404 TARGET_NOT_FOUND, got status=%d out=%+v", resp.StatusCode, errOut)
	}
}

func TestOnlineReceiverTimeout(t *testing.T) {
	env := newTestEnv(t, nil)
	env.srv.SetReceiverTimeout(250 * time.Millisecond)

	pcConn, _ := env.connectDeviceWS("win-slow", "Slow-PC", "windows", nil, "")

	// Drain incoming_transfer on WS without calling /pull.
	gotIncoming := make(chan protocol.WSIncomingTransferMessage, 1)
	go func() {
		var msg protocol.WSIncomingTransferMessage
		_ = pcConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := pcConn.ReadJSON(&msg); err == nil {
			gotIncoming <- msg
		}
	}()

	req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", strings.NewReader("timed-out-payload"))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.HeaderToID, "win-slow")
	req.Header.Set(protocol.HeaderKind, protocol.KindText)
	req.Header.Set(protocol.HeaderSize, "17")

	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("push timeout test: %v", err)
	}
	var errOut protocol.ErrorResponse
	_ = json.NewDecoder(resp.Body).Decode(&errOut)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusGatewayTimeout || errOut.Code != protocol.ErrCodeReceiverTimeout {
		t.Fatalf("expected 504 RECEIVER_TIMEOUT, got status=%d out=%+v", resp.StatusCode, errOut)
	}

	select {
	case msg := <-gotIncoming:
		if msg.Type != "incoming_transfer" {
			t.Errorf("expected incoming_transfer, got %+v", msg)
		}
	case <-time.After(time.Second):
		t.Errorf("receiver never got incoming_transfer signal")
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	cfg := &config.Config{
		Listen:               "127.0.0.1:0",
		Token:                testToken,
		DataDir:              dataDir,
		MaxOfflineFileBytes:  config.DefaultMaxOfflineFileBytes,
		MaxOfflineTotalBytes: config.DefaultMaxOfflineTotalBytes,
		OfflineTTL:           config.DefaultOfflineTTL,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Boot #1: register a device and spool an offline payload.
	srv1, err := api.NewServer(cfg, logger)
	if err != nil {
		t.Fatalf("NewServer #1: %v", err)
	}
	ts1 := httptest.NewServer(srv1.Handler())
	client1 := ts1.Client()

	body, _ := json.Marshal(protocol.RegisterDeviceRequest{
		DeviceID:  "win-persist",
		Name:      "Persist-PC",
		Platform:  "windows",
		LanAddrs:  []string{"192.168.1.50:18443"},
		LanCertFP: "abcdef0123456789",
	})
	regReq, _ := http.NewRequest(http.MethodPost, ts1.URL+"/api/v1/devices/register", bytes.NewReader(body))
	regReq.Header.Set("Authorization", "Bearer "+testToken)
	regResp, err := client1.Do(regReq)
	if err != nil || regResp.StatusCode != http.StatusOK {
		t.Fatalf("register #1 failed: err=%v resp=%v", err, regResp)
	}
	_ = regResp.Body.Close()

	pushReq, _ := http.NewRequest(http.MethodPost, ts1.URL+"/api/v1/relay/push", strings.NewReader("persisted-clipboard-text"))
	pushReq.Header.Set("Authorization", "Bearer "+testToken)
	pushReq.Header.Set(protocol.HeaderToID, "win-persist")
	pushReq.Header.Set(protocol.HeaderKind, protocol.KindText)
	pushReq.Header.Set(protocol.HeaderFilename, "clipboard.txt")
	authorizeStorage(t, client1, pushReq)
	pushResp, err := client1.Do(pushReq)
	if err != nil || pushResp.StatusCode != http.StatusAccepted {
		t.Fatalf("offline push #1 failed: err=%v resp=%v", err, pushResp)
	}
	var pushOut protocol.RelayPushResponse
	_ = json.NewDecoder(pushResp.Body).Decode(&pushOut)
	_ = pushResp.Body.Close()

	srv1.Shutdown()
	ts1.Close()

	// Boot #2 on the exact same DataDir: verify device and offline transfer survived restart.
	srv2, err := api.NewServer(cfg, logger)
	if err != nil {
		t.Fatalf("NewServer #2: %v", err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	defer func() {
		srv2.Shutdown()
		ts2.Close()
	}()

	dev, ok := srv2.DeviceStore().Get("win-persist")
	if !ok || dev.Online || dev.Name != "Persist-PC" || len(dev.LanAddrs) != 1 {
		t.Fatalf("unexpected reloaded device: ok=%v dev=%+v", ok, dev)
	}

	pullReq, _ := http.NewRequest(http.MethodGet, ts2.URL+"/api/v1/relay/pull/"+pushOut.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := ts2.Client().Do(pullReq)
	if err != nil || pullResp.StatusCode != http.StatusOK {
		t.Fatalf("pull after restart failed: err=%v resp=%v", err, pullResp)
	}
	got, _ := io.ReadAll(pullResp.Body)
	_ = pullResp.Body.Close()
	if gotSrc := pullResp.Header.Get(protocol.HeaderSyncSource); gotSrc != protocol.SyncSourceShare {
		t.Fatalf("reloaded pull %s = %q, want %q", protocol.HeaderSyncSource, gotSrc, protocol.SyncSourceShare)
	}
	if string(got) != "persisted-clipboard-text" {
		t.Fatalf("reloaded payload = %q, want %q", string(got), "persisted-clipboard-text")
	}
}

func TestOnlineStreamReceiverAbort(t *testing.T) {
	env := newTestEnv(t, nil)
	pcConn, _ := env.connectDeviceWS("win-abort", "Abort-PC", "windows", nil, "")

	// Stream a continuous payload that only stops when pipe breaks.
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("Z"), 64*1024)
		for i := 0; i < 64; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		_ = pw.Close()
	}()

	pushStatusCh := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", pr)
		req.ContentLength = -1
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderToID, "win-abort")
		req.Header.Set(protocol.HeaderKind, protocol.KindFile)
		req.Header.Set(protocol.HeaderFilename, "abort.bin")
		req.Header.Set(protocol.HeaderSize, "-1")
		resp, err := env.client.Do(req)
		if err != nil {
			pushStatusCh <- -1
			return
		}
		_ = resp.Body.Close()
		pushStatusCh <- resp.StatusCode
	}()

	_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var incoming protocol.WSIncomingTransferMessage
	if err := pcConn.ReadJSON(&incoming); err != nil {
		t.Fatalf("read incoming_transfer: %v", err)
	}

	// Receiver pulls only 1024 bytes and aborts connection abruptly.
	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+incoming.Transfer.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull GET: %v", err)
	}
	buf := make([]byte, 1024)
	_, _ = io.ReadFull(pullResp.Body, buf)
	_ = pullResp.Body.Close()

	select {
	case status := <-pushStatusCh:
		if status == http.StatusOK {
			t.Fatalf("expected non-200 status when receiver aborts mid-stream, got 200")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("push handler deadlocked after receiver aborted mid-stream")
	}
}

func TestRelayPendingAndClipboardSyncSource(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.OfflineTTL = time.Hour
	})

	// Register an HTTP-only offline Android device.
	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "and-11223344",
		Name:     "Xiaomi 14",
		Platform: "android",
	})

	// 1. Validation errors for missing/invalid device_id on GET /api/v1/relay/pending.
	for _, query := range []string{
		"",
		"?device_id=",
		"?device_id=../escape",
		"?device_id=bad%20id",
		"?device_id=dev$1",
		"?device_id=" + strings.Repeat("a", 129),
	} {
		req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending"+query, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("pending query=%q: %v", query, err)
		}
		var errOut protocol.ErrorResponse
		_ = json.NewDecoder(resp.Body).Decode(&errOut)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || errOut.Code != protocol.ErrCodeBadRequest {
			t.Fatalf("pending query=%q: status=%d out=%+v, want 400 BAD_REQUEST", query, resp.StatusCode, errOut)
		}
	}

	// 2. Unauthorized request on GET /api/v1/relay/pending returns 401.
	unauthReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending?device_id=and-11223344", nil)
	unauthResp, err := env.client.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth pending: %v", err)
	}
	var unauthErr protocol.ErrorResponse
	_ = json.NewDecoder(unauthResp.Body).Decode(&unauthErr)
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized || unauthErr.Code != protocol.ErrCodeUnauthorized {
		t.Fatalf("unauth pending: status=%d out=%+v, want 401 UNAUTHORIZED", unauthResp.StatusCode, unauthErr)
	}

	// 3. Empty pending returns non-nil JSON array [].
	getPending := func(deviceID string) (protocol.RelayPendingResponse, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending?device_id="+url.QueryEscape(deviceID), nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("GET pending: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET pending status=%d body=%s, want 200", resp.StatusCode, string(raw))
		}
		var out protocol.RelayPendingResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode pending: %v (raw=%s)", err, string(raw))
		}
		return out, string(raw)
	}

	emptyOut, emptyRaw := getPending("and-11223344")
	if !emptyOut.OK || emptyOut.Items == nil || len(emptyOut.Items) != 0 {
		t.Fatalf("expected empty non-nil items, got %+v raw=%s", emptyOut, emptyRaw)
	}
	if !strings.Contains(emptyRaw, `"items":[]`) {
		t.Fatalf("expected JSON \"items\":[], got raw=%s", emptyRaw)
	}

	// 4. Invalid X-AirClip-Sync-Source on push returns 400.
	badSrcReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", strings.NewReader("bad"))
	badSrcReq.Header.Set("Authorization", "Bearer "+testToken)
	badSrcReq.Header.Set(protocol.HeaderToID, "and-11223344")
	badSrcReq.Header.Set(protocol.HeaderKind, protocol.KindText)
	badSrcReq.Header.Set(protocol.HeaderSyncSource, "unknown_source")
	badSrcResp, err := env.client.Do(badSrcReq)
	if err != nil {
		t.Fatalf("push invalid sync_source: %v", err)
	}
	var badSrcErr protocol.ErrorResponse
	_ = json.NewDecoder(badSrcResp.Body).Decode(&badSrcErr)
	_ = badSrcResp.Body.Close()
	if badSrcResp.StatusCode != http.StatusBadRequest || badSrcErr.Code != protocol.ErrCodeBadRequest {
		t.Fatalf("invalid sync_source: status=%d out=%+v, want 400 BAD_REQUEST", badSrcResp.StatusCode, badSrcErr)
	}

	// 5. Push an offline clipboard sync item, then wait >1s and push a default ("share") item.
	pushOffline := func(body, filename, syncSource string) protocol.RelayPushResponse {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderFromID, "win-pc1")
		req.Header.Set(protocol.HeaderFromName, url.QueryEscape("My-PC"))
		req.Header.Set(protocol.HeaderToID, "and-11223344")
		req.Header.Set(protocol.HeaderKind, protocol.KindText)
		req.Header.Set(protocol.HeaderFilename, filename)
		if syncSource != "" {
			req.Header.Set(protocol.HeaderSyncSource, syncSource)
		}
		authorizeStorage(t, env.client, req)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("offline push: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("offline push status=%d body=%s, want 202", resp.StatusCode, string(raw))
		}
		var out protocol.RelayPushResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode push response: %v", err)
		}
		return out
	}

	clipPush := pushOffline("copied from PC clipboard", "clipboard.txt", protocol.SyncSourceClipboard)
	time.Sleep(1100 * time.Millisecond)
	sharePush := pushOffline("shared manually", "note.txt", "")

	// 6. GET /api/v1/relay/pending returns items sorted by created_at ascending with sync_source intact.
	pendingOut, _ := getPending("and-11223344")
	if !pendingOut.OK || len(pendingOut.Items) != 2 {
		t.Fatalf("expected 2 pending items, got %+v", pendingOut)
	}
	if pendingOut.Items[0].TransferID != clipPush.TransferID {
		t.Fatalf("expected oldest item first (%s), got %s", clipPush.TransferID, pendingOut.Items[0].TransferID)
	}
	if pendingOut.Items[0].SyncSource != protocol.SyncSourceClipboard {
		t.Fatalf("item[0].SyncSource = %q, want %q", pendingOut.Items[0].SyncSource, protocol.SyncSourceClipboard)
	}
	if pendingOut.Items[1].TransferID != sharePush.TransferID {
		t.Fatalf("expected second item (%s), got %s", sharePush.TransferID, pendingOut.Items[1].TransferID)
	}
	if pendingOut.Items[1].SyncSource != protocol.SyncSourceShare {
		t.Fatalf("item[1].SyncSource = %q, want %q", pendingOut.Items[1].SyncSource, protocol.SyncSourceShare)
	}
	if pendingOut.Items[0].CreatedAt > pendingOut.Items[1].CreatedAt {
		t.Fatalf("items not sorted by created_at ascending: %d > %d", pendingOut.Items[0].CreatedAt, pendingOut.Items[1].CreatedAt)
	}

	// 7. Pull clipboard item and verify X-AirClip-Sync-Source header & payload.
	pullAndCheck := func(transferID, wantSyncSource, wantBody string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+transferID, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("pull %s: %v", transferID, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("pull %s status=%d body=%s, want 200", transferID, resp.StatusCode, string(raw))
		}
		if got := resp.Header.Get(protocol.HeaderSyncSource); got != wantSyncSource {
			t.Fatalf("pull %s header %s = %q, want %q", transferID, protocol.HeaderSyncSource, got, wantSyncSource)
		}
		if string(raw) != wantBody {
			t.Fatalf("pull %s body = %q, want %q", transferID, string(raw), wantBody)
		}
	}

	pullAndCheck(clipPush.TransferID, protocol.SyncSourceClipboard, "copied from PC clipboard")
	pullAndCheck(sharePush.TransferID, protocol.SyncSourceShare, "shared manually")

	// 8. Ack both items and verify GET /api/v1/relay/pending becomes [].
	for _, id := range []string{clipPush.TransferID, sharePush.TransferID} {
		ackReq, _ := http.NewRequest(http.MethodDelete, env.ts.URL+"/api/v1/relay/ack/"+id, nil)
		ackReq.Header.Set("Authorization", "Bearer "+testToken)
		ackResp, err := env.client.Do(ackReq)
		if err != nil {
			t.Fatalf("ack %s: %v", id, err)
		}
		_ = ackResp.Body.Close()
		if ackResp.StatusCode != http.StatusOK {
			t.Fatalf("ack %s status=%d, want 200", id, ackResp.StatusCode)
		}
	}

	afterAckOut, afterAckRaw := getPending("and-11223344")
	if !afterAckOut.OK || afterAckOut.Items == nil || len(afterAckOut.Items) != 0 || !strings.Contains(afterAckRaw, `"items":[]`) {
		t.Fatalf("expected empty items [] after ack, got out=%+v raw=%s", afterAckOut, afterAckRaw)
	}

	// 9. Incremental clipboard coalescing: multiple offline clipboard texts keep only the latest,
	// while explicit share texts/files are all preserved.
	staleClip := pushOffline("stale clipboard 1", "clipboard.txt", protocol.SyncSourceClipboard)
	keptShare := pushOffline("explicit share kept", "share.txt", protocol.SyncSourceShare)
	latestClip := pushOffline("latest clipboard 2", "clipboard.txt", protocol.SyncSourceClipboard)

	coalescedOut, _ := getPending("and-11223344")
	if !coalescedOut.OK || len(coalescedOut.Items) != 2 {
		t.Fatalf("expected 2 items after clipboard coalescing (1 share + 1 latest clip), got %+v", coalescedOut.Items)
	}
	seenIDs := map[string]bool{}
	for _, it := range coalescedOut.Items {
		seenIDs[it.TransferID] = true
	}
	if seenIDs[staleClip.TransferID] {
		t.Fatalf("expected stale clipboard item %s evicted, but still present", staleClip.TransferID)
	}
	if !seenIDs[keptShare.TransferID] || !seenIDs[latestClip.TransferID] {
		t.Fatalf("expected keptShare (%s) and latestClip (%s) present, got %+v", keptShare.TransferID, latestClip.TransferID, seenIDs)
	}
	pullAndCheck(latestClip.TransferID, protocol.SyncSourceClipboard, "latest clipboard 2")

	// 10. Expired offline items are omitted by GET /api/v1/relay/pending.
	future := time.Now().Add(2 * time.Hour)
	env.srv.OfflineStore().SetClock(func() time.Time { return future })
	expiredOut, expiredRaw := getPending("and-11223344")
	if !expiredOut.OK || len(expiredOut.Items) != 0 || !strings.Contains(expiredRaw, `"items":[]`) {
		t.Fatalf("expected expired items omitted, got out=%+v raw=%s", expiredOut, expiredRaw)
	}
}

func TestOnlineStreamClipboardSyncSource(t *testing.T) {
	env := newTestEnv(t, nil)
	pcConn, _ := env.connectDeviceWS("win-clip", "Clip-PC", "windows", nil, "")

	const payload = "live clipboard text from phone"
	pushDone := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderFromID, "and-11223344")
		req.Header.Set(protocol.HeaderToID, "win-clip")
		req.Header.Set(protocol.HeaderKind, protocol.KindText)
		req.Header.Set(protocol.HeaderFilename, "clipboard.txt")
		req.Header.Set(protocol.HeaderSyncSource, protocol.SyncSourceClipboard)
		resp, err := env.client.Do(req)
		if err != nil {
			pushDone <- -1
			return
		}
		_ = resp.Body.Close()
		pushDone <- resp.StatusCode
	}()

	_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var incoming protocol.WSIncomingTransferMessage
	if err := pcConn.ReadJSON(&incoming); err != nil {
		t.Fatalf("read incoming_transfer: %v", err)
	}
	if incoming.Transfer.SyncSource != protocol.SyncSourceClipboard {
		t.Fatalf("incoming_transfer sync_source = %q, want %q", incoming.Transfer.SyncSource, protocol.SyncSourceClipboard)
	}

	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+incoming.Transfer.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull live stream: %v", err)
	}
	gotBody, _ := io.ReadAll(pullResp.Body)
	_ = pullResp.Body.Close()
	if pullResp.StatusCode != http.StatusOK {
		t.Fatalf("pull status = %d, want 200", pullResp.StatusCode)
	}
	if got := pullResp.Header.Get(protocol.HeaderSyncSource); got != protocol.SyncSourceClipboard {
		t.Fatalf("pull header %s = %q, want %q", protocol.HeaderSyncSource, got, protocol.SyncSourceClipboard)
	}
	if string(gotBody) != payload {
		t.Fatalf("pull body = %q, want %q", string(gotBody), payload)
	}

	select {
	case status := <-pushDone:
		if status != http.StatusOK {
			t.Fatalf("push status = %d, want 200", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for live clipboard push completion")
	}
}

func TestP2POfferAnswerOfflineAndTimeout(t *testing.T) {
	env := newTestEnv(t, nil)
	env.srv.SetP2POfferTimeout(250 * time.Millisecond)

	postOffer := func(req protocol.P2POfferRequest) (*http.Response, []byte) {
		t.Helper()
		rawReq, _ := json.Marshal(req)
		httpReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/p2p/offer", bytes.NewReader(rawReq))
		httpReq.Header.Set("Authorization", "Bearer "+testToken)
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(httpReq)
		if err != nil {
			t.Fatalf("POST /api/v1/p2p/offer: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, body
	}

	// 1. Invalid session_id -> 400 BAD_REQUEST.
	badResp, badBody := postOffer(protocol.P2POfferRequest{
		SessionID:    "../evil",
		FromDeviceID: "and-11223344",
		ToDeviceID:   "win-p2p",
		Candidates:   []string{"198.51.100.4:5000"},
	})
	var badErr protocol.ErrorResponse
	_ = json.Unmarshal(badBody, &badErr)
	if badResp.StatusCode != http.StatusBadRequest || badErr.Code != protocol.ErrCodeBadRequest {
		t.Fatalf("invalid session_id: status=%d body=%s, want 400 BAD_REQUEST", badResp.StatusCode, string(badBody))
	}

	// 2. Target offline -> immediate 409 TARGET_OFFLINE.
	offResp, offBody := postOffer(protocol.P2POfferRequest{
		SessionID:    "p2p_offline_1",
		FromDeviceID: "and-11223344",
		ToDeviceID:   "win-p2p",
		Candidates:   []string{"198.51.100.3:54321"},
	})
	var offErr protocol.ErrorResponse
	_ = json.Unmarshal(offBody, &offErr)
	if offResp.StatusCode != http.StatusConflict || offErr.Code != protocol.ErrCodeTargetOffline {
		t.Fatalf("offline offer: status=%d body=%s, want 409 TARGET_OFFLINE", offResp.StatusCode, string(offBody))
	}

	// 3. Connect target over WS -> happy path offer/answer round-trip.
	pcConn, _ := env.connectDeviceWS("win-p2p", "P2P-PC", "windows", []string{"192.168.1.105:18443"}, "fp")

	type offerResult struct {
		status int
		body   []byte
	}
	happyDone := make(chan offerResult, 1)
	go func() {
		r, b := postOffer(protocol.P2POfferRequest{
			SessionID:    "p2p_happy_012345",
			FromDeviceID: "and-11223344",
			ToDeviceID:   "win-p2p",
			Candidates:   []string{"198.51.100.30:54321", "192.168.1.5:54321"},
		})
		happyDone <- offerResult{status: r.StatusCode, body: b}
	}()

	_ = pcConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var wsOffer protocol.WSP2POfferMessage
	if err := pcConn.ReadJSON(&wsOffer); err != nil {
		t.Fatalf("read ws p2p_offer: %v", err)
	}
	if wsOffer.Type != "p2p_offer" || wsOffer.SessionID != "p2p_happy_012345" || wsOffer.FromDeviceID != "and-11223344" || len(wsOffer.Candidates) != 2 {
		t.Fatalf("unexpected ws p2p_offer: %+v", wsOffer)
	}

	wantAnswerCandidates := []string{"203.0.113.10:6043", "192.168.1.105:59941"}
	if err := pcConn.WriteJSON(protocol.WSClientMessage{
		Type:       "p2p_answer",
		SessionID:  wsOffer.SessionID,
		Candidates: wantAnswerCandidates,
	}); err != nil {
		t.Fatalf("write ws p2p_answer: %v", err)
	}

	select {
	case res := <-happyDone:
		if res.status != http.StatusOK {
			t.Fatalf("happy offer status=%d body=%s, want 200", res.status, string(res.body))
		}
		var out protocol.P2POfferResponse
		if err := json.Unmarshal(res.body, &out); err != nil {
			t.Fatalf("decode happy offer resp: %v", err)
		}
		if !out.OK || out.SessionID != "p2p_happy_012345" || len(out.Candidates) != 2 ||
			out.Candidates[0] != wantAnswerCandidates[0] || out.Candidates[1] != wantAnswerCandidates[1] {
			t.Fatalf("unexpected happy offer resp: %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for happy P2P offer response")
	}

	// 4. Online target ignores offer -> 504 P2P_TIMEOUT.
	go func() {
		var ignored protocol.WSP2POfferMessage
		_ = pcConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_ = pcConn.ReadJSON(&ignored)
	}()

	timeoutResp, timeoutBody := postOffer(protocol.P2POfferRequest{
		SessionID:    "p2p_timeout_01",
		FromDeviceID: "and-11223344",
		ToDeviceID:   "win-p2p",
		Candidates:   []string{"198.51.100.30:55555"},
	})
	var timeoutErr protocol.ErrorResponse
	_ = json.Unmarshal(timeoutBody, &timeoutErr)
	if timeoutResp.StatusCode != http.StatusGatewayTimeout || timeoutErr.Code != protocol.ErrCodeP2PTimeout {
		t.Fatalf("timeout offer: status=%d body=%s, want 504 P2P_TIMEOUT", timeoutResp.StatusCode, string(timeoutBody))
	}
}

func TestOnlineMultipartParallelOutOfOrder(t *testing.T) {
	env := newTestEnv(t, nil)
	pcConn, _ := env.connectDeviceWS("win-mp-online", "MP-PC", "windows", nil, "")

	const (
		chunkSize  = 512 * 1024
		chunkCount = 6
		lastSize   = 123456
		totalSize  = (chunkCount-1)*chunkSize + lastSize
	)
	payload := make([]byte, totalSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	// 1. Init multipart upload.
	initReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/init", nil)
	initReq.Header.Set("Authorization", "Bearer "+testToken)
	initReq.Header.Set(protocol.HeaderFromID, "and-11223344")
	initReq.Header.Set(protocol.HeaderFromName, url.QueryEscape("Xiaomi 14"))
	initReq.Header.Set(protocol.HeaderToID, "win-mp-online")
	initReq.Header.Set(protocol.HeaderBatchID, "b_mp_online")
	initReq.Header.Set(protocol.HeaderBatchIndex, "0")
	initReq.Header.Set(protocol.HeaderBatchTotal, "1")
	initReq.Header.Set(protocol.HeaderKind, protocol.KindVideo)
	initReq.Header.Set(protocol.HeaderFilename, url.PathEscape("clip_4k.mp4"))
	initReq.Header.Set(protocol.HeaderMime, "video/mp4")
	initReq.Header.Set(protocol.HeaderSize, strconv.Itoa(totalSize))
	initReq.Header.Set(protocol.HeaderChunkSize, strconv.Itoa(chunkSize))
	initReq.Header.Set(protocol.HeaderChunkCount, strconv.Itoa(chunkCount))

	initResp, err := env.client.Do(initReq)
	if err != nil {
		t.Fatalf("multipart init: %v", err)
	}
	var initOut protocol.MultipartInitResponse
	if err := json.NewDecoder(initResp.Body).Decode(&initOut); err != nil {
		_ = initResp.Body.Close()
		t.Fatalf("decode multipart init: %v", err)
	}
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || !initOut.OK || initOut.Mode != protocol.ModeStream ||
		initOut.ChunkSize != chunkSize || initOut.ChunkCount != chunkCount || initOut.TransferID == "" {
		t.Fatalf("unexpected multipart init response: status=%d out=%+v", initResp.StatusCode, initOut)
	}

	// 2. Receiver immediately gets WS incoming_transfer and begins pulling.
	_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var incoming protocol.WSIncomingTransferMessage
	if err := pcConn.ReadJSON(&incoming); err != nil {
		t.Fatalf("read incoming_transfer: %v", err)
	}
	if incoming.Type != "incoming_transfer" || incoming.Transfer.TransferID != initOut.TransferID || incoming.Transfer.Mode != protocol.ModeStream {
		t.Fatalf("unexpected incoming_transfer: %+v", incoming)
	}

	type pullRes struct {
		n    int64
		hash string
		err  error
	}
	pullDone := make(chan pullRes, 1)
	go func() {
		pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+initOut.TransferID, nil)
		pullReq.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(pullReq)
		if err != nil {
			pullDone <- pullRes{err: err}
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			pullDone <- pullRes{err: io.ErrUnexpectedEOF}
			return
		}
		h := sha256.New()
		n, err := io.Copy(h, resp.Body)
		pullDone <- pullRes{n: n, hash: hex.EncodeToString(h.Sum(nil)), err: err}
	}()

	// 3. Concurrently upload all 6 chunks out of order: [5, 2, 0, 4, 1, 3].
	order := []int{5, 2, 0, 4, 1, 3}
	var wg sync.WaitGroup
	errCh := make(chan error, chunkCount)
	for _, idx := range order {
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			start := chunkIdx * chunkSize
			end := start + chunkSize
			if end > len(payload) {
				end = len(payload)
			}
			chunk := payload[start:end]

			req, _ := http.NewRequest(
				http.MethodPut,
				env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/"+strconv.Itoa(chunkIdx),
				bytes.NewReader(chunk),
			)
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := env.client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(resp.Body)
				errCh <- &httpError{status: resp.StatusCode, body: string(raw)}
				return
			}
			var out protocol.MultipartChunkResponse
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				errCh <- err
				return
			}
			if !out.OK || out.ChunkIndex != chunkIdx || out.Bytes != int64(len(chunk)) {
				errCh <- &httpError{status: resp.StatusCode, body: "unexpected chunk response"}
			}
		}(idx)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("parallel chunk upload failed: %v", err)
	}

	// 4. Complete multipart upload -> 200 OK stream.
	compReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/complete", nil)
	compReq.Header.Set("Authorization", "Bearer "+testToken)
	compResp, err := env.client.Do(compReq)
	if err != nil {
		t.Fatalf("multipart complete: %v", err)
	}
	var compOut protocol.RelayPushResponse
	compBody, _ := io.ReadAll(compResp.Body)
	_ = compResp.Body.Close()
	_ = json.Unmarshal(compBody, &compOut)
	if compResp.StatusCode != http.StatusOK || !compOut.OK || compOut.Mode != protocol.ModeStream || compOut.Bytes != totalSize {
		t.Fatalf("multipart complete: status=%d body=%s, want 200 stream bytes=%d", compResp.StatusCode, string(compBody), totalSize)
	}

	// 5. Verify pulled stream byte-exact SHA-256 match and zero disk usage.
	select {
	case res := <-pullDone:
		if res.err != nil {
			t.Fatalf("pull error: %v", res.err)
		}
		if res.n != totalSize {
			t.Fatalf("pulled bytes = %d, want %d", res.n, totalSize)
		}
		if res.hash != hex.EncodeToString(wantHash[:]) {
			t.Fatalf("SHA-256 mismatch: got %s want %s", res.hash, hex.EncodeToString(wantHash[:]))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for pull completion")
	}

	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil {
		t.Fatalf("ReadDir offline: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 offline files for online multipart stream, found %d", len(entries))
	}
}

func TestOfflineMultipartParallelPendingPullAckAndJanitor(t *testing.T) {
	env := newTestEnv(t, nil)

	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "win-mp-offline",
		Name:     "Offline-MP-PC",
		Platform: "windows",
	})

	const (
		chunkSize  = 512 * 1024
		chunkCount = 6
		lastSize   = 77777
		totalSize  = (chunkCount-1)*chunkSize + lastSize
	)
	payload := make([]byte, totalSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	// 1. Init offline multipart upload -> 200 OK with mode=offline.
	initReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/init", nil)
	initReq.Header.Set("Authorization", "Bearer "+testToken)
	initReq.Header.Set(protocol.HeaderFromID, "and-phone")
	initReq.Header.Set(protocol.HeaderFromName, url.QueryEscape("Pixel 9"))
	initReq.Header.Set(protocol.HeaderToID, "win-mp-offline")
	initReq.Header.Set(protocol.HeaderKind, protocol.KindFile)
	initReq.Header.Set(protocol.HeaderFilename, url.PathEscape("bundle.tar.gz"))
	initReq.Header.Set(protocol.HeaderMime, "application/gzip")
	initReq.Header.Set(protocol.HeaderSize, strconv.Itoa(totalSize))
	initReq.Header.Set(protocol.HeaderChunkSize, strconv.Itoa(chunkSize))
	initReq.Header.Set(protocol.HeaderChunkCount, strconv.Itoa(chunkCount))

	authorizeStorage(t, env.client, initReq)
	initResp, err := env.client.Do(initReq)
	if err != nil {
		t.Fatalf("offline multipart init: %v", err)
	}
	var initOut protocol.MultipartInitResponse
	_ = json.NewDecoder(initResp.Body).Decode(&initOut)
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || !initOut.OK || initOut.Mode != protocol.ModeOffline {
		t.Fatalf("offline multipart init: status=%d out=%+v", initResp.StatusCode, initOut)
	}

	// 2. Completing before chunks arrive -> 400 BAD_REQUEST.
	earlyReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/complete", nil)
	earlyReq.Header.Set("Authorization", "Bearer "+testToken)
	earlyResp, err := env.client.Do(earlyReq)
	if err != nil {
		t.Fatalf("early complete: %v", err)
	}
	_ = earlyResp.Body.Close()
	if earlyResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("early complete status = %d, want 400", earlyResp.StatusCode)
	}

	// 3. Upload 6 chunks concurrently out-of-order.
	order := []int{5, 2, 0, 4, 1, 3}
	var wg sync.WaitGroup
	errCh := make(chan error, chunkCount)
	for _, idx := range order {
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			start := chunkIdx * chunkSize
			end := start + chunkSize
			if end > len(payload) {
				end = len(payload)
			}
			chunk := payload[start:end]
			req, _ := http.NewRequest(
				http.MethodPut,
				env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/"+strconv.Itoa(chunkIdx),
				bytes.NewReader(chunk),
			)
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := env.client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(resp.Body)
				errCh <- &httpError{status: resp.StatusCode, body: string(raw)}
			}
		}(idx)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("offline parallel chunk upload failed: %v", err)
	}

	// 4. Complete -> 202 Accepted.
	compReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/complete", nil)
	compReq.Header.Set("Authorization", "Bearer "+testToken)
	compResp, err := env.client.Do(compReq)
	if err != nil {
		t.Fatalf("offline complete: %v", err)
	}
	compBody, _ := io.ReadAll(compResp.Body)
	_ = compResp.Body.Close()
	var compOut protocol.RelayPushResponse
	_ = json.Unmarshal(compBody, &compOut)
	if compResp.StatusCode != http.StatusAccepted || !compOut.OK || compOut.Mode != protocol.ModeOffline || compOut.Bytes != totalSize {
		t.Fatalf("offline complete: status=%d body=%s, want 202 offline bytes=%d", compResp.StatusCode, string(compBody), totalSize)
	}

	// 5. GET /api/v1/relay/pending lists the committed offline item.
	pendReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending?device_id=win-mp-offline", nil)
	pendReq.Header.Set("Authorization", "Bearer "+testToken)
	pendResp, err := env.client.Do(pendReq)
	if err != nil {
		t.Fatalf("GET pending: %v", err)
	}
	var pendOut protocol.RelayPendingResponse
	_ = json.NewDecoder(pendResp.Body).Decode(&pendOut)
	_ = pendResp.Body.Close()
	if pendResp.StatusCode != http.StatusOK || !pendOut.OK || len(pendOut.Items) != 1 || pendOut.Items[0].TransferID != initOut.TransferID || pendOut.Items[0].Size != totalSize {
		t.Fatalf("unexpected pending: status=%d out=%+v", pendResp.StatusCode, pendOut)
	}

	// 6. Pull and verify SHA-256.
	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+initOut.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull offline multipart: %v", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, pullResp.Body)
	_ = pullResp.Body.Close()
	if err != nil || pullResp.StatusCode != http.StatusOK || n != totalSize {
		t.Fatalf("pull failed: status=%d n=%d err=%v", pullResp.StatusCode, n, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("offline multipart SHA-256 mismatch")
	}

	// 7. Ack deletes files immediately.
	ackReq, _ := http.NewRequest(http.MethodDelete, env.ts.URL+"/api/v1/relay/ack/"+initOut.TransferID, nil)
	ackReq.Header.Set("Authorization", "Bearer "+testToken)
	ackResp, err := env.client.Do(ackReq)
	if err != nil {
		t.Fatalf("ack offline multipart: %v", err)
	}
	_ = ackResp.Body.Close()
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack status = %d, want 200", ackResp.StatusCode)
	}

	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil {
		t.Fatalf("ReadDir offline: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 offline files after ack, found %d", len(entries))
	}

	// 8. Abandoned multipart session janitor cleanup deletes leftover temp file.
	env.srv.SetMultipartIdleTTL(20 * time.Millisecond)
	abInitReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/init", nil)
	abInitReq.Header.Set("Authorization", "Bearer "+testToken)
	abInitReq.Header.Set(protocol.HeaderToID, "win-mp-offline")
	abInitReq.Header.Set(protocol.HeaderKind, protocol.KindFile)
	abInitReq.Header.Set(protocol.HeaderFilename, "abandoned.bin")
	abInitReq.Header.Set(protocol.HeaderChunkSize, strconv.Itoa(64*1024))
	abInitReq.Header.Set(protocol.HeaderChunkCount, "2")
	abInitReq.Header.Set(protocol.HeaderSize, "-1")
	authorizeStorage(t, env.client, abInitReq)
	abResp, err := env.client.Do(abInitReq)
	if err != nil {
		t.Fatalf("abandoned init: %v", err)
	}
	var abOut protocol.MultipartInitResponse
	_ = json.NewDecoder(abResp.Body).Decode(&abOut)
	_ = abResp.Body.Close()
	if abResp.StatusCode != http.StatusOK {
		t.Fatalf("abandoned init status = %d, want 200", abResp.StatusCode)
	}

	time.Sleep(40 * time.Millisecond)
	if removed := env.srv.CleanExpiredMultipart(); removed != 1 {
		t.Fatalf("CleanExpiredMultipart() = %d, want 1", removed)
	}
	entries, err = os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil {
		t.Fatalf("ReadDir after janitor: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 leftover temp files after janitor, found %d", len(entries))
	}
}

func TestOnlineMultipartBackpressureAndOfflineOversize(t *testing.T) {
	// Part 1: Offline multipart rejects declared size > MaxOfflineFileBytes with 409 TARGET_OFFLINE_TOO_LARGE.
	const offlineCap = 1 * 1024 * 1024
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.MaxOfflineFileBytes = offlineCap
		cfg.MaxOfflineTotalBytes = 4 * offlineCap
	})
	env.registerHTTPDevice(protocol.RegisterDeviceRequest{
		DeviceID: "win-off-big",
		Name:     "Off-PC",
		Platform: "windows",
	})

	bigInitReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/init", nil)
	bigInitReq.Header.Set("Authorization", "Bearer "+testToken)
	bigInitReq.Header.Set(protocol.HeaderToID, "win-off-big")
	bigInitReq.Header.Set(protocol.HeaderKind, protocol.KindVideo)
	bigInitReq.Header.Set(protocol.HeaderFilename, "huge.mp4")
	bigInitReq.Header.Set(protocol.HeaderSize, strconv.Itoa(offlineCap+1))
	bigInitReq.Header.Set(protocol.HeaderChunkSize, strconv.Itoa(512*1024))
	bigInitReq.Header.Set(protocol.HeaderChunkCount, "3")
	authorizeStorage(t, env.client, bigInitReq)
	bigResp, err := env.client.Do(bigInitReq)
	if err != nil {
		t.Fatalf("big offline init: %v", err)
	}
	var bigErr protocol.ErrorResponse
	_ = json.NewDecoder(bigResp.Body).Decode(&bigErr)
	_ = bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusConflict || bigErr.Code != protocol.ErrCodeTargetOfflineTooLarge {
		t.Fatalf("expected 409 TARGET_OFFLINE_TOO_LARGE, got status=%d out=%+v", bigResp.StatusCode, bigErr)
	}

	// Part 2: Online multipart with 19 chunks of 512 KiB (9.5 MiB > 8 MiB out-of-order window):
	// Upload chunks 1..18 first (18*512KiB = 9 MiB, so chunks 17 & 18 block on 8 MiB window backpressure),
	// then release chunk 0 and pull -> verifies backpressure unblocks and delivers byte-exact SHA-256!
	pcConn, _ := env.connectDeviceWS("win-bp", "BP-PC", "windows", nil, "")

	const (
		chunkSize  = 512 * 1024
		chunkCount = 19
		totalSize  = chunkSize * chunkCount
	)
	payload := make([]byte, totalSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	initReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/init", nil)
	initReq.Header.Set("Authorization", "Bearer "+testToken)
	initReq.Header.Set(protocol.HeaderToID, "win-bp")
	initReq.Header.Set(protocol.HeaderKind, protocol.KindFile)
	initReq.Header.Set(protocol.HeaderFilename, "backpressure.bin")
	initReq.Header.Set(protocol.HeaderSize, strconv.Itoa(totalSize))
	initReq.Header.Set(protocol.HeaderChunkSize, strconv.Itoa(chunkSize))
	initReq.Header.Set(protocol.HeaderChunkCount, strconv.Itoa(chunkCount))
	initResp, err := env.client.Do(initReq)
	if err != nil {
		t.Fatalf("bp init: %v", err)
	}
	var initOut protocol.MultipartInitResponse
	_ = json.NewDecoder(initResp.Body).Decode(&initOut)
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || initOut.Mode != protocol.ModeStream {
		t.Fatalf("bp init failed: status=%d out=%+v", initResp.StatusCode, initOut)
	}

	_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var incoming protocol.WSIncomingTransferMessage
	if err := pcConn.ReadJSON(&incoming); err != nil {
		t.Fatalf("bp read incoming: %v", err)
	}

	uploadChunk := func(idx int) error {
		chunk := payload[idx*chunkSize : (idx+1)*chunkSize]
		req, _ := http.NewRequest(
			http.MethodPut,
			env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/"+strconv.Itoa(idx),
			bytes.NewReader(chunk),
		)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			return &httpError{status: resp.StatusCode, body: string(raw)}
		}
		return nil
	}

	// Fill the 8 MiB out-of-order window with chunks 1..16 (16 * 512 KiB = 8 MiB).
	for i := 1; i <= 16; i++ {
		if err := uploadChunk(i); err != nil {
			t.Fatalf("upload chunk %d: %v", i, err)
		}
	}

	// Chunks 17 and 18 must block until chunk 0 arrives and frees pending window.
	blockedDone := make(chan error, 2)
	for _, idx := range []int{17, 18} {
		go func(c int) {
			blockedDone <- uploadChunk(c)
		}(idx)
	}

	select {
	case err := <-blockedDone:
		t.Fatalf("expected chunk 17/18 to block on 8 MiB out-of-order cap, returned early with err=%v", err)
	case <-time.After(60 * time.Millisecond):
	}

	// Start receiver pull and upload chunk 0 (head-of-line must NOT deadlock!).
	pullHashCh := make(chan string, 1)
	pullErrCh := make(chan error, 1)
	go func() {
		pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+initOut.TransferID, nil)
		pullReq.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := env.client.Do(pullReq)
		if err != nil {
			pullErrCh <- err
			return
		}
		defer resp.Body.Close()
		h := sha256.New()
		n, err := io.Copy(h, resp.Body)
		if err != nil {
			pullErrCh <- err
			return
		}
		if n != totalSize {
			pullErrCh <- io.ErrUnexpectedEOF
			return
		}
		pullHashCh <- hex.EncodeToString(h.Sum(nil))
	}()

	if err := uploadChunk(0); err != nil {
		t.Fatalf("upload chunk 0: %v", err)
	}

	// Blocked chunks 17 & 18 must now complete cleanly.
	for i := 0; i < 2; i++ {
		select {
		case err := <-blockedDone:
			if err != nil {
				t.Fatalf("blocked chunk upload failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("blocked chunk did not unblock after chunk 0 arrived")
		}
	}

	compReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/multipart/"+initOut.TransferID+"/complete", nil)
	compReq.Header.Set("Authorization", "Bearer "+testToken)
	compResp, err := env.client.Do(compReq)
	if err != nil {
		t.Fatalf("bp complete: %v", err)
	}
	_ = compResp.Body.Close()
	if compResp.StatusCode != http.StatusOK {
		t.Fatalf("bp complete status = %d, want 200", compResp.StatusCode)
	}

	select {
	case err := <-pullErrCh:
		t.Fatalf("bp pull error: %v", err)
	case gotHash := <-pullHashCh:
		if gotHash != hex.EncodeToString(wantHash[:]) {
			t.Fatalf("bp SHA-256 mismatch")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for bp pull")
	}
}

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string {
	return "HTTP " + strconv.Itoa(e.status) + ": " + e.body
}

func TestServerConfigDynamicBufferLimits(t *testing.T) {
	env := newTestEnv(t, nil)

	// 1. Default GET /api/v1/server/config
	getReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/server/config", nil)
	getReq.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := env.client.Do(getReq)
	if err != nil {
		t.Fatalf("GET /api/v1/server/config: %v", err)
	}
	var cfgResp protocol.ServerConfigResponse
	_ = json.NewDecoder(resp.Body).Decode(&cfgResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || cfgResp.MaxOfflineMB != 50 || cfgResp.MinOfflineMB != 50 {
		t.Fatalf("unexpected default server config: status=%d resp=%+v", resp.StatusCode, cfgResp)
	}

	// 2. Reject < 50 MB
	putSmall, _ := http.NewRequest(http.MethodPut, env.ts.URL+"/api/v1/server/config", strings.NewReader(`{"max_offline_mb":49}`))
	putSmall.Header.Set("Authorization", "Bearer "+testToken)
	respSmall, err := env.client.Do(putSmall)
	if err != nil {
		t.Fatalf("PUT small: %v", err)
	}
	_ = respSmall.Body.Close()
	if respSmall.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for 49MB, got %d", respSmall.StatusCode)
	}

	// 3. Accept large custom size with no upper cap (e.g. 2048 MB)
	putBig, _ := http.NewRequest(http.MethodPut, env.ts.URL+"/api/v1/server/config", strings.NewReader(`{"max_offline_mb":2048}`))
	putBig.Header.Set("Authorization", "Bearer "+testToken)
	respBig, err := env.client.Do(putBig)
	if err != nil {
		t.Fatalf("PUT 2048MB: %v", err)
	}
	var updated protocol.ServerConfigResponse
	_ = json.NewDecoder(respBig.Body).Decode(&updated)
	_ = respBig.Body.Close()
	if respBig.StatusCode != http.StatusOK || updated.MaxOfflineMB != 2048 || updated.MaxOfflineFileBytes != 2048*1024*1024 {
		t.Fatalf("unexpected updated server config: status=%d resp=%+v", respBig.StatusCode, updated)
	}
	if updated.MaxOfflineTotalBytes < updated.MaxOfflineFileBytes {
		t.Fatalf("total pool bytes %d < file limit %d", updated.MaxOfflineTotalBytes, updated.MaxOfflineFileBytes)
	}

	// 4. Reloading server from same DataDir restores persisted 2048 MB limit
	srv2, err := api.NewServer(env.cfg, nil)
	if err != nil {
		t.Fatalf("reload server: %v", err)
	}
	defer srv2.Shutdown()
	if got := srv2.OfflineStore().MaxFileBytes(); got != 2048*1024*1024 {
		t.Fatalf("reloaded MaxFileBytes = %d, want %d", got, int64(2048*1024*1024))
	}
}

func TestClipboardPullLiveTextAndImage(t *testing.T) {
	env := newTestEnv(t, nil)

	// 1. Offline target returns 409 TARGET_OFFLINE
	offReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/clipboard/pull", strings.NewReader(`{"from_device_id":"and-1","to_device_id":"win-clip-pull"}`))
	offReq.Header.Set("Authorization", "Bearer "+testToken)
	offResp, err := env.client.Do(offReq)
	if err != nil {
		t.Fatalf("offline pull: %v", err)
	}
	_ = offResp.Body.Close()
	if offResp.StatusCode != http.StatusConflict {
		t.Fatalf("offline pull status = %d, want 409", offResp.StatusCode)
	}

	// 2. Online PC responds to clipboard_pull_request with text and then PNG screenshot bytes
	pcConn, _ := env.connectDeviceWS("win-clip-pull", "Workstation", "windows", nil, "")

	runPullRound := func(kind, mime, filename string, payload []byte) {
		t.Helper()
		type res struct {
			status   int
			kind     string
			filename string
			fromName string
			body     []byte
			err      error
		}
		doneCh := make(chan res, 1)
		go func() {
			req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/clipboard/pull", strings.NewReader(`{"from_device_id":"and-1","to_device_id":"win-clip-pull"}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			r, err := env.client.Do(req)
			if err != nil {
				doneCh <- res{err: err}
				return
			}
			defer r.Body.Close()
			b, _ := io.ReadAll(r.Body)
			doneCh <- res{
				status:   r.StatusCode,
				kind:     r.Header.Get(protocol.HeaderKind),
				filename: protocol.DecodeHeaderValue(r.Header.Get(protocol.HeaderFilename)),
				fromName: protocol.DecodeHeaderValue(r.Header.Get(protocol.HeaderFromName)),
				body:     b,
			}
		}()

		_ = pcConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var wsReq protocol.WSClipboardPullRequestMessage
		if err := pcConn.ReadJSON(&wsReq); err != nil {
			t.Fatalf("read clipboard_pull_request: %v", err)
		}
		if wsReq.Type != "clipboard_pull_request" || wsReq.RequestID == "" {
			t.Fatalf("unexpected ws message: %+v", wsReq)
		}

		postRespReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/clipboard/pull/"+wsReq.RequestID, bytes.NewReader(payload))
		postRespReq.Header.Set("Authorization", "Bearer "+testToken)
		postRespReq.Header.Set(protocol.HeaderKind, kind)
		postRespReq.Header.Set(protocol.HeaderMime, mime)
		postRespReq.Header.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(filename))
		postResp, err := env.client.Do(postRespReq)
		if err != nil {
			t.Fatalf("POST clipboard response: %v", err)
		}
		_ = postResp.Body.Close()
		if postResp.StatusCode != http.StatusOK {
			t.Fatalf("POST clipboard response status = %d, want 200", postResp.StatusCode)
		}

		got := <-doneCh
		if got.err != nil {
			t.Fatalf("clipboard pull failed: %v", got.err)
		}
		if got.status != http.StatusOK || got.kind != kind || got.filename != filename || got.fromName != "Workstation" {
			t.Fatalf("unexpected pull result: status=%d kind=%q filename=%q fromName=%q", got.status, got.kind, got.filename, got.fromName)
		}
		if !bytes.Equal(got.body, payload) {
			t.Fatalf("clipboard pull payload mismatch: got %d bytes, want %d", len(got.body), len(payload))
		}
	}

	runPullRound("text", "text/plain; charset=utf-8", "clipboard.txt", []byte("hello from Windows 剪贴板"))
	runPullRound("image", "image/png", "screenshot.png", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4})
}

func TestOfflinePullLeaseAndUploadIdempotency(t *testing.T) {
	env := newTestEnv(t, nil)

	// Register offline target phone.
	regBody := `{"device_id":"and-lease-1","name":"Phone","platform":"android","lan_addrs":[],"lan_cert_fp":""}`
	regReq, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/devices/register", strings.NewReader(regBody))
	regReq.Header.Set("Authorization", "Bearer "+testToken)
	regResp, err := env.client.Do(regReq)
	if err != nil {
		t.Fatalf("register device: %v", err)
	}
	_ = regResp.Body.Close()
	if regResp.StatusCode != http.StatusOK {
		t.Fatalf("register status = %d, want 200", regResp.StatusCode)
	}

	// 1. Push same (to_device_id, batch_id, batch_index) twice while offline -> idempotent dedup.
	payload := bytes.Repeat([]byte("A"), 512*1024)
	pushOnce := func() protocol.RelayPushResponse {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/push", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set(protocol.HeaderFromID, "win-1")
		req.Header.Set(protocol.HeaderFromName, "PC")
		req.Header.Set(protocol.HeaderToID, "and-lease-1")
		req.Header.Set(protocol.HeaderBatchID, "b_idem_001")
		req.Header.Set(protocol.HeaderBatchIndex, "0")
		req.Header.Set(protocol.HeaderBatchTotal, "1")
		req.Header.Set(protocol.HeaderKind, protocol.KindFile)
		req.Header.Set(protocol.HeaderFilename, "AirClip.apk")
		authorizeStorage(t, env.client, req)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("offline push: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("offline push status = %d, want 202: %s", resp.StatusCode, string(raw))
		}
		var out protocol.RelayPushResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode push response: %v", err)
		}
		return out
	}

	first := pushOnce()
	second := pushOnce()
	if first.TransferID == "" || first.TransferID != second.TransferID {
		t.Fatalf("expected idempotent transfer_id, got first=%q second=%q", first.TransferID, second.TransferID)
	}
	if cnt, _ := env.srv.OfflineStore().Stats(); cnt != 1 {
		t.Fatalf("offline store item count = %d, want 1", cnt)
	}

	// 2. Claim pull lease directly via OfflineStore.ClaimOpen to hold an active in-flight download deterministically.
	_, f, release, err := env.srv.OfflineStore().ClaimOpen(first.TransferID, false)
	if err != nil {
		t.Fatalf("ClaimOpen first: %v", err)
	}
	_ = f.Close()

	// Concurrent GET /api/v1/relay/pull/{transfer_id} must return 409 TRANSFER_IN_PROGRESS.
	dupPullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+first.TransferID, nil)
	dupPullReq.Header.Set("Authorization", "Bearer "+testToken)
	dupPullResp, err := env.client.Do(dupPullReq)
	if err != nil {
		t.Fatalf("duplicate pull request: %v", err)
	}
	var errOut protocol.ErrorResponse
	_ = json.NewDecoder(dupPullResp.Body).Decode(&errOut)
	_ = dupPullResp.Body.Close()
	if dupPullResp.StatusCode != http.StatusConflict || errOut.Code != protocol.ErrCodeTransferInProgress {
		t.Fatalf("concurrent pull got status=%d code=%q, want 409 %q", dupPullResp.StatusCode, errOut.Code, protocol.ErrCodeTransferInProgress)
	}

	// GET /api/v1/relay/pending must hide the currently in-flight item.
	pendReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending?device_id=and-lease-1", nil)
	pendReq.Header.Set("Authorization", "Bearer "+testToken)
	pendResp, err := env.client.Do(pendReq)
	if err != nil {
		t.Fatalf("pending while in-flight: %v", err)
	}
	var pendOut protocol.RelayPendingResponse
	_ = json.NewDecoder(pendResp.Body).Decode(&pendOut)
	_ = pendResp.Body.Close()
	if len(pendOut.Items) != 0 {
		t.Fatalf("pending while in-flight returned %d items, want 0", len(pendOut.Items))
	}

	// 3. Releasing lease without ACK makes item visible and pullable again.
	release()

	pendReq2, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pending?device_id=and-lease-1", nil)
	pendReq2.Header.Set("Authorization", "Bearer "+testToken)
	pendResp2, err := env.client.Do(pendReq2)
	if err != nil {
		t.Fatalf("pending after release: %v", err)
	}
	var pendOut2 protocol.RelayPendingResponse
	_ = json.NewDecoder(pendResp2.Body).Decode(&pendOut2)
	_ = pendResp2.Body.Close()
	if len(pendOut2.Items) != 1 || pendOut2.Items[0].TransferID != first.TransferID {
		t.Fatalf("pending after release = %+v, want [%s]", pendOut2.Items, first.TransferID)
	}

	pullReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/api/v1/relay/pull/"+first.TransferID, nil)
	pullReq.Header.Set("Authorization", "Bearer "+testToken)
	pullResp, err := env.client.Do(pullReq)
	if err != nil {
		t.Fatalf("pull after release: %v", err)
	}
	gotBody, _ := io.ReadAll(pullResp.Body)
	_ = pullResp.Body.Close()
	if pullResp.StatusCode != http.StatusOK || !bytes.Equal(gotBody, payload) {
		t.Fatalf("pull after release failed: status=%d len=%d", pullResp.StatusCode, len(gotBody))
	}

	// 4. ACK removes item cleanly.
	ackReq, _ := http.NewRequest(http.MethodDelete, env.ts.URL+"/api/v1/relay/ack/"+first.TransferID, nil)
	ackReq.Header.Set("Authorization", "Bearer "+testToken)
	ackResp, err := env.client.Do(ackReq)
	if err != nil {
		t.Fatalf("ack offline item: %v", err)
	}
	_ = ackResp.Body.Close()
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("ack status = %d, want 200", ackResp.StatusCode)
	}
	if cnt, _ := env.srv.OfflineStore().Stats(); cnt != 0 {
		t.Fatalf("offline store item count after ack = %d, want 0", cnt)
	}
}
