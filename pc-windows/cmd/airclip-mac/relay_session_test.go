package main

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func waitForEvent(t *testing.T, out events, match func(event) bool) event {
	t.Helper()
	timeout := time.After(25 * time.Second)
	for {
		select {
		case e := <-out:
			if match(e) {
				return e
			}
			if e["event"] == "error" || e["phase"] == "failed" {
				t.Fatal("unexpected event", e["message"], e["phase"])
			}
		case <-timeout:
			t.Fatal("expected event not received")
		}
	}
}

// Measure bytes actually read, including partial and overlapped attempts.
type relayMeter struct {
	io.ReadCloser
	total, high *atomic.Int64
	offset      int64
}

func (m *relayMeter) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	m.total.Add(int64(n))
	m.offset += int64(n)
	for old := m.high.Load(); old < m.offset; old = m.high.Load() {
		if m.high.CompareAndSwap(old, m.offset) {
			break
		}
	}
	return n, err
}

func TestSessionRelayDelivery(t *testing.T) {
	s := newMacRelayServer(t)
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = s.client.Transport
	var grants, commits, pulls, legacy, v2, bytesPut, bytesGot, blocked atomic.Int64
	var cut, interrupted atomic.Bool
	var puts, gets [6]atomic.Int64
	meter := func(path string, body io.ReadCloser, total *atomic.Int64, seen []atomic.Int64) io.ReadCloser {
		_, key, _ := strings.Cut(path, "/chunk/")
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 || idx >= len(seen) {
			t.Error("bad chunk", path)
			return body
		}
		return &relayMeter{ReadCloser: body, total: total, high: &seen[idx]}
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, testPrefix+"/api/")
		switch {
		case path == "v1/relay/authorize":
			grants.Add(1)
		case path == "v1/relay/push":
			legacy.Add(1)
		case strings.HasPrefix(path, "v1/relay/commit/"):
			commits.Add(1)
		case strings.HasPrefix(path, "v1/relay/pull/"):
			pulls.Add(1)
		case path == "v2/relay/init":
			v2.Add(1)
		case strings.HasPrefix(path, "v2/relay/") && strings.Contains(path, "/chunk/"):
			if r.Method == "PUT" {
				r.Body = meter(path, r.Body, &bytesPut, puts[:])
				if strings.HasSuffix(path, "/chunk/2") && interrupted.CompareAndSwap(false, true) {
					_, _ = io.CopyN(io.Discard, r.Body, 8192)
					w.WriteHeader(503)
					return
				}
			} else if r.Method == "GET" {
				pulls.Add(1)
				if strings.HasSuffix(path, "/chunk/1") && cut.CompareAndSwap(false, true) {
					w.WriteHeader(503)
					return
				}
			}
		case path == "v1/ws", path == "v1/routes", path == "v1/relay/control", strings.HasPrefix(path, "v2/relay/"):
		default:
			blocked.Add(1)
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.Method == "GET" && strings.Contains(resp.Request.URL.Path, "/chunk/") && resp.StatusCode == 200 {
			resp.Body = meter(resp.Request.URL.Path, resp.Body, &bytesGot, gets[:])
		}
		return nil
	}
	a, left := testEngine(t)
	b, right := testEngine(t)
	ids := []string{a.store.Get().DeviceID, b.store.Get().DeviceID}
	for i, x := range []*engine{a, b} {
		if _, err := x.store.Update(func(c *config.Config) {
			c.Token = s.token
			c.ServerURL = endpoint.URL + testPrefix
			c.SendLANOnly = false
			c.SetRoute(ids[1-i], config.Relay, "")
		}); err != nil {
			t.Fatal(err)
		}
		listen(t, x)
		x.stunServers = []string{}
		x.startNetwork()
	}
	defer func() {
		for _, x := range []*engine{a, b} {
			x.peerMu.Lock()
			x.netState.cancel()
			x.peerMu.Unlock()
			x.workers.Wait()
		}
	}()
	for i, x := range []*engine{a, b} {
		networkEventually(t, "relay peer online", func() bool {
			x.peerMu.Lock()
			defer x.peerMu.Unlock()
			return x.netState.connected && x.netState.devices[ids[1-i]].Online
		})
	}
	const payload = "synthetic V1 text"
	large := strings.Repeat("V2 first and last", 160001)
	for i, src := range []*engine{a, b} {
		dst := []*engine{b, a}[i]
		sent, received := left, right
		if i == 1 {
			sent, received = right, left
		}
		data := payload
		req := command{Op: "send", Target: ids[1-i], Kind: "text", Text: data}
		if i == 1 {
			data = large
			req.Kind = "files"
			req.Text = ""
			req.Paths = []string{qaFile(t, filepath.Join(t.TempDir(), "resume.bin"), data)}
		}
		before := pulls.Load()
		src.send(req)
		e := waitForEvent(t, sent, func(e event) bool { return e["event"] == "waiting" && e["id"] != "" })
		if grants.Load() != int64(i) {
			t.Fatal("automatic upload")
		}
		src.storeWait(command{Op: "storeWait", ID: e["id"].(string), Target: req.Target, StorageOffer: e["storageOffer"].(string)})
		invitation := waitForEvent(t, received, func(e event) bool { return e["event"] == "relayInvites" && len(e["items"].([]any)) != 0 })
		items := invitation["items"].([]any)
		row := items[0].(map[string]any)
		if len(items) != 1 || row["target"] != ids[i] || row["route"] != "stream" || row["size"] != float64(len(data)) || pulls.Load() != before {
			t.Fatal("automatic claim or wrong metadata", row)
		}
		selectItem := command{Op: "receiveRelay", ID: row["id"].(string)}
		dst.chooseRelay(selectItem)
		dst.chooseRelay(selectItem)
		pub := waitForEvent(t, received, func(e event) bool { return e["event"] == "publish" })
		success := func(e event) bool { return e["phase"] == "success" }
		in := waitForEvent(t, received, success)
		out := waitForEvent(t, sent, success)
		checkDeliveryIDs(t, pub, []string{in["id"].(string)})
		if in["route"] != "stream" || out["route"] != "stream" || in["done"] != float64(len(data)) || out["done"] != in["done"] || out["target"] != req.Target || in["target"] != ids[i] {
			t.Fatal(in, out)
		}
		var body []byte
		if i == 0 {
			body = []byte(pub["text"].(string))
		} else {
			var err error
			body, err = os.ReadFile(in["path"].(string))
			if err != nil {
				t.Fatal(err)
			}
		}
		if sha256.Sum256(body) != sha256.Sum256([]byte(data)) {
			t.Fatal("hash mismatch")
		}
		t.Logf("V%d route=stream size=%d SHA256=%x", i+1, len(body), sha256.Sum256(body))
	}
	var uniquePut, uniqueGet int64
	for i := range puts {
		uniquePut += puts[i].Load()
		uniqueGet += gets[i].Load()
	}
	t.Logf("V2 PUT=%d GET=%d payload=%d repeated PUT=%d repeated GET=%d", bytesPut.Load(), bytesGot.Load(), len(large), bytesPut.Load()-uniquePut, bytesGot.Load()-uniqueGet)
	if !interrupted.Load() || uniquePut != int64(len(large)) || uniqueGet != uniquePut || bytesPut.Load()-uniquePut < 8192 {
		t.Fatal("incomplete resume or byte count")
	}
	if files, err := os.ReadDir(a.store.Get().ReceiveDir); err != nil || len(files) != 1 {
		t.Fatal("V2 delivery count", len(files), err)
	}
	if grants.Load() != 2 || commits.Load() != 1 || legacy.Load() != 1 || v2.Load() != 1 || !cut.Load() || blocked.Load() != 0 || bytesPut.Load() < int64(len(large)) || bytesGot.Load() < int64(len(large)) {
		t.Fatal("unexpected request counts", grants.Load(), commits.Load(), legacy.Load(), v2.Load(), cut.Load(), blocked.Load())
	}
}

