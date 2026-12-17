package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestPullUpgrade(t *testing.T) {
	for _, value := range []string{"missing", "true", "false"} {
		t.Run(value, func(t *testing.T) {
			a, out := testEngine(t)
			path := a.store.Path()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if value != "missing" {
				data = bytes.Replace(data, []byte("{"), []byte(`{"allow_file_pull":`+value+`,`), 1)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			a.store, err = config.NewStore(path, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.store.Update(func(c *config.Config) { c.DisableClipboardWrite = true }); err != nil {
				t.Fatal(err)
			}
			data, err = os.ReadFile(path)
			if err != nil || bytes.Contains(data, []byte("allow_file_pull")) {
				t.Fatal("obsolete preference persisted")
			}
			phone, in := testEngine(t)
			if _, err := phone.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token }); err != nil {
				t.Fatal(err)
			}
			p, _ := listen(t, phone)
			in.next(t, "state")
			a.updatePeers([]protocol.DeviceInfo{p})
			out.next(t, "devices")
			got := askForClipboard(t, a, out, p.DeviceID, true, command{Kind: "text", Text: "allowed"}, nil)
			if string(got.Body) != "allowed" {
				t.Fatal("auto-write affected remote pull")
			}
			file := filepath.Join(t.TempDir(), "sample.bin")
			want := []byte("single file")
			if err := os.WriteFile(file, want, 0600); err != nil {
				t.Fatal(err)
			}
			got = askForClipboard(t, a, out, p.DeviceID, true, command{Kind: "files", Paths: []string{file}}, nil)
			if got.Kind != "queued" || len(got.Body) != 0 {
				t.Fatal("file pull was not queued")
			}
			_, sent := out.completed(t, "send", 1)
			published, received := in.completed(t, "receive", 1)
			paths := published["paths"].([]any)
			files, err := os.ReadDir(phone.store.Get().ReceiveDir)
			if err != nil || len(files) != 1 || len(paths) != 1 || sent[0]["target"] != p.DeviceID || received[0]["target"] != a.store.Get().DeviceID || sent[0]["route"] != protocol.ModeLAN || received[0]["route"] != protocol.ModeLAN {
				t.Fatal("wrong target, route or file count")
			}
			body, err := os.ReadFile(paths[0].(string))
			if err != nil || !bytes.Equal(body, want) {
				t.Fatal("wrong file contents")
			}
			t.Logf("requester=A copies=1 size=%d SHA256=%x sent=%v received=%v", len(body), sha256.Sum256(body), sent[0]["route"], received[0]["route"])
		})
	}
}

func TestPullGroupABA(t *testing.T) {
	a, out := testEngine(t)
	original := a.store.Get().Token
	got := askForClipboard(t, a, out, "phone", false, command{Kind: "text", Text: "private"}, func() {
		for _, token := range []string{config.GenerateToken(), original} {
			if _, err := a.store.Update(func(c *config.Config) { c.Token = token }); err != nil {
				t.Fatal(err)
			}
		}
	})
	if got.Kind != "error" || len(got.Body) != 0 {
		t.Fatal("stale reply returned across group changes")
	}
}

func TestPullHTTPSRefusals(t *testing.T) {
	a, out := testEngine(t)
	self, client := listen(t, a)
	if _, ok := out.next(t, "state")["allowFilePull"]; ok {
		t.Fatal("removed setting still advertised")
	}
	if _, err := a.store.Update(func(c *config.Config) {
		c.HiddenDeviceIDs = []string{"hidden"}
		c.Routes = map[string]config.Route{"blocked": {Mask: config.Relay}, "edited": {Mask: config.Local, Edit: config.Direct}}
	}); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"", self.DeviceID, "hidden", "blocked", "edited"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+self.LANAddrs[0]+"/api/v1/lan/clipboard", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(protocol.HeaderFromID, peer)
		req.Header.Set("Authorization", "Bearer "+a.store.Get().Token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get(protocol.HeaderKind) != "error" || resp.Header.Get(protocol.HeaderMessage) == "" || resp.Header.Get(protocol.HeaderFilename) != "" || len(body) != 0 || len(out) != 0 {
			t.Fatal("rejected request triggered clipboard read or returned data")
		}
	}
}

