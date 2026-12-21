package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func liveMacPair(t *testing.T, platform string) (*engine, events, *engine, events, *httptest.Server) {
	t.Helper()
	source, reads := testEngine(t)
	dest, results := testEngine(t)
	cfg := source.store.Get()
	if _, err := dest.store.Update(func(c *config.Config) { c.Token = cfg.Token }); err != nil {
		t.Fatal(err)
	}
	dest.netState.ctx = t.Context()
	s := httptest.NewTLSServer(lan.LiveClipboardHandler(source.store.Get, source.liveSnapshot))
	t.Cleanup(s.Close)
	d := httptest.NewTLSServer(lan.LiveClipboardHandler(dest.store.Get, dest.liveSnapshot))
	t.Cleanup(d.Close)
	source.updatePeers([]protocol.DeviceInfo{livePeer(d, dest.store.Get().DeviceID, platform)})
	reads.next(t, "devices")
	dest.updatePeers([]protocol.DeviceInfo{livePeer(s, cfg.DeviceID, protocol.PlatformMacOS)})
	results.next(t, "devices")
	return source, reads, dest, results, s
}

func TestMacLiveMacFile(t *testing.T) {
	source, reads, dest, out, _ := liveMacPair(t, protocol.PlatformMacOS)
	const name = "测试 + #.bin"
	path := filepath.Join(t.TempDir(), name)
	dir := dest.store.Get().ReceiveDir
	original := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	id := source.store.Get().DeviceID
	setPull(t, dest, out, id, "")
	req := command{ID: "recv", Target: id, PullKey: dest.pullChoices[id].key, UseDefault: true}
	dest.pullPhone(req)
	read := reads.next(t, "read")
	source.reply(command{ID: read["id"].(string), Kind: "files", Paths: []string{path}})
	e := out.next(t, "phoneClipboard")
	dest.workers.Wait()
	paths, ok := e["paths"].([]any)
	if !ok || len(paths) != 1 || e["kind"] != "files" || e["body"] != nil || e["id"] != req.ID || e["target"] != id || read["allowFiles"] != true {
		t.Fatal("missing confirmed file", e["message"])
	}
	got := paths[0].(string)
	data, err := os.ReadFile(got)
	prior, priorErr := os.ReadFile(original)
	files, listErr := os.ReadDir(dir)
	if !filepath.IsAbs(got) || filepath.Dir(got) != dir || got == original || err != nil || string(data) != "fixture" || priorErr != nil || string(prior) != "original" || listErr != nil || len(files) != 2 || len(reads)+len(out) != 0 {
		t.Fatal("clobber, residue, or independent delivery")
	}
}

// Match Android LivePullHttp: Accept-File only, a ticket and both device IDs.
// Use a sparse fixture and stream the reply instead of buffering 25 MiB.
func TestMacLiveAndroidProvider(t *testing.T) {
	source, reads, dest, _, s := liveMacPair(t, "android")
	from, to := source.store.Get(), dest.store.Get()
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"exact", "oversized", "multiple", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			size := int64(maxPullFile)
			if mode == "oversized" {
				size++
			}
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
			ticket := lan.NewPullTicket(from.DeviceID, to.DeviceID, s.Listener.Addr().String(), func(config.Config) error {
				if mode == "unconfirmed" {
					return context.Canceled
				}
				return nil
			})
			defer ticket.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL+"/api/v1/lan/clipboard", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+to.Token)
			req.Header.Set(protocol.HeaderFromID, to.DeviceID)
			req.Header.Set(protocol.HeaderToID, from.DeviceID)
			req.Header.Set(lan.PullIDHeader, ticket.ID)
			req.Header.Set("X-AirClip-Accept-File", "1")
			req.Header.Set("X-AirClip-Pull-Timeout-Ms", "15000")
			response := make(chan *http.Response, 1)
			go func() { resp, _ := s.Client().Do(req); response <- resp }()
			if mode != "unconfirmed" {
				read := reads.next(t, "read")
				paths := []string{path}
				if mode == "multiple" {
					paths = append(paths, path)
				}
				source.reply(command{ID: read["id"].(string), Kind: "files", Paths: paths})
			}
			resp := <-response
			if resp == nil || resp.StatusCode != 200 {
				t.Fatal("request failed")
			}
			defer resp.Body.Close()
			h := resp.Header
			n, err := io.Copy(io.Discard, resp.Body)
			if err != nil || h.Get(protocol.HeaderToID) != to.DeviceID || h.Get(protocol.HeaderFromID) != from.DeviceID || len(reads) != 0 || source.sending {
				t.Fatal("unexpected read, unbound response, or independent send")
			}
			if mode == "exact" {
				if h.Get(protocol.HeaderKind) != "file" || h.Get(protocol.HeaderFilename) != "sample.bin" || n != maxPullFile || resp.ContentLength != maxPullFile || h.Get(protocol.HeaderMime) != "application/octet-stream" {
					t.Fatal("25 MiB boundary rejected")
				}
			} else if n != 0 || h.Get(protocol.HeaderKind) != "error" || h.Get(protocol.HeaderFilename) != "" || mode != "unconfirmed" && protocol.DecodeHeaderValue(h.Get(protocol.HeaderMessage)) != pullSendInstead {
				t.Fatal("unexpected reverse payload or missing Android guidance")
			}
		})
	}
}

func TestMacLiveRefusalAndTimeout(t *testing.T) {
	for _, mode := range []string{"拒绝", "超时", "手机已取消本次拉取"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "拒绝":
					w.WriteHeader(http.StatusForbidden)
				case "超时":
					w.WriteHeader(http.StatusGatewayTimeout)
				default:
					w.Header().Set(protocol.HeaderFromID, "and-chosen")
					w.Header().Set(protocol.HeaderKind, "error")
					w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(mode))
				}
			}))
			defer s.Close()
			a, out, req := phoneFixture(t, s.URL)
			a.pullPhone(req)
			e := out.next(t, "phoneClipboard")
			a.workers.Wait()
			if e["kind"] != "error" || !strings.Contains(e["message"].(string), mode) || e["body"] != nil || e["paths"] != nil || len(out) != 0 {
				t.Fatal("denial or timeout not terminal")
			}
		})
	}
}
