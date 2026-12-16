package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/server/internal/protocol"
)

const v2Base = "/api/v2/relay/"
const blockSize = 524288

type v2Status struct {
	OK        bool   `json:"ok"`
	Mode      string `json:"mode"`
	ID        string `json:"transfer_id"`
	ChunkSize int    `json:"chunk_size"`
	Next      int    `json:"next"`
	Done      bool   `json:"done"`
}

func (e *testEnv) connectV2(device string) *websocket.Conn {
	e.t.Helper()
	previous := e.srv.Hub().RelayV2Client(device)
	h := http.Header{}
	h.Set("Authorization", "Bearer "+testToken)
	h.Set("X-AirClip-Relay", "2")
	conn, _, err := websocket.DefaultDialer.Dial(e.wsURL("/api/v1/ws"), h)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteJSON(protocol.WSClientMessage{Type: "hello", DeviceID: device, Name: device, Platform: "test"}); err != nil {
		e.t.Fatal(err)
	}
	var welcome protocol.WSWelcomeMessage
	if err := conn.ReadJSON(&welcome); err != nil || welcome.Type != "welcome" || len(welcome.PendingItems) != 0 {
		e.t.Fatalf("welcome %v, %v", welcome, err)
	}
	deadline := time.Now().Add(time.Second)
	for e.srv.Hub().RelayV2Client(device) == previous || e.srv.Hub().RelayV2Client(device) == nil {
		if time.Now().After(deadline) {
			e.t.Fatal("v2 connection not registered")
		}
		time.Sleep(time.Millisecond)
	}
	return conn
}

func checkIncoming(t *testing.T, conn *websocket.Conn, id string) {
	t.Helper()
	for {
		var event struct {
			Type     string `json:"type"`
			Transfer struct {
				protocol.TransferMeta
				Version   int `json:"relay_v"`
				ChunkSize int `json:"chunk_size"`
			} `json:"transfer"`
		}
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "devices_updated" {
			continue
		}
		m := event.Transfer
		if event.Type != "incoming_transfer" || m.TransferID != id || m.Mode != "stream" || m.Version != 2 || m.ChunkSize != blockSize || m.Filename != "样例.bin" {
			t.Fatalf("incoming = %+v", event)
		}
		return
	}
}

func v2Headers(from, to, batch string, size int) http.Header {
	h := http.Header{}
	h.Set(protocol.HeaderFromID, from)
	h.Set(protocol.HeaderToID, to)
	h.Set(protocol.HeaderBatchID, batch)
	h.Set(protocol.HeaderBatchIndex, "0")
	h.Set(protocol.HeaderBatchTotal, "1")
	h.Set(protocol.HeaderSize, strconv.Itoa(size))
	h.Set(protocol.HeaderKind, protocol.KindFile)
	h.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue("样例.bin"))
	return h
}

