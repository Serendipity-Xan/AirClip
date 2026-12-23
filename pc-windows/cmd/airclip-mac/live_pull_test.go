package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// Only loopback HTTPS and disposable stores. The bridge is a JSON recorder,
// never the OS pasteboard. Real pinned pings and PullLive run in every LAN case.
func livePeer(s *httptest.Server, id, platform string) protocol.DeviceInfo {
	return protocol.DeviceInfo{DeviceID: id, Platform: platform, LANAddrs: []string{s.Listener.Addr().String()}, LANCertFP: lan.CertFingerprintDER(s.Certificate().Raw)}
}

func liveSource(t *testing.T, platform string, handler http.HandlerFunc) (*engine, events, command) {
	t.Helper()
	a, out, req := phoneFixture(t, "")
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/lan/ping" {
			_, _ = io.WriteString(w, `{"ok":true,"device_id":"and-chosen"}`)
			return
		}
		if r.URL.Path != "/api/v1/lan/clipboard" || r.Header.Get(protocol.HeaderToID) != "and-chosen" ||
			!lan.ValidPullID(r.Header.Get(lan.PullIDHeader)) || r.Header.Get("X-AirClip-Accept-File") != "1" {
			t.Error("incorrect live request")
		}
		w.Header().Set(protocol.HeaderFromID, "and-chosen")
		w.Header().Set(protocol.HeaderToID, r.Header.Get(protocol.HeaderFromID))
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	a.updatePeers([]protocol.DeviceInfo{livePeer(s, req.Target, platform)})
	row := pullRow(t, out.next(t, "devices"), req.Target)
	req.PullKey = row["pullKey"].(string)
	if req.PullKey == "" || row["canDefaultPull"] != true || row["canPull"] != true || row["platform"] != platform {
		t.Fatal("missing explicit pinned source")
	}
	return a, out, req
}

func TestMacLiveDesktopDefaultAndQueued(t *testing.T) {
	var reads atomic.Int32
	a, out, req := liveSource(t, protocol.PlatformWindows, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AirClip-Accept-Files") != "1" || r.Header.Get("X-AirClip-Consent-Ms") != "" {
			t.Error("unexpected desktop negotiation")
		}
		if reads.Add(1) == 1 {
			phoneText(w, "desktop")
			return
		}
		w.Header().Set(protocol.HeaderKind, "queued")
		w.Header().Set("Content-Length", "0")
	})
	setPull(t, a, out, req.Target, "")
	req.UseDefault = true
	a.pullPhone(req)
	if got := out.next(t, "phoneClipboard"); got["kind"] != "text" || got["body"] != base64.StdEncoding.EncodeToString([]byte("desktop")) {
		t.Fatal("desktop read failed", got["message"])
	}
	req.ID, req.UseDefault = "once", false
	a.pullPhone(req)
	got := out.next(t, "phoneClipboard")
	a.workers.Wait()
	if got["kind"] != "queued" || got["paths"] != nil || got["body"] != nil || got["id"] != req.ID || a.store.Get().DefaultPullID != req.Target || a.store.Get().DefaultTargetID != "and-default" {
		t.Fatal("queued treated as delivery or preferences changed")
	}
	p := a.discovered[req.Target]
	p.Platform = protocol.PlatformMacOS
	a.updatePeers([]protocol.DeviceInfo{p})
	out.next(t, "devices")
	a.pullPhone(req)
	if out.next(t, "phoneClipboard")["kind"] != "error" || reads.Load() != 2 {
		t.Fatal("platform change reused a stale key")
	}
}

