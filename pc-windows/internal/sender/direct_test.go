package sender

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func directStore(t *testing.T, h http.HandlerFunc) *config.Store {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-pair" || r.Method != http.MethodPost ||
			(r.URL.Path != "/api/v1/p2p/offer" && r.URL.Path != "/api/v1/relay/control") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	store := routeStore(t, "pc", srv.URL)
	setRoute(t, store, "phone", config.Direct|config.Relay|config.Local)
	return store
}

func TestDirectAdmission(t *testing.T) {
	for _, name := range []string{"snapshot", "target", "offline", "lan", "server", "disconnect", "hidden", "group", "aba", "self", "policy", "conflict", "cancel"} {
		t.Run(name, func(t *testing.T) {
			store := directStore(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected %s", r.URL.Path) })
			snapshot := store.Get()
			peer := protocol.DeviceInfo{DeviceID: "phone", Online: true}
			want := ErrDirectDenied
			switch name {
			case "snapshot":
				snapshot.Disconnect = true
			case "target":
				peer.DeviceID = "other"
			case "offline":
				peer.Online = false
				want = p2p.ErrTargetOffline
			case "lan":
				peer.LANOnly = true
			case "cancel":
				want = transfer.ErrCancelled
			}
			s := NewDirectSender(store, snapshot, "phone", []string{}, true)
			s.OnTask = func(task *transfer.Task, _, _ string) {
				if name == "cancel" {
					task.Control(transfer.Cancelled)
					return
				}
				if _, err := store.Update(func(c *config.Config) {
					switch name {
					case "server":
						c.ServerURL += "/other"
					case "disconnect":
						c.Disconnect = true
					case "hidden":
						c.HiddenDeviceIDs = []string{"phone"}
					case "group", "aba":
						c.Token = "other-pair"
					case "self":
						c.DeviceID = "another-pc"
					case "policy":
						c.SetRoute("phone", config.Relay, "")
					case "conflict":
						r := c.Routes["phone"]
						r.Conflict = config.Local
						c.Routes["phone"] = r
					}
				}); err != nil {
					t.Fatal(err)
				}
				if name == "aba" {
					if _, err := store.Update(func(c *config.Config) { c.Token = snapshot.Token }); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := s.SendText(t.Context(), peer, "text", ""); !errors.Is(err, want) {
				t.Fatalf("err=%v want %v", err, want)
			}
		})
	}
}

func TestDirectNoFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want error
	}{
		{"redirect", 307, "", p2p.ErrOffer},
		{"rejected", 409, `{"ok":false,"code":"ROUTE_DISABLED"}`, p2p.ErrRouteDisabled},
		{"offline", 409, `{"ok":false,"code":"TARGET_OFFLINE"}`, p2p.ErrTargetOffline},
		{"server", 503, "internal server error", p2p.ErrOffer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			store := directStore(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/api/v1/relay/push")
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			})
			s := NewDirectSender(store, store.Get(), "phone", []string{}, true)
			var task *transfer.Task
			s.OnTask = func(v *transfer.Task, _, _ string) { task = v }
			_, err := s.SendImageBytes(t.Context(), protocol.DeviceInfo{DeviceID: "phone", Online: true}, "image.png", []byte("data"), "")
			if !errors.Is(err, tc.want) || calls.Load() != 1 || task == nil {
				t.Fatalf("err=%v calls=%d", err, calls.Load())
			}
			v := task.View()
			if v.Retryable || v.State != transfer.Failed || v.Route != protocol.ModeP2P || v.Note != tc.want.Error() || v.Fallback != "" {
				t.Fatalf("wrong failure %+v", v)
			}
		})
	}
}

