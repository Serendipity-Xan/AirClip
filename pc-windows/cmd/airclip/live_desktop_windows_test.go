package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

type liveDest struct {
	phoneTestWriter
	seq   atomic.Uint32
	files []string
}

func (w *liveDest) Sequence() uint32 { return w.seq.Load() }
func (w *liveDest) WriteFilesIfCurrent(paths []string, rev uint32) error {
	if w.Sequence() != rev {
		return clipboard.ErrClipboardChanged
	}
	w.writes++
	w.files = paths
	return nil
}

func TestLiveDesktopTLS(t *testing.T) {
	for _, scenario := range []string{"text", "disconnected-lan", "image", "single", "multi", "expired-hint", "new-copy", "late-text", "before-read", "pending-copy", "pending-replay", "replaced-peer", "wrong-requester", "unverified-ip", "mixed", "old-mac", "unsupported", "no-id", "lost", "wrong-to", "truncated", "bad-name", "extra-part"} {
		t.Run(scenario, func(t *testing.T) {
			var reads, public, captures, confirmations atomic.Int32
			desk, store, _, _ := phoneTestHost(t, func(http.ResponseWriter, *http.Request) { public.Add(1) })
			src, err := config.NewStore(filepath.Join(t.TempDir(), "test.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "disconnected-lan" {
				if _, err := store.Update(func(c *config.Config) { c.Disconnect = true }); err != nil || store.Get().ServerURL == "" {
					t.Fatal("missing disconnected LAN fixture")
				}
			}
			cfg := store.Network()
			_, err = src.Update(func(c *config.Config) {
				c.Token = cfg.Token
				c.DeviceID = "source"
				c.DefaultTargetID = "never"
				c.ServerURL = ""
			})
			if err != nil {
				t.Fatal(err)
			}
			dest := &liveDest{}
			desk.phone.writer = dest
			root := t.TempDir()
			desk.phone.root = root
			desk.phone.cache = filepath.Join(root, "staging", "run")
			desk.phone.history = openHistory(root)
			if err := os.MkdirAll(desk.phone.cache, 0700); err != nil {
				t.Fatal(err)
			}
			const name = "同名 + %.bin"
			a, b := filepath.Join(t.TempDir(), name), filepath.Join(t.TempDir(), name)
			raw := bytes.Repeat([]byte{0, 255, 13, 10, 42}, 100000)
			if os.WriteFile(a, raw, 0600) != nil || os.WriteFile(b, nil, 0600) != nil {
				t.Fatal("fixture")
			}
			var pic bytes.Buffer
			if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
				t.Fatal(err)
			}
			source := windowsPull{store: src, read: func() (clipboard.Content, error) {
				captures.Add(1)
				if scenario == "new-copy" || scenario == "late-text" {
					dest.seq.Add(1)
				}
				if scenario == "wrong-requester" || scenario == "unverified-ip" {
					t.Error("unverified requester reached clipboard")
				}
				switch scenario {
				case "text", "disconnected-lan", "late-text":
					return clipboard.Content{Kind: clipboard.ContentText, Text: "  合成 \n"}, nil
				case "image":
					return clipboard.Content{Kind: clipboard.ContentImage, PNGBytes: pic.Bytes()}, nil
				case "mixed":
					return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{a, filepath.Dir(b)}}, nil
				case "single":
					return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{a}}, nil
				}
				return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{a, b}}, nil
			}}
			checks := lan.LiveClipboardHandler(store.Get, nil)
			requester := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/clipboard/confirm" {
					confirmations.Add(1)
					if scenario == "pending-copy" {
						dest.seq.Add(1)
					}
					if scenario == "pending-replay" {
						initial := httptest.NewRecorder()
						checks.ServeHTTP(initial, r)
						if initial.Code != 204 {
							t.Error("initial confirmation failed")
						}
					}
					checks.ServeHTTP(w, r)
					return
				}
				if r.URL.Path != "/api/v1/lan/ping" || r.Header.Get("Authorization") != "Bearer "+cfg.Token {
					t.Error("unexpected reverse lookup")
					w.WriteHeader(403)
					return
				}
				id := cfg.DeviceID
				if scenario == "wrong-requester" {
					id = "wrong"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "device_id": id})
			}))
			defer requester.Close()
			requesterAddr := strings.TrimPrefix(requester.URL, "https://")
			if scenario == "unverified-ip" {
				requesterAddr = "127.0.0.2:1"
			}
			verify := source.verifiedLAN(func() []protocol.DeviceInfo {
				return []protocol.DeviceInfo{{DeviceID: cfg.DeviceID, LANAddrs: []string{requesterAddr}, LANCertFP: lan.CertFingerprintDER(requester.Certificate().Raw)}}
			}, nil)
			actual := lan.LiveClipboardHandler(src.Network, verify)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/ping" {
					data := map[string]any{"device_id": "source", "ok": true}
					if scenario == "before-read" {
						dest.seq.Add(1)
					}
					if scenario == "unsupported" {
						data["clipboard_pull_supported"] = false
					}
					if scenario == "no-id" {
						delete(data, "device_id")
					}
					_ = json.NewEncoder(w).Encode(data)
					return
				}
				reads.Add(1)
				if r.Header.Get(protocol.HeaderToID) != "source" || r.Header.Get(protocol.HeaderFromID) != cfg.DeviceID || r.Header.Get("X-AirClip-Accept-Files") != "1" {
					t.Error("wrong source or request")
				}
				switch scenario {
				case "old-mac":
					w.Header().Set(protocol.HeaderFromID, "source")
					w.Header().Set(protocol.HeaderKind, "queued")
					w.Header().Set("Content-Length", "0")
					return
				case "lost":
					panic(http.ErrAbortHandler)
				case "wrong-to", "truncated", "bad-name", "extra-part":
					h := w.Header()
					h.Set(protocol.HeaderFromID, "source")
					h.Set(protocol.HeaderToID, cfg.DeviceID)
					h.Set(protocol.HeaderKind, "file")
					h.Set(protocol.HeaderMime, "application/octet-stream")
					h.Set(protocol.HeaderFilename, "sample.bin")
					h.Set("Content-Length", "1")
					if scenario == "truncated" {
						h.Set("Content-Length", "2")
					}
					if scenario == "wrong-to" {
						h.Set(protocol.HeaderToID, "other")
					}
					if scenario == "bad-name" {
						h.Set(protocol.HeaderFilename, "..%2Fsample")
					}
					if scenario == "extra-part" {
						h.Del("Content-Length")
						h.Set(protocol.HeaderKind, "files")
						h.Set("X-AirClip-File-Count", "1")
						h.Set(protocol.HeaderMime, "multipart/mixed; boundary=test")
						h.Set("Content-Type", h.Get(protocol.HeaderMime))
						_, _ = w.Write([]byte(strings.Repeat("--test\r\nX-AirClip-Filename: a.bin\r\nContent-Length: 1\r\n\r\nx\r\n", 2) + "--test--\r\n"))
						return
					}
					_, _ = w.Write([]byte{0})
					return
				}
				actual.ServeHTTP(w, r)
			}))
			defer srv.Close()
			platform := "windows"
			if scenario == "old-mac" || scenario == "unsupported" {
				platform = "macos"
			}
			peer := protocol.DeviceInfo{Platform: platform, DeviceID: "source", LANFound: true, Online: true, LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{strings.TrimPrefix(srv.URL, "https://")}}
			peers := func() []protocol.DeviceInfo {
				if reads.Load() > 0 && (scenario != "expired-hint" || captures.Load() > 0) {
					if scenario == "expired-hint" {
						return nil
					}
					if scenario == "replaced-peer" {
						other := peer
						other.LANCertFP = strings.Repeat("f", 64)
						return []protocol.DeviceInfo{other}
					}
				}
				return []protocol.DeviceInfo{peer}
			}
			ticket, err := desk.phone.start(t.Context(), store, peers, command{ID: peer.DeviceID, Value: cfg.ServerURL, Flag: true, Version: int64(cfg.GroupGeneration)})
			if err != nil {
				t.Fatal(err)
			}
			st := waitDesktopPhone(t, desk)
			if st.ID != ticket || public.Load() != 0 || reads.Load() > 1 {
				t.Fatal("incorrect ticket, route or retry")
			}
			if scenario == "pending-copy" || scenario == "pending-replay" {
				if confirmations.Load() != 1 || captures.Load() != 0 {
					t.Fatal("unconfirmed read")
				}
			}
			if (scenario == "late-text" || scenario == "new-copy" || scenario == "text") && (captures.Load() != 1 || confirmations.Load() != 1) {
				t.Fatal("missing authorized read")
			}
			saved, _ := desk.phone.history.snapshot()
			switch scenario {
			case "text", "disconnected-lan":
				if dest.text != "  合成 \n" || dest.writes != 1 {
					t.Fatal(st)
				}
			case "image":
				if !bytes.Equal(dest.image, pic.Bytes()) || dest.writes != 1 {
					t.Fatal(st)
				}
			case "single", "multi", "expired-hint", "new-copy":
				count := 2
				if scenario == "single" {
					count = 1
				}
				if len(saved) != count {
					t.Fatalf("stored=%d %s", len(saved), st.Message)
				}
				for i, v := range saved {
					value, e := os.ReadFile(v.Path)
					if e != nil || i == 0 && !bytes.Equal(value, raw) || i == 1 && len(value) != 0 {
						t.Fatal("bytes incorrect")
					}
					if scenario != "new-copy" && (len(dest.files) != count || dest.files[i] != v.Path || dest.writes != 1) {
						t.Fatal("not one ordered file list")
					}
				}
				if scenario == "new-copy" && (dest.writes != 0 || !strings.Contains(st.Message, "未覆盖")) {
					t.Fatal(st)
				}
			default:
				if dest.writes != 0 || len(saved) != 0 {
					t.Fatal("unexpected publication")
				}
				if (scenario == "before-read" || scenario == "unsupported" || scenario == "no-id") && reads.Load() != 0 {
					t.Fatal("early read")
				}
				if scenario == "old-mac" && !strings.Contains(st.Message, "请求对方回传") {
					t.Fatal(st)
				}
				rows := desktopDevices(cfg, peers())
				desk.phone.annotate(cfg, peers(), rows)
				if (rows[0]["pullUnsupported"] == true) != (scenario == "unsupported") {
					t.Error("capability classification")
				}
			}
		})
	}
}
