package sender

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestOnlineOnlyRelay(t *testing.T) {
	for _, name := range []string{"v2", "legacy", "empty", "offline", "old-server", "unscoped", "refused", "duplicate", "not-online", "notify-failed", "dropped", "offline-init", "unexpected-202"} {
		t.Run(name, func(t *testing.T) {
			data := "sample"
			switch name {
			case "empty":
				data = ""
			case "offline-init":
				data = strings.Repeat("f", MultipartThreshold+1)
			}
			paths, infos := storageFiles(t, []string{data})
			var authorizations, inits, uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer group" {
					t.Error("group changed")
				}
				intent := r.Header.Get("X-AirClip-Storage")
				if intent == "allow" || intent != "" && r.URL.Path != storageBase+"authorize" {
					t.Error("invalid storage intent")
				}
				if r.URL.Path == v2Init || r.URL.Path == storageBase+"push" || r.URL.Path == storageBase+"multipart/init" {
					if r.Header.Get(permitHeader) != testPermit {
						t.Error("permit absent")
					}
				} else if r.Header.Get(permitHeader) != "" {
					t.Error("permit leaked")
				}
				switch r.URL.Path {
				case storageBase + "authorize":
					authorizations.Add(1)
					if intent != "online" || r.ContentLength != 0 || r.Header.Get(protocol.HeaderToID) != "peer" || r.Header.Get(protocol.HeaderFromID) != "local" || r.Header.Get(protocol.HeaderKind) != protocol.KindFile {
						t.Error("wrong preflight")
					}
					switch name {
					case "old-server":
						http.NotFound(w, r)
					case "unscoped":
						io.WriteString(w, acceptedPermit)
					case "refused":
						fmt.Fprintf(w, `{"ok":true,"permit":"%s","online_only":false}`, testPermit)
					case "duplicate":
						fmt.Fprintf(w, `{"ok":true,"permit":"%s","online_only":true,"online_only":true}`, testPermit)
					case "not-online":
						w.WriteHeader(409)
						io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
					default:
						fmt.Fprintf(w, `{"online_only":true,"ok":true,"permit":"%s"}`, testPermit)
					}
				case v2Init:
					inits.Add(1)
					switch name {
					case "v2":
						io.WriteString(w, `{"ok":true,"mode":"stream","transfer_id":"example","chunk_size":524288,"next":0,"done":false}`)
					case "dropped":
						w.WriteHeader(409)
						io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
					default:
						io.WriteString(w, `{"ok":true,"mode":"legacy"}`)
					}
				case storageBase + "multipart/init":
					if name != "offline-init" {
						t.Error("unexpected V1 multipart")
					}
					io.WriteString(w, `{"ok":true,"transfer_id":"bad","mode":"offline"}`)
				case storageBase + "push", v2Base + "/chunk/0":
					uploads.Add(1)
					b, err := io.ReadAll(r.Body)
					if err != nil || string(b) != data {
						t.Error("payload mismatch")
					}
					switch name {
					case "v2":
						if r.Method != "PUT" {
							t.Error("wrong V2 transport")
						}
						io.WriteString(w, `{"ok":true,"next":1,"done":true}`)
					case "notify-failed":
						w.WriteHeader(409)
						io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
					case "unexpected-202":
						w.WriteHeader(202)
						fmt.Fprintf(w, `{"ok":true,"mode":"offline","bytes":%d}`, len(data))
					default:
						fmt.Fprintf(w, `{"ok":true,"mode":"stream","delivered":true,"bytes":%d}`, len(data))
					}
				case storageBase + "control":
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			cfg := config.Config{DeviceID: "local", ServerURL: srv.URL, Token: "group", GroupGeneration: 3}
			s := NewOnlineSender(func() config.Config { return cfg }, cfg, "peer")
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			res, err := s.SendSelectedFiles(t.Context(), protocol.DeviceInfo{DeviceID: "peer", Online: name != "offline"}, paths, "", infos)
			var wantAuth, wantInit, wantUpload int32 = 1, 0, 0
			switch name {
			case "offline":
				wantAuth = 0
			case "v2", "legacy", "notify-failed", "unexpected-202":
				wantInit, wantUpload = 1, 1
			case "empty":
				wantUpload = 1
			case "dropped", "offline-init":
				wantInit = 1
			}
			if authorizations.Load() != wantAuth || inits.Load() != wantInit || uploads.Load() != wantUpload {
				t.Fatalf("auth=%d init=%d upload=%d err=%v", authorizations.Load(), inits.Load(), uploads.Load(), err)
			}
			if name == "v2" || name == "legacy" || name == "empty" {
				if err != nil || res.Mode != protocol.ModeStream || !task.View().Receipt.PeerConfirmed {
					t.Fatalf("wrong receipt %+v %v", res, err)
				}
			} else if err == nil || task != nil && (task.View().Retryable || task.State() == transfer.Done) || name == "unexpected-202" && !errors.Is(err, ErrDeliveryUnconfirmed) {
				t.Fatalf("unexpected result %+v %v", res, err)
			}
		})
	}
}
