package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

const relayBase = "/api/v1/relay/"

func TestRelayV2PermitAdmissionAndLegacyFallback(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	for _, path := range []string{"push", "multipart/init"} {
		body, want := "abc", 202
		if path == "multipart/init" {
			body, want = "", 200
		}
		req := storageRequest(e, path, body)
		req.Header.Set(protocol.HeaderBatchID, protocol.NewID("b_"))
		authorizeStorage(t, e.client, req)
		if got := e.v2("POST", v2Base+"init", req.Header, nil, 200); got.Mode != "legacy" {
			t.Fatalf("expected fallback, got %+v", got)
		}
		checkStorageResponse(t, e, req, want)
		e.v2("POST", v2Base+"init", req.Header, nil, 409) // exhausted permits cannot authorize another fallback
	}
	conn := e.connectV2("receiver")
	req := storageRequest(e, "push", "abc")
	req.Header = v2Headers("sender", "receiver", "b_online", 3)
	req.Header.Set("Authorization", "Bearer "+testToken)
	authorizeStorage(t, e.client, req)
	bad := req.Header.Clone()
	bad.Set(protocol.HeaderSize, "4")
	e.v2("POST", v2Base+"init", bad, nil, 409)
	e.v2("POST", v2Base+"init", req.Header, nil, 409)
	req.Header.Del(protocol.HeaderPermit)
	authorizeStorage(t, e.client, req)
	first := e.v2("POST", v2Base+"init", req.Header, nil, 200)
	checkIncoming(t, conn, first.ID)
	if got := e.v2("POST", v2Base+"init", req.Header, nil, 200); got.ID != first.ID {
		t.Fatal("lost init response created another transfer")
	}
	checkStorageResponse(t, e, req, 409) // consumed by V2, no V1 replay
}

func TestRelayV2SingleChunkOwnership(t *testing.T) {
	e := newTestEnv(t, nil)
	conn := e.connectV2("mac")
	init := e.v2("POST", v2Base+"init", v2Headers("pc", "mac", "first", 3), nil, 200)
	checkIncoming(t, conn, init.ID)
	base := v2Base + init.ID
	e.v2("PUT", base+"/chunk/0", nil, []byte("abc"), 200)
	first, restart := http.Header{}, http.Header{}
	first.Set("X-AirClip-Pull-Id", "0123456789abcdef0123456789abcdef")
	restart.Set("X-AirClip-Pull-Id", "fedcba9876543210fedcba9876543210")
	read := func() {
		t.Helper()
		if body, err := e.requestV2("GET", base+"/chunk/0", first, nil, 200); err != nil || string(body) != "abc" {
			t.Fatalf("original pull: %s %v", body, err)
		}
	}
	read()
	// The file can already be published while the sender still sees next=0.
	conn.Close()
	reconnected := e.connectV2("mac")
	for _, wrong := range []http.Header{restart, nil} {
		e.v2("GET", base+"/chunk/0", wrong, nil, 409)
		e.v2("POST", base+"/ack?next=1", wrong, nil, 409)
	}
	second := e.v2("POST", v2Base+"init", v2Headers("pc", "mac", "second", 3), nil, 200)
	checkIncoming(t, reconnected, second.ID) // no replay of an owned transfer
	read()
	if !e.v2("POST", base+"/ack?next=1", first, nil, 200).Done {
		t.Fatal("owner could not confirm delivery")
	}
}

const receiptIDHeader = "X-AirClip-Receipt-Id"

func commitHeaders(m protocol.TransferMeta) http.Header {
	h := http.Header{}
	h.Set(protocol.HeaderFromID, m.ToDeviceID)
	h.Set(protocol.HeaderToID, m.FromDeviceID)
	h.Set(protocol.HeaderBatchID, m.BatchID)
	h.Set(protocol.HeaderBatchIndex, strconv.Itoa(m.BatchIndex))
	h.Set(protocol.HeaderBatchTotal, strconv.Itoa(m.BatchTotal))
	h.Set(protocol.HeaderSize, strconv.FormatInt(m.Size, 10))
	return h
}

