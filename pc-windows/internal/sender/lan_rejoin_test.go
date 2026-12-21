//go:build windows || darwin

package sender

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func TestWindowsLANRejoinGuards(t *testing.T) {
	const chunk = LANMultipartChunkSize
	f := trackedSample(t, 2, make([]byte, 2*chunk+1))
	for _, mode := range []string{"missing", "lost-error-body", "rejected", "empty-400", "partial-400", "received", "unknown", "wrong-id", "wrong-geometry", "revoked", "legacy", "not-enabled", "second-loss", "cancelled", "delivered-stop", "removed"} {
		t.Run(mode, func(t *testing.T) {
			var puts, get, commit atomic.Int32
			var revoked atomic.Bool
			ping := resumePing
			stopProof := mode == "cancelled" || mode == "delivered-stop"
			if stopProof {
				ping = strings.TrimSuffix(resumePing, "}") + `,"gap_version":1}`
			}
			if mode == "legacy" {
				ping = receiptPing
			}
			s, p := trackedLoopback(t, ping, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case resumeRoot + "init":
					io.WriteString(w, `{"ok":true,"mode":"lan","transfer_id":"active"}`)
				case "/api/v1/lan/receipt":
					count := get.Add(1)
					body := partialFixture(f, "active", "03", chunk)
					switch mode {
					case "cancelled", "delivered-stop":
						state := "unknown"
						if mode == "delivered-stop" {
							state = "delivered"
						}
						body = fmt.Sprintf(`{"ok":true,"state":"%s","gap_cancelled":true,"from_id":"local","to_id":"peer","batch_id":"%s","batch_index":2,"batch_total":4,"bytes":%d,"sha256":"%s"}`, state, trackedBatch, f.Info.Size(), f.Digest)
					case "removed":
						body = strings.TrimSuffix(body, "}") + `,"removal_pause_id":"11111111111111111111111111111111"}`
					case "unknown":
						body = `{"ok":true,"state":"unknown"}`
					case "wrong-id":
						body = partialFixture(f, "new", "03", chunk)
					case "wrong-geometry":
						body = partialFixture(f, "active", "03", chunk-1)
					case "received":
						body = partialFixture(f, "active", "07", chunk)
					case "revoked":
						revoked.Store(true)
					case "second-loss":
						if count == 2 {
							body = partialFixture(f, "active", "07", chunk)
						}
					}
					io.WriteString(w, body)
				case resumeRoot + "active/complete":
					commit.Add(1)
					fmt.Fprintf(w, `{"ok":true,"mode":"lan","transfer_id":"active","bytes":%d}`, f.Info.Size())
				default:
					i, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, resumeRoot+"active/"))
					if err != nil || r.Method != "PUT" {
						t.Error("unexpected request")
						return
					}
					n, _ := io.Copy(io.Discard, r.Body)
					if i == 2 {
						attempt := puts.Add(1)
						if attempt == 1 {
							switch mode {
							case "lost-error-body", "partial-400":
								w.Header().Set("Content-Length", "110")
								w.WriteHeader(http.StatusBadRequest)
								if mode == "partial-400" {
									io.WriteString(w, `{`)
								}
								w.(http.Flusher).Flush()
								panic(http.ErrAbortHandler)
							case "rejected":
								w.WriteHeader(http.StatusBadRequest)
								io.WriteString(w, `{"code":"CHUNK_SIZE_MISMATCH"}`)
								return
							case "empty-400":
								w.WriteHeader(http.StatusBadRequest)
								return
							}
						}
						if attempt == 1 || mode == "second-loss" && attempt == 2 {
							panic(http.ErrAbortHandler)
						}
					}
					fmt.Fprintf(w, `{"ok":true,"chunk_index":%d,"bytes":%d}`, i, n)
				}
			})
			cfg := s.getConfig()
			s.getConfig = func() config.Config {
				c := cfg
				if revoked.Load() {
					c.GroupGeneration++
				}
				return c
			}
			if mode != "not-enabled" {
				s.SetLANRediscovery(func(context.Context) []protocol.DeviceInfo { t.Error("unnecessary discovery"); return nil })
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			var stopped, saved atomic.Bool
			_, err := s.SendTrackedLANWithCancel(ctx, p, trackedBatch, 4, []TrackedFile{f}, func(i int, state string) error {
				if state == "delivered" {
					saved.Store(i == 2 && stopped.Load())
				}
				return nil
			}, LANBatchHooks{Stop: func(i int, whole bool) error { stopped.Store(i == 2 && whole); return nil }})
			if stopped.Load() != stopProof || saved.Load() != (mode == "delivered-stop") {
				t.Fatal("lost exact stop on rejoin")
			}
			var wantGet, wantPuts, wantCommit int32 = 1, 1, 0
			switch mode {
			case "received":
				wantCommit = 1
			case "missing", "lost-error-body":
				wantPuts, wantCommit = 2, 1
			case "partial-400", "rejected", "empty-400":
				wantGet = 0
			case "second-loss":
				wantGet, wantPuts, wantCommit = 2, 2, 1
			case "legacy", "not-enabled":
				wantGet, wantPuts, wantCommit = 0, 2, 1
			}
			if (err == nil) != (wantCommit == 1) || commit.Load() != wantCommit || puts.Load() != wantPuts || get.Load() != wantGet {
				t.Fatalf("puts=%d get=%d complete=%d err=%v", puts.Load(), get.Load(), commit.Load(), err)
			}
		})
	}
}

