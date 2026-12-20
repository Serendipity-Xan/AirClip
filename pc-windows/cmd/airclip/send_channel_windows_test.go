package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/transfer"
)

func TestDev18SendDefaultFallback(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	c, err := f.store.Update(func(c *config.Config) {
		c.DefaultTargetID = "phone"
		c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay}
	})
	if err != nil {
		t.Fatal(err)
	}
	probes, picks := 0, 0
	q.discover = func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
		probes++
		if end, ok := ctx.Deadline(); !ok || time.Until(end) > time.Second {
			t.Fatal("missing first reachability budget")
		}
		return nil
	}
	q.pick = func(title string, rows []pickerRow, allow bool) (string, bool) {
		picks++
		if !strings.Contains(title, "默认设备已离线") || !allow || len(rows) != 2 || probes != 1 {
			t.Fatal(title, rows, probes)
		}
		f.online.Store(true) // A recovers while the list is open.
		return "other", false
	}
	id, err := q.selectPeer(t.Context(), c, false)
	if err != nil || id != "other" || picks != 1 || f.store.Network().DefaultTargetID != "phone" {
		t.Fatal(id, err)
	}
	if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("selection authorized traffic")
	}
}

func TestDev18SendNoImplicitWait(t *testing.T) {
	f := newSendFixture(t, false)
	q, got := testNotices(t, f)
	q.drafts = openDraftShelf(t.TempDir(), f.store.Network())
	c, err := f.store.Update(func(c *config.Config) {
		c.DefaultTargetID = ""
		c.Routes["phone"] = config.Route{Mask: config.Local}
		// Both offline peers must be locally added for the explicit picker.
		c.AddWindowsPeer("phone", "Phone", "android")
		c.AddWindowsPeer("other", "Other", "windows")
	})
	if err != nil {
		t.Fatal(err)
	}
	other := false
	q.status = func() relay.Status {
		return relay.Status{Connected: true, Devices: []protocol.DeviceInfo{f.target, {DeviceID: "other", Online: other}}}
	}
	var offline, chosen int
	q.noOnline = func() { offline++ }
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) { chosen++; return "", false }
	q.prompt = func(*windowsSends, *sendSelection) error { t.Fatal("unavailable choice opened"); return nil }
	for _, id := range []string{"", "phone"} {
		_, err = q.send(t.Context(), c, id, clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Now().Add(sendWait))
		if !errors.Is(err, errSendOffline) || q.waiting() != nil || len(q.draftsList()) != 0 {
			t.Fatal(err)
		}
	}
	drainNotices(q.notices)
	if len(*got) != 0 || offline != 2 || chosen != 0 {
		t.Fatal(*got, offline, chosen)
	}
	if _, err = q.selectPeer(t.Context(), c, true); !errors.Is(err, context.Canceled) || chosen != 1 {
		t.Fatal("explicit list unavailable")
	}
	other = true
	_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Time{})
	if !errors.Is(err, errSendTarget) || offline != 2 || chosen != 1 {
		t.Fatal("explicit target redirected", err)
	}
	if _, err = q.selectPeer(t.Context(), c, false); !errors.Is(err, context.Canceled) || chosen != 2 {
		t.Fatal("sole online peer guessed")
	}
}

