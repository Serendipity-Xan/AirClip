package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func dev18PullStore(t *testing.T) *config.Store {
	t.Helper()
	s, err := config.NewStore(filepath.Join(t.TempDir(), "synthetic.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDev18FrozenPickerPresence(t *testing.T) {
	store := dev18PullStore(t)
	cfg, err := store.Update(func(c *config.Config) { c.DefaultTargetID = "A"; c.SetPullSource("B", "") })
	if err != nil {
		t.Fatal(err)
	}
	guard := &pickerGuard{store: store, auth: cfg}
	live := map[string]pickerPresence{"B": {online: true}}
	rows := []pickerRow{{ID: "A", Number: 6, Label: "同名", guard: guard, presence: func() map[string]pickerPresence { return live }}, {ID: "B", Number: 1, Label: "同名", guard: guard}}
	p := newPickerSnapshot(rows, true)
	p.syncRows()
	if !p.defaultOffline(cfg) || !strings.Contains(pickerHint(true, false), "默认设备已离线") {
		t.Fatal("missing default warning")
	}
	if id, remember := p.result(p.shortcut(0x66, 0, true, false), false); id != "A" || remember {
		t.Fatal("offline row not selectable")
	}
	live = map[string]pickerPresence{"A": {online: true, pin: "pin"}, "C": {online: true}}
	p.syncRows()
	if p.defaultOffline(cfg) || len(p.rows) != 2 || p.rows[1].Online || p.shortcut('1', 0, true, false) != 1 || p.shortcut('6', 1<<30, true, false) != -1 {
		t.Fatal("selection changed after presence update")
	}
	live["A"] = pickerPresence{online: true, pin: "other"}
	p.syncRows()
	if p.shortcut('6', 0, true, false) != -1 {
		t.Fatal("accepted replacement identity")
	}
	if _, err = store.Update(func(c *config.Config) { c.RemoveWindowsPeer("B") }); err != nil {
		t.Fatal(err)
	}
	p.syncRows()
	if id, remember := p.result(1, true); id != "" || remember || !strings.Contains(p.line(1), "已失效") {
		t.Fatal("removed row remained selectable")
	}
	for _, tc := range []struct{ title, label string }{{"选择拉取来源", "本次选择设置为默认拉取来源"}, {"选择接收设备", "本次选择设置为默认设备"}} {
		if !strings.Contains(string(utf16.Decode(pickerTemplate(tc.title, 2, true))), tc.label) {
			t.Fatal(tc.title)
		}
	}
}

func dev18PullStatus(t *testing.T, p *desktopPhonePull) phonePullStatus {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		if s := p.status(); s.Choice != nil || s.Message != "" {
			return s
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no terminal pull state")
	return phonePullStatus{}
}

func TestDev18OfflinePullReselection(t *testing.T) {
	for _, mode := range []string{"temporary", "remember", "explicit", "cancel", "none", "unsupported", "changed"} {
		t.Run(mode, func(t *testing.T) {
			store := dev18PullStore(t)
			c, err := store.Update(func(c *config.Config) { c.ServerURL = ""; c.DefaultTargetID = "send"; c.SetPullSource("A", "") })
			if err != nil {
				t.Fatal(err)
			}
			w := &phoneTestWriter{}
			d := &desktop{}
			d.phone.writer = w
			var online atomic.Bool
			peers := func() []protocol.DeviceInfo {
				return []protocol.DeviceInfo{{DeviceID: "A", Name: "同名", Platform: "android", LANFound: online.Load()}, {DeviceID: "B", Name: "同名", Platform: "windows", LANFound: mode != "none"}}
			}
			var choices, probes atomic.Int32
			d.phone.discover = func(ctx context.Context, _ config.Config) []protocol.DeviceInfo {
				probes.Add(1)
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > time.Second {
					t.Error("missing shared one-second budget")
				}
				return nil
			}
			d.phone.pick = func(_ string, rows []pickerRow, allow bool) (string, bool) {
				choices.Add(1)
				if !allow || len(rows) != 2 || rows[0].Online || !rows[1].Online || !rows[0].source {
					t.Error("bad picker rows")
				}
				online.Store(true) // recovery never commits A
				if mode == "cancel" {
					return "", false
				}
				if mode == "changed" {
					if _, err := store.Update(func(c *config.Config) { c.RemoveWindowsPeer("B") }); err != nil {
						t.Error(err)
					}
				}
				return "B", mode == "remember"
			}
			notified := make(chan struct{}, 1)
			d.phone.noOnline = func() { notified <- struct{}{} }
			d.handle = desktopHandler(t.Context(), d, store, t.TempDir(), "", &journal{}, peers, nil, nil, nil, nil, nil, func() bool { return false }, nil, nil)
			q := command{Action: "pullPhone", ID: "A", State: "default", Version: int64(c.GroupGeneration)}
			if mode == "explicit" {
				q.State = "device"
			}
			if mode == "unsupported" {
				d.phone.markUnsupported(c, peers()[0])
			}
			_, err = d.handle(q)
			if mode == "unsupported" {
				if err == nil || probes.Load() != 0 {
					t.Fatal("bypassed unsupported capability")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			st := dev18PullStatus(t, &d.phone)
			if probes.Load() != 1 || w.writes != 0 || store.Get().DefaultTargetID != "send" {
				t.Fatal("retried automatically or modified send default")
			}
			if mode == "explicit" || mode == "none" {
				if choices.Load() != 0 || st.Choice != nil || st.Silent != (mode == "none") {
					t.Fatal("unwanted picker or offline notice", st)
				}
				if mode == "none" {
					select {
					case <-notified:
					case <-time.After(time.Second):
						t.Fatal("missing offline notice")
					}
				}
			} else if mode == "cancel" || mode == "changed" {
				if st.Choice != nil || choices.Load() != 1 {
					t.Fatal("accepted stale choice")
				}
			} else {
				if st.Choice == nil || st.Choice.ID != "B" || choices.Load() != 1 {
					t.Fatal("wrong choice", st)
				}
				if _, err = d.handle(command{Action: "pullPhone", State: "chosen", ID: "A"}); !errors.Is(err, errSendChanged) {
					t.Fatal("choice reused for another peer", err)
				}
			}
			want := "A"
			if mode == "remember" {
				want = "B"
			}
			if got := store.Get().DefaultPullID; got != want {
				t.Fatal("default", got)
			}
		})
	}
}

func TestDev18PickerToLiveClipboard(t *testing.T) {
	const a, b = "and-a-123456", "and-b-123456"
	var reads atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			_, _ = w.Write([]byte(`{"ok":true,"device_id":"and-b-123456"}`))
		case "/api/v1/lan/clipboard":
			reads.Add(1)
			if r.Header.Get(protocol.HeaderToID) != b {
				t.Error("wrong target")
			}
			w.Header().Set(protocol.HeaderFromID, b)
			w.Header().Set(protocol.HeaderKind, "text")
			w.Header().Set(protocol.HeaderMime, "text/plain")
			_, _ = w.Write([]byte("synthetic live text"))
		default:
			t.Error("unexpected endpoint")
		}
	}))
	defer srv.Close()
	store := dev18PullStore(t)
	cfg, err := store.Update(func(c *config.Config) { c.ServerURL = ""; c.SetPullSource(a, "") })
	if err != nil {
		t.Fatal(err)
	}
	peers := func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{
			{DeviceID: a, Name: "同名", Platform: "android"},
			{DeviceID: b, Name: "同名", Platform: "android", LANFound: true, LANAddrs: []string{strings.TrimPrefix(srv.URL, "https://")}, LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw)},
		}
	}
	writer := &phoneTestWriter{}
	d := &desktop{}
	d.phone.writer, d.phone.guard = writer, clipboard.NewEchoGuard(0)
	d.phone.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) { return rows[1].ID, false }
	d.handle = desktopHandler(t.Context(), d, store, t.TempDir(), "", &journal{}, peers, nil, nil, nil, nil, nil, func() bool { return false }, nil, nil)
	for _, change := range []bool{true, false} {
		ticket, err := d.handle(command{Action: "pullPhone", State: "default", ID: a, Version: int64(cfg.GroupGeneration)})
		if err != nil {
			t.Fatal(err)
		}
		st := dev18PullStatus(t, &d.phone)
		if st.ID != ticket || st.Choice == nil || st.Choice.ID != b || reads.Load() != 0 {
			t.Fatal("read before selection", st)
		}
		q := command{Action: "pullPhone", State: "chosen", ID: b, Version: int64(cfg.GroupGeneration), ListVersion: uint64(st.ID)}
		if change {
			writer.revision++
			if _, err = d.handle(q); !errors.Is(err, clipboard.ErrClipboardChanged) {
				t.Fatal("accepted stale clipboard", err)
			}
			d.phone.stop(st.ID)
			continue
		}
		if _, err = d.handle(q); err != nil {
			t.Fatal(err)
		}
		st = dev18PullStatus(t, &d.phone)
		if writer.text != "synthetic live text" || writer.writes != 1 || reads.Load() != 1 || store.Get().DefaultPullID != a {
			t.Fatal("wrong publication or default", st)
		}
		if _, err = d.handle(q); !errors.Is(err, errSendChanged) {
			t.Fatal("replayed native choice", err)
		}
	}
}

