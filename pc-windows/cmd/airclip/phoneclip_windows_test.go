package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

type phoneTestWriter struct {
	revision uint32
	text     string
	image    []byte
	writes   int
	err      error
}

func (w *phoneTestWriter) Sequence() uint32 { return w.revision }

func (w *phoneTestWriter) WriteTextIfCurrent(v string, revision uint32) error {
	if revision != w.revision {
		return clipboard.ErrClipboardChanged
	}
	return w.WriteText(v)
}
func (w *phoneTestWriter) WriteImageIfCurrent(v []byte, revision uint32) error {
	if revision != w.revision {
		return clipboard.ErrClipboardChanged
	}
	return w.WriteImageDIB(v)
}
func (w *phoneTestWriter) WriteText(v string) error {
	w.text = v
	w.writes++
	return w.err
}
func (w *phoneTestWriter) WriteImageDIB(v []byte) error {
	w.image = bytes.Clone(v)
	w.writes++
	return w.err
}

func phoneTestHost(t *testing.T, serve http.HandlerFunc) (*desktop, *config.Store, *phoneTestWriter, func() []protocol.DeviceInfo) {
	t.Helper()
	srv := httptest.NewServer(serve)
	t.Cleanup(srv.Close)
	root := t.TempDir()
	store, err := config.NewStore(filepath.Join(root, "test.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(func(c *config.Config) {
		c.ServerURL, c.DeviceID, c.DefaultTargetID = srv.URL, "win-test", "and-default"
		c.HiddenDeviceIDs = []string{"and-hidden"}
		c.SendLANOnly = false
	})
	if err != nil {
		t.Fatal(err)
	}
	peers := func() []protocol.DeviceInfo {
		return []protocol.DeviceInfo{
			{DeviceID: "and-default", Name: "Same", Platform: "android", Online: true},
			{DeviceID: "and-test", Name: "Same", Platform: "android", Online: true},
			{DeviceID: "and-hidden", Platform: "android", Online: true},
			{DeviceID: "win-test", Platform: "android", Online: true},
			{DeviceID: "and-pc", Platform: "windows", Online: true},
		}
	}
	w := &phoneTestWriter{}
	d := &desktop{}
	d.phone.writer, d.phone.guard = w, clipboard.NewEchoGuard(0)
	d.handle = desktopHandler(t.Context(), d, store, root, root, &journal{}, peers, nil, nil, nil, nil, nil, func() bool { return true }, nil, nil)
	t.Cleanup(func() { d.phone.stop(0) })
	return d, store, w, peers
}