func (e *testEnv) requestV2(method, path string, h http.Header, body []byte, want int) ([]byte, error) {
	req, err := http.NewRequest(method, e.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if h != nil {
		req.Header = h.Clone()
	}
	if want != 401 {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	if method == "PUT" && req.Header.Get("X-AirClip-SHA256") == "" {
		req.Header.Set("X-AirClip-SHA256", fmt.Sprintf("%x", sha256.Sum256(body)))
	}
	res, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != want {
		return nil, fmt.Errorf("%s %s: got %d want %d (%q)", method, path, res.StatusCode, want, data[:min(len(data), 200)])
	}
	if method == "GET" && want == 200 && strings.Contains(path, "/chunk/") && res.Header.Get("X-AirClip-SHA256") != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return nil, fmt.Errorf("wrong chunk digest for %s", path)
	}
	return data, nil
}

func (e *testEnv) v2(method, path string, h http.Header, body []byte, want int) v2Status {
	e.t.Helper()
	data, err := e.requestV2(method, path, h, body, want)
	if err != nil {
		e.t.Fatal(err)
	}
	var result v2Status
	if want == 200 && (json.Unmarshal(data, &result) != nil || !result.OK) {
		e.t.Fatalf("invalid JSON result %s", data)
	}
	return result
}

func TestRelayV2BidirectionalResume(t *testing.T) {
	e := newTestEnv(t, nil)
	pc, mobile := e.connectV2("pc"), e.connectV2("mobile")
	first := bytes.Repeat([]byte{123}, blockSize)
	last := []byte("last")
	h := v2Headers("pc", "mobile", "batch", len(first)+len(last))
	a := e.v2("POST", v2Base+"init", h, nil, 200)
	if a.ID == "" || a.Mode != "stream" || a.ChunkSize != blockSize || a.Next != 0 || a.Done {
		t.Fatalf("init %+v", a)
	}
	checkIncoming(t, mobile, a.ID)
	reverse := v2Headers("mobile", "pc", "batch", len(last))
	b := e.v2("POST", v2Base+"init", reverse, nil, 200)
	if b.ID == a.ID {
		t.Fatal("opposite directions shared a session")
	}
	checkIncoming(t, pc, b.ID)
	base := v2Base + a.ID
	back := v2Base + b.ID
	if e.v2("PUT", base+"/chunk/1", nil, last, 200).Done {
		t.Fatal("premature completion")
	}
	e.v2("PUT", base+"/chunk/1", nil, last, 200)
	e.v2("PUT", base+"/chunk/1", nil, []byte("diff"), 409)
	e.v2("PUT", base+"/chunk/0", nil, first, 200)
	e.v2("POST", base+"/ack?next=1", nil, nil, 409)
	for i, data := range [][]byte{last, first} {
		got, err := e.requestV2("GET", base+"/chunk/"+strconv.Itoa(1-i), nil, nil, 200)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("wrong payload: %v", err)
		}
		if i == 0 {
			e.v2("POST", base+"/ack?next=2", nil, nil, 409)
		}
	}
	if state := e.v2("POST", base+"/ack?next=1", nil, nil, 200); state.Next != 1 || state.Done {
		t.Fatalf("first ACK %+v", state)
	}
	e.v2("GET", base+"/chunk/0", nil, nil, 409)
	e.v2("PUT", base+"/chunk/0", nil, first, 200)
	mobile.Close()
	old, _ := e.connectDeviceWS("mobile", "old", "test", nil, "")
	defer old.Close()
	if got := e.v2("POST", v2Base+"init", h, nil, 200); got.ID != a.ID || got.Next != 1 {
		t.Fatalf("lost session after reconnect %+v", got)
	}
	other := v2Headers("pc", "mobile", "other", 2)
	if got := e.v2("POST", v2Base+"init", other, nil, 200); got.Mode != "legacy" {
		t.Fatalf("v1 capability leaked %+v", got)
	}
	mobile = e.connectV2("mobile")
	checkIncoming(t, mobile, a.ID)
	if got, err := e.requestV2("GET", base+"/chunk/1", nil, nil, 200); err != nil || !bytes.Equal(got, last) {
		t.Fatalf("resume %v", err)
	}
	e.v2("PUT", back+"/chunk/0", nil, last, 200)
	if got, err := e.requestV2("GET", back+"/chunk/0", nil, nil, 200); err != nil || !bytes.Equal(got, last) {
		t.Fatalf("reverse %v", err)
	}
	if !e.v2("POST", back+"/ack?next=1", nil, nil, 200).Done {
		t.Fatal("reverse not complete")
	}
	end := e.v2("POST", base+"/ack?next=2", nil, nil, 200)
	if !end.Done || end.Next != 2 || end.ID != a.ID {
		t.Fatalf("bad receipt %+v", end)
	}
	for _, got := range []v2Status{
		e.v2("POST", base+"/ack?next=1", nil, nil, 200),
		e.v2("POST", base+"/ack?next=2", nil, nil, 200),
		e.v2("POST", v2Base+"init", h, nil, 200),
		e.v2("GET", base+"/status?after=2", nil, nil, 200),
		e.v2("PUT", base+"/chunk/1", nil, last, 200),
	} {
		if got != end {
			t.Fatalf("receipt changed %+v", got)
		}
	}
	if len(e.srv.OfflineStore().PendingForDevice("mobile")) != 0 {
		t.Fatal("online relay created offline data")
	}
}

func TestRelayV2ConcurrentWindow(t *testing.T) {
	e := newTestEnv(t, nil)
	e.connectV2("mobile")
	h := v2Headers("pc", "mobile", "batch", blockSize*16+1)
	id := e.v2("POST", v2Base+"init", h, nil, 200).ID
	base := v2Base + id
	e.v2("PUT", base+"/chunk/16", nil, []byte("x"), 425)
	e.v2("GET", base+"/chunk/16", nil, nil, 425)
	e.v2("GET", base+"/chunk/17", nil, nil, 400)
	var wg sync.WaitGroup
	for i := range 16 {
		path := base + "/chunk/" + strconv.Itoa(i)
		data := bytes.Repeat([]byte{byte(i)}, blockSize)
		for _, method := range []string{"GET", "PUT", "PUT"} {
			wg.Go(func() {
				var body []byte
				if method == "PUT" {
					body = data
				}
				got, err := e.requestV2(method, path, nil, body, 200)
				if err != nil || method == "GET" && !bytes.Equal(got, data) {
					t.Errorf("%s %s: %v", method, path, err)
				}
			})
		}
	}
	wg.Wait()
	if got := e.v2("POST", base+"/ack?next=16", nil, nil, 200); got.Next != 16 || got.Done {
		t.Fatalf("merged ACK %+v", got)
	}
	e.v2("PUT", base+"/chunk/16", nil, []byte("x"), 200)
	e.v2("DELETE", base, nil, nil, 200)
	e.v2("GET", base+"/status", nil, nil, 410)
	e.v2("PUT", base+"/chunk/16", nil, []byte("x"), 410)
	e.v2("POST", v2Base+"init", h, nil, 410)
}

