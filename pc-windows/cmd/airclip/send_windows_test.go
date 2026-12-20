package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

type sendFixture struct {
	store                *config.Store
	target               protocol.DeviceInfo
	auth, pushes, offers atomic.Int32
	online               atomic.Bool
	missingOffline       atomic.Bool
	intent               string
	reject, lost         bool
}

func newSendFixture(t *testing.T, online bool) *sendFixture {
	t.Helper()
	f := &sendFixture{target: protocol.DeviceInfo{DeviceID: "phone", Platform: "android", Online: online}, intent: "allow"}
	f.online.Store(online)
	if online {
		f.intent = "online"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/routes":
			io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
		case "/api/v1/devices":
			if f.missingOffline.Load() && !f.online.Load() {
				io.WriteString(w, `{"ok":true,"devices":[]}`)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"devices":[{"device_id":"phone","online":%t}]}`, f.online.Load())
		case "/api/v1/server/config":
			io.WriteString(w, `{"ok":true,"max_offline_file_bytes":1048576,"max_offline_total_bytes":2097152,"offline_ttl_seconds":86400}`)
		case "/api/v1/p2p/offer":
			f.offers.Add(1)
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
		case "/api/v1/relay/control":
			return
		case "/api/v1/relay/authorize":
			n := f.auth.Add(1)
			if r.ContentLength != 0 || r.Header.Get("X-AirClip-Storage") != f.intent || r.Header.Get(protocol.HeaderToID) != "phone" {
				t.Error("unexpected grant")
			}
			if f.reject {
				w.WriteHeader(409)
				if f.intent == "online" {
					io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
				}
				return
			}
			if r.Header.Get("X-AirClip-Storage") == "online" {
				fmt.Fprintf(w, `{"ok":true,"online_only":true,"permit":"%064x"}`, n)
			} else {
				fmt.Fprintf(w, `{"ok":true,"permit":"%064x"}`, n)
			}
		case "/api/v2/relay/init":
			if len(r.Header.Get("X-AirClip-Permit")) != 64 {
				t.Error("unpermitted init")
			}
			io.WriteString(w, `{"ok":true,"mode":"legacy"}`)
		case "/api/v1/relay/push":
			if r.Header.Get(protocol.HeaderKind) == protocol.KindText && r.Header.Get(protocol.HeaderSyncSource) != protocol.SyncSourceShare {
				t.Error("manual text sent as coalescible clipboard sync")
			}
			f.pushes.Add(1)
			b, _ := io.ReadAll(r.Body)
			if len(r.Header.Get("X-AirClip-Permit")) != 64 || r.Header.Get(protocol.HeaderToID) != "phone" || string(b) != "sample" {
				t.Error("unapproved body or changed destination")
			}
			if f.lost {
				io.WriteString(w, `{`)
				return
			}
			if f.online.Load() {
				io.WriteString(w, `{"ok":true,"mode":"stream","bytes":6,"delivered":true}`)
				return
			}
			w.WriteHeader(202)
			io.WriteString(w, `{"ok":true,"transfer_id":"stored","mode":"offline","bytes":6}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	var err error
	f.store, err = config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.Update(func(c *config.Config) {
		c.DefaultTargetID = "other"
		c.ServerURL = srv.URL
		c.Routes = map[string]config.Route{"phone": {Mask: config.Relay}}
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func sampleSelection(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	return []string{path}
}

func TestWindowsReversePermit(t *testing.T) {
	f := newSendFixture(t, true)
	c := f.store.Network()
	r := pullRequest{store: f.store, peer: "phone", device: c.DeviceID, generation: c.GroupGeneration, channel: config.Relay, server: c.ServerURL}
	files := sampleSelection(t)
	approved, err := clipboard.ApproveFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.sendFiles(t.Context(), sender.New(r.network), f.target, files, approved)
	if err != nil || res.Mode != protocol.ModeStream || f.auth.Load() != 1 || f.pushes.Load() != 1 {
		t.Fatalf("auth=%d body=%d error=%v", f.auth.Load(), f.pushes.Load(), err)
	}
}

func awaitOutcome(t *testing.T, done <-chan error, want error) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("send stalled")
	}
}

func (f *sendFixture) queue() *windowsSends {
	return &windowsSends{store: f.store, stun: []string{}, loopback: true,
		prompt:   func(*windowsSends, *sendSelection) error { return nil },
		noOnline: func() {}, status: func() relay.Status {
			p := f.target
			p.Online = f.online.Load()
			return relay.Status{Connected: true, Devices: []protocol.DeviceInfo{{DeviceID: "other", Online: true}, p}}
		}}
}

func beginSend(t *testing.T, q *windowsSends, files []string, wait time.Duration) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	content := clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}
	if files != nil {
		content = clipboard.Content{Kind: clipboard.ContentFiles, Files: files}
	}
	go func() {
		_, err := q.send(t.Context(), q.store.Network(), "phone", content, time.Now().Add(wait))
		done <- err
	}()
	return done
}

func offerForTest(t *testing.T, q *windowsSends, old string) string {
	t.Helper()
	for limit := time.Now().Add(2 * time.Second); time.Now().Before(limit); time.Sleep(time.Millisecond) {
		if o := q.waiting(); o != nil && (o.CanStore || o.CanWAN) && o.ID != "" && o.ID != old {
			return o.ID
		}
	}
	t.Fatal("missing storage choice")
	return ""
}

func TestWindowsSendWait(t *testing.T) {
	for _, name := range []string{"timeout", "cancel", "append", "revoke", "ABA", "refused", "unknown", "online", "wake", "store"} {
		t.Run(name, func(t *testing.T) {
			f := newSendFixture(t, name == "online")
			q := f.queue()
			if name != "online" {
				f.intent = "allow"
			}
			f.lost = name == "unknown"
			f.reject = name == "refused"
			wait := 4 * time.Second
			if name == "timeout" {
				wait = 40 * time.Millisecond
			}
			var files []string
			if name == "append" {
				files = sampleSelection(t)
			}
			done := beginSend(t, q, files, wait)
			var want error
			var grants, uploads int32
			switch name {
			case "timeout":
				key := offerForTest(t, q, "")
				select {
				case err := <-done:
					t.Fatalf("legacy timeout closed consent: %v", err)
				case <-time.After(2 * wait):
				}
				if err := q.chooseRoute(key, 0); err != nil {
					t.Fatal(err)
				}
				want = context.Canceled
			default:
				key := offerForTest(t, q, "")
				if f.auth.Load() != 0 || f.pushes.Load() != 0 {
					t.Fatal("upload before choice")
				}
				switch name {
				case "online":
					if q.decide(key, true) == nil || q.chooseRoute(key, explicitWAN) != nil {
						t.Fatal("online-only consent")
					}
					grants, uploads = 1, 1
				case "wake":
					f.online.Store(true)
					if _, route := q.probe(t.Context(), &sendSelection{auth: f.store.Network(), peer: "phone"}); route != 0 {
						t.Fatal("presence became an upload grant")
					}
					if err := q.decide(key, false); err != nil {
						t.Fatal(err)
					}
					want = context.Canceled
				case "cancel":
					if err := q.decide(key, false); err != nil {
						t.Fatal(err)
					}
					want = context.Canceled
				case "ABA", "revoke":
					if name == "ABA" {
						switchPullGroup(t, f.store, true)
					} else {
						_, err := f.store.Update(func(c *config.Config) { c.HiddenDeviceIDs = []string{"phone"} })
						if err != nil {
							t.Fatal(err)
						}
					}
					if q.decide(key, true) == nil {
						t.Fatal("revoked offer accepted")
					}
					select {
					case err := <-done:
						if err == nil {
							t.Fatal("sent after revocation")
						}
					case <-time.After(time.Second):
						t.Fatal("revocation stalled")
					}
					if f.auth.Load() != 0 || f.pushes.Load() != 0 {
						t.Fatal("revoked upload")
					}
					return
				default:
					grants, uploads = 1, 1
					if name == "append" {
						next := beginSend(t, q, sampleSelection(t), wait)
						fresh := offerForTest(t, q, key)
						if q.decide(key, true) == nil {
							t.Fatal("stale click accepted")
						}
						awaitOutcome(t, done, errSendMerged)
						done = next
						key = fresh
						grants, uploads = 2, 2
					}
					if err := q.decide(key, true); err != nil {
						t.Fatal(err)
					}
					if name == "refused" {
						want = sender.ErrStorageUnavailable
						uploads = 0
					}
					if name == "unknown" {
						want = sender.ErrDeliveryUnconfirmed
					}
				}
				if q.decide(key, true) == nil {
					t.Fatal("replayed choice")
				}
			}
			awaitOutcome(t, done, want)
			if f.auth.Load() != grants || f.pushes.Load() != uploads || q.waiting() != nil {
				t.Fatalf("grants=%d uploads=%d", f.auth.Load(), f.pushes.Load())
			}
		})
	}
}

func TestWindowsSendExpiredAppend(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	// A's folder expansion finishes after B is waiting for the same peer.
	a := clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{filepath.Dir(sampleSelection(t)[0])}}
	deadline := time.Now()
	b := beginSend(t, q, sampleSelection(t), sendWait)
	key := offerForTest(t, q, "")
	if _, err := q.send(t.Context(), f.store.Network(), "phone", a, deadline); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired A: %v", err)
	}
	if err := q.decide(key, true); err != nil {
		t.Fatalf("expired A displaced B: %v", err)
	}
	awaitOutcome(t, b, nil)
	if f.auth.Load() != 1 || f.pushes.Load() != 1 {
		t.Fatal("only B should be uploaded")
	}
}