func TestWindowsLANRejoinMoves(t *testing.T) {
	const chunk = 1 << 20
	f := trackedSample(t, 2, make([]byte, 8*chunk+1))
	// Worker count uses the initial 4 MiB proposal, before init selects 1 MiB.
	workers := EffectiveLANMultipartWorkers(f.Info.Size(), protocol.KindFile)
	var init, disc, get, commit, initial, tailPing, tailPush atomic.Int32
	var put [9]atomic.Int32
	control := make(chan struct{})
	var once sync.Once
	old := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			if init.Load() == 0 {
				io.WriteString(w, resumePing)
				return
			}
			w.WriteHeader(503)
		case "/api/v1/lan/control":
			w.WriteHeader(404)
		case resumeRoot + "init":
			init.Add(1)
			fmt.Fprintf(w, `{"ok":true,"mode":"lan","transfer_id":"initial","chunk_size":%d,"chunk_count":9}`, chunk)
		default:
			if r.Method != "PUT" {
				t.Error("unexpected old path")
				return
			}
			i, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, resumeRoot+"initial/"))
			if err != nil || i < 0 || i >= workers {
				t.Error("expected first wave only")
				return
			}
			io.Copy(io.Discard, r.Body)
			initial.Add(1)
			panic(http.ErrAbortHandler)
		}
	}))
	defer old.Close()
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("mismatching candidate contacted") }))
	defer other.Close()
	moved := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("missing auth")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/lan/ping":
			if commit.Load() == 1 {
				tailPing.Add(1)
			}
			io.WriteString(w, resumePing)
		case "POST /api/v1/lan/push":
			if tailPing.Load() != 1 || tailPush.Add(1) != 1 || r.Header.Get(protocol.HeaderBatchIndex) != "3" {
				t.Error("tail not reverified at new address")
			}
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{"ok":true,"mode":"lan","bytes":1}`)
		case "GET /api/v1/lan/receipt":
			get.Add(1)
			if r.Header.Get(digestHeader) != f.Digest {
				t.Error("wrong digest")
			}
			io.WriteString(w, partialFixture(f, "initial", "0500", chunk))
		case "POST /api/v1/lan/control":
			once.Do(func() { close(control) })
			io.WriteString(w, `{"state":"running"}`)
		case "POST " + resumeRoot + "initial/complete":
			select {
			case <-control:
			case <-time.After(3 * time.Second):
				t.Error("control did not move")
			}
			commit.Add(1)
			fmt.Fprintf(w, `{"ok":true,"mode":"lan","transfer_id":"initial","bytes":%d}`, f.Info.Size())
		default:
			i, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, resumeRoot+"initial/"))
			if r.Method != "PUT" || err != nil || i < 0 || i > 8 || i == 0 || i == 2 || put[i].Add(1) != 1 {
				t.Error("replayed or invalid PUT")
				w.WriteHeader(409)
				return
			}
			n, _ := io.Copy(io.Discard, r.Body)
			fmt.Fprintf(w, `{"ok":true,"chunk_index":%d,"bytes":%d}`, i, n)
		}
	}))
	defer moved.Close()
	peer := protocol.DeviceInfo{DeviceID: "peer", LANCertFP: lan.CertFingerprintDER(old.Certificate().Raw), LANAddrs: []string{old.Listener.Addr().String()}}
	s := New(func() config.Config { return config.Config{DeviceID: "local", Token: "synthetic"} })
	s.SetLANRediscovery(func(ctx context.Context) []protocol.DeviceInfo {
		disc.Add(1)
		return []protocol.DeviceInfo{
			{DeviceID: "peer2", LANCertFP: peer.LANCertFP, LANAddrs: []string{other.Listener.Addr().String()}},
			{DeviceID: "peer", LANCertFP: strings.Repeat("0", 64), LANAddrs: []string{other.Listener.Addr().String()}},
			{DeviceID: "peer", LANCertFP: peer.LANCertFP, LANAddrs: []string{moved.Listener.Addr().String()}},
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	marks := ""
	tail := trackedSample(t, 3, []byte{1})
	res, err := s.SendTrackedLAN(ctx, peer, trackedBatch, 4, []TrackedFile{f, tail}, func(i int, state string) error { marks += state; return nil })
	if err != nil || marks != "pendingdeliveredpendingdelivered" || tailPush.Load() != 1 || res.Bytes != f.Info.Size()+1 || init.Load() != 1 || commit.Load() != 1 || initial.Load() != int32(workers) || disc.Load() != 1 || get.Load() != 1 {
		t.Fatalf("result=%v marks=%s init=%d commit=%d initial=%d disc=%d get=%d", err, marks, init.Load(), commit.Load(), initial.Load(), disc.Load(), get.Load())
	}
	for i := range put {
		if i != 0 && i != 2 && put[i].Load() != 1 {
			t.Fatalf("missing PUT %d", i)
		}
	}
}