func TestMacLiveNoWidening(t *testing.T) {
	var calls atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer relay.Close()
	a, out, req := phoneFixture(t, relay.URL)
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"device_id":"another"}`)
	}))
	defer bad.Close()
	for _, platform := range []string{"android", protocol.PlatformWindows, protocol.PlatformMacOS} {
		p := livePeer(bad, req.Target, platform)
		p.Online = true
		a.netState.devices[req.Target] = p
		a.updatePeers([]protocol.DeviceInfo{p})
		out.next(t, "devices")
		req.PullKey = a.pullChoices[req.Target].key
		a.pullPhone(req)
		if got := out.next(t, "phoneClipboard"); req.PullKey == "" || got["kind"] != "error" || calls.Load() != 0 {
			t.Fatal("failed ping widened to relay")
		}
		a.workers.Wait()
		if platform == "android" {
			p.LANAddrs = nil // Relay is now the only eligible route.
		} // A roster address alone does not establish desktop presence.
		a.netState.devices[req.Target] = p
		a.updatePeers(nil)
		row := pullRow(t, out.next(t, "devices"), req.Target)
		if row["pullKey"] == req.PullKey || platform != "android" && row["canPull"] != false {
			t.Fatal("desktop relay or stale LAN choice offered")
		}
		a.pullPhone(req)
		if out.next(t, "phoneClipboard")["kind"] != "error" || calls.Load() != 0 {
			t.Fatal("stale LAN key reached relay")
		}
	}
}

// Exercise the same single-use pending and confirmation HEADs as Android.
func checkLiveTicket(t *testing.T, callback *httptest.Server, get *http.Request, op string) {
	t.Helper()
	r, err := http.NewRequestWithContext(get.Context(), http.MethodHead, callback.URL+"/api/v1/lan/clipboard/"+op, nil)
	if err != nil {
		t.Error(err)
		return
	}
	r.Header.Set("Authorization", get.Header.Get("Authorization"))
	r.Header.Set(protocol.HeaderFromID, get.Header.Get(protocol.HeaderToID))
	r.Header.Set(protocol.HeaderToID, get.Header.Get(protocol.HeaderFromID))
	r.Header.Set(lan.PullIDHeader, get.Header.Get(lan.PullIDHeader))
	resp, err := callback.Client().Do(r)
	if err != nil {
		t.Error(err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("ticket %s: %d", op, resp.StatusCode)
	}
}

func TestMacLiveLateApproval(t *testing.T) {
	if testing.Short() {
		t.Skip("exercises the real 15-second legacy deadline")
	}
	t.Parallel()
	for _, via := range []string{"lan", "relay"} {
		t.Run(via, func(t *testing.T) {
			t.Parallel()
			callback := make(chan *httptest.Server, 1)
			handler := func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-AirClip-Consent-Ms") != "30000" || r.Header.Get("X-AirClip-Pull-Hints") != "1" {
					t.Error("consent not negotiated")
				}
				w.Header().Set(protocol.HeaderFromID, "and-chosen")
				w.Header().Set(protocol.HeaderToID, r.Header.Get(protocol.HeaderFromID))
				var listener *httptest.Server
				if via == "lan" {
					listener = <-callback
					checkLiveTicket(t, listener, r, "pending")
					ms, _ := strconv.Atoi(r.Header.Get("X-AirClip-Pull-Timeout-Ms"))
					if ms < 1 || ms > 15000 || r.Header.Get("X-AirClip-Accept-Files") != "" {
						t.Error("old LAN parser incompatible")
					}
					w.Header().Set("X-AirClip-Pull-State", "pending")
					for _, hint := range []string{"locked", "open", "confirm"} {
						w.Header().Set("X-AirClip-Pull-Hint", hint)
						w.WriteHeader(http.StatusProcessing)
					}
				} // Relay simulates a proxy filtering 102 responses.
				select {
				case <-r.Context().Done():
				case <-time.After(15200 * time.Millisecond):
					if listener != nil {
						checkLiveTicket(t, listener, r, "confirm")
					}
					phoneText(w, "approved")
				}
			}
			var a *engine
			var out events
			var req command
			if via == "lan" {
				a, out, req = liveSource(t, "android", handler)
				peer := a.discovered[req.Target]
				route := config.Route{Address: peer.LANAddrs[0], Fingerprint: peer.LANCertFP, Name: peer.DisplayName()}
				cfg, err := a.store.Update(func(c *config.Config) {
					c.SendLANOnly = true
					c.Routes[req.Target] = route
				})
				if err != nil {
					t.Fatal(err)
				}
				a.acceptDiscoveryLocked(a.discoveryEpoch, cfg.Token, []protocol.DeviceInfo{peer})
				req.PullKey = pullRow(t, out.next(t, "devices"), req.Target)["pullKey"].(string)
				listener := httptest.NewTLSServer(lan.LiveClipboardHandler(a.store.Get, a.liveSnapshot))
				defer listener.Close()
				callback <- listener
			} else {
				s := httptest.NewServer(http.HandlerFunc(handler))
				defer s.Close()
				a, out, req = phoneFixture(t, s.URL)
			}
			a.pullPhone(req)
			if via == "lan" {
				for _, want := range []string{"解锁", "打开", "弹窗"} {
					e := out.next(t, "phoneProgress")
					if e["id"] != req.ID || e["target"] != req.Target || e["session"] != float64(req.Session) || e["groupEpoch"] != float64(req.GroupEpoch) || !strings.Contains(e["message"].(string), want) {
						t.Fatal("uncorrelated or untrusted progress")
					}
				}
				// Interleave two refresh cycles while the confirmation is pending.
				// A full discovery can renew platform evidence; a bare ping cannot.
				for range 2 {
					select {
					case <-time.After(5 * time.Second):
					case <-t.Context().Done():
						t.Fatal("pull test cancelled")
					}
					a.peerMu.Lock()
					cfg := a.store.Get()
					peer := a.discovered[req.Target]
					peer.LANOnly = false
					a.acceptDiscoveryLocked(a.discoveryEpoch, cfg.Token, []protocol.DeviceInfo{peer})
					a.acceptDiscoveryLocked(a.discoveryEpoch, cfg.Token, []protocol.DeviceInfo{manualPeer(req.Target, cfg.Routes[req.Target])})
					a.peerMu.Unlock()
					for range 2 {
						row := pullRow(t, out.next(t, "devices"), req.Target)
						if row["canPull"] != true || row["pullKey"] != req.PullKey {
							t.Fatal("lost pending source on refresh")
						}
					}
				}
			}
			select {
			case e := <-out:
				if e["event"] != "phoneClipboard" || e["kind"] != "text" || e["body"] != base64.StdEncoding.EncodeToString([]byte("approved")) {
					t.Fatal("lost late approval", e["message"])
				}
			case <-time.After(23 * time.Second):
				a.cancelPhone(req.ID)
				t.Fatal("consent stalled")
			}
			a.workers.Wait()
		})
	}
}

func singleFile(w http.ResponseWriter, size int) {
	w.Header().Set(protocol.HeaderKind, protocol.KindFile)
	w.Header().Set(protocol.HeaderMime, "application/octet-stream")
	w.Header().Set(protocol.HeaderFilename, "sample.bin")
	w.Header().Set("Content-Length", strconv.Itoa(size))
}

func TestMacLiveRejectedFiles(t *testing.T) {
	for _, mode := range []string{"oversized", "multiple", "truncated", "traversal", "provider"} {
		t.Run(mode, func(t *testing.T) {
			a, out, req := liveSource(t, protocol.PlatformWindows, func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "multiple":
					parts := multipart.NewWriter(w)
					media := "multipart/mixed; boundary=" + parts.Boundary()
					w.Header().Set(protocol.HeaderKind, "files")
					w.Header().Set(protocol.HeaderMime, media)
					w.Header().Set("Content-Type", media)
					w.Header().Set("X-AirClip-File-Count", "2")
					for i := range 2 {
						h := make(textproto.MIMEHeader)
						h.Set(protocol.HeaderFilename, fmt.Sprintf("part%d", i))
						h.Set("Content-Length", "1")
						part, _ := parts.CreatePart(h)
						_, _ = io.WriteString(part, "a")
					}
					_ = parts.Close()
				case "truncated":
					singleFile(w, 10)
					_, _ = io.WriteString(w, "short")
				case "oversized":
					singleFile(w, maxPullFile+1)
				case "traversal":
					singleFile(w, 0)
					w.Header().Set(protocol.HeaderFilename, "..%2Fprivate")
				case "provider":
					w.Header().Set(protocol.HeaderKind, "error")
					w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(pullSendInstead))
				}
			})
			a.pullPhone(req)
			e := out.next(t, "phoneClipboard")
			a.workers.Wait()
			files, err := os.ReadDir(a.store.Get().ReceiveDir)
			if err != nil || len(files) != 0 || e["kind"] != "error" || e["paths"] != nil || e["body"] != nil {
				t.Fatal("invalid file published or staged material left behind")
			}
			if mode != "truncated" && (!strings.Contains(e["message"].(string), "主动发送") || !strings.Contains(e["message"].(string), "25 MiB")) {
				t.Fatal("missing active send guidance")
			}
		})
	}
}

func TestMacLiveStagedCancellation(t *testing.T) {
	for _, mode := range []string{"cancel", "pin", "directory", "group"} {
		t.Run(mode, func(t *testing.T) {
			resume := make(chan struct{})
			a, out, req := liveSource(t, "android", func(w http.ResponseWriter, r *http.Request) {
				singleFile(w, 2)
				_, _ = io.WriteString(w, "a")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-resume:
					_, _ = io.WriteString(w, "b")
				}
			})
			dir := a.store.Get().ReceiveDir
			a.pullPhone(req)
			defer a.cancelPhone(req.ID)
			networkEventually(t, "unpublished part", func() bool {
				files, _ := os.ReadDir(dir)
				return len(files) == 1 && strings.HasSuffix(files[0].Name(), ".part")
			})
			switch mode {
			case "cancel":
				a.cancelPhone(req.ID)
			case "pin":
				a.peerMu.Lock()
				p := a.discovered[req.Target]
				p.LANCertFP = "replaced"
				a.discovered[req.Target] = p
				a.peerMu.Unlock()
			default:
				other := t.TempDir()
				if _, err := a.store.Update(func(c *config.Config) {
					if mode == "group" {
						c.Token = config.GenerateToken()
					} else {
						c.ReceiveDir = other
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			close(resume)
			a.workers.Wait()
			if mode != "cancel" && out.next(t, "phoneClipboard")["kind"] != "error" {
				t.Fatal("stale publication")
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 || len(out) != 0 {
				t.Fatal("residual file or late event")
			}
		})
	}
}

func TestMacLiveInboundLimit(t *testing.T) {
	t.Run("regular", func(t *testing.T) { checkInboundLimit(t, false) })
	t.Run("symlink", func(t *testing.T) { checkInboundLimit(t, true) })
}

func checkInboundLimit(t *testing.T, symlink bool) {
	t.Helper()
	a, out, req := liveSource(t, "android", func(w http.ResponseWriter, r *http.Request) {
		singleFile(w, maxPullFile)
		block := make([]byte, 64<<10)
		for range maxPullFile / len(block) {
			if _, err := w.Write(block); err != nil {
				t.Error(err)
				return
			}
		}
	})
	dir := a.store.Get().ReceiveDir
	link, target := filepath.Join(dir, "sample.bin"), filepath.Join(t.TempDir(), "missing")
	if symlink {
		if err := os.Symlink(target, link); err != nil {
			// ERROR_PRIVILEGE_NOT_HELD: the normal collision case must still run.
			if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
				t.Skip("creating a Windows symlink requires a privilege unavailable to this account")
			}
			t.Fatal(err)
		}
	} else if err := os.WriteFile(link, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	a.pullPhone(req)
	e := out.next(t, "phoneClipboard")
	a.workers.Wait()
	paths, ok := e["paths"].([]any)
	if !ok || len(paths) != 1 || e["kind"] != "files" || e["body"] != nil {
		t.Fatal("limit not accepted", e["message"])
	}
	info, err := os.Lstat(paths[0].(string))
	if err != nil || !info.Mode().IsRegular() || info.Size() != maxPullFile || paths[0] == link {
		t.Fatal("incorrect size or collision handling")
	}
	if symlink {
		to, linkErr := os.Readlink(link)
		_, targetErr := os.Stat(target)
		if linkErr != nil || to != target || !os.IsNotExist(targetErr) {
			t.Fatal("symlink replaced or followed")
		}
	} else if data, err := os.ReadFile(link); err != nil || string(data) != "keep" {
		t.Fatal("existing file was overwritten")
	}
}
