package sender

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const trackedBatch = "b_0123456789abcdeffedcba9876543210"
const receiptPing = `{"ok":true,"device_id":"peer","receipt_version":1}`

func trackedLoopback(t *testing.T, ping string, data http.HandlerFunc) (*Sender, protocol.DeviceInfo) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("bad auth")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			io.WriteString(w, ping)
		case "/api/v1/lan/control":
			w.WriteHeader(404)
		default:
			data(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return New(func() config.Config { return config.Config{DeviceID: "local", Token: "fixture", ServerURL: srv.URL} }), protocol.DeviceInfo{DeviceID: "peer", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{srv.Listener.Addr().String()}}
}

func trackedSample(t *testing.T, index int, data []byte) TrackedFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := relaySourceInfo(path)
	if err != nil {
		t.Fatal(err)
	}
	return TrackedFile{Index: index, Path: path, Info: info, Digest: fmt.Sprintf("%x", sha256.Sum256(data))}
}

func TestWindowsTrackedLostReceipt(t *testing.T) {
	var files []TrackedFile
	for i := range 10 {
		files = append(files, trackedSample(t, i, []byte{byte(i)}))
	}
	var pushes, queries atomic.Int32
	var pending atomic.Int32
	pending.Store(-1)
	s, p := trackedLoopback(t, receiptPing, func(w http.ResponseWriter, r *http.Request) {
		h := r.Header
		i, err := strconv.Atoi(h.Get(protocol.HeaderBatchIndex))
		if err != nil || i < 0 || i >= 10 || h.Get(protocol.HeaderFromID) != "local" || h.Get(protocol.HeaderToID) != "peer" || h.Get(protocol.HeaderBatchID) != trackedBatch || h.Get(protocol.HeaderBatchTotal) != "10" || h.Get(protocol.HeaderSize) != "1" || h.Get("X-AirClip-Receipt") != "1" || h.Get("X-AirClip-SHA256") != files[i].Digest {
			t.Error("invalid manifest headers")
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/lan/push":
			if pending.Load() != int32(i) || pushes.Add(1) != int32(i+1) || len(body) != 1 || body[0] != byte(i) {
				t.Error("replay, wrong file or dispatch before pending")
			}
			if i == 6 {
				panic(http.ErrAbortHandler)
			}
			io.WriteString(w, `{"ok":true,"bytes":1,"mode":"lan"}`)
		case "GET /api/v1/lan/receipt":
			queries.Add(1)
			if i != 6 || len(body) != 0 || r.URL.RawQuery != "" || h.Get(protocol.HeaderFilename) != "" || h.Get(protocol.HeaderFromName) != "" || h.Get(protocol.HeaderKind) != "" {
				t.Error("unexpected receipt data")
			}
			fmt.Fprintf(w, `{"ok":true,"state":"delivered","from_id":"local","to_id":"peer","batch_id":"%s","batch_index":6,"batch_total":10,"bytes":1,"sha256":"%s"}`, trackedBatch, files[6].Digest)
		default:
			t.Error("unexpected route")
		}
	})
	var state [10]string
	mark := func(index int, next string) error {
		if next == "pending" && state[index] == "" {
			pending.Store(int32(index))
		} else if next != "delivered" || state[index] != "pending" {
			return errors.New("illegal transition")
		}
		state[index] = next
		return nil
	}
	res, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 10, files, mark)
	if !errors.Is(err, ErrDeliveryUnconfirmed) || res.Count != 6 || pushes.Load() != 7 || state != [10]string{"delivered", "delivered", "delivered", "delivered", "delivered", "delivered", "pending"} {
		t.Fatalf("count=%d pushes=%d states=%v err=%v", res.Count, pushes.Load(), state, err)
	}
	for i := 6; i < 10; i++ {
		if transfer.Resolve(transfer.Key(trackedBatch, i), "retry") == nil {
			t.Fatal("generic retry enabled")
		}
	}
	fresh := New(s.getConfig)
	if ok, err := fresh.CheckLANReceipt(t.Context(), p, trackedBatch, 6, 10, 1, files[6].Digest); !ok || err != nil || queries.Load() != 1 || pushes.Load() != 7 {
		t.Fatalf("recheck: %v %v", ok, err)
	}
	res, err = fresh.SendTrackedLAN(t.Context(), p, trackedBatch, 10, files[7:], mark)
	if err != nil || res.Count != 3 || pushes.Load() != 10 || res.BatchID != trackedBatch || res.Mode != protocol.ModeLAN {
		t.Fatalf("tail: count=%d err=%v", res.Count, err)
	}
}