func TestInviteInvalidation(t *testing.T) {
	a, out := testEngine(t)
	c, err := a.store.Update(func(c *config.Config) { c.ServerURL = "http://127.0.0.1:1"; c.SendLANOnly = false })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.netState.ctx = ctx
	a.netState.connected = true
	meta := protocol.TransferMeta{Mode: "stream", TransferID: "wire", BatchID: "batch", BatchTotal: 1, FromDeviceID: "phone", ToDeviceID: c.DeviceID, Kind: "file", Size: 3}
	a.inviteRelay(ctx, meta)
	a.inviteRelay(ctx, meta)
	e := out.next(t, "relayInvites")
	h := e["items"].([]any)[0].(map[string]any)["id"].(string)
	if h == meta.TransferID || len(out) != 0 {
		t.Fatal("duplicate or leaked handle")
	}
	a.chooseRelay(command{Op: "ignoreRelay", ID: h})
	out.next(t, "relayInvites")
	a.chooseRelay(command{Op: "receiveRelay", ID: h})
	meta.BatchTotal = 2
	meta.TransferID = "first"
	a.inviteRelay(ctx, meta)
	stale := out.next(t, "relayInvites")["items"].([]any)[0].(map[string]any)["id"].(string)
	meta.BatchIndex = 1
	meta.TransferID = "second"
	a.inviteRelay(ctx, meta)
	rows := out.next(t, "relayInvites")["items"].([]any)
	a.chooseRelay(command{Op: "receiveRelay", ID: stale})
	if len(rows) != 2 || len(out) != 0 {
		t.Fatal("stale selection expanded")
	}
	a.chooseRelay(command{Op: "ignoreRelay", ID: rows[0].(map[string]any)["id"].(string)})
	if len(out.next(t, "relayInvites")["items"].([]any)) != 0 {
		t.Fatal("batch was not cleared")
	}
	cancel()
	a.inviteRelay(ctx, meta)
	if len(out) != 0 {
		t.Fatal("stale action revived a transfer")
	}
}
