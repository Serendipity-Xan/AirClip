package api_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
)

func authorizeStorage(t *testing.T, client *http.Client, req *http.Request) {
	t.Helper()
	if req.Header.Get(protocol.HeaderFromID) == "" {
		req.Header.Set(protocol.HeaderFromID, "sender")
	}
	if req.Header.Get(protocol.HeaderBatchID) == "" {
		req.Header.Set(protocol.HeaderBatchID, protocol.NewID("b_"))
	}
	if req.Header.Get(protocol.HeaderSize) == "" {
		req.Header.Set(protocol.HeaderSize, strconv.FormatInt(req.ContentLength, 10))
	}
	auth, err := http.NewRequest(http.MethodPost, req.URL.Scheme+"://"+req.URL.Host+"/api/v1/relay/authorize", nil)
	if err != nil {
		t.Fatal(err)
	}
	auth.Header = req.Header.Clone()
	auth.Header.Set(protocol.HeaderStorage, "allow")
	resp, err := client.Do(auth)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out protocol.RelayAuthorizeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || !out.OK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("authorization status=%d decode=%v", resp.StatusCode, err)
	}
	if b, err := hex.DecodeString(out.Permit); err != nil || len(b) != 32 {
		t.Fatal("invalid permit format")
	}
	req.Header.Set(protocol.HeaderPermit, out.Permit)
}

func storageRequest(env *testEnv, path, body string) *http.Request {
	req, err := http.NewRequest(http.MethodPost, env.ts.URL+"/api/v1/relay/"+path, strings.NewReader(body))
	if err != nil {
		env.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set(protocol.HeaderFromID, "sender")
	req.Header.Set(protocol.HeaderToID, "target")
	req.Header.Set(protocol.HeaderBatchID, "b_one")
	req.Header.Set(protocol.HeaderBatchIndex, "0")
	req.Header.Set(protocol.HeaderBatchTotal, "2")
	req.Header.Set(protocol.HeaderKind, protocol.KindFile)
	req.Header.Set(protocol.HeaderSize, "3")
	if path == "multipart/init" {
		req.Header.Set(protocol.HeaderChunkCount, "1")
	}
	return req
}

func checkStorageResponse(t *testing.T, env *testEnv, req *http.Request, want int) []byte {
	t.Helper()
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		t.Fatalf("%s status=%d want=%d err=%v", req.URL.Path, resp.StatusCode, want, err)
	}
	if want == http.StatusConflict {
		var out protocol.ErrorResponse
		if err := json.Unmarshal(raw, &out); err != nil || out.OK || out.Code != "STORAGE_CONSENT_REQUIRED" {
			t.Fatalf("unexpected refusal code=%s err=%v", out.Code, err)
		}
	}
	return raw
}

func assertEmptySpool(t *testing.T, env *testEnv) {
	t.Helper()
	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	count, size := env.srv.OfflineStore().Stats()
	if err != nil || len(entries) != 0 || count != 0 || size != 0 {
		t.Fatalf("spool entries=%v items=%d bytes=%d err=%v", entries, count, size, err)
	}
}

func TestStorageAuthorizationRequiresExplicitConsentAndNoBody(t *testing.T) {
	env := newTestEnv(t, nil)
	env.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	for _, value := range []string{"", "deny", "yes"} {
		req := storageRequest(env, "authorize", "")
		if value != "" {
			req.Header.Set(protocol.HeaderStorage, value)
		}
		checkStorageResponse(t, env, req, 409)
	}
	for _, missing := range []string{protocol.HeaderFromID, protocol.HeaderToID, protocol.HeaderBatchID, protocol.HeaderSize} {
		req := storageRequest(env, "authorize", "")
		req.Header.Set(protocol.HeaderStorage, "allow")
		req.Header.Del(missing)
		checkStorageResponse(t, env, req, 400)
	}
	req := storageRequest(env, "authorize", "abc")
	req.Header.Set(protocol.HeaderStorage, "allow")
	checkStorageResponse(t, env, req, 400)
	assertEmptySpool(t, env)
}

