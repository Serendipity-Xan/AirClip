package sender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestDirectHandoff(t *testing.T) {
	for _, name := range []string{"offline", "timeout", "decline", "cancel", "aba", "wrong-peer", "wrong-sender", "revoked", "denied", "unauthorized", "unknown", "blocked", "late-consent", "paused"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var calls, offers, auth, push atomic.Int32
			var batch atomic.Value
			data := []string{"", "second"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/p2p/offer":
					offers.Add(1)
					switch name {
					case "timeout":
						w.WriteHeader(504)
						io.WriteString(w, `{"code":"P2P_TIMEOUT"}`)
					case "denied":
						w.WriteHeader(409)
						io.WriteString(w, `{"code":"ROUTE_DISABLED"}`)
					case "unauthorized":
						w.WriteHeader(403)
						io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
					case "unknown":
						w.WriteHeader(500)
					default:
						w.WriteHeader(409)
						io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
					}
				case storageBase + "authorize", storageBase + "push":
					i, err := strconv.Atoi(r.Header.Get(protocol.HeaderBatchIndex))
					if err != nil || i < 0 || i >= len(data) || r.Header.Get(protocol.HeaderBatchID) != batch.Load() || r.Header.Get(protocol.HeaderToID) != "phone" || r.Header.Get(protocol.HeaderBatchTotal) != "2" || calls.Load() != 1 {
						t.Error("batch identity changed")
						return
					}
					permit := fmt.Sprintf("%064x", i+1)
					if r.URL.Path == storageBase+"authorize" {
						auth.Add(1)
						if r.ContentLength != 0 || r.Header.Get("X-AirClip-Storage") != "allow" {
							t.Error("invalid intent")
						}
						fmt.Fprintf(w, `{"ok":true,"permit":"%s"}`, permit)
						return
					}
					push.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != data[i] || r.Header.Get(permitHeader) != permit {
						t.Error("wrong item")
					}
					w.WriteHeader(202)
					fmt.Fprintf(w, `{"ok":true,"bytes":%d,"mode":"offline","transfer_id":"item%d"}`, len(body), i)
				case storageBase + "control":
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			store := routeStore(t, "pc", srv.URL)
			setRoute(t, store, "phone", config.Direct|config.Relay)
			if name == "blocked" || name == "late-consent" {
				setRoute(t, store, "phone", config.Direct)
			}
			s := NewDirectSender(store, store.Get(), "phone", []string{}, true)
			if name == "late-consent" {
				setRoute(t, store, "phone", config.Direct|config.Relay)
			}
			var tasks []*transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { tasks = append(tasks, v); batch.Store(v.View().Batch) }
			var next *Sender
			s.OnDirectUnavailable = func(prompt context.Context) *Sender {
				calls.Add(1)
				next = NewStorageSender(store.Network, store.Get(), "phone")
				next.OnTask = func(*transfer.Task, string, string) { t.Error("task registered twice") }
				switch name {
				case "cancel":
					tasks[1].Control(transfer.Cancelled)
					if prompt.Err() == nil {
						t.Error("prompt was not cancelled")
					}
				case "decline":
					return nil
				case "wrong-peer":
					return NewStorageSender(store.Network, store.Get(), "other")
				case "wrong-sender":
					return New(store.Network)
				case "aba":
					for _, v := range []string{"other", "test-pair"} {
						if _, err := store.Update(func(c *config.Config) { c.Token = v }); err != nil {
							t.Fatal(err)
						}
					}
				case "revoked":
					setRoute(t, store, "phone", config.Direct)
				case "paused":
					tasks[0].Control(transfer.Paused)
					go func() {
						<-prompt.Done()
						if tasks[0].State() != transfer.Paused {
							t.Error("pause lost")
						}
						tasks[0].Control(transfer.Running)
					}()
				}
				return next
			}
			peer := protocol.DeviceInfo{DeviceID: "phone", Online: true}
			paths, infos := storageFiles(t, data)
			res, err := s.SendSelectedFiles(ctx, peer, paths, "", infos)
			if offers.Load() != 1 || len(tasks) != 2 {
				t.Fatalf("offers=%d tasks=%d", offers.Load(), len(tasks))
			}
			switch name {
			case "offline", "timeout", "paused":
				if err != nil || calls.Load() != 1 || auth.Load() != 2 || push.Load() != 2 || res.BatchID != batch.Load() || res.Count != 2 {
					t.Fatalf("result=%+v err=%v callback=%d auth=%d push=%d", res, err, calls.Load(), auth.Load(), push.Load())
				}
				for i, task := range tasks {
					v := task.View()
					if v.State != transfer.Done || v.Fallback == "" || v.Batch != res.BatchID || v.Receipt.TransferID != fmt.Sprintf("item%d", i) {
						t.Errorf("wrong receipt %+v", v)
					}
				}
				if _, err := next.SendText(ctx, peer, "another", ""); !errors.Is(err, ErrStorageDenied) {
					t.Error("handoff grant reusable")
				}
			default:
				want := int32(1)
				if name == "denied" || name == "unauthorized" || name == "unknown" || name == "blocked" || name == "late-consent" {
					want = 0
				}
				if err == nil || calls.Load() != want || auth.Load() != 0 || push.Load() != 0 {
					t.Fatalf("err=%v callback=%d auth=%d push=%d", err, calls.Load(), auth.Load(), push.Load())
				}
			}
		})
	}
}
