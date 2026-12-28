package sender

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestStorageOnlineNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		fallback bool
	}{
		{"legacy", 200, `{"mode":"legacy","ok":true}`, true},
		{"missing", 404, "404 page not found\n", true},
		{"device", 404, `{"code":"TARGET_NOT_FOUND"}`, false},
		{"structured", 404, `{"error":"404 page not found"}`, false},
		{"denied", 404, "permission denied", false},
		{"wrong-method", 405, "Method Not Allowed", false},
		{"ambiguous", 200, `{"ok":true,"mode":"stream","mode":"legacy"}`, false},
		{"admitted", 200, `{"ok":true,"mode":"legacy","transfer_id":"x"}`, false},
		{"refused", 403, `{"ok":false}`, false},
		{"redirect", 307, "", false},
		{"uncertain-init", 503, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var auth, initCount, pushes atomic.Int32
			var batch atomic.Value
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case storageBase + "authorize":
					auth.Add(1)
					batch.Store(r.Header.Get(protocol.HeaderBatchID))
					io.WriteString(w, acceptedPermit)
				case v2Init:
					if initCount.Add(1) > 1 {
						t.Error("init replayed")
						w.WriteHeader(403)
						return
					}
					if r.Method != "POST" || r.ContentLength != 0 || r.Header.Get(permitHeader) != testPermit || r.Header.Get(protocol.HeaderBatchID) != batch.Load() {
						t.Error("wrong init")
					}
					w.Header().Set("Location", "/redirected")
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				case storageBase + "push":
					pushes.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != "data" || r.Header.Get(permitHeader) != testPermit || r.Header.Get(protocol.HeaderBatchID) != batch.Load() {
						t.Error("fallback lost authorization scope")
					}
					io.WriteString(w, `{"ok":true,"bytes":4,"transfer_id":"one","mode":"stream","delivered":true}`)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			})
			s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
			s.EnableOnlineRelay()
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			res, err := s.SendImageBytes(t.Context(), protocol.DeviceInfo{DeviceID: "peer", Online: true}, "x.png", []byte("data"), "")
			var wantPushes int32
			if tc.fallback {
				wantPushes = 1
			}
			if (err == nil) != tc.fallback || initCount.Load() != 1 || auth.Load() != 1 || pushes.Load() != wantPushes || task.View().Retryable {
				t.Fatalf("auth=%d init=%d push=%d err=%v", auth.Load(), initCount.Load(), pushes.Load(), err)
			}
			if tc.fallback && (!res.peerConfirmed || !task.View().Receipt.PeerConfirmed) {
				t.Fatal("missing V1 commit")
			}
		})
	}
}

func TestStorageOnlineResume(t *testing.T) {
	for _, scenario := range []string{"resume", "lost", "redirect", "revoked", "incomplete", "cancel", "cancel-after-write"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var auth, initCount, first, last, status atomic.Int32
			var revoked atomic.Bool
			var task atomic.Pointer[transfer.Task]
			payload := bytes.Repeat([]byte("q"), MultipartChunkSize+1)
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				state := func(next int, done bool) {
					fmt.Fprintf(w, `{"ok":true,"transfer_id":"example","mode":"stream","chunk_size":524288,"next":%d,"done":%t}`, next, done)
				}
				switch r.URL.Path {
				case storageBase + "authorize":
					auth.Add(1)
					io.WriteString(w, acceptedPermit)
				case v2Init:
					initCount.Add(1)
					if r.Header.Get(permitHeader) != testPermit {
						t.Error("init missing permit")
					}
					if scenario == "revoked" {
						revoked.Store(true)
					}
					if scenario == "cancel" {
						task.Load().Control(transfer.Cancelled)
					}
					state(0, false)
				case v2Base + "/chunk/0":
					first.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(body, payload[:MultipartChunkSize]) {
						t.Error("first chunk changed")
					}
					if scenario == "incomplete" {
						http.NotFound(w, r)
						return
					}
					if scenario == "resume" {
						w.WriteHeader(503)
						return
					}
					state(1, false)
				case v2Base + "/chunk/1":
					last.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(body, payload[MultipartChunkSize:]) {
						t.Error("last chunk changed")
					}
					if scenario == "cancel-after-write" {
						task.Load().Control(transfer.Cancelled)
						return
					}
					if scenario == "redirect" {
						http.Redirect(w, r, "/redirected", 307)
						return
					}
					w.WriteHeader(408)
				case v2Base + "/status":
					n := status.Add(1)
					if scenario == "lost" {
						http.NotFound(w, r)
						return
					}
					state(int(n), n == 2)
				case v2Base:
					if r.Method != "DELETE" {
						t.Error("wrong cleanup method")
					}
				default:
					t.Errorf("unpermitted fallback %s", r.URL.Path)
				}
			})
			cfg.RelayMaxThreads = 1
			s := NewStorageSender(func() config.Config {
				current := cfg
				if revoked.Load() {
					current.GroupGeneration += 2
				}
				return current
			}, cfg, "peer")
			s.EnableOnlineRelay()
			s.OnTask = func(v *transfer.Task, _, _ string) { task.Store(v) }
			res, err := s.SendImageBytes(ctx, protocol.DeviceInfo{DeviceID: "peer", Online: true}, "x.png", payload, "")
			v := task.Load().View()
			if initCount.Load() != 1 || auth.Load() != 1 || v.Retryable || first.Load() > 1 || last.Load() > 1 {
				t.Fatalf("auth=%d init=%d first=%d last=%d task=%+v err=%v", auth.Load(), initCount.Load(), first.Load(), last.Load(), v, err)
			}
			switch scenario {
			case "resume":
				if err != nil || !res.peerConfirmed || res.TransferID != "example" || !v.Receipt.PeerConfirmed || v.Bytes != int64(len(payload)) || status.Load() != 2 || first.Load() != 1 || last.Load() != 1 {
					t.Fatalf("bad resume %+v %+v %v", res, v, err)
				}
			case "lost", "redirect", "cancel-after-write":
				if !errors.Is(err, ErrDeliveryUnconfirmed) || v.Note != ErrDeliveryUnconfirmed.Error() || last.Load() != 1 {
					t.Fatalf("bad lost receipt %+v %v", v, err)
				}
			case "revoked":
				if !errors.Is(err, ErrStorageDenied) || first.Load() != 0 {
					t.Fatalf("group change ignored %+v %v", v, err)
				}
			case "cancel":
				if !errors.Is(err, transfer.ErrCancelled) || first.Load() != 0 {
					t.Fatalf("cancellation ignored %+v %v", v, err)
				}
			case "incomplete":
				if err == nil || errors.Is(err, ErrDeliveryUnconfirmed) || last.Load() != 0 {
					t.Fatalf("incomplete upload misclassified %+v %v", v, err)
				}
			}
		})
	}
}

