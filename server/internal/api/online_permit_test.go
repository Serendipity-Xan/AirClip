package api_test

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
)

func authorizeOnline(t *testing.T, e *testEnv, h http.Header) {
	t.Helper()
	auth := h.Clone()
	auth.Set(protocol.HeaderStorage, "online")
	raw, err := e.requestV2("POST", relayBase+"authorize", auth, nil, 200)
	var out protocol.RelayAuthorizeResponse
	if err != nil || json.Unmarshal(raw, &out) != nil || !out.OK || !out.OnlineOnly {
		t.Fatalf("online authorization failed: %v", err)
	}
	if b, err := hex.DecodeString(out.Permit); err != nil || len(b) != 32 {
		t.Fatal("invalid permit format")
	}
	h.Set(protocol.HeaderPermit, out.Permit)
}

func TestOnlinePermitNeverSpools(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	h := storageRequest(e, "authorize", "").Header
	h.Set(protocol.HeaderStorage, "online")
	raw, err := e.requestV2("POST", relayBase+"authorize", h, nil, 409)
	var rejection protocol.ErrorResponse
	if err != nil || json.Unmarshal(raw, &rejection) != nil || rejection.Code != protocol.ErrCodeTargetOffline {
		t.Fatalf("unexpected offline authorization %s err=%v", raw, err)
	}
	hub := e.srv.Hub()
	for _, path := range []string{"push", "multipart/init"} {
		for _, dropped := range []bool{true, false} {
			client := relay.NewClient("target", nil, false)
			hub.RegisterClient(client)
			defer hub.UnregisterClient(client)
			req := storageRequest(e, path, "")
			authorizeOnline(t, e, req.Header)
			if got := e.v2("POST", v2Base+"init", req.Header, nil, 200); got.Mode != "legacy" {
				t.Fatal("expected a V1 peer")
			}
			if dropped {
				hub.UnregisterClient(client)
				raw, err := e.requestV2("POST", v2Base+"init", req.Header, nil, 409)
				if err != nil || json.Unmarshal(raw, &rejection) != nil || rejection.Code != protocol.ErrCodeTargetOffline {
					t.Fatalf("dropped peer got %s err=%v", raw, err)
				}
			} else {
				for client.SendBytes(nil) {
				} // signal queue saturated
			}
			req.Header.Set(protocol.HeaderStorage, "allow") // cannot promote the issued ticket
			if path == "push" {
				req.Body = io.NopCloser(unreadBody{t})
				req.ContentLength = 3
			}
			w := httptest.NewRecorder()
			e.srv.Handler().ServeHTTP(w, req)
			var out protocol.ErrorResponse
			if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != protocol.ErrCodeTargetOffline {
				t.Fatalf("%s dropped=%v status=%d body=%s", path, dropped, w.Code, w.Body.String())
			}
			hub.UnregisterClient(client)
			assertEmptySpool(t, e)
		}
	}
}

func TestOnlinePermitV2(t *testing.T) {
	e := newTestEnv(t, nil)
	conn := e.connectV2("target")
	h := v2Headers("sender", "target", "online", 3)
	authorizeOnline(t, e, h)
	init := e.v2("POST", v2Base+"init", h, nil, 200)
	checkIncoming(t, conn, init.ID)
	e.v2("POST", relayBase+"push", h, []byte("abc"), 409)
	e.v2("PUT", v2Base+init.ID+"/chunk/0", nil, []byte("abc"), 200)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	e.v2("DELETE", v2Base+init.ID, nil, nil, 200)
	assertEmptySpool(t, e)
}