func TestDev18SendPublicGates(t *testing.T) {
	for _, name := range []string{"disconnected", "no server", "local only", "unknown", "missing", "too large", "direct offline", "changed after click", "changed file"} {
		t.Run(name, func(t *testing.T) {
			f := newSendFixture(t, name == "local only")
			q := f.queue()
			want := errSendUnknown
			if name == "unknown" {
				want = errSendServer
			}
			c, err := q.store.Update(func(c *config.Config) {
				switch name {
				case "disconnected":
					c.Disconnect = true
					want = errSendPermission
				case "no server":
					c.ServerURL = ""
					want = errSendPermission
				case "local only":
					c.Routes["phone"] = config.Route{Mask: config.Local}
					want = errSendLocal
				case "direct offline":
					c.Routes["phone"] = config.Route{Mask: config.Direct}
					want = errSendWentOffline
				case "too large":
					want = errSendLimit
				case "changed file":
					want = errDraftSource
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if c.Disconnect {
				c = q.store.Network()
			}
			if name == "unknown" || name == "missing" {
				q.status = func() relay.Status { return relay.Status{Connected: name == "missing"} }
			}
			var checks, windows int
			q.verifyServer = func(ctx context.Context, c config.Config, id string, online bool) (protocol.ServerConfigResponse, error) {
				checks++
				if id != "phone" || online {
					t.Fatal("wrong public preflight")
				}
				if checks == 2 {
					return protocol.ServerConfigResponse{}, errSendUnknown
				}
				limit := int64(20)
				if name == "too large" {
					limit = 5
				}
				return protocol.ServerConfigResponse{OK: true, MaxOfflineFileBytes: limit, MaxOfflineTotalBytes: limit}, nil
			}
			paths := sampleSelection(t)
			q.prompt = func(q *windowsSends, w *sendSelection) error {
				windows++
				if name == "changed file" {
					if err := os.WriteFile(paths[0], []byte("replaced"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return q.chooseRoute(q.waiting().ID, explicitStorage)
			}
			_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, time.Time{})
			if !errors.Is(err, want) || f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
				t.Fatal(err, want)
			}
			if name == "changed after click" || name == "changed file" || name == "missing" {
				if windows != 1 || name == "changed after click" && checks != 2 {
					t.Fatal(windows, checks)
				}
			} else if windows != 0 {
				t.Fatal("ineligible offer displayed")
			}
		})
	}
}

func TestDev18SendNativeAuthority(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	done := beginSend(t, q, nil, sendWait)
	id := offerForTest(t, q, "")
	o := q.waiting()
	if o.Seconds != 0 || !strings.Contains(o.Detail, "1 件 · 6 B") || channelModel(*o).choice != explicitStorage {
		t.Fatal(o)
	}
	root := t.TempDir()
	h := desktopHandler(t.Context(), &desktop{sends: q}, q.store, root, root, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	for _, action := range []string{"sendChoice", "useWAN", "cancelWait", "storeWait"} {
		if _, err := h(command{Action: action, ID: id, Flag: true}); !errors.Is(err, errSendChanged) {
			t.Fatal(action, err)
		}
	}
	f.online.Store(true)
	next := offerForTest(t, q, id)
	if q.chooseRoute(id, explicitStorage) == nil {
		t.Fatal("superseded storage click accepted")
	}
	view := channelModel(*q.waiting())
	if view.choice != explicitWAN || view.id != next || view.route != "仅在线中转" {
		t.Fatal(view)
	}
	d := channelDialog{q: q, confirm: 12, pressedButton: 12, pressedID: id, view: view}
	d.release(12)
	if q.waiting() == nil || q.chooseRoute(next, 0) != nil {
		t.Fatal("late mouse release authorized new route")
	}
	awaitOutcome(t, done, context.Canceled)
	if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("unexpected upload")
	}
	for mask, want := range map[int]string{2: "仅 P2P 直连", 4: "仅在线中转", 6: "优先 P2P 直连，可在线中转"} {
		if v := channelModel(sendOffer{CanWAN: true, Online: true, WANMask: mask}); v.route != want || v.choice != explicitWAN {
			t.Fatal(v)
		}
	}
	if template := channelTemplate(); template[1]&8 != 0 || template[2]&8 != 0 {
		t.Fatal("system menu or topmost")
	}
	if channelProc(0, 0x10, 0, 0) != 1 || channelProc(0, 0x111, 2, 0) != 1 {
		t.Fatal("system close bypass")
	}
}

func TestDev18SendRecoveredLANOnce(t *testing.T) {
	for _, decision := range []int{-1, 0, explicitStorage} {
		t.Run(fmt.Sprint(decision), func(t *testing.T) {
			f := newSendFixture(t, false)
			q, got := testNotices(t, f)
			_, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay} })
			if err != nil {
				t.Fatal(err)
			}
			var uploads atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
				case "/api/v1/lan/control":
				case "/api/v1/lan/push":
					io.Copy(io.Discard, r.Body)
					uploads.Add(1)
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer srv.Close()
			var recovered atomic.Bool
			q.local = func() []protocol.DeviceInfo {
				if !recovered.Load() {
					return nil
				}
				return []protocol.DeviceInfo{{DeviceID: "phone", LANAddrs: []string{srv.Listener.Addr().String()}, LANCertFP: fmt.Sprintf("%x", sha256.Sum256(srv.Certificate().Raw))}}
			}
			done := beginSend(t, q, nil, sendWait)
			key := offerForTest(t, q, "")
			recovered.Store(true)
			if decision >= 0 && q.chooseRoute(key, decision) != nil {
				t.Fatal("decision unavailable")
			}
			if decision == 0 {
				awaitOutcome(t, done, context.Canceled)
			} else {
				awaitOutcome(t, done, nil)
			}
			drainNotices(q.notices)
			if decision == 0 {
				if uploads.Load() != 0 || len(*got) != 0 {
					t.Fatal("cancel leaked data")
				}
			} else if uploads.Load() != 1 || len(*got) == 0 || !strings.Contains((*got)[0].title, recoveredSendTitle) {
				t.Fatal(uploads.Load(), *got)
			}
			if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 || q.chooseRoute(key, explicitStorage) == nil {
				t.Fatal("consent reused")
			}
		})
	}
}

func TestDev18SendProgressAndInFlightIsolation(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	w := &sendSelection{promptDone: make(chan struct{}), auth: q.store.Network(), peer: "phone"}
	stop := w.watchStart(config.Local)
	task := transfer.Begin(t.Name(), 0, 2, "first", "phone", 10, true)
	defer task.Finish(true)
	task.NotifyUpload(w.uploadStarted)
	task.Route(protocol.ModeLAN)
	select {
	case <-w.promptDone:
		t.Fatal("route selection reported as payload")
	default:
	}
	task.Add(1)
	stop()
	select {
	case <-w.promptDone:
	default:
		t.Fatal("first progress did not close dialog")
	}
	active, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	q.active = map[*sendSelection]context.CancelCauseFunc{w: cancel}
	q.status = func() relay.Status { return relay.Status{} }
	awaitOutcome(t, beginSend(t, q, nil, time.Minute), errSendServer)
	if active.Err() != nil || task.State() != transfer.Running || task.View().Bytes != 1 || q.waiting() != nil {
		t.Fatal("unrelated first failure interrupted a live batch")
	}
}

func TestDev18SendFirstDeadlineAndDefaultLAN(t *testing.T) {
	for _, reachable := range []bool{false, true} {
		t.Run(fmt.Sprint(reachable), func(t *testing.T) {
			f := newSendFixture(t, false)
			q := f.queue()
			c, err := f.store.Update(func(c *config.Config) {
				c.DefaultTargetID = "phone"
				c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay}
			})
			if err != nil {
				t.Fatal(err)
			}
			var uploads atomic.Int32
			lan := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
				case "/api/v1/lan/control":
				case "/api/v1/lan/push":
					io.Copy(io.Discard, r.Body)
					uploads.Add(1)
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer lan.Close()
			probes, picks := 0, 0
			q.discover = func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
				probes++
				end, ok := ctx.Deadline()
				if !ok || time.Until(end) > time.Second {
					t.Fatal("unbounded LAN verification")
				}
				if !reachable {
					<-ctx.Done()
					return nil
				}
				return []protocol.DeviceInfo{{DeviceID: "phone", LANAddrs: []string{lan.Listener.Addr().String()}, LANCertFP: fmt.Sprintf("%x", sha256.Sum256(lan.Certificate().Raw))}}
			}
			q.pick = func(string, []pickerRow, bool) (string, bool) { picks++; return "", false }
			q.prompt = func(*windowsSends, *sendSelection) error { t.Fatal("unexpected channel prompt"); return nil }
			_, err = q.send(t.Context(), c, "", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Time{})
			if probes != 1 || f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
				t.Fatal("repeated probe or public request")
			}
			if reachable {
				if err != nil || picks != 0 || uploads.Load() != 1 {
					t.Fatal(err, picks, uploads.Load())
				}
			} else if !errors.Is(err, context.Canceled) || picks != 1 || uploads.Load() != 0 {
				t.Fatal(err, picks, uploads.Load())
			}
		})
	}
}

