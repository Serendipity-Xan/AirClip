package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func askForClipboard(t *testing.T, a *engine, out events, peer string, wantFiles bool, reply command, beforeReply func()) protocol.ClipboardSnapshot {
	t.Helper()
	result := make(chan protocol.ClipboardSnapshot, 1)
	go func() { result <- a.snapshot(peer, true) }()
	read := out.next(t, "read")
	if read["allowFiles"] != wantFiles {
		t.Fatalf("wrong file permission: %v", read["allowFiles"])
	}
	if beforeReply != nil {
		beforeReply()
	}
	reply.ID = read["id"].(string)
	a.reply(reply)
	return <-result
}

func TestPullClipboardPrivacy(t *testing.T) {
	a, out := testEngine(t)
	for _, reply := range []command{
		{Kind: "files", Paths: []string{a.store.Path()}},
		{Kind: "text", Text: "prefix\nAirCLIP://PAIR?token=private"},
		{Kind: "text", Text: " file:///private/hidden"},
	} {
		got := askForClipboard(t, a, out, "phone", false, reply, nil)
		if (got.Kind != "empty" && got.Kind != "error") || len(got.Body) != 0 || got.Filename != "" || len(out) != 0 {
			t.Fatal("clipboard disclosed protected content")
		}
	}
}