func pullReceipt(t *testing.T, e *testEnv, id string, enabled bool) string {
	t.Helper()
	req, _ := http.NewRequest("GET", e.ts.URL+relayBase+"pull/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	if enabled {
		req.Header.Set(protocol.HeaderReceipt, protocol.ReceiptCommitV1)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "abc" || resp.StatusCode != 200 {
		t.Fatalf("pull status=%d data=%q err=%v", resp.StatusCode, data, err)
	}
	if (resp.Header.Get(protocol.HeaderReceipt) == protocol.ReceiptCommitV1) != enabled || resp.Header.Get(protocol.HeaderSize) != "3" {
		t.Fatalf("unexpected receipt negotiation: %v", resp.Header)
	}
	return resp.Header.Get(receiptIDHeader)
}

func TestRelayLiveReceipt(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		multipart, enabled, timeout bool
	}{
		{"single", false, true, false}, {"multipart", true, true, false},
		{"legacySingle", false, false, false}, {"legacyMultipart", true, false, false},
		{"timeoutSingle", false, true, true}, {"timeoutMultipart", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, nil)
			if tc.timeout {
				e.srv.SetReceiverTimeout(250 * time.Millisecond)
			}
			conn, _ := e.connectDeviceWS("target", "target", "test", nil, "")
			req := storageRequest(e, "push", "abc")
			if tc.multipart {
				initReq := storageRequest(e, "multipart/init", "")
				if tc.enabled {
					authorizeOnline(t, e, initReq.Header)
				}
				var init protocol.MultipartInitResponse
				if err := json.Unmarshal(checkStorageResponse(t, e, initReq, 200), &init); err != nil {
					t.Fatal(err)
				}
				path := "multipart/" + init.TransferID
				e.v2("PUT", relayBase+path+"/0", nil, []byte("abc"), 200)
				req = storageRequest(e, path+"/complete", "")
			} else if tc.enabled {
				authorizeOnline(t, e, req.Header)
			}
			type result struct {
				raw []byte
				err error
			}
			done := make(chan result, 1)
			want := 200
			if tc.timeout {
				want = 504
			}
			go func() {
				var body []byte
				if !tc.multipart {
					body = []byte("abc")
				}
				raw, err := e.requestV2("POST", req.URL.Path, req.Header, body, want)
				done <- result{raw, err}
			}()
			var incoming protocol.WSIncomingTransferMessage
			if err := conn.ReadJSON(&incoming); err != nil || incoming.Type != "incoming_transfer" {
				t.Fatalf("incoming notification: %v", err)
			}
			m := incoming.Transfer
			path := relayBase + "commit/" + m.TransferID
			e.v2("POST", path, commitHeaders(m), nil, 404) // before GET
			pullReceipt(t, e, m.TransferID, tc.enabled)
			if tc.enabled && !tc.timeout {
				e.v2("POST", path, commitHeaders(m), []byte("bad"), 400)
				for name := range commitHeaders(m) {
					h := commitHeaders(m)
					h.Set(name, "other")
					e.v2("POST", path, h, nil, 409)
				}
				select {
				case <-done:
					t.Fatal("sender completed before commit")
				default:
				}
				e.v2("POST", path, commitHeaders(m), nil, 200)
			}
			select {
			case out := <-done:
				if out.err != nil {
					t.Fatal(out.err)
				}
				if tc.timeout {
					if !bytes.Contains(out.raw, []byte(`"code":"DELIVERY_UNCONFIRMED"`)) {
						t.Fatalf("timeout: %s", out.raw)
					}
				} else {
					var ack protocol.RelayPushResponse
					if json.Unmarshal(out.raw, &ack) != nil || !ack.OK || ack.Delivered != tc.enabled || ack.Bytes != 3 || ack.TransferID != m.TransferID || (!tc.enabled && bytes.Contains(out.raw, []byte(`"delivered"`))) {
						t.Fatalf("unexpected sender ack %s", out.raw)
					}
				}
			case <-time.After(3 * time.Second):
				t.Fatal("sender stalled")
			}
			e.v2("POST", path, commitHeaders(m), nil, 404) // old, late or replay
			assertEmptySpool(t, e)
		})
	}
}