func TestDirectLoopback(t *testing.T) {
	for _, scenario := range []string{"text", "image", "files", "paused", "lost", "revoked", "revoked-paused", "empty-rejected"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			// Both roles talk only to this UDP loopback proxy. It drops the
			// first group of ACKs, or every ACK in the lost-receipt case.
			addr, acks := fileEndProxy(t, scenario == "lost")
			inbox := &captureIngestor{}
			var sink p2p.TransferIngestor = inbox
			if scenario == "empty-rejected" {
				sink = rejectP2P{}
			}
			var offers, controls atomic.Int32
			var first atomic.Pointer[transfer.Task]
			var live atomic.Pointer[config.Store]
			store := directStore(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/relay/control" {
					if r.ContentLength != 0 || r.Header.Get("X-AirClip-Side") != "send" || r.Header.Get("X-AirClip-Task") == "" {
						t.Error("unexpected control request")
					}
					controls.Add(1)
					if scenario == "lost" && acks.Load() >= 4 {
						// End the wait after the peer has committed and re-ACKed.
						cancel()
					}
					if r.Header.Get("X-AirClip-State") == transfer.Paused {
						if scenario == "revoked-paused" {
							if _, err := live.Load().Update(func(c *config.Config) { c.Disconnect = true }); err != nil {
								t.Error(err)
							}
						}
						first.Load().Control(transfer.Running)
					}
					io.WriteString(w, `{"state":"running"}`)
					return
				}
				offers.Add(1)
				var req protocol.P2POfferRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FromDeviceID != "pc" || req.ToDeviceID != "phone" || req.SessionID == "" {
					t.Error("unexpected signalling")
					return
				}
				if scenario == "revoked" {
					if _, err := live.Load().Update(func(c *config.Config) { c.SetRoute("phone", config.Relay, "") }); err != nil {
						t.Error(err)
					}
				}
				ready := make(chan struct{})
				go func() {
					_ = p2p.HandleOffer(ctx, p2p.OfferOptions{
						SessionID: req.SessionID, Token: "test-pair", FromDeviceID: req.FromDeviceID,
						RemoteCandidates: []string{addr}, STUNServers: []string{}, IncludeLoopback: true,
						Ingestor: sink, SendAnswer: func(string, []string) error { close(ready); return nil },
					})
				}()
				select {
				case <-ready:
					_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: req.SessionID, Candidates: []string{addr}})
				case <-r.Context().Done():
				}
			})
			live.Store(store)
			s := NewDirectSender(store, store.Get(), "phone", []string{}, true)
			s.OnDirectUnavailable = func(context.Context) *Sender {
				t.Error("offered a new upload after direct negotiation succeeded")
				return nil
			}
			if s.p2pSTUNServers == nil {
				t.Fatal("empty STUN list must not select public defaults")
			}
			var tasks []*transfer.Task
			s.OnTask = func(task *transfer.Task, _, _ string) {
				tasks = append(tasks, task)
				if first.CompareAndSwap(nil, task) && (scenario == "paused" || scenario == "revoked-paused") {
					task.Control(transfer.Paused)
				}
			}
			peer := protocol.DeviceInfo{DeviceID: "phone", Online: true}
			payload := []string{strings.Repeat("sample", 2071)}
			var res PushResult
			var err error
			switch scenario {
			case "empty-rejected":
				payload = []string{""}
				paths, infos := storageFiles(t, payload)
				res, err = s.SendSelectedFiles(ctx, peer, paths, "", infos)
			case "files", "lost":
				payload = append(payload, "", "tail")
				paths, infos := storageFiles(t, payload)
				res, err = s.SendSelectedFiles(ctx, peer, paths, "", infos)
			case "image":
				res, err = s.SendImageBytes(ctx, peer, "image.png", []byte(payload[0]), "")
			default:
				res, err = s.SendText(ctx, peer, payload[0], "")
			}
			inbox.mu.Lock()
			defer inbox.mu.Unlock()
			if offers.Load() != 1 || len(tasks) != len(payload) {
				t.Fatalf("offers=%d tasks=%d err=%v", offers.Load(), len(tasks), err)
			}
			if scenario == "empty-rejected" {
				if !errors.Is(err, p2p.ErrTransfer) || acks.Load() < 4 || tasks[0].View().Bytes != 0 {
					t.Fatalf("missing empty file attempt err=%v acks=%d", err, acks.Load())
				}
				return
			}
			if scenario == "revoked" || scenario == "revoked-paused" {
				if !errors.Is(err, ErrDirectDenied) || len(inbox.items) != 0 || tasks[0].View().Bytes != 0 {
					t.Fatalf("revocation ignored, err=%v", err)
				}
				return
			}
			if scenario == "lost" {
				if !errors.Is(err, ErrDeliveryUnconfirmed) || len(inbox.items) != 1 || acks.Load() < 4 || tasks[0].View().Note != ErrDeliveryUnconfirmed.Error() || tasks[0].View().Retryable || tasks[1].View().Note == ErrDeliveryUnconfirmed.Error() {
					t.Fatalf("bad lost receipt err=%v items=%d acks=%d", err, len(inbox.items), acks.Load())
				}
				return
			}
			if err != nil || res.Mode != protocol.ModeP2P || res.Count != len(payload) || res.TransferID == "" || len(inbox.items) != len(payload) || acks.Load() < 4 {
				t.Fatalf("res=%+v err=%v received=%d", res, err, len(inbox.items))
			}
			if scenario == "paused" && controls.Load() == 0 {
				t.Fatal("no task control")
			}
			for i, task := range tasks {
				v := task.View()
				if string(inbox.items[i].body) != payload[i] || v.Batch != res.BatchID || v.State != transfer.Done || v.Route != protocol.ModeP2P || v.Bytes != int64(len(payload[i])) || v.Receipt != (transfer.Receipt{Mode: protocol.ModeP2P, TransferID: res.TransferID, PeerConfirmed: true}) {
					t.Errorf("bad item %d %+v", i, v)
				}
			}
		})
	}
}