func TestWindowsTrackedGuards(t *testing.T) {
	for _, mode := range []string{"old", "wrong-peer", "wrong-pin", "disabled", "persist-failed", "digest", "cancel", "revoke", "epoch", "redirect", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			ping := receiptPing
			if mode == "old" {
				ping = `{"ok":true,"device_id":"peer"}`
			}
			if mode == "wrong-peer" {
				ping = strings.Replace(ping, "peer", "peer-other", 1)
			}
			s, p := trackedLoopback(t, ping, func(w http.ResponseWriter, r *http.Request) {
				if mode != "redirect" || calls.Add(1) > 1 {
					t.Error("unexpected dispatch")
					return
				}
				http.Redirect(w, r, "/untrusted", 307)
			})
			if mode == "wrong-pin" {
				p.LANCertFP = strings.Repeat("a", 64)
			}
			cfg := s.getConfig()
			if mode == "disabled" {
				cfg.Routes = map[string]config.Route{"peer": {Mask: config.Direct}}
			}
			s.getConfig = func() config.Config { return cfg }
			if mode == "old" {
				if ok, err := s.SupportsLANReceipts(t.Context(), p); ok || err != nil {
					t.Fatal("old peer not identified")
				}
			}
			f := trackedSample(t, 0, []byte("test"))
			if mode == "digest" {
				f.Digest = strings.Repeat("0", 64)
			}
			g := f
			g.Index = 1
			if mode == "duplicate" {
				g.Index = 0
			}
			if mode == "cancel" {
				s.OnTask = func(task *transfer.Task, _, _ string) { task.Control(transfer.Cancelled) }
			}
			var states []string
			_, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 2, []TrackedFile{f, g}, func(i int, state string) error {
				states = append(states, state)
				if mode == "persist-failed" {
					return errors.New("disk unavailable")
				}
				if mode == "epoch" {
					cfg.ReceiptEpoch++
				}
				if mode == "revoke" {
					cfg.GroupGeneration++
				}
				return nil
			})
			if err == nil {
				t.Fatal("unexpected success")
			}
			want := ""
			switch mode {
			case "cancel":
				want = "cancelled,cancelled"
			case "epoch", "revoke", "persist-failed", "redirect":
				want = "pending"
			}
			if strings.Join(states, ",") != want {
				t.Fatalf("states=%v err=%v", states, err)
			}
		})
	}
	for _, raw := range []string{"example.invalid:443", "203.0.113.25:443", "127.0.0.1:443/elsewhere", "127.0.0.1@localhost:443"} {
		if receiptAddress(raw) != "" {
			t.Fatal("non-LAN address admitted")
		}
	}
}

func TestWindowsTrackedCommitPersistence(t *testing.T) {
	f := trackedSample(t, 0, []byte("original"))
	g := f
	g.Index = 1
	var pushed atomic.Int32
	s, p := trackedLoopback(t, receiptPing, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if pushed.Add(1) != 1 || string(data) != "original" {
			t.Error("changed or extra payload")
		}
		io.WriteString(w, `{"ok":true,"bytes":8,"mode":"lan"}`)
	})
	disk := errors.New("cannot persist commit")
	_, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 2, []TrackedFile{f, g}, func(i int, state string) error {
		if i != 0 {
			t.Error("advanced past failed ledger write")
		}
		if state == "pending" {
			if err := os.WriteFile(f.Path, []byte("tampered"), 0600); err == nil {
				t.Error("lost source lease")
			}
			return nil
		}
		return disk
	})
	if !errors.Is(err, disk) || pushed.Load() != 1 {
		t.Fatalf("pushes=%d err=%v", pushed.Load(), err)
	}
}

func TestWindowsTrackedReceiptProof(t *testing.T) {
	digest := strings.Repeat("a", 64)
	good := fmt.Sprintf(`{"ok":true,"state":"delivered","batch_id":"%s","batch_index":0,"batch_total":1,"from_id":"local","to_id":"peer","bytes":0,"sha256":"%s"}`, trackedBatch, digest)
	for _, bad := range []string{`{"ok":true,"state":"unknown"}`, strings.Replace(good, `"bytes":0,`, "", 1), strings.Replace(good, `"batch_index":0`, `"batch_index":null`, 1), strings.Replace(good, "peer", "peer2", 1), strings.Replace(good, digest, strings.Repeat("b", 64), 1), strings.Replace(good, `"ok":true`, `"ok":false,"ok":true`, 1), good + "{}"} {
		s, p := trackedLoopback(t, receiptPing, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, bad) })
		if ok, _ := s.CheckLANReceipt(t.Context(), p, trackedBatch, 0, 1, 0, digest); ok {
			t.Fatal("accepted invalid proof")
		}
	}
}

func TestWindowsTrackedMultipart(t *testing.T) {
	f := trackedSample(t, 3, make([]byte, LANMultipartThreshold+1))
	for _, mode := range []string{"success", "missing-init", "lost-complete"} {
		t.Run(mode, func(t *testing.T) {
			var init, chunks, complete atomic.Int32
			const root = "/api/v1/lan/multipart/"
			s, p := trackedLoopback(t, receiptPing, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == root+"init" {
					init.Add(1)
					if r.Header.Get(receiptHeader) != "1" || r.Header.Get(digestHeader) != f.Digest || r.Header.Get(protocol.HeaderBatchIndex) != "3" {
						t.Error("bad init")
					}
					if mode == "missing-init" {
						w.WriteHeader(404)
						return
					}
					io.WriteString(w, `{"ok":true,"transfer_id":"x","mode":"lan"}`)
					return
				}
				if r.Header.Get(receiptHeader) != "" || r.Header.Get(digestHeader) != "" {
					t.Error("extra receipt headers")
				}
				if r.URL.Path == root+"x/complete" {
					complete.Add(1)
					if mode == "lost-complete" {
						panic(http.ErrAbortHandler)
					}
					fmt.Fprintf(w, `{"ok":true,"transfer_id":"x","bytes":%d}`, f.Info.Size())
					return
				}
				if r.Method != "PUT" {
					t.Error("unexpected fallback")
					return
				}
				chunks.Add(1)
				n, _ := io.Copy(io.Discard, r.Body)
				fmt.Fprintf(w, `{"ok":true,"chunk_index":%s,"bytes":%d}`, strings.TrimPrefix(r.URL.Path, root+"x/"), n)
			})
			state := ""
			_, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 4, []TrackedFile{f}, func(i int, v string) error { state = v; return nil })
			if init.Load() != 1 || (mode == "success") != (err == nil) || (mode == "success") != (state == "delivered") {
				t.Fatalf("init=%d state=%s err=%v", init.Load(), state, err)
			}
			if mode != "missing-init" && (chunks.Load() != 3 || complete.Load() != 1) {
				t.Fatalf("chunks=%d complete=%d", chunks.Load(), complete.Load())
			}
		})
	}
}