func TestWindowsSendDirectDeadline(t *testing.T) {
	for _, delay := range []string{"offer", "punch", "established"} {
		t.Run(delay, func(t *testing.T) {
			f := newSendFixture(t, true)
			q := f.queue()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			inbox := make(testInbox, 2)
			var offers atomic.Int32
			deadline := time.Now().Add(650 * time.Millisecond)
			stall := func(stage string) {
				if stage == delay {
					select {
					case <-time.After(time.Until(deadline) + 50*time.Millisecond):
					case <-ctx.Done():
					}
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/routes" {
					io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
					return
				}
				if r.URL.Path == "/api/v1/devices" {
					io.WriteString(w, `{"ok":true,"devices":[{"device_id":"phone","online":true}]}`)
					return
				}
				if r.URL.Path == "/api/v1/relay/control" {
					return
				}
				var req protocol.P2POfferRequest
				if r.URL.Path != "/api/v1/p2p/offer" || json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Errorf("unexpected request %s", r.URL.Path)
					return
				}
				offers.Add(1)
				answer := make(chan string, 1)
				go func() {
					_ = p2p.HandleOffer(ctx, p2p.OfferOptions{
						SessionID: req.SessionID, Token: f.store.Network().Token, FromDeviceID: req.FromDeviceID,
						STUNServers: []string{}, IncludeLoopback: true, Ingestor: inbox,
						SendAnswer: func(_ string, candidates []string) error {
							// Only advertise the loopback socket. Delay its UDP reader independently of HTTP.
							answer <- candidates[0]
							stall("punch")
							return nil
						},
						Logf: func(format string, args ...any) {
							if strings.Contains(fmt.Sprintf(format, args...), "stage=punch_ok ") {
								stall("established")
							}
						},
					})
				}()
				select {
				case addr := <-answer:
					stall("offer")
					_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: req.SessionID, Candidates: []string{addr}})
				case <-ctx.Done():
				}
			}))
			defer srv.Close()
			c, err := f.store.Update(func(c *config.Config) {
				c.ServerURL = srv.URL
				c.Routes["phone"] = config.Route{Mask: config.Direct | config.Relay}
			})
			if err != nil {
				t.Fatal(err)
			}
			q.setupTimeout = 650 * time.Millisecond
			done := make(chan struct{})
			var res sender.PushResult
			go func() {
				defer close(done)
				res, err = q.send(ctx, c, "phone", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, deadline)
			}()
			key := offerForTest(t, q, "")
			if offers.Load() != 0 || q.chooseRoute(key, explicitWAN) != nil {
				t.Fatal("expected explicit WAN consent")
			}
			<-done
			if offers.Load() != 1 || q.waiting() != nil {
				t.Fatalf("offers=%d waiting=%v", offers.Load(), q.waiting())
			}
			if delay == "established" {
				if err != nil || res.Mode != protocol.ModeP2P || time.Now().Before(deadline) || len(inbox) != 1 || !strings.HasSuffix(<-inbox, "/sample") {
					t.Fatalf("established transfer: %v mode=%s", err, res.Mode)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) || len(inbox) != 0 {
				t.Fatalf("late connection: err=%v mode=%s deliveries=%d", err, res.Mode, len(inbox))
			}
		})
	}
}