func TestPullHTTPSGroupChange(t *testing.T) {
	for _, stage := range []string{"after-authentication", "awaiting-snapshot"} {
		t.Run(stage, func(t *testing.T) {
			a, out := testEngine(t)
			self, client := listen(t, a)
			out.next(t, "state")
			peer := protocol.DeviceInfo{DeviceID: "phone", LANCertFP: "pin", LANAddrs: []string{"127.0.0.1:1"}}
			a.updatePeers([]protocol.DeviceInfo{peer})
			out.next(t, "devices")
			path := filepath.Join(t.TempDir(), "file.bin")
			if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
				t.Fatal(err)
			}
			original := a.store.Get().Token
			changeGroups := func() error {
				for _, token := range []string{config.GenerateToken(), original} {
					if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=win&token=" + token}); err != nil {
						return err
					}
				}
				a.peerMu.Lock()
				a.updatePeers([]protocol.DeviceInfo{peer})
				a.peerMu.Unlock()
				return nil
			}
			if stage == "after-authentication" {
				a.server.SetAuthenticatedClipboardProvider(func(id string, local bool, auth config.Config) protocol.ClipboardSnapshot {
					if err := changeGroups(); err != nil {
						t.Error(err)
					}
					return a.authenticatedSnapshot(id, local, auth)
				})
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+self.LANAddrs[0]+"/api/v1/lan/clipboard", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(protocol.HeaderFromID, peer.DeviceID)
			req.Header.Set("Authorization", "Bearer "+original)
			response := make(chan *http.Response, 1)
			go func() {
				resp, err := client.Do(req)
				if err != nil {
					t.Error(err)
				}
				response <- resp
			}()
			if stage == "awaiting-snapshot" {
				read := out.next(t, "read")
				if err := changeGroups(); err != nil {
					t.Fatal(err)
				}
				a.reply(command{ID: read["id"].(string), Kind: "files", Paths: []string{path}})
			}
			resp := <-response
			if resp == nil {
				t.Fatal("no response")
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusUnauthorized || len(data) != 0 || resp.Header.Get(protocol.HeaderKind) != "" {
				t.Fatal("stale request succeeded")
			}
			for range 2 {
				out.next(t, "paired")
				out.next(t, "devices")
				out.next(t, "status")
			}
			out.next(t, "devices")
			if len(out) != 0 || a.sending || a.waiting != nil {
				t.Fatal("stale request read or sent files")
			}
		})
	}
}

func TestPullReadErrors(t *testing.T) {
	a, out := testEngine(t)
	for reason, hint := range map[string]string{"permission": "权限", "requester": "请求设备", "unsupported": "不支持", "unavailable": "重新复制", "private-path": "重新复制"} {
		reply := command{Kind: "error", Reason: reason, Text: "private-path", PNG: []byte("bytes"), Paths: []string{a.store.Path()}}
		got := askForClipboard(t, a, out, "phone", false, reply, nil)
		if got.Kind != "error" || !strings.Contains(got.Message, hint) || strings.Contains(got.Message, "private-path") || len(got.Body) != 0 || got.Filename != "" || len(out) != 0 {
			t.Fatal("missing reason or unsafe data fallback")
		}
	}
}

func TestPullLegacyCommandRejected(t *testing.T) {
	a, _ := testEngine(t)
	var req command
	if err := json.Unmarshal([]byte(`{"op":"clipboardSettings","allowFilePull":true}`), &req); err != nil {
		t.Fatal(err)
	}
	if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=win&token=" + config.GenerateToken()}); err != nil {
		t.Fatal(err)
	}
	if a.configure(req) == nil {
		t.Fatal("obsolete setting accepted in a different group")
	}
}