func TestRelayV2AuthMetadataAndControl(t *testing.T) {
	e := newTestEnv(t, nil)
	for _, req := range []struct{ method, path string }{
		{"POST", "init"}, {"PUT", "fake/chunk/1"}, {"GET", "fake/chunk/1"},
		{"GET", "fake/status"}, {"POST", "fake/ack?next=1"}, {"DELETE", "fake"},
	} {
		e.v2(req.method, v2Base+req.path, nil, nil, 401)
	}
	e.v2("GET", v2Base+"missing/status", nil, nil, 404)
	h := v2Headers("pc", "mobile", "batch", 1)
	e.v2("POST", v2Base+"init", h, nil, 404)
	e.registerHTTPDevice(protocol.RegisterDeviceRequest{DeviceID: "mobile", Name: "mobile", Platform: "android"})
	if e.v2("POST", v2Base+"init", h, nil, 200).Mode != "legacy" {
		t.Fatal("expected offline fallback")
	}
	e.connectV2("mobile")
	for key, value := range map[string]string{protocol.HeaderSize: "0", protocol.HeaderBatchID: "", protocol.HeaderBatchIndex: "", protocol.HeaderFromID: "", protocol.HeaderKind: "text"} {
		bad := h.Clone()
		bad.Set(key, value)
		e.v2("POST", v2Base+"init", bad, nil, 400)
	}
	e.v2("POST", v2Base+"init", h, []byte("x"), 400)
	id := e.v2("POST", v2Base+"init", h, nil, 200).ID
	base := v2Base + id
	for key, value := range map[string]string{protocol.HeaderSize: "2", protocol.HeaderFilename: "new.bin", protocol.HeaderMime: "image/png"} {
		bad := h.Clone()
		bad.Set(key, value)
		e.v2("POST", v2Base+"init", bad, nil, 409)
	}
	e.v2("PUT", base+"/chunk/0", nil, []byte("xx"), 400)
	invalid := http.Header{}
	invalid.Set("X-AirClip-SHA256", strings.Repeat("a", 64))
	e.v2("PUT", base+"/chunk/0", invalid, []byte("x"), 400)
	e.v2("HEAD", base+"/chunk/0", nil, nil, 405)
	e.v2("POST", base+"/ack?next=1", nil, nil, 409)
	e.v2("POST", base+"/ack?next=99999999999", nil, nil, 409)
	e.v2("POST", base+"/ack?next=-1", nil, nil, 400)
	results := make(chan error, 2)
	for _, suffix := range []string{"/chunk/0", "/status?after=0"} {
		go func() { _, err := e.requestV2("GET", base+suffix, nil, nil, 410); results <- err }()
	}
	control := http.Header{}
	control.Set("X-AirClip-Task", "batch:0")
	control.Set("X-AirClip-Side", "receive")
	control.Set("X-AirClip-State", "cancelled")
	if _, err := e.requestV2("POST", "/api/v1/relay/control", control, nil, 200); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cancel did not wake relay waiters")
		}
	}
	e.v2("POST", base+"/ack?next=0", nil, nil, 410)
}

func TestRelayV2SessionLimitAndConcurrentInit(t *testing.T) {
	e := newTestEnv(t, nil)
	e.connectV2("mobile")
	h := v2Headers("pc", "mobile", "batch", 8)
	var wg sync.WaitGroup
	ids := make(chan string, 24)
	for range cap(ids) {
		wg.Go(func() {
			data, err := e.requestV2("POST", v2Base+"init", h, nil, 200)
			var state v2Status
			if err != nil || json.Unmarshal(data, &state) != nil || state.ID == "" {
				t.Errorf("concurrent init: %v, %s", err, data)
				return
			}
			ids <- state.ID
		})
	}
	wg.Wait()
	close(ids)
	first := <-ids
	for id := range ids {
		if id != first {
			t.Fatal("duplicate sessions")
		}
	}
	for i := 1; i < 32; i++ {
		other := v2Headers("pc", "mobile", fmt.Sprintf("b_%d", i), 1)
		e.v2("POST", v2Base+"init", other, nil, 200)
	}
	over := v2Headers("pc", "mobile", "over", 1)
	e.v2("POST", v2Base+"init", over, nil, 429)
	if e.v2("POST", v2Base+"init", h, nil, 200).ID != first {
		t.Fatal("existing init blocked by session limit")
	}
	e.v2("DELETE", v2Base+first, nil, nil, 200)
	e.v2("POST", v2Base+"init", over, nil, 200)
}