func TestStoragePermitBindingAndReplay(t *testing.T) {
	env := newTestEnv(t, nil)
	for _, target := range []string{"target", "other"} {
		env.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: target})
	}
	for field, value := range map[string]string{
		protocol.HeaderFromID: "other", protocol.HeaderToID: "other", protocol.HeaderBatchID: "b_two",
		protocol.HeaderBatchIndex: "1", protocol.HeaderBatchTotal: "3", protocol.HeaderKind: "text", protocol.HeaderSize: "4",
	} {
		t.Run(field, func(t *testing.T) {
			req := storageRequest(env, "push", "abc")
			authorizeStorage(t, env.client, req)
			req.Header.Set(field, value)
			checkStorageResponse(t, env, req, 409)
			assertEmptySpool(t, env)
		})
	}
	req := storageRequest(env, "push", "abc")
	authorizeStorage(t, env.client, req)
	permit := req.Header.Get(protocol.HeaderPermit)
	assertEmptySpool(t, env)
	checkStorageResponse(t, env, req, 202)
	for _, path := range []string{"push", "multipart/init"} {
		replay := storageRequest(env, path, "")
		replay.Header.Set(protocol.HeaderPermit, permit)
		checkStorageResponse(t, env, replay, 409)
	}
	// A different sender using the same batch ID must get an independent item.
	other := storageRequest(env, "push", "def")
	other.Header.Set(protocol.HeaderFromID, "other")
	authorizeStorage(t, env.client, other)
	checkStorageResponse(t, env, other, 202)
	if n, size := env.srv.OfflineStore().Stats(); n != 2 || size != 6 {
		t.Fatalf("items=%d bytes=%d", n, size)
	}
	dir := env.srv.OfflineStore().Dir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range entries {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil || bytes.Contains(data, []byte(permit)) {
			t.Fatalf("unexpected spool content in %s err=%v", file.Name(), err)
		}
	}
}

func TestStorageConsentOfflineAndSignalFailure(t *testing.T) {
	for _, path := range []string{"push", "multipart/init"} {
		t.Run(path, func(t *testing.T) {
			env := newTestEnv(t, nil)
			env.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
			req := storageRequest(env, path, "")
			req.Header.Set(protocol.HeaderStorage, "allow") // A declaration alone is no permit.
			checkStorageResponse(t, env, req, 409)
			assertEmptySpool(t, env)

			// Keep the hub online but fill the queue without a writer so SendJSON fails.
			client := relay.NewClient("target", nil, false)
			hub := env.srv.Hub()
			hub.RegisterClient(client)
			defer hub.UnregisterClient(client)
			for client.SendBytes(nil) {
			}
			req = storageRequest(env, path, "")
			if path == "push" {
				req.Body = io.NopCloser(unreadBody{t})
				req.ContentLength = 3
			}
			w := httptest.NewRecorder()
			env.srv.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "STORAGE_CONSENT_REQUIRED") {
				t.Fatalf("queue full status=%d body=%s", w.Code, w.Body.String())
			}
			assertEmptySpool(t, env)
			body, want := "abc", http.StatusAccepted
			if path == "multipart/init" {
				body, want = "", http.StatusOK
			}
			req = storageRequest(env, path, body)
			authorizeStorage(t, env.client, req)
			if raw := checkStorageResponse(t, env, req, want); !bytes.Contains(raw, []byte(`"mode":"offline"`)) {
				t.Fatal("authorized notification failure did not fall back to offline mode")
			}
		})
	}
}

type unreadBody struct{ t *testing.T }

func (b unreadBody) Read([]byte) (int, error) {
	b.t.Fatal("the handler read the body before validating storage consent")
	return 0, io.EOF
}

