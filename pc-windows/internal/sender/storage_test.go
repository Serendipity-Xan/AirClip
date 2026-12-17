package sender

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	storageBase    = "/api/v1/relay/"
	testPermit     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	acceptedPermit = `{"ok":true,"permit":"` + testPermit + `"}`
)

func storageServer(t *testing.T, handle http.HandlerFunc) config.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer group" {
			t.Error("missing group identity")
		}
		path := strings.TrimPrefix(r.URL.Path, storageBase)
		if path == "authorize" {
			b, err := io.ReadAll(r.Body)
			if r.Method != "POST" || err != nil || len(b) != 0 || r.ContentLength != 0 || r.Header.Get("X-AirClip-Storage") != "allow" {
				t.Errorf("bad preflight %s, bytes=%d, err=%v", r.Method, len(b), err)
			}
			if r.Header.Get(protocol.HeaderFromID) != "local" || r.Header.Get(protocol.HeaderToID) != "peer" {
				t.Error("wrong endpoint identity")
			}
			for _, k := range []string{protocol.HeaderFromName, protocol.HeaderBatchID, protocol.HeaderBatchIndex, protocol.HeaderBatchTotal, protocol.HeaderSize, protocol.HeaderKind, protocol.HeaderFilename, protocol.HeaderMime, protocol.HeaderSyncSource} {
				if r.Header.Get(k) == "" {
					t.Errorf("missing %s", k)
				}
			}
		} else if r.Header.Get("X-AirClip-Storage") != "" {
			t.Errorf("storage intent leaked to %s", path)
		}
		if path != "push" && path != "multipart/init" && r.URL.Path != v2Init && r.Header.Get(permitHeader) != "" {
			t.Errorf("permit leaked to %s", path)
		}
		if path == "control" {
			return
		}
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return config.Config{DeviceID: "local", DeviceName: "sender", Token: "group", ServerURL: srv.URL, GroupGeneration: 7}
}