func TestStorageV1Commit(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		status               int
		body                 string
		confirmed, uncertain bool
	}{
		{"old", 200, `{"ok":true,"mode":"stream","bytes":1}`, false, false},
		{"negative", 200, `{"ok":true,"mode":"stream","bytes":1,"delivered":false}`, false, false},
		{"commit", 200, `{"ok":true,"mode":"stream","bytes":1,"delivered":true}`, true, false},
		{"offline", 202, `{"ok":true,"mode":"offline","bytes":1,"delivered":true}`, false, false},
		{"conflicting", 200, `{"ok":true,"mode":"stream","bytes":1,"delivered":false,"Delivered":true}`, false, true},
		{"lost", 504, `{"code":"DELIVERY_UNCONFIRMED"}`, false, true},
		{"gateway", 502, "", false, true},
		{"unavailable", 503, "service unavailable", false, true},
		{"proxy-timeout", 504, "<html>timeout</html>", false, true},
		{"conflicting-error", 504, `{"code":"DELIVERY_UNCONFIRMED","Code":"RECEIVER_TIMEOUT"}`, false, true},
		{"contradictory", 504, `{"ok":true,"code":"RECEIVER_TIMEOUT"}`, false, true},
		{"wrong-status", 502, `{"code":"RECEIVER_TIMEOUT"}`, false, true},
		{"aborted", 502, `{"ok":false,"code":"STREAM_ABORTED"}`, false, false},
		{"unclaimed", 504, `{"code":"RECEIVER_TIMEOUT"}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pushes atomic.Int32
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case storageBase + "authorize":
					io.WriteString(w, acceptedPermit)
				case storageBase + "push":
					pushes.Add(1)
					io.Copy(io.Discard, r.Body)
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			})
			s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
			s.EnableOnlineRelay()
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			var res PushResult
			var err error
			if tc.name == "offline" {
				res, err = s.SendImageBytes(t.Context(), protocol.DeviceInfo{DeviceID: "peer"}, "x.png", []byte("x"), "")
			} else {
				res, err = s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "peer", Online: true}, "x", "")
			}
			if pushes.Load() != 1 || res.peerConfirmed != tc.confirmed || task.View().Receipt.PeerConfirmed != tc.confirmed || errors.Is(err, ErrDeliveryUnconfirmed) != tc.uncertain || (err != nil) != (tc.status >= 400 || tc.uncertain) {
				t.Fatalf("wrong receipt %+v err=%v", task.View(), err)
			}
		})
	}
}

// A transport may finish reading a valid receipt even as cancellation wins
// the task lock. The result must not become a retryable cancellation or a
// success notice, even for a cancelled item in a larger batch.
func TestRelayCancelRacingReceipt(t *testing.T) {
	for _, mode := range []string{protocol.ModeOffline, protocol.ModeStream, "lost"} {
		t.Run(mode, func(t *testing.T) {
			task := transfer.Begin(t.Name(), 0, 2, "fixture.bin", "peer", 1, true)
			defer task.Release()
			item := uploadItem{task: task, batchTotal: 2}
			res, err := item.controlled(t.Context(), nil, "", "", protocol.ModeStream, func(context.Context) (PushResult, error) {
				task.Control(transfer.Cancelled)
				if mode == "lost" {
					return PushResult{}, ErrDeliveryUnconfirmed
				}
				return PushResult{Mode: mode, TransferID: "committed", Bytes: 1, peerConfirmed: mode == protocol.ModeStream}, nil
			})
			v := task.View()
			if res != (PushResult{}) || !errors.Is(err, ErrDeliveryUnconfirmed) || v.State != transfer.Failed || v.Note != ErrDeliveryUnconfirmed.Error() || v.Retryable {
				t.Fatalf("unsafe relay result: mode=%s state=%s err=%v", res.Mode, v.State, err)
			}
		})
	}
}
