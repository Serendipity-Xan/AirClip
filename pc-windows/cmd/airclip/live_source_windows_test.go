package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func TestWindowsLiveSourceRejectsMixedAndPrivate(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(path string) string {
		if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first := write(filepath.Join(dir, "first.bin"))
	private := write(filepath.Join(filepath.Dir(store.Path()), "history.json"))
	linked := filepath.Join(dir, "linked.bin")
	if err := os.Link(private, linked); err != nil {
		t.Fatal(err)
	}
	for stage, second := range map[string]string{
		"folder": dir, "private": private, "hardlink": linked, "missing": filepath.Join(dir, "missing.bin"),
		"lnk": write(filepath.Join(dir, "shortcut.LnK")), "url": write(filepath.Join(dir, "shortcut.URL")),
		"stream": first + ":data", "alias": first + ".", "relative": "relative.bin",
	} {
		t.Run(stage, func(t *testing.T) {
			p := windowsPull{store: store, read: func() (clipboard.Content, error) {
				return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{first, second}}, nil
			}, dispatch: func(pullRequest, []string, []os.FileInfo) { t.Error("unsafe reverse dispatch") }}
			for _, opts := range []lan.LivePullOptions{{}, {AcceptFile: true}, {AcceptFile: true, AcceptFiles: true}} {
				got := p.liveSnapshot(t.Context(), "peer", store.Network(), opts)
				if got.Kind != "error" || len(got.Files) != 0 || len(got.Body) != 0 || got.Filename != "" || strings.Contains(got.Message, dir) {
					t.Fatal("unsafe batch escaped")
				}
			}
		})
	}
}