func TestFilePullOnlyToRequester(t *testing.T) {
	a, out := testEngine(t)
	b, in := testEngine(t)
	other, otherEvents := testEngine(t)
	self, client := listen(t, a)
	out.next(t, "state")
	for _, target := range []*engine{b, other} {
		if _, err := target.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token; c.DeviceName = "same" }); err != nil {
			t.Fatal(err)
		}
	}
	phone, _ := listen(t, b)
	def, _ := listen(t, other)
	in.next(t, "state")
	otherEvents.next(t, "state")
	a.updatePeers([]protocol.DeviceInfo{phone, def})
	out.next(t, "devices")
	if _, err := a.store.Update(func(c *config.Config) { c.DefaultTargetID = def.DeviceID; c.DisableClipboardWrite = true }); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(t.TempDir(), "中文 + #.bin"), filepath.Join(t.TempDir(), "中文 + #.bin")}
	for i, path := range paths {
		if err := os.WriteFile(path, bytes.Repeat([]byte{0x6a}, i*3123), 0600); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+self.LANAddrs[0]+"/api/v1/lan/clipboard", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(protocol.HeaderFromID, phone.DeviceID)
	req.Header.Set("Authorization", "Bearer "+config.GenerateToken())
	foreign, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	foreign.Body.Close()
	if foreign.StatusCode != http.StatusUnauthorized || len(out) != 0 {
		t.Fatal("foreign group triggered clipboard read")
	}
	req.Header.Set("Authorization", "Bearer "+a.store.Get().Token)
	response := make(chan *http.Response, 1)
	go func() { resp, _ := client.Do(req); response <- resp }()
	read := out.next(t, "read")
	if read["allowFiles"] != true {
		t.Fatal("verified LAN requester was refused")
	}
	reply := command{ID: read["id"].(string), Kind: "files", Paths: paths, Target: def.DeviceID}
	a.reply(reply)
	a.reply(reply)
	resp := <-response
	if resp == nil {
		t.Fatal("clipboard request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get(protocol.HeaderKind) != "queued" || len(body) != 0 || resp.Header.Get(protocol.HeaderFilename) != "" || resp.Header.Get(protocol.HeaderMessage) != protocol.EncodeHeaderValue("已请求传输 2 个文件") {
		t.Fatal("expected path-free queued response")
	}
	_, sent := out.completed(t, "send", 2)
	published, received := in.completed(t, "receive", 2)
	if resp.Header.Get("X-AirClip-Mode") != protocol.ModeLAN || a.store.Get().DefaultTargetID != def.DeviceID {
		t.Fatal("wrong response channel or default target changed")
	}
	if files, err := os.ReadDir(b.store.Get().ReceiveDir); err != nil || len(files) != len(paths) {
		t.Fatal("wrong number of copies delivered to requester")
	}
	if len(published["paths"].([]any)) != len(paths) {
		t.Fatal("incomplete file list")
	}
	for i, path := range published["paths"].([]any) {
		got, err := os.ReadFile(path.(string))
		want := bytes.Repeat([]byte{0x6a}, i*3123)
		if err != nil || !bytes.Equal(got, want) || sha256.Sum256(got) != sha256.Sum256(want) || sent[i]["target"] != phone.DeviceID || received[i]["target"] != self.DeviceID || sent[i]["route"] != protocol.ModeLAN || received[i]["route"] != protocol.ModeLAN {
			t.Fatal("wrong target, route, order or content")
		}
		t.Logf("requester=A default=B copies=1 size=%d SHA256=%x sent=%v received=%v", len(got), sha256.Sum256(got), sent[i]["route"], received[i]["route"])
	}
	if files, err := os.ReadDir(other.store.Get().ReceiveDir); err != nil || len(files) != 0 || len(otherEvents) != 0 {
		t.Fatal("default peer received requester's files")
	}
}

func TestFilePullRefusals(t *testing.T) {
	a, out := testEngine(t)
	p := protocol.DeviceInfo{DeviceID: "phone", LANAddrs: []string{"127.0.0.1:1"}, LANCertFP: "pinned"}
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	hide := func(value bool) {
		if _, err := a.store.Update(func(c *config.Config) {
			c.HiddenDeviceIDs = nil
			if value {
				c.HiddenDeviceIDs = []string{p.DeviceID}
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.bin")
	if err := os.WriteFile(path, []byte("bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, files []string, change func()) {
		t.Helper()
		s := askForClipboard(t, a, out, p.DeviceID, true, command{Kind: "files", Paths: files}, change)
		if s.Kind != "error" || s.Filename != "" || len(s.Body) > 0 || strings.Contains(s.Message, dir) || len(out) != 0 {
			t.Fatal("unsafe file selection or stale request accepted")
		}
	}
	a.stage = filepath.Join(filepath.Dir(a.store.Path()), "staging", "session")
	for _, files := range [][]string{nil, {path, dir}, {path, path + ".absent"}, {"relative"}, {path, a.store.Path()}} {
		check(t, files, nil)
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(path, link); err != nil {
			t.Skip("symbolic links unavailable on this host")
		}
		check(t, []string{path, link}, nil)
	})
	check(t, []string{path}, func() { hide(true) })
	hide(false)
	check(t, []string{path}, func() {
		if _, err := a.store.Update(func(c *config.Config) { c.Routes[p.DeviceID] = config.Route{Mask: config.Relay} }); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := a.store.Update(func(c *config.Config) { delete(c.Routes, p.DeviceID) }); err != nil {
		t.Fatal(err)
	}
	old := seenPeer{peer: p, seen: time.Now().Add(-presenceTTL)}
	check(t, []string{path}, func() { a.recent = map[string]seenPeer{p.DeviceID: old} })
	if s := askForClipboard(t, a, out, p.DeviceID, false, command{Kind: "files", Paths: []string{path}}, nil); s.Kind != "error" {
		t.Fatal("expired destination accepted")
	}
	a.recent = nil
	check(t, []string{path}, func() { a.sending = true })
	a.sending = false
	check(t, []string{path}, func() { a.waiting = &pendingSend{} })
	a.waiting = nil
	check(t, []string{path}, func() { changed := p; changed.LANCertFP = "new"; a.peers[p.DeviceID] = changed })
	check(t, []string{path}, func() { delete(a.peers, p.DeviceID) })
	a.peers[p.DeviceID] = p
	check(t, []string{path}, func() {
		if _, err := a.store.Update(func(c *config.Config) { c.Token = config.GenerateToken() }); err != nil {
			t.Fatal(err)
		}
	})
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.ctx = ctx
	check(t, []string{path}, cancel)
}

// Hold task registration so the second reply deterministically overlaps the
// first, then close the app before the queued transfer can touch the network.
func TestFilePullDuplicateAndShutdown(t *testing.T) {
	a, phone, out, in, _, destination := pairedEngines(t)
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.ctx = ctx
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	pending := make(chan protocol.ClipboardSnapshot, 2)
	var requests []command
	for range 2 {
		go func() { pending <- a.snapshot(destination.DeviceID, true) }()
		requests = append(requests, command{ID: out.next(t, "read")["id"].(string), Kind: "files", Paths: []string{path}})
	}
	a.taskMu.Lock()
	a.reply(requests[0])
	first := <-pending
	a.reply(requests[1])
	second := <-pending
	cancel()
	a.taskMu.Unlock()
	if first.Kind != "queued" || second.Kind != "error" || !strings.Contains(second.Message, "稍后") {
		t.Fatal("concurrent duplicate was not refused")
	}
	out.next(t, "status")
	if out.next(t, "status")["message"] != "已取消发送" {
		t.Fatal("missing shutdown cancellation")
	}
	if files, err := os.ReadDir(phone.store.Get().ReceiveDir); err != nil || len(files) > 0 || len(in) != 0 {
		t.Fatal("sent after shutdown")
	}
}

func TestPairLinkNotRetainedInTransfer(t *testing.T) {
	a, out := testEngine(t)
	g := a.store.Get().GroupGeneration
	meta := protocol.TransferMeta{Kind: protocol.KindText, FromDeviceID: "phone", GroupGeneration: &g, BatchID: transferID(), TransferID: transferID(), BatchTotal: 1}
	job := transfer.Incoming(meta)
	a.track(meta.TransferID, job, "phone", meta.Kind, "")
	out.phase(t, "running")
	a.published(meta, "", "airclip://pair?token=private")
	job.Finish(true)
	a.report(false)
	if out.phase(t, "success")["text"] != nil {
		t.Fatal("pair link retained in history")
	}
}
