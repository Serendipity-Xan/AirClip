package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Compare hashes without buffering an entire large file on either side.
func TestMultipartAndSavedClipboard(t *testing.T) {
	left, right, out, in, l, r := pairedEngines(t)
	name := "空 格+% & 中文 🌊.bin"
	src := filepath.Join(t.TempDir(), name)
	file, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	block := bytes.Repeat([]byte("0123abcdefg"), 1<<15)
	want := sha256.New()
	for i := 0; i < 32; i++ {
		block[0] = byte(i)
		if _, err := io.MultiWriter(file, want).Write(block); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(right.store.Get().ReceiveDir, name)
	if err := os.WriteFile(existing, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	left.send(command{Target: r.DeviceID, Kind: "files", Paths: []string{src}})
	_, sent := out.completed(t, "send", 1)
	_, saved := in.completed(t, "receive", 1)
	if sent[0]["size"].(float64) <= sender.LANMultipartThreshold || sent[0]["speed"].(float64) <= 0 || saved[0]["size"] != sent[0]["size"] || saved[0]["name"] != name || saved[0]["path"] == existing || right.server.ActiveMultipartSessions() != 0 {
		t.Fatal("multipart event or session leak", sent, saved)
	}
	if body, err := os.ReadFile(existing); err != nil || string(body) != "keep" {
		t.Fatal("overwrote existing file")
	}
	f, err := os.Open(saved[0]["path"].(string))
	if err != nil {
		t.Fatal(err)
	}
	got := sha256.New()
	_, err = io.Copy(got, f)
	_ = f.Close()
	if err != nil || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatal("multipart content changed")
	}
	dir := t.TempDir()
	if err := left.configure(command{Op: "settings", Dir: dir, Auto: new(bool)}); err != nil {
		t.Fatal(err)
	}
	out.next(t, "status")
	stored, err := config.NewStore(left.store.Path(), "")
	if err != nil || !stored.Get().DisableClipboardWrite || stored.Get().ReceiveDir != dir {
		t.Fatal("settings did not persist")
	}
	right.send(command{Target: l.DeviceID, Kind: "text", Text: "保存在文件里 🍓"})
	in.completed(t, "send", 1)
	publish, received := out.completed(t, "receive", 1)
	path := received[0]["path"].(string)
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "保存在文件里 🍓" || publish != nil || received[0]["text"] != nil || filepath.Dir(path) != dir {
		t.Fatal("disabled clipboard not respected")
	}
}

// Use the same batch:index and chunk/control requests as Android, without
// requiring an emulator, internet access, or a real system pasteboard.
func TestAndroidLANControlAndDisconnect(t *testing.T) {
	a, ch := testEngine(t)
	self, client := listen(t, a)
	ch.next(t, "state")
	cfg := a.store.Get()
	post := func(method, path string, body io.Reader, batch string, size int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "https://"+self.LANAddrs[0]+"/api/v1/lan/"+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set(protocol.HeaderFromID, "android")
		req.Header.Set(protocol.HeaderToID, cfg.DeviceID)
		req.Header.Set(protocol.HeaderBatchID, batch)
		req.Header.Set(protocol.HeaderSize, strconv.Itoa(size))
		req.Header.Set(protocol.HeaderKind, protocol.KindFile)
		req.Header.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue("传输 #1.bin"))
		req.Header.Set(protocol.HeaderChunkSize, "262144")
		req.Header.Set("X-AirClip-Task", batch+":0")
		req.Header.Set("X-AirClip-State", "running")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	const chunk = 256 << 10
	batch := transferID()
	init := post("POST", "multipart/init", nil, batch, chunk*4)
	id := ch.next(t, "transfer")["id"].(string)
	if a.server.ActiveMultipartSessions() != 1 {
		t.Fatal("no active session")
	}
	uri := qr.BuildPairURI(config.DefaultConfig(), "127.0.0.1:18443", "fp")
	if a.configure(command{Op: "pair", URI: uri}) == nil || a.store.Get().Token != cfg.Token {
		t.Fatal("group changed while receiving")
	}
	for range 2 {
		ack := post("PUT", "multipart/"+init["transfer_id"].(string)+"/0", bytes.NewReader(make([]byte, chunk)), batch, chunk)
		if ack["ok"] != true || ack["chunk_index"] != float64(0) || ack["bytes"] != float64(chunk) {
			t.Fatal("missing or invalid first chunk acknowledgement", ack)
		}
	}
	progress := ch.phase(t, "running")
	if progress["done"] != float64(chunk) || progress["size"] != float64(4*chunk) {
		t.Fatal("duplicate chunk double counted", progress)
	}
	for _, tc := range []struct{ op, state string }{{"pause", "paused"}, {"resume", "running"}, {"cancel", "cancelled"}} {
		a.control(command{Op: tc.op, ID: id})
		ev := ch.phase(t, tc.state)
		if ev["id"] != id || post("POST", "control", nil, batch, 0)["state"] != tc.state {
			t.Fatal("peer state does not match", tc)
		}
	}
	if a.server.ActiveMultipartSessions() != 0 {
		t.Fatal("session not released")
	}
	if response := post("POST", "push", strings.NewReader("interrupted"), transferID(), 100); response["ok"] == true {
		t.Fatal("accepted a short stream")
	}
	ch.phase(t, "failed")
	if files, err := os.ReadDir(cfg.ReceiveDir); err != nil || len(files) != 0 {
		t.Fatal("published incomplete data")
	}
	if err := a.configure(command{Op: "pair", URI: uri}); err != nil {
		t.Fatal(err)
	}
	ch.next(t, "paired")
}

func (ch events) phase(t *testing.T, phase string) event {
	t.Helper()
	for {
		ev := ch.next(t, "transfer")
		if ev["phase"] == phase {
			return ev
		}
		if ev["phase"] != "running" {
			t.Fatalf("unexpected transfer %v", ev)
		}
	}
}

func TestCancelBlockedLANReadAndClipboardPull(t *testing.T) {
	a, ch := testEngine(t)
	self, client := listen(t, a)
	ch.next(t, "state")
	cfg := a.store.Get()
	makeRequest := func(method, endpoint string, body io.Reader) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), method, "https://"+self.LANAddrs[0]+"/api/v1/lan/"+endpoint, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set(protocol.HeaderFromID, "phone")
		return req
	}
	// A slow writer leaves the server blocked inside a socket read. Cancel
	// locally and require the server to finish before closing the writer.
	r, w := io.Pipe()
	defer w.Close()
	req := makeRequest("POST", "push", r)
	req.Header.Set(protocol.HeaderKind, protocol.KindFile)
	req.Header.Set(protocol.HeaderBatchID, transferID())
	req.Header.Set(protocol.HeaderSize, "2048")
	resp := make(chan *http.Response, 1)
	go func() { res, _ := client.Do(req); resp <- res }()
	if _, err := w.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	ev := ch.phase(t, "running")
	a.control(command{Op: "cancel", ID: ev["id"].(string)})
	ch.phase(t, "cancelled")
	select {
	case result := <-resp:
		if result != nil {
			result.Body.Close()
			if result.StatusCode < 400 {
				t.Fatal("partial file acknowledged")
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked socket did not unblock")
	}
	if files, err := os.ReadDir(cfg.ReceiveDir); err != nil || len(files) != 0 {
		t.Fatal("partial data published")
	}
	pull := makeRequest("GET", "clipboard", nil)
	go func() { res, _ := client.Do(pull); resp <- res }()
	read := ch.next(t, "read")
	a.reply(command{ID: read["id"].(string), Kind: "text", Text: "a private message"})
	res := <-resp
	if res == nil {
		t.Fatal("clipboard request failed")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || string(b) != "a private message" {
		t.Fatal("clipboard mismatch")
	}
	history := ch.phase(t, "success")
	if history["text"] != nil || history["target"] != "phone" || history["size"] != float64(len(b)) {
		t.Fatal("unexpected clipboard metadata", history)
	}
}

func TestBatchControlsUseLocalInstances(t *testing.T) {
	a, ch := testEngine(t)
	batch := transferID()
	track := func(id, peer string, idx int, sending bool) (*transfer.Task, event) {
		job := transfer.Begin(batch, idx, 4, "sample", "phone", 10, sending)
		job.Route("lan")
		a.track(id, job, peer, "file", "")
		return job, ch.phase(t, "running")
	}
	first, e1 := track("one", "peer", 0, true)
	second, e2 := track("two", "peer", 1, true)
	other, e3 := track("other", "second-peer", 2, true)
	incoming, e4 := track("receive", "peer", 3, false)
	if e1["batch"] == "" || e1["batch"] == batch || e1["batch"] != e2["batch"] || e1["batch"] == e3["batch"] || e1["batch"] == e4["batch"] || e2["index"] != float64(1) || e2["total"] != float64(4) || e2["route"] != "lan" {
		t.Fatal("invalid or ambiguous local batches", e1, e2, e3, e4)
	}
	for _, whole := range []bool{true, false} {
		a.control(command{Op: "cancel", IDs: []string{"one", "other"}, Whole: whole})
		if first.State() != transfer.Running || other.State() != transfer.Running {
			t.Fatal("mixed selection crossed local batches")
		}
	}
	a.control(command{Op: "pause", IDs: []string{"one", "two", "missing", "one"}, Whole: true})
	ch.phase(t, "paused")
	ch.phase(t, "paused")
	if other.State() != transfer.Running || incoming.State() != transfer.Running || first.State() != transfer.Paused || second.State() != transfer.Paused {
		t.Fatal("wrong batch was paused")
	}
	a.control(command{Op: "resume", IDs: []string{"two"}})
	if ch.phase(t, "running")["id"] != "two" || first.State() != transfer.Paused {
		t.Fatal("detail resumed siblings")
	}
	a.control(command{Op: "cancel", ID: "one", IDs: []string{"other"}})
	if first.State() != transfer.Paused || other.State() != transfer.Running {
		t.Fatal("accepted ambiguous selection")
	}
	second.Finish(true)
	a.report(false)
	ch.phase(t, "success")
	replacement, _ := track("retry", "peer", 1, true)
	a.control(command{Op: "cancel", IDs: []string{"one", "two"}, Whole: true})
	if ch.phase(t, "cancelled")["id"] != "one" || replacement.State() != transfer.Running || second.State() != transfer.Done {
		t.Fatal("stale cancel changed replacement or completed task")
	}
}

func TestFailureCategoriesDoNotLeakPrivateDetails(t *testing.T) {
	for input, expected := range map[string]string{"deadline exceeded": "超时", "no space left": "空间", "证书": "安全连接", "permission denied": "权限", "other": "发送未完成"} {
		msg := failureMessage(input+" /Users/private/file.txt", true)
		if strings.Contains(msg, "private") || !strings.Contains(msg, expected) {
			t.Errorf("bad category for %s", input)
		}
	}
}

func TestRejectedSelectionsHaveSeparateLocalBatches(t *testing.T) {
	a, ch := testEngine(t)
	dir := t.TempDir()
	req := command{Kind: "files", Target: "phone", Paths: []string{filepath.Join(dir, "a"), filepath.Join(dir, "b")}}
	var previous string
	for range 2 {
		a.rejected(req, "phone", "timeout")
		first, second := ch.phase(t, "failed"), ch.phase(t, "failed")
		batch, _ := first["batch"].(string)
		if batch == "" || batch == previous || second["batch"] != batch || first["index"] != float64(0) || second["index"] != float64(1) || second["total"] != float64(2) {
			t.Fatal("ambiguous rejected selection")
		}
		previous = batch
		ch.next(t, "error")
	}
}

func TestRejectedRetryPreservesOriginal(t *testing.T) {
	a, ch := testEngine(t)
	req := command{Kind: "files", Target: "android", Paths: []string{filepath.Join(t.TempDir(), "missing.zip")}}
	const why = "等待目标设备上线超时（15 秒），未发送"
	a.rejected(req, "设备", why)
	if ev := ch.phase(t, "failed"); ev["message"] != why || ev["target"] != req.Target || ev["path"] != req.Paths[0] {
		t.Fatal("lost original failure metadata", ev)
	}
	ch.next(t, "error")
	req.ID = "record-id"
	a.rejected(req, "设备", why)
	if ev := ch.next(t, "retryRejected"); ev["id"] != req.ID {
		t.Fatal("failed to release retried record", ev)
	}
	ch.next(t, "error")
}

func TestInstanceControlAndProgress(t *testing.T) {
	a, ch := testEngine(t)
	id, batch := transferID(), transferID()
	job := transfer.Begin(batch, 0, 1, "sample", "phone", 4096, true)
	a.track(id, job, "android", "file", "")
	ch.phase(t, "running")
	a.control(command{Op: "pause", ID: id})
	ch.phase(t, "paused")
	ctx, cancel := job.Bind(t.Context())
	defer cancel()
	read := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, job.Reader(ctx, bytes.NewReader(make([]byte, 1024))))
		read <- err
	}()
	select {
	case <-read:
		t.Fatal("paused reader advanced")
	case <-time.After(270 * time.Millisecond):
	}
	a.control(command{Op: "resume", ID: id})
	ch.phase(t, "running")
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	a.report(true)
	if ev := ch.phase(t, "running"); ev["done"] != float64(1024) || ev["speed"].(float64) <= 0 {
		t.Fatal("missing byte progress", ev)
	}
	a.control(command{Op: "cancel", ID: id})
	ch.phase(t, "cancelled")
	if ctx.Err() == nil {
		t.Fatal("sender was not cancelled")
	}
	retry := transfer.Begin(batch, 0, 1, "sample", "phone", 4096, true)
	a.track(transferID(), retry, "android", "file", "")
	ch.phase(t, "running")
	a.control(command{Op: "cancel", ID: id})
	if retry.State() != transfer.Running {
		t.Fatal("stale control affected retry")
	}
	retry.Fail("private detail", nil)
	a.report(false)
	if ev := ch.phase(t, "failed"); strings.Contains(ev["message"].(string), "private detail") {
		t.Fatal("leaked internal error")
	}
}