func TestDesktopPhonePullNoImplicitRelay(t *testing.T) {
	var calls atomic.Int32
	d, store, w, _ := phoneTestHost(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	if _, err := d.handle(command{Action: "pullPhone", ID: "and-test", Value: store.Network().ServerURL}); err != nil {
		t.Fatal(err)
	}
	waitDesktopPhone(t, d)
	if calls.Load() != 0 || w.writes != 0 {
		t.Fatal("unapproved relay pull")
	}
}

func TestDesktopPhonePullExplicitOnly(t *testing.T) {
	var calls atomic.Int32
	d, store, w, _ := phoneTestHost(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	for _, id := range []string{"", "and-missing", "and-hidden", "win-test", "and-pc", " and-test"} {
		if _, err := d.handle(command{Action: "pullPhone", ID: id, Value: store.Network().ServerURL}); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	q := command{Action: "pullPhone", ID: "and-test", Value: store.Network().ServerURL}
	if _, err := store.Update(func(c *config.Config) { c.Token = config.GenerateToken() }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(q); err == nil {
		t.Error("accepted selection from previous group")
	}
	if calls.Load() != 0 || w.writes != 0 {
		t.Fatal("unexpected request or write")
	}
}

func TestDesktopPhonePullLateResult(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	d, store, w, peers := phoneTestHost(t, func(rw http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			<-release
			return
		}
		rw.Header().Set(protocol.HeaderFromID, "and-test")
		rw.Header().Set(protocol.HeaderKind, "text")
		rw.Header().Set(protocol.HeaderMime, "text/plain")
		rw.Write([]byte("old"))
	})
	defer close(release)
	auth := store.Network()
	phone := peers()[1]
	result, err := phoneclip.Pull(t.Context(), store.Network, auth, phone)
	if err != nil || !result.Valid(auth) {
		t.Fatal(err)
	}
	q := command{Action: "pullPhone", ID: phone.DeviceID, Value: auth.ServerURL, Flag: true}
	start := func() int64 {
		t.Helper()
		id, err := d.handle(q)
		if err != nil {
			t.Fatal(err)
		}
		return id.(int64)
	}
	old := start()
	if _, err := d.handle(q); err == nil {
		t.Fatal("accepted duplicate request")
	}
	if _, err := d.handle(command{Action: "cancelPhone", Version: old}); err != nil {
		t.Fatal(err)
	}
	next := start()
	d.phone.stop(old)
	d.phone.complete(t.Context(), old, store, peers, phone, result, nil)
	if st := d.phone.status(); st.ID != next || st.Message != "" {
		t.Fatal("old completion displaced current pull")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d.phone.complete(ctx, next, store, peers, phone, result, nil)
	missing := start()
	d.phone.complete(t.Context(), missing, store, func() []protocol.DeviceInfo { return nil }, phone, result, nil)
	closed := start()
	d.phone.stop(0)
	d.phone.complete(t.Context(), closed, store, peers, phone, result, nil)
	newCopy := start()
	w.revision++
	d.phone.complete(t.Context(), newCopy, store, peers, phone, result, nil)
	if !strings.Contains(d.phone.status().Message, "未覆盖") || w.writes != 0 {
		t.Fatal("overwrote a more recent local copy")
	}
	changed := start()
	for _, token := range []string{config.GenerateToken(), auth.Token} {
		if _, err = store.Update(func(c *config.Config) { c.Token = token }); err != nil {
			t.Fatal(err)
		}
	}
	d.phone.complete(t.Context(), changed, store, peers, phone, result, nil)
	if w.writes != 0 {
		t.Fatal("published stale response")
	}
}

func TestDesktopPhonePullRevokedThenRestored(t *testing.T) {
	for _, change := range []string{"hide", "server", "route", "unrelated"} {
		t.Run(change, func(t *testing.T) {
			started, resume := make(chan struct{}), make(chan struct{})
			d, store, w, _ := phoneTestHost(t, func(rw http.ResponseWriter, r *http.Request) {
				close(started)
				<-resume
				rw.Header().Set(protocol.HeaderFromID, "and-test")
				rw.Header().Set(protocol.HeaderKind, "text")
				rw.Header().Set(protocol.HeaderMime, "text/plain")
				_, _ = rw.Write([]byte("delayed"))
			})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			before := store.Network()
			if _, err := d.handle(command{Action: "pullPhone", ID: "and-test", Value: before.ServerURL, Flag: true}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("pull never started")
			}
			if _, err := store.Update(func(c *config.Config) {
				switch change {
				case "hide":
					c.HiddenDeviceIDs = append(c.HiddenDeviceIDs, "and-test")
				case "server":
					c.Disconnect = true
				case "route":
					c.Routes = map[string]config.Route{"and-test": {Mask: config.Local}}
				case "unrelated":
					c.HiddenDeviceIDs = append(c.HiddenDeviceIDs, "and-default")
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(func(c *config.Config) { *c = before }); err != nil {
				t.Fatal(err)
			}
			release()
			st := waitDesktopPhone(t, d)
			if change == "unrelated" {
				if w.writes != 1 || w.text != "delayed" {
					t.Fatal("unrelated peer interrupted pull", st)
				}
			} else if w.writes != 0 {
				t.Fatal("restoring settings revived a revoked pull", st)
			}
		})
	}
}

func TestDesktopPhonePullDisconnectedLAN(t *testing.T) {
	var direct, relay atomic.Int32
	d, store, w, _ := phoneTestHost(t, func(http.ResponseWriter, *http.Request) { relay.Add(1) })
	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/lan/ping" {
			json.NewEncoder(rw).Encode(map[string]any{"ok": true, "device_id": "and-test"})
			return
		}
		direct.Add(1)
		if r.URL.Path != "/api/v1/lan/clipboard" || r.Header.Get(protocol.HeaderToID) != "and-test" {
			t.Error("wrong phone endpoint")
		}
		rw.Header().Set(protocol.HeaderFromID, "and-test")
		rw.Header().Set(protocol.HeaderKind, "text")
		rw.Header().Set(protocol.HeaderMime, "text/plain")
		rw.Write([]byte("local"))
	}))
	defer srv.Close()
	// Route pins belong to the new group and are installed after switching.
	if _, err := store.Update(func(c *config.Config) {
		c.Disconnect = true
		c.Token = config.GenerateToken()
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Update(func(c *config.Config) {
		c.Routes = map[string]config.Route{"and-test": {
			Address: strings.TrimPrefix(srv.URL, "https://"), Fingerprint: lan.CertFingerprintDER(srv.Certificate().Raw),
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.handle(command{Action: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	group := snapshot.(objectMap)["phoneGroup"].(uint64)
	if group != cfg.GroupGeneration || group == 0 {
		t.Fatal("missing selection generation")
	}
	id, err := d.handle(command{Action: "pullPhone", ID: "and-test", Version: int64(group)})
	if err != nil {
		t.Fatal(err)
	}
	st := waitDesktopPhone(t, d)
	if st.ID != id || direct.Load() != 1 || relay.Load() != 0 || w.writes != 1 || w.text != "local" {
		t.Fatal("LAN pull failed", st)
	}
}

func waitDesktopPhone(t *testing.T, d *desktop) phonePullStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, err := d.handle(command{Action: "snapshot"})
		if err != nil {
			t.Fatal(err)
		}
		st := snapshot.(objectMap)["phonePull"].(phonePullStatus)
		if st.Message != "" {
			return st
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("pull timeout")
	return phonePullStatus{}
}

func TestDesktopPhonePullWrites(t *testing.T) {
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"text", "image", "busy"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			d, store, w, _ := phoneTestHost(t, func(rw http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req map[string]string
				if r.URL.Path != "/api/v1/clipboard/pull" || json.NewDecoder(r.Body).Decode(&req) != nil || req["to_device_id"] != "and-test" || req["from_device_id"] != "win-test" {
					t.Error("wrong target")
				}
				rw.Header().Set(protocol.HeaderFromID, "and-test")
				if kind == "image" {
					rw.Header().Set(protocol.HeaderKind, "image")
					rw.Header().Set(protocol.HeaderMime, "image/png")
					rw.Write(img.Bytes())
					return
				}
				rw.Header().Set(protocol.HeaderKind, "text")
				rw.Header().Set(protocol.HeaderMime, "text/plain; charset=utf-8")
				rw.Write([]byte("合成文本\n "))
			})
			if kind == "busy" {
				w.err = errors.New("private error")
			}
			id, err := d.handle(command{Action: "pullPhone", ID: "and-test", Value: store.Network().ServerURL, Flag: true})
			if err != nil {
				t.Fatal(err)
			}
			st := waitDesktopPhone(t, d)
			if st.ID != id || w.writes != 1 || calls.Load() != 1 || strings.Contains(st.Message, "合成文本") || strings.Contains(st.Message, "private") {
				t.Fatal("wrong completion", st)
			}
			switch kind {
			case "image":
				if !bytes.Equal(w.image, img.Bytes()) || !d.phone.guard.IsSuppressed(clipboard.HashImageBytes(w.image)) {
					t.Error("missing image or echo guard")
				}
			case "text":
				if w.text != "合成文本\n " || !d.phone.guard.IsSuppressed(clipboard.HashText(w.text)) {
					t.Error("missing text or echo guard")
				}
			case "busy":
				if !strings.Contains(st.Message, "失败") {
					t.Error("reported success on failed write")
				}
			}
		})
	}
}