func TestWindowsLiveSourceRejectsPathsAndCancelledRead(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	var text string
	p := windowsPull{store: store, read: func() (clipboard.Content, error) {
		reads++
		return clipboard.Content{Kind: clipboard.ContentText, Text: text}, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if p.liveSnapshot(ctx, "peer", store.Network(), lan.LivePullOptions{}).Kind != "error" || reads != 0 {
		t.Fatal("cancelled request read the clipboard")
	}
	for _, sample := range []string{`"C:\synthetic data\f.bin"`, `c:/synthetic/f.bin`, `\\share\item`, "intro\r\n/storage/example/data", "file:///tmp/a", "CONTENT://example/f", "AirClip://pair", store.Network().Token} {
		text = sample
		got := p.liveSnapshot(t.Context(), "peer", store.Network(), lan.LivePullOptions{})
		if got.Kind != "error" || len(got.Body) != 0 || got.Filename != "" {
			t.Fatal("sensitive text escaped")
		}
	}
	text = "https://example.invalid/a/b"
	if got := p.liveSnapshot(t.Context(), "peer", store.Network(), lan.LivePullOptions{}); got.Kind != "text" || string(got.Body) != text {
		t.Fatal("regular URL not preserved")
	}
}

const sourceTestPullID = "0123456789abcdef0123456789abcdef"

func TestWindowsLiveSourceConfirmOnce(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		pings, confirms, reads, discoveries int32
	}{
		{"confirmed", 1, 1, 1, 0}, {"legacy", 1, 0, 1, 0}, {"manual", 1, 1, 1, 0},
		{"missing", 1, 1, 1, 1}, {"moved", 1, 1, 1, 1}, {"lost-ping", 2, 1, 1, 1},
		{"changed-pin", 0, 0, 0, 1}, {"wrong-pin", 0, 0, 0, 1}, {"different-ip", 0, 0, 0, 1},
		{"duplicate", 0, 0, 0, 0}, {"duplicate-fresh", 0, 0, 0, 1}, {"expired", 0, 0, 0, 0},
		{"wrong-device", 2, 0, 0, 1}, {"revoked-at-ping", 1, 0, 0, 0},
		{"redirect", 1, 1, 0, 0}, {"denied", 1, 1, 0, 0}, {"plain-ok", 1, 1, 0, 0},
		{"lost-confirm", 1, 1, 0, 0}, {"revoked", 1, 1, 0, 0}, {"cancelled", 1, 1, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := config.NewStore(filepath.Join(t.TempDir(), "settings.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.name == "expired" {
				past, done := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer done()
				ctx = past
			}
			cfg := store.Network()
			var pings, confirms atomic.Int32
			var reads, discoveries int32
			revoke := func() {
				if _, err := store.Update(func(c *config.Config) { c.HiddenDeviceIDs = []string{"peer"} }); err != nil {
					t.Error(err)
				}
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+cfg.Token {
					t.Error("wrong group")
				}
				switch r.RequestURI {
				case "/api/v1/lan/ping":
					if pings.Add(1) == 1 && tc.name == "lost-ping" {
						panic(http.ErrAbortHandler)
					}
					id := "peer"
					if tc.name == "wrong-device" {
						id = "other"
					}
					if tc.name == "revoked-at-ping" {
						revoke()
					}
					_ = json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: id})
				case "/api/v1/lan/clipboard/confirm":
					confirms.Add(1)
					if pings.Load() == 0 || r.Method != http.MethodHead || r.ContentLength != 0 || r.Header.Get(protocol.HeaderFromID) != cfg.DeviceID || r.Header.Get(protocol.HeaderToID) != "peer" || r.Header.Get(lan.PullIDHeader) != sourceTestPullID {
						t.Error("unbound confirmation")
					}
					switch tc.name {
					case "redirect":
						w.Header().Set("Location", "/redirected")
						w.WriteHeader(http.StatusTemporaryRedirect)
						return
					case "denied":
						w.WriteHeader(http.StatusForbidden)
						return
					case "plain-ok":
						w.WriteHeader(http.StatusOK)
						return
					case "lost-confirm":
						panic(http.ErrAbortHandler)
					case "revoked":
						revoke()
					case "cancelled":
						cancel()
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Error("redirect followed or unexpected request")
				}
			}))
			defer srv.Close()
			peer := protocol.DeviceInfo{DeviceID: "peer", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
			if tc.name == "manual" {
				_, err = store.Update(func(c *config.Config) {
					c.Routes = map[string]config.Route{"peer": {Mask: config.Local, Address: peer.LANAddrs[0], Fingerprint: peer.LANCertFP}}
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			cached := peer
			switch tc.name {
			case "changed-pin", "moved":
				cached.LANAddrs = []string{"127.0.0.2:1"}
			case "different-ip":
				cached.LANAddrs = []string{"127.0.0.2:1"}
				peer = cached
			case "wrong-pin":
				cached.LANCertFP = strings.Repeat("0", 64)
				peer = cached
			}
			if tc.name == "changed-pin" {
				cached.LANCertFP = strings.Repeat("0", 64)
			}
			p := windowsPull{store: store, read: func() (clipboard.Content, error) {
				reads++
				if confirms.Load() != tc.confirms {
					t.Error("read before confirmation")
				}
				return clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, nil
			}}
			provider := p.verifiedLAN(func() []protocol.DeviceInfo {
				switch tc.name {
				case "manual":
					t.Fatal("manual endpoint used discovery")
				case "missing", "duplicate-fresh":
					return nil
				case "duplicate":
					return []protocol.DeviceInfo{cached, cached}
				}
				return []protocol.DeviceInfo{cached}
			}, func(context.Context, config.Config) []protocol.DeviceInfo {
				discoveries++
				if tc.name == "duplicate-fresh" {
					return []protocol.DeviceInfo{peer, peer}
				}
				return []protocol.DeviceInfo{peer}
			})
			opt := lan.LivePullOptions{AcceptFile: true, RemoteAddr: "127.0.0.1:12345", PullID: sourceTestPullID}
			if tc.name == "legacy" {
				opt.PullID = ""
			}
			got := provider(ctx, "peer", store.Network(), opt)
			if pings.Load() != tc.pings || confirms.Load() != tc.confirms || reads != tc.reads || discoveries != tc.discoveries || tc.reads == 0 && got.Kind != "error" || tc.reads == 1 && got.Kind != "text" {
				t.Fatalf("pings %d, confirmations %d, reads %d, refreshes %d, result %s", pings.Load(), confirms.Load(), reads, discoveries, got.Kind)
			}
		})
	}
}

func TestWindowsLiveSourceCompatibility(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{path}
	reverse := make(chan string, 4)
	p := windowsPull{store: store, read: func() (clipboard.Content, error) {
		return clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, nil
	}, dispatch: func(r pullRequest, _ []string, _ []os.FileInfo) { reverse <- r.peer }}
	pull := func(opts lan.LivePullOptions) lan.LiveClipboardResult {
		return p.liveSnapshot(t.Context(), "peer", store.Network(), opts)
	}
	one := lan.LivePullOptions{AcceptFile: true}
	both := lan.LivePullOptions{AcceptFile: true, AcceptFiles: true}
	if one.FileKind(1, 25<<20) != "file" || one.FileKind(1, (25<<20)+1) != "" || both.FileKind(1, (25<<20)+1) != "files" {
		t.Fatal("invalid direct size negotiation")
	}
	got := pull(one)
	if got.Kind != "file" || len(got.Files) != 1 {
		t.Fatal("single file not returned directly")
	}
	confirmed := one
	confirmed.PullID = sourceTestPullID
	if result := pull(confirmed); result.Kind != "file" || len(result.Files) != 1 {
		t.Fatal("confirmed single file was not returned directly")
	}
	checkNoQueue := func() {
		t.Helper()
		result := pull(confirmed)
		if result.Kind != "error" || len(result.Files) != 0 || !strings.Contains(result.Message, "主动发送") {
			t.Fatal("confirmed request fell back to an unbound transfer")
		}
	}
	large := filepath.Join(filepath.Dir(path), "large.bin")
	if err := os.WriteFile(large, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, (25<<20)+1); err != nil {
		t.Fatal(err)
	}
	paths = []string{large}
	checkNoQueue()
	paths = []string{path, path}
	checkNoQueue()
	if pull(one).Kind != "queued" {
		t.Fatal("old client lost reverse transfer")
	}
	select {
	case peer := <-reverse:
		if peer != "peer" {
			t.Fatal("wrong requester")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing reverse transfer")
	}
	both.PullID = sourceTestPullID
	if batch := pull(both); batch.Kind != "files" || len(batch.Files) != 2 {
		t.Fatal("batch was not streamed")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := got.Files[0].Open(); err == nil {
		f.Close()
		t.Fatal("replacement accepted")
	}
}