func TestWindowsSendLANFirst(t *testing.T) {
	for _, badAck := range []bool{false, true} {
		f := newSendFixture(t, true)
		q := f.queue()
		var uploads atomic.Int32
		lan := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/lan/ping":
				io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
			case "/api/v1/lan/push":
				b, _ := io.ReadAll(r.Body)
				uploads.Add(1)
				if string(b) != "sample" || r.Header.Get("X-AirClip-Permit") != "" {
					t.Error("bad LAN payload")
				}
				if !badAck {
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
				}
			case "/api/v1/lan/control":
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}))
		t.Cleanup(lan.Close)
		_, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay} })
		if err != nil {
			t.Fatal(err)
		}
		q.local = func() []protocol.DeviceInfo {
			return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: fmt.Sprintf("%x", sha256.Sum256(lan.Certificate().Raw)), LANAddrs: []string{lan.Listener.Addr().String()}}}
		}
		var want error
		if badAck {
			want = sender.ErrDeliveryUnconfirmed
		}
		awaitOutcome(t, beginSend(t, q, nil, 3*time.Second), want)
		if f.auth.Load() != 0 || f.pushes.Load() != 0 || uploads.Load() != 1 {
			t.Fatal("LAN was skipped or replayed")
		}
	}
}

func TestWindowsSendStaleLANThenDirect(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	q.local = func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{{DeviceID: "phone", LANCertFP: "expired", LANAddrs: []string{"127.0.0.1:0"}}}
	}
	_, err := f.store.Update(func(c *config.Config) {
		c.Routes["phone"] = config.Route{Mask: config.Local | config.Direct | config.Relay}
	})
	if err != nil {
		t.Fatal(err)
	}
	done := beginSend(t, q, nil, 5*time.Second)
	old := offerForTest(t, q, "")
	f.online.Store(true)
	key := offerForTest(t, q, old)
	if f.offers.Load() != 0 || f.auth.Load() != 0 || q.decide(old, true) == nil {
		t.Fatal("unsafe direct handoff")
	}
	f.intent = "online"
	if err := q.chooseRoute(key, explicitWAN); err != nil {
		t.Fatal(err)
	}
	awaitOutcome(t, done, nil)
	if f.offers.Load() != 1 || f.auth.Load() != 1 || f.pushes.Load() != 1 {
		t.Fatal("expected a single authorized upload")
	}
}