func TestStoragePermitOnlineAndDroppedTarget(t *testing.T) {
	env := newTestEnv(t, nil)
	conn, _ := env.connectDeviceWS("target", "receiver", "windows", nil, "")
	for _, path := range []string{"push", "multipart/init"} {
		req := storageRequest(env, path, "")
		req.Header.Set(protocol.HeaderPermit, "invalid")
		checkStorageResponse(t, env, req, 409)
	}
	req := storageRequest(env, "multipart/init", "")
	authorizeStorage(t, env.client, req)
	permit := req.Header.Get(protocol.HeaderPermit)
	if raw := checkStorageResponse(t, env, req, 200); !bytes.Contains(raw, []byte(`"mode":"stream"`)) {
		t.Fatal("expected online-first stream")
	}
	_, msg, err := conn.ReadMessage()
	if err != nil || !bytes.Contains(msg, []byte("incoming_transfer")) || bytes.Contains(msg, []byte(permit)) {
		t.Fatalf("unexpected incoming transfer frame err=%v", err)
	}
	replay := storageRequest(env, "push", "abc")
	replay.Header.Set(protocol.HeaderPermit, permit)
	checkStorageResponse(t, env, replay, 409)
	// The sender observed a live target, but it disconnects before the next request.
	sender, _ := env.connectDeviceWS("sender", "sender", "windows", nil, "")
	// Welcome is written before the hub registers the new socket. Observe
	// the registration broadcast before disconnecting the target.
	var joined protocol.WSDevicesUpdatedMessage
	if err := conn.ReadJSON(&joined); err != nil || joined.Type != "devices_updated" || !env.srv.Hub().IsOnline("sender") {
		t.Fatalf("sender not registered: %s, %v", joined.Type, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	// Other frames may already be queued. Wait for the target's offline
	// snapshot within the connection's existing read deadline.
	disconnected := false
	for !disconnected {
		var update protocol.WSDevicesUpdatedMessage
		if err := sender.ReadJSON(&update); err != nil {
			t.Fatalf("did not observe target disconnect: %v", err)
		}
		if update.Type == "devices_updated" {
			for _, device := range update.Devices {
				if device.DeviceID == "target" && !device.Online {
					disconnected = true
				}
			}
		}
		if !disconnected {
			t.Logf("before disconnect: %s", update.Type)
		}
	}
	if env.srv.Hub().IsOnline("target") {
		t.Fatal("target still registered after offline snapshot")
	}
	checkStorageResponse(t, env, storageRequest(env, "push", "abc"), 409)
	checkStorageResponse(t, env, storageRequest(env, "multipart/init", ""), 409)
	assertEmptySpool(t, env)
}

func TestStoragePermitChecksActualBytes(t *testing.T) {
	env := newTestEnv(t, nil)
	env.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	for _, body := range []string{"ab", "abcd"} {
		for _, chunked := range []bool{false, true} {
			req := storageRequest(env, "push", body)
			if chunked {
				req.ContentLength = -1
			}
			authorizeStorage(t, env.client, req)
			checkStorageResponse(t, env, req, 400)
			assertEmptySpool(t, env)
		}
	}
	req := storageRequest(env, "multipart/init", "")
	authorizeStorage(t, env.client, req)
	var init protocol.MultipartInitResponse
	if err := json.Unmarshal(checkStorageResponse(t, env, req, 200), &init); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"ab", "abcd"} {
		chunk, _ := http.NewRequest(http.MethodPut, env.ts.URL+"/api/v1/relay/multipart/"+init.TransferID+"/0", strings.NewReader(body))
		chunk.Header.Set("Authorization", "Bearer "+testToken)
		checkStorageResponse(t, env, chunk, 400)
	}
	entries, err := os.ReadDir(env.srv.OfflineStore().Dir())
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one authorized temp file, got %v, err=%v", entries, err)
	}
	if info, err := entries[0].Info(); err != nil || info.Size() != 0 {
		t.Fatal("invalid chunk wrote to temp file")
	}
	if n, size := env.srv.OfflineStore().Stats(); n != 0 || size != 0 {
		t.Fatalf("unexpected committed data items=%d bytes=%d", n, size)
	}
}
