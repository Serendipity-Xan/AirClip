package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

func TestOfflineRevokeOwnershipExpiryAndLists(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	outgoing := func(id string, expected *protocol.TransferMeta, active bool) {
		t.Helper()
		raw, err := e.requestV2("GET", relayBase+"outgoing?device_id="+id, nil, nil, 200)
		var list struct {
			Items []struct {
				protocol.TransferMeta
				ExpiresAt int64 `json:"expires_at"`
				InFlight  *bool `json:"in_flight"`
			} `json:"items"`
		}
		if err != nil || json.Unmarshal(raw, &list) != nil || list.Items == nil {
			t.Fatalf("invalid outgoing list: %s %v", raw, err)
		}
		if expected == nil {
			if len(list.Items) != 0 {
				t.Fatalf("unexpected outgoing: %s", raw)
			}
			return
		}
		if len(list.Items) != 1 {
			t.Fatalf("outgoing: %s", raw)
		}
		item := list.Items[0]
		if item.TransferMeta != *expected || item.ExpiresAt != expected.CreatedAt+int64(e.cfg.OfflineTTL/time.Second) || item.InFlight == nil || *item.InFlight != active {
			t.Fatalf("wrong outgoing item: %s", raw)
		}
	}
	pending := func(id string, expected *protocol.TransferMeta) {
		t.Helper()
		raw, err := e.requestV2("GET", relayBase+"pending?device_id="+id, nil, nil, 200)
		var list protocol.RelayPendingResponse
		if err != nil || json.Unmarshal(raw, &list) != nil || !list.OK || list.Items == nil {
			t.Fatalf("invalid pending list: %s %v", raw, err)
		}
		if expected == nil && len(list.Items) != 0 || expected != nil && (len(list.Items) != 1 || list.Items[0] != *expected) {
			t.Fatalf("wrong pending items: %s", raw)
		}
	}
	reject := func(transferID, sender string, status int, code string) {
		t.Helper()
		raw, err := e.requestV2("DELETE", relayBase+"outgoing/"+transferID+"?device_id="+sender, nil, nil, status)
		var out protocol.ErrorResponse
		if err != nil || json.Unmarshal(raw, &out) != nil || out.OK || out.Code != code {
			t.Fatalf("rejection: %s err=%v, want %d %s", raw, err, status, code)
		}
	}
	m := storeForReceipt(t, e, "list")
	reject(m.TransferID, "", 400, protocol.ErrCodeBadRequest)
	reject(m.TransferID, "other", 404, protocol.ErrCodeTransferNotFound)
	outgoing("target", nil, false)
	outgoing("sender", &m, false)
	pending("sender", nil)
	pending("target", &m)
	claim := pullReceipt(t, e, m.TransferID, true)
	reject(m.TransferID, "other", 404, protocol.ErrCodeTransferNotFound)
	reject(m.TransferID, "sender", 409, protocol.ErrCodeTransferInProgress)
	pending("target", nil)
	outgoing("sender", &m, true)
	h := commitHeaders(m)
	h.Set(receiptIDHeader, claim)
	e.v2("POST", relayBase+"commit/"+m.TransferID, h, nil, 200)
	reject(m.TransferID, "sender", 404, protocol.ErrCodeTransferNotFound)
	outgoing("sender", nil, false)
	m = storeForReceipt(t, e, "expire")
	expired := time.Unix(m.CreatedAt, 0).Add(e.cfg.OfflineTTL)
	e.srv.OfflineStore().SetClock(func() time.Time { return expired })
	// Check before any list request or cleaner could sweep the expired record.
	reject(m.TransferID, "sender", 404, protocol.ErrCodeTransferNotFound)
	pending("target", nil)
	outgoing("sender", nil, false)
	assertEmptySpool(t, e)
}

func TestOfflineRevokeConcurrentClaim(t *testing.T) {
	e := newTestEnv(t, nil)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "target"})
	type result struct {
		status int
		claim  string
		body   []byte
		err    error
	}
	for i := range 20 {
		m := storeForReceipt(t, e, "race_"+strconv.Itoa(i))
		start := make(chan struct{})
		issue := func(method, path string) <-chan result {
			req, err := http.NewRequest(method, e.ts.URL+relayBase+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+testToken)
			if method == "GET" {
				req.Header.Set(protocol.HeaderReceipt, protocol.ReceiptCommitV1)
			}
			ch := make(chan result, 1)
			go func() {
				<-start
				resp, err := e.client.Do(req)
				if err != nil {
					ch <- result{err: err}
					return
				}
				data, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				ch <- result{resp.StatusCode, resp.Header.Get(receiptIDHeader), data, err}
			}()
			return ch
		}
		pull := issue("GET", "pull/"+m.TransferID)
		revoke := issue("DELETE", "outgoing/"+m.TransferID+"?device_id=sender")
		close(start)
		p, r := <-pull, <-revoke
		if p.err != nil || r.err != nil {
			t.Fatalf("pull=%v revoke=%v", p.err, r.err)
		}
		switch {
		case p.status == 200 && r.status == 409:
			var conflict protocol.ErrorResponse
			if string(p.body) != "abc" || json.Unmarshal(r.body, &conflict) != nil || conflict.Code != protocol.ErrCodeTransferInProgress {
				t.Fatalf("pull=%q conflict=%s", p.body, r.body)
			}
			h := commitHeaders(m)
			h.Set(receiptIDHeader, p.claim)
			e.v2("POST", relayBase+"commit/"+m.TransferID, h, nil, 200)
		case p.status == 404 && r.status == 200:
			var ack protocol.AckResponse
			if json.Unmarshal(r.body, &ack) != nil || !ack.OK {
				t.Fatalf("revoke=%s", r.body)
			}
			e.v2("POST", relayBase+"commit/"+m.TransferID, commitHeaders(m), nil, 404)
		default:
			t.Fatalf("pull=%d revoke=%d", p.status, r.status)
		}
		assertEmptySpool(t, e)
	}
}