func TestStorageSingleUse(t *testing.T) {
	var auth, push, accepted atomic.Int32
	var batch atomic.Value
	cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case storageBase + "authorize":
			auth.Add(1)
			batch.Store(r.Header.Get(protocol.HeaderBatchID))
			io.WriteString(w, acceptedPermit)
		case storageBase + "push":
			push.Add(1)
			b, err := io.ReadAll(r.Body)
			if r.Method != "POST" || r.Header.Get(permitHeader) != testPermit || r.Header.Get(protocol.HeaderBatchID) != batch.Load() || err != nil || string(b) != "hello" {
				t.Error("unexpected push")
			}
			w.WriteHeader(202)
			io.WriteString(w, `{"ok":true,"bytes":5,"mode":"offline","transfer_id":"saved"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
	var task *transfer.Task
	s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			res, err := s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "peer"}, "hello", "")
			if err == nil && res.BatchID == batch.Load() && res.Mode == protocol.ModeOffline && res.Count == 1 {
				accepted.Add(1)
			} else if !errors.Is(err, ErrStorageDenied) {
				t.Errorf("unexpected result %+v %v", res, err)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 1 || auth.Load() != 1 || push.Load() != 1 || task == nil {
		t.Fatalf("accepted=%d auth=%d push=%d", accepted.Load(), auth.Load(), push.Load())
	}
	if v := task.View(); v.State != transfer.Done || v.Bytes != 5 || v.Receipt != (transfer.Receipt{Mode: protocol.ModeOffline, TransferID: "saved"}) {
		t.Fatalf("wrong receipt %+v", v)
	}
}

func TestStorageRejection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"old", 404, ""}, {"denied", 403, acceptedPermit}, {"redirect", 307, acceptedPermit},
		{"wrong-status", 202, acceptedPermit}, {"no-permit", 200, `{"ok":true}`},
		{"refused", 200, strings.Replace(acceptedPermit, "true", "false", 1)},
		{"short", 200, `{"ok":true,"permit":"abc"}`},
		{"uppercase", 200, strings.Replace(acceptedPermit, "abc", "ABC", 1)},
		{"trailing", 200, acceptedPermit + `{}`}, {"oversize", 200, acceptedPermit + strings.Repeat(" ", 4096)},
		{"ambiguous", 200, `{"ok":false,` + acceptedPermit[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 || r.URL.Path != storageBase+"authorize" {
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			for _, want := range []error{ErrStorageUnavailable, ErrStorageDenied} {
				_, err := s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "peer"}, "hello", "")
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			}
			if calls.Load() != 1 || task == nil || task.View().Retryable || task.View().Bytes != 0 {
				t.Fatal("refusal leaked data or retained a retry")
			}
		})
	}
}

func TestStorageRevocation(t *testing.T) {
	for _, stage := range []string{"before", "during"} {
		for name, change := range map[string]func(*config.Config){
			"disconnect": func(c *config.Config) { c.Disconnect = true },
			"hidden":     func(c *config.Config) { c.HiddenDeviceIDs = []string{"peer"} },
			"conflict": func(c *config.Config) {
				c.Routes = map[string]config.Route{"peer": {Mask: config.Relay, Conflict: config.Local}}
			},
			"removed": func(c *config.Config) {
				c.Routes = map[string]config.Route{"peer": {Mask: config.Local | config.Direct}}
			},
			"server": func(c *config.Config) { c.ServerURL += "/changed" },
			"device": func(c *config.Config) { c.DeviceID = "new" },
			"group":  func(c *config.Config) { c.Token = "new" },
			"aba":    func(c *config.Config) { c.GroupGeneration += 2 },
		} {
			t.Run(stage+"/"+name, func(t *testing.T) {
				var calls atomic.Int32
				var live atomic.Value
				cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.URL.Path != storageBase+"authorize" {
						t.Errorf("unexpected %s", r.URL.Path)
					}
					c := live.Load().(config.Config)
					change(&c)
					live.Store(c)
					io.WriteString(w, acceptedPermit)
				})
				s := NewStorageSender(func() config.Config { return live.Load().(config.Config) }, cfg, "peer")
				want := int32(1)
				if stage == "before" {
					change(&cfg)
					want = 0
				}
				live.Store(cfg)
				_, err := s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "peer"}, "hello", "")
				if !errors.Is(err, ErrStorageDenied) || calls.Load() != want {
					t.Fatalf("calls=%d err=%v", calls.Load(), err)
				}
			})
		}
	}
}

func TestStorageCancelledOrMisdirected(t *testing.T) {
	for _, name := range []string{"context", "task", "during", "target", "lan", "snapshot"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != storageBase+"authorize" {
					t.Errorf("unexpected %s", r.URL.Path)
				}
				cancel()
				io.WriteString(w, acceptedPermit)
			})
			target := protocol.DeviceInfo{DeviceID: "peer"}
			snapshot := cfg
			var want int32
			switch name {
			case "context":
				cancel()
			case "during":
				want = 1
			case "target":
				target.DeviceID = "other"
			case "lan":
				target.LANOnly = true
			case "snapshot":
				snapshot.Disconnect = true
			}
			s := NewStorageSender(func() config.Config { return cfg }, snapshot, "peer")
			if name == "task" {
				s.OnTask = func(v *transfer.Task, _, _ string) { v.Control(transfer.Cancelled) }
			}
			_, err := s.SendText(ctx, target, "hello", "")
			if err == nil || calls.Load() != want {
				t.Fatalf("requests=%d, err=%v", calls.Load(), err)
			}
		})
	}
}

func storageFiles(t *testing.T, data []string) ([]string, []os.FileInfo) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	var infos []os.FileInfo
	for i, content := range data {
		path := filepath.Join(dir, strconv.Itoa(i)+".bin")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
		infos = append(infos, info)
	}
	return paths, infos
}

func TestStorageFileBatch(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			payload := []string{"", "abc", "def"}
			paths, infos := storageFiles(t, payload)
			var auth, push [3]atomic.Int32
			var batches [3]atomic.Value
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				i, err := strconv.Atoi(r.Header.Get(protocol.HeaderBatchIndex))
				if err != nil || i < 0 || i >= len(payload) || r.Header.Get(protocol.HeaderBatchTotal) != "3" || r.Header.Get(protocol.HeaderSize) != strconv.Itoa(len(payload[i])) {
					t.Error("bad item metadata")
					return
				}
				permit := fmt.Sprintf("%064x", i+1)
				switch r.URL.Path {
				case storageBase + "authorize":
					auth[i].Add(1)
					batches[i].Store(r.Header.Get(protocol.HeaderBatchID))
					if partial && i == 2 {
						w.WriteHeader(403)
						return
					}
					fmt.Fprintf(w, `{"ok":true,"permit":"%s"}`, permit)
				case storageBase + "push":
					push[i].Add(1)
					b, err := io.ReadAll(r.Body)
					if r.Header.Get(permitHeader) != permit || r.Header.Get(protocol.HeaderBatchID) != batches[i].Load() || err != nil || string(b) != payload[i] || r.ContentLength != int64(len(b)) {
						t.Errorf("bad push %d", i)
					}
					w.WriteHeader(202)
					if partial && i == 1 {
						return
					}
					fmt.Fprintf(w, `{"ok":true,"bytes":%d,"mode":"offline","transfer_id":"file%d"}`, len(b), i)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			})
			s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
			var tasks []*transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { tasks = append(tasks, v) }
			res, err := s.SendSelectedFiles(t.Context(), protocol.DeviceInfo{DeviceID: "peer", Online: true}, paths, "", infos)
			if partial && !errors.Is(err, ErrDeliveryUnconfirmed) || !partial && (err != nil || res.Bytes != 6 || res.Count != 3) || len(tasks) != 3 {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			for i, task := range tasks {
				v := task.View()
				want := int32(1)
				if partial && i == 2 {
					want = 0
				}
				if auth[i].Load() != 1 || push[i].Load() != want || batches[i].Load() != tasks[0].View().Batch || v.Retryable {
					t.Errorf("bad request count/batch for item %d", i)
				}
				if partial && i > 0 {
					if v.State != transfer.Failed || v.Note != []string{"", ErrDeliveryUnconfirmed.Error(), ErrStorageUnavailable.Error()}[i] {
						t.Errorf("wrong per-item failure %+v", v)
					}
				} else if v.State != transfer.Done || v.Receipt.TransferID != fmt.Sprintf("file%d", i) || v.Receipt.Mode != protocol.ModeOffline || v.Receipt.PeerConfirmed {
					t.Errorf("wrong receipt %+v", v)
				}
			}
		})
	}
}

func TestStorageRepeatedPermit(t *testing.T) {
	var auth, push atomic.Int32
	cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case storageBase + "authorize":
			auth.Add(1)
			io.WriteString(w, acceptedPermit)
		case storageBase + "push":
			push.Add(1)
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(202)
			io.WriteString(w, `{"ok":true,"transfer_id":"one","bytes":1}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	paths, infos := storageFiles(t, []string{"a", "b"})
	s := NewStorageSender(func() config.Config { return cfg }, cfg, "peer")
	_, err := s.SendSelectedFiles(t.Context(), protocol.DeviceInfo{DeviceID: "peer"}, paths, "", infos)
	if !errors.Is(err, ErrStorageUnavailable) || auth.Load() != 2 || push.Load() != 1 {
		t.Fatalf("auth=%d push=%d err=%v", auth.Load(), push.Load(), err)
	}
}

func TestStorageMultipart(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), MultipartThreshold+1)
	for _, name := range []string{"ok", "missing-init", "changed-after-init", "changed-before-complete", "put-failed", "redirect-complete"} {
		t.Run(name, func(t *testing.T) {
			var revoked atomic.Bool
			var auth, initCount, puts, complete atomic.Int32
			var chunks [5]atomic.Int32
			var total atomic.Int64
			cfg := storageServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case storageBase + "authorize":
					auth.Add(1)
					if r.Header.Get(protocol.HeaderKind) != protocol.KindImage || r.Header.Get(protocol.HeaderSize) != strconv.Itoa(len(payload)) {
						t.Error("wrong multipart authorization")
					}
					io.WriteString(w, acceptedPermit)
				case storageBase + "multipart/init":
					initCount.Add(1)
					if r.Method != "POST" || r.ContentLength != 0 || r.Header.Get(permitHeader) != testPermit || r.Header.Get(protocol.HeaderChunkCount) != "5" {
						t.Error("bad init")
					}
					if name == "missing-init" {
						http.NotFound(w, r)
						return
					}
					if name == "changed-after-init" {
						revoked.Store(true)
					}
					io.WriteString(w, `{"ok":true,"transfer_id":"sid"}`)
				case storageBase + "multipart/sid/complete":
					complete.Add(1)
					if name == "redirect-complete" {
						http.Redirect(w, r, "/redirected", 307)
						return
					}
					fmt.Fprintf(w, `{"ok":true,"transfer_id":"sid","bytes":%d,"mode":"stream"}`, len(payload))
				default:
					i, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, storageBase+"multipart/sid/"))
					if err != nil || i < 0 || i >= len(chunks) || r.Method != "PUT" {
						t.Errorf("unexpected %s", r.URL.Path)
						return
					}
					if chunks[i].Add(1) != 1 {
						t.Errorf("chunk %d replayed", i)
					}
					b, err := io.ReadAll(r.Body)
					if name == "put-failed" {
						w.WriteHeader(500)
						return
					}
					if err != nil || !bytes.Equal(b, payload[i*MultipartChunkSize:min(len(payload), (i+1)*MultipartChunkSize)]) {
						t.Errorf("bad chunk %d", i)
					}
					total.Add(int64(len(b)))
					if puts.Add(1) == 5 && name == "changed-before-complete" {
						revoked.Store(true)
					}
				}
			})
			s := NewStorageSender(func() config.Config { c := cfg; c.Disconnect = revoked.Load(); return c }, cfg, "peer")
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			res, err := s.SendImageBytes(t.Context(), protocol.DeviceInfo{DeviceID: "peer", Online: true}, "image.png", payload, "")
			if auth.Load() != 1 || initCount.Load() != 1 || task == nil || task.View().Retryable {
				t.Fatalf("auth=%d init=%d err=%v", auth.Load(), initCount.Load(), err)
			}
			if name == "ok" {
				if err != nil || res.Bytes != int64(len(payload)) || task.View().Receipt != (transfer.Receipt{Mode: protocol.ModeStream, TransferID: "sid"}) {
					t.Fatalf("bad receipt %+v, %v", task.View(), err)
				}
			} else if err == nil {
				t.Fatal("unexpected success")
			}
			if name == "ok" || name == "redirect-complete" || name == "changed-before-complete" {
				if total.Load() != int64(len(payload)) || puts.Load() != 5 {
					t.Fatalf("bytes=%d puts=%d", total.Load(), puts.Load())
				}
			} else if puts.Load() != 0 {
				t.Fatal("unexpected upload")
			}
			if name == "ok" || name == "redirect-complete" {
				if complete.Load() != 1 {
					t.Error("expected one completion")
				}
			} else if complete.Load() != 0 {
				t.Error("unexpected completion")
			}
		})
	}
}
