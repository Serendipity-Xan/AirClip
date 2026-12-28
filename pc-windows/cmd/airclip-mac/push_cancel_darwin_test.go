package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

// Exercise Darwin startup and a negotiated v1 push, not just a legacy POST
// accepted by a receipt-capable listener.
func TestCancelReceiptLANPushAndClipboardPull(t *testing.T) {
	a, ch := testEngine(t)
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache, err := receiver.NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agg := a.newReceiver(cache)
	t.Cleanup(agg.Close)
	srv, err := a.startLAN(cert, agg)
	if err != nil {
		t.Fatal(err)
	}
	self, client := listenClient(t, a, cert, srv)
	ch.next(t, "state")
	cfg := a.store.Get()
	request := func(method, endpoint string, body io.Reader) *http.Request {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "https://"+self.LANAddrs[0]+"/api/v1/lan/"+endpoint, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set(protocol.HeaderFromID, "phone")
		return req
	}
	lookup := request("GET", "receipt", nil)
	lookup.Header.Set(protocol.HeaderToID, cfg.DeviceID)
	lookup.Header.Set(protocol.HeaderBatchID, "b_"+strings.Repeat("a", 32))
	lookup.Header.Set(protocol.HeaderBatchIndex, "0")
	lookup.Header.Set(protocol.HeaderBatchTotal, "1")
	lookup.Header.Set(protocol.HeaderSize, "2048")
	lookup.Header.Set("X-AirClip-Receipt", "1")
	lookup.Header.Set("X-AirClip-SHA256", fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Repeat("x", 2048)))))
	r, w := io.Pipe()
	defer w.Close()
	push := request("POST", "push", r)
	push.Header = lookup.Header.Clone()
	push.Header.Set(protocol.HeaderKind, protocol.KindFile)
	push.Header.Set(protocol.HeaderFilename, "test.bin")
	type result struct {
		res *http.Response
		err error
	}
	done := make(chan result, 1)
	do := func(req *http.Request) { res, err := client.Do(req); done <- result{res, err} }
	go do(push)
	if _, err := w.Write([]byte("xxxxxxx")); err != nil {
		t.Fatal(err)
	}
	id := ch.phase(t, "running")["id"].(string)
	start := time.Now()
	a.control(command{Op: "cancel", ID: id})
	if ch.phase(t, "cancelled")["id"] != id {
		t.Fatal("wrong transfer cancelled")
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.res.Body.Close()
		t.Logf("cancel to receipt response: %v HTTP %d", time.Since(start), got.res.StatusCode)
		var reply protocol.ErrorResponse
		if err := json.NewDecoder(got.res.Body).Decode(&reply); err != nil || got.res.StatusCode != 500 || reply.Code != "DELIVERY_UNCONFIRMED" {
			t.Fatal("expected unconfirmed receipt")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("receipt upload stalled")
	}
	for _, dir := range []string{cfg.ReceiveDir, cache.Root()} {
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatal("partial data left behind")
		}
	}
	receipt, err := client.Do(lookup)
	if err != nil {
		t.Fatal(err)
	}
	defer receipt.Body.Close()
	var proof struct{ State string }
	if err := json.NewDecoder(receipt.Body).Decode(&proof); err != nil || receipt.StatusCode != 200 || proof.State != "unknown" {
		t.Fatal("unexpected receipt for incomplete file")
	}
	go do(request("GET", "clipboard", nil))
	read := ch.next(t, "read")
	a.reply(command{ID: read["id"].(string), Kind: "text", Text: "synthetic"})
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.res.Body.Close()
	body, err := io.ReadAll(got.res.Body)
	if err != nil || got.res.StatusCode != 200 || string(body) != "synthetic" {
		t.Fatal("clipboard pull failed")
	}
	history := ch.phase(t, "success")
	if history["text"] != nil || history["target"] != "phone" || history["size"] != float64(len(body)) {
		t.Fatal("unexpected clipboard metadata")
	}
}