func TestRelayLiveReceiptTruncatedBody(t *testing.T) {
	e := newTestEnv(t, nil)
	conn, _ := e.connectDeviceWS("target", "target", "test", nil, "")
	req := storageRequest(e, "push", "ab") // expected 3 bytes, sent 2
	authorizeOnline(t, e, req.Header)
	done := make(chan error, 1)
	go func() {
		_, err := e.requestV2("POST", req.URL.Path, req.Header, []byte("ab"), 502)
		done <- err
	}()
	var event protocol.WSIncomingTransferMessage
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	m := event.Transfer
	h := http.Header{}
	h.Set(protocol.HeaderReceipt, protocol.ReceiptCommitV1)
	if _, err := e.requestV2("GET", relayBase+"pull/"+m.TransferID, h, nil, 200); err == nil {
		t.Fatal("truncated response received a clean EOF")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	e.v2("POST", relayBase+"commit/"+m.TransferID, commitHeaders(m), nil, 404)
	assertEmptySpool(t, e)
}

func storeForReceipt(t *testing.T, env *testEnv, batch string) protocol.TransferMeta {
	t.Helper()
	req := storageRequest(env, "push", "abc")
	req.Header.Set(protocol.HeaderBatchID, batch)
	authorizeStorage(t, env.client, req)
	checkStorageResponse(t, env, req, 202)
	items := env.srv.OfflineStore().PendingForDevice("target")
	if len(items) != 1 {
		t.Fatalf("pending=%v", items)
	}
	return items[0]
}

func TestRelayOfflineCommitAndDelete(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	conn, _ := e.connectDeviceWS("sender", "sender", "test", nil, "")
	legacy := storeForReceipt(t, e, "old")
	pullReceipt(t, e, legacy.TransferID, false)
	e.v2("POST", relayBase+"commit/"+legacy.TransferID, commitHeaders(legacy), nil, 404)
	e.v2("DELETE", relayBase+"ack/"+legacy.TransferID, nil, nil, 200)
	revoked := storeForReceipt(t, e, "revoked")
	e.v2("DELETE", relayBase+"outgoing/"+revoked.TransferID+"?device_id=sender", nil, nil, 200)
	e.v2("GET", relayBase+"pull/"+revoked.TransferID, nil, nil, 404)
	e.v2("POST", relayBase+"commit/"+revoked.TransferID, commitHeaders(revoked), nil, 404)
	m := storeForReceipt(t, e, "new")
	path := relayBase + "commit/" + m.TransferID
	e.v2("POST", path, commitHeaders(m), nil, 404)
	claim := pullReceipt(t, e, m.TransferID, true)
	e.v2("DELETE", relayBase+"outgoing/"+m.TransferID+"?device_id=sender", nil, nil, 409)
	bad := commitHeaders(m)
	bad.Set(receiptIDHeader, claim)
	bad.Set(protocol.HeaderToID, "wrong")
	e.v2("POST", path, bad, nil, 409)
	e.v2("GET", relayBase+"pull/"+m.TransferID, nil, nil, 409)
	h := commitHeaders(m)
	e.v2("POST", path, h, nil, 409)
	h.Set(receiptIDHeader, claim)
	e.v2("POST", path, h, nil, 200)
	e.v2("POST", path, commitHeaders(m), nil, 404)
	var event protocol.WSIncomingTransferMessage
	if err := conn.ReadJSON(&event); err != nil || event.Type != "relay_committed" || event.Transfer != m {
		t.Fatalf("sender received wrong receipt %+v err=%v", event, err)
	}
	assertEmptySpool(t, e)
}

func TestRelayCoalescingPreservesClaim(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	push := func(batch string) protocol.TransferMeta {
		t.Helper()
		req := storageRequest(e, "push", "abc")
		req.Header.Set(protocol.HeaderBatchID, batch)
		req.Header.Set(protocol.HeaderBatchTotal, "1")
		req.Header.Set(protocol.HeaderKind, protocol.KindText)
		req.Header.Set(protocol.HeaderSyncSource, protocol.SyncSourceClipboard)
		authorizeStorage(t, e.client, req)
		checkStorageResponse(t, e, req, 202)
		items := e.srv.OfflineStore().PendingForDevice("target")
		if len(items) != 1 || items[0].BatchID != batch {
			t.Fatalf("unexpected queued clipboard items: %v", items)
		}
		return items[0]
	}
	first := push("clip_a")
	claim := pullReceipt(t, e, first.TransferID, true)
	latest := push("clip_b")
	e.v2("DELETE", relayBase+"outgoing/"+first.TransferID+"?device_id=sender", nil, nil, 409)
	h := commitHeaders(first)
	h.Set(receiptIDHeader, claim)
	e.v2("POST", relayBase+"commit/"+first.TransferID, h, nil, 200)
	e.v2("POST", relayBase+"commit/"+first.TransferID, h, nil, 404)
	pullReceipt(t, e, latest.TransferID, false)
	e.v2("DELETE", relayBase+"ack/"+latest.TransferID, nil, nil, 200)
	assertEmptySpool(t, e)
}

func TestRelayOfflineDelayedLegacyAck(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	m := storeForReceipt(t, e, "delayed-ack")
	pullReceipt(t, e, m.TransferID, false)
	claim := pullReceipt(t, e, m.TransferID, true)
	// A delayed ACK for the prior download must not remove the new claim.
	e.v2("DELETE", relayBase+"ack/"+m.TransferID, nil, nil, 409)
	e.v2("GET", relayBase+"pull/"+m.TransferID, nil, nil, 409)
	h := commitHeaders(m)
	h.Set(receiptIDHeader, claim)
	e.v2("POST", relayBase+"commit/"+m.TransferID, h, nil, 200)
	assertEmptySpool(t, e)
}

func TestRelayOfflineCommitTimeoutReleasesLease(t *testing.T) {
	e := newTestEnv(t, nil)
	e.srv.SetReceiverTimeout(75 * time.Millisecond)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	m := storeForReceipt(t, e, "timeout")
	old := pullReceipt(t, e, m.TransferID, true)
	deadline := time.Now().Add(2 * time.Second)
	for len(e.srv.OfflineStore().PendingForDevice("target")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("offline lease was not released")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.v2("POST", relayBase+"commit/"+m.TransferID, commitHeaders(m), nil, 404)
	fresh := pullReceipt(t, e, m.TransferID, true)
	h := commitHeaders(m)
	h.Set(receiptIDHeader, old)
	e.v2("POST", relayBase+"commit/"+m.TransferID, h, nil, 409)
	h.Set(receiptIDHeader, fresh)
	e.v2("POST", relayBase+"commit/"+m.TransferID, h, nil, 200)
	assertEmptySpool(t, e)
}