func TestDev18HomeNativeSendEntry(t *testing.T) {
	store := dev18PullStore(t)
	c, err := store.Update(func(c *config.Config) { c.DefaultTargetID = "A" })
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := filepath.Join(root, "fixture.txt")
	if err = os.WriteFile(file, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	ids := make(chan string, 2)
	push := func(cfg config.Config, id string) {
		if cfg.DefaultTargetID != "A" {
			t.Error("lost default snapshot")
		}
		ids <- id
	}
	send := func(cfg config.Config, id string, _ []string) { push(cfg, id) }
	handle := desktopHandler(t.Context(), &desktop{}, store, root, "", &journal{}, nil, nil, send, push, nil, nil, nil, nil, nil)
	for _, op := range []string{"push", "drop"} {
		q := command{Action: op, ID: "A", Version: int64(c.GroupGeneration), Value: c.ServerURL, Files: []string{file}}
		if _, err := handle(q); err != nil {
			t.Fatal(err)
		}
		select {
		case id := <-ids:
			if id != "" {
				t.Fatal("home bypassed native default decision")
			}
		case <-time.After(time.Second):
			t.Fatal("no send callback")
		}
		q.ID = "B"
		if _, err := handle(q); !errors.Is(err, errSendChanged) {
			t.Fatal("accepted stale target")
		}
	}
}
