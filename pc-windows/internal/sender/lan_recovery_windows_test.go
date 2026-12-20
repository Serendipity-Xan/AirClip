package sender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestDev24LANClosedDuringUpload(t *testing.T) {
	if !temporaryLANFailure(&url.Error{Op: "Put", Err: net.ErrClosed}) {
		t.Fatal("closed socket prevented rediscovery")
	}
	for _, err := range []error{context.Canceled, ErrNoAllowedRoute, ErrDeliveryUnconfirmed, &APIError{StatusCode: 400}, &APIError{StatusCode: 400, Code: "INVALID_CHUNK_INDEX"}, &APIError{StatusCode: 409}} {
		if temporaryLANFailure(err) {
			t.Fatalf("unexpected retry for %v", err)
		}
	}
}

func TestWindowsLANRecovery(t *testing.T) {
	for _, mode := range []string{"recover", "lost-init", "expired", "conflict", "bad-ack", "revoked", "cancel", "lost-commit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			task := transfer.Begin(t.Name(), 0, 1, "x.bin", "peer", 5, true)
			defer task.Release()
			defer task.Finish(false)
			var init, first, last, commit, reads atomic.Int32
			var revoked atomic.Bool
			const root = "/api/v1/lan/multipart/"
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("auth changed")
				}
				body, _ := io.ReadAll(r.Body)
				switch r.Method + " " + r.URL.Path {
				case "POST " + root + "init":
					init.Add(1)
					if mode == "lost-init" {
						panic(http.ErrAbortHandler)
					}
					io.WriteString(w, `{"ok":true,"mode":"lan","transfer_id":"original","chunk_size":3,"chunk_count":2}`)
				case "PUT " + root + "original/0":
					first.Add(1)
					if string(body) != "abc" {
						t.Error("wrong first chunk")
					}
					io.WriteString(w, `{"ok":true,"chunk_index":0,"bytes":3}`)
				case "PUT " + root + "original/1":
					attempt := last.Add(1)
					if string(body) != "de" {
						t.Error("wrong retry body")
					}
					switch mode {
					case "recover":
						if attempt <= 3 {
							panic(http.ErrAbortHandler)
						}
					case "expired":
						w.WriteHeader(404)
						return
					case "conflict":
						w.WriteHeader(409)
						return
					case "bad-ack":
						io.WriteString(w, `{"ok":true,"chunk_index":0,"bytes":2}`)
						return
					case "revoked":
						revoked.Store(true)
						panic(http.ErrAbortHandler)
					case "cancel":
						cancel()
						panic(http.ErrAbortHandler)
					}
					io.WriteString(w, `{"ok":true,"chunk_index":1,"bytes":2}`)
				case "POST " + root + "original/complete":
					commit.Add(1)
					if mode == "lost-commit" {
						panic(http.ErrAbortHandler)
					}
					io.WriteString(w, `{"ok":true,"bytes":5,"transfer_id":"original","mode":"lan"}`)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config.Config{DeviceID: "local", Token: "test-token", ServerURL: srv.URL}
			s := New(func() config.Config {
				c := cfg
				if revoked.Load() {
					c.GroupGeneration++
				}
				return c
			})
			s.EnableLANRecovery()
			if s.getConfig().Allowed("peer") != config.Local {
				t.Fatal("WAN available")
			}
			peer := protocol.DeviceInfo{DeviceID: "peer", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw)}
			client := newPinnedLANClient(peer.LANCertFP, 0)
			defer client.CloseIdleConnections()
			item := uploadItem{size: 5, task: task, openRange: func(off, n int64) (io.ReadCloser, error) {
				if reads.Add(1) > 2 {
					return nil, fmt.Errorf("source reopened")
				}
				return io.NopCloser(strings.NewReader("abcde"[off : off+n])), nil
			}}
			res, err := s.pushLANMultipart(ctx, cfg, peer, srv.Listener.Addr().String(), client, item, 1)
			wantFirst, wantLast, wantCommit := int32(1), int32(1), int32(0)
			switch mode {
			case "recover":
				wantLast, wantCommit = 4, 1
				if err != nil || res.TransferID != "original" || task.View().Bytes != 5 {
					t.Fatal(res, err)
				}
			case "lost-init":
				wantFirst, wantLast = 0, 0
			case "lost-commit":
				wantCommit = 1
				if !errors.Is(err, ErrDeliveryUnconfirmed) {
					t.Fatal(err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "revoked":
				if !errors.Is(err, ErrNoAllowedRoute) {
					t.Fatal(err)
				}
			}
			if (mode != "recover" && err == nil) || init.Load() != 1 || first.Load() != wantFirst || last.Load() != wantLast || commit.Load() != wantCommit {
				t.Fatalf("init=%d first=%d last=%d commit=%d err=%v", init.Load(), first.Load(), last.Load(), commit.Load(), err)
			}
		})
	}
}

func TestWindowsLANRecoveryFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "test.bin")
	if err := os.WriteFile(p, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := relaySourceInfo(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DeviceID: "local", Token: "test"}
	s := New(func() config.Config { return cfg })
	s.EnableLANRecovery()
	session, err := s.lanRecovery(cfg, protocol.DeviceInfo{DeviceID: "peer"}, uploadItem{size: 3, sourcePath: p, source: info})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("def"), 0600); err == nil {
		t.Error("source writable during upload")
	}
	session.close()
	if err := os.WriteFile(p, []byte("def"), 0600); err != nil {
		t.Fatal(err)
	}
}