func TestWindowsReverseRequestChecks(t *testing.T) {
	f := newSendFixture(t, true)
	files := sampleSelection(t)
	for _, name := range []string{"stale", "expired", "offline", "pair", "private", "ok"} {
		t.Run(name, func(t *testing.T) {
			reads, checks := 0, 0
			queued := make(chan pullRequest, 1)
			p := windowsPull{store: f.store, relayPeers: func() []protocol.DeviceInfo {
				d := f.target
				d.Online = name != "offline"
				return []protocol.DeviceInfo{d}
			}, read: func() (clipboard.Content, error) {
				reads++
				if name == "pair" {
					return clipboard.Content{Kind: clipboard.ContentText, Text: "AirClip://Pair?token=demo"}, nil
				}
				if name == "private" {
					return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{f.store.Path()}}, nil
				}
				return clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, nil
			}, dispatch: func(r pullRequest, _ []string, _ []os.FileInfo) { queued <- r }}
			got := p.remoteSnapshot(t.Context(), "phone", f.store.Network(), func() bool { checks++; return name != "stale" && (checks == 1 || name != "expired") })
			if name == "ok" {
				if got.Kind != "queued" || len(got.Body) != 0 || checks < 2 {
					t.Fatal("missing verified queue")
				}
				select {
				case r := <-queued:
					if r.peer != "phone" || r.channel != config.Relay {
						t.Fatal("wrong peer or channel")
					}
				case <-time.After(time.Second):
					t.Fatal("not queued")
				}
			} else if got.Kind != "error" || len(got.Body) != 0 || len(queued) != 0 || name == "stale" && reads != 0 {
				t.Fatalf("stale or unsafe request %v", got.Kind)
			}
		})
	}
}

func TestWindowsSendServerChangedDuringProbe(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	_, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay} })
	if err != nil {
		t.Fatal(err)
	}
	f.store.OnChange(q.changed)
	started, release := make(chan struct{}), make(chan struct{})
	var probes atomic.Int32
	q.discover = func(ctx context.Context, c config.Config) []protocol.DeviceInfo {
		if probes.Add(1) == 2 {
			close(started)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
		return nil
	}
	done := beginSend(t, q, nil, 4*time.Second)
	key := offerForTest(t, q, "")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe missing")
	}
	base := f.store.Network().ServerURL
	for _, url := range []string{base + "/changed", base} {
		if _, err := f.store.Update(func(c *config.Config) { c.ServerURL = url }); err != nil {
			t.Fatal(err)
		}
	}
	accepted := q.decide(key, true) == nil
	close(release)
	if accepted {
		t.Error("stale choice after server round trip")
	}
	awaitOutcome(t, done, errSendChanged)
	if f.auth.Load() != 0 || f.pushes.Load() != 0 {
		t.Fatal("revoked send uploaded")
	}
}

func TestWindowsSendStalePicker(t *testing.T) {
	f := newSendFixture(t, false)
	old := f.store.Network()
	switchPullGroup(t, f.store, true)
	root := t.TempDir()
	handle := desktopHandler(t.Context(), &desktop{}, f.store, root, root, &journal{}, nil, nil, func(config.Config, string, []string) {}, func(config.Config, string) {}, nil, nil, nil, nil, nil)
	for _, action := range []string{"drop", "push"} {
		_, err := handle(command{Action: action, ID: "phone", Version: int64(old.GroupGeneration), Value: old.ServerURL, Files: sampleSelection(t)})
		if !errors.Is(err, errSendChanged) {
			t.Errorf("%s accepted stale target: %v", action, err)
		}
	}
}

func TestWindowsSendChoiceUI(t *testing.T) {
	if !strings.Contains(desktopJS, "等待确认通道") || strings.Contains(desktopJS, "call('sendChoice'") || strings.Contains(desktopJS, "call('useWAN'") {
		t.Fatal("desktop must not authorize pending sends")
	}
}