func TestDev18SendConcurrentChoices(t *testing.T) {
	for _, online := range []bool{false, true} {
		f := newSendFixture(t, online)
		q := f.queue()
		done := beginSend(t, q, nil, sendWait)
		key := offerForTest(t, q, "")
		q.mu.Lock()
		unbounded := q.pending.deadline.IsZero() && q.pending.expires.IsZero()
		q.mu.Unlock()
		if !unbounded {
			t.Fatal("live offer inherited legacy 15 second or draft timer")
		}
		confirm := explicitStorage
		if online {
			confirm = explicitWAN
		}
		start, winners := make(chan struct{}), make(chan int, 3)
		for _, route := range []int{0, confirm, confirm} {
			go func() {
				<-start
				if q.chooseRoute(key, route) == nil {
					winners <- route
				} else {
					winners <- -1
				}
			}()
		}
		close(start)
		winner := -1
		for range 3 {
			if r := <-winners; r != -1 {
				if winner != -1 {
					t.Fatal("multiple choices accepted")
				}
				winner = r
			}
		}
		want := int32(1)
		if winner == 0 {
			awaitOutcome(t, done, context.Canceled)
			want = 0
		} else if winner == confirm {
			awaitOutcome(t, done, nil)
		} else {
			t.Fatal("no decision accepted")
		}
		if f.auth.Load() != want || f.pushes.Load() != want || q.waiting() != nil {
			t.Fatal("unexpected upload count")
		}
	}
}
