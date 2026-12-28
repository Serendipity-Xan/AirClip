package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

func phoneFixture(t *testing.T, server string) (*engine, events, command) {
	t.Helper()
	a, ch := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) {
		c.ServerURL, c.SendLANOnly, c.Disconnect = server, false, false
		c.DefaultTargetID, c.DisableClipboardWrite = "and-default", true
	}); err != nil {
		t.Fatal(err)
	}
	a.netState.ctx, a.netState.session, a.netState.connected = t.Context(), 7, server != ""
	a.netState.devices = map[string]protocol.DeviceInfo{
		"and-chosen":  {DeviceID: "and-chosen", Name: "同名", Platform: "android", Online: true},
		"and-default": {DeviceID: "and-default", Name: "同名", Platform: "android", Online: true},
		"and-pc":      {DeviceID: "and-pc", Platform: "windows", Online: true},
		"and-away":    {DeviceID: "and-away", Platform: "android"},
	}
	a.publishDevices(a.store.Get())
	ch.next(t, "devices")
	return a, ch, command{Op: "pullPhone", ID: "first", Target: "and-chosen", PullKey: a.pullChoices["and-chosen"].key, Session: 7}
}

func phoneText(w http.ResponseWriter, text string) {
	w.Header().Set(protocol.HeaderFromID, "and-chosen")
	w.Header().Set(protocol.HeaderKind, "text")
	w.Header().Set(protocol.HeaderMime, "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

func TestMacPhoneExplicitRelay(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/api/v1/clipboard/pull" || json.NewDecoder(r.Body).Decode(&body) != nil || body["to_device_id"] != "and-chosen" {
			t.Error("wrong phone or protocol")
		}
		phoneText(w, "合成内容\n ")
	}))
	defer srv.Close()
	a, ch, req := phoneFixture(t, srv.URL)
	for _, target := range []string{"", "and-away", "and-pc", "and-missing", a.store.Get().DeviceID} {
		bad := req
		bad.Target = target
		a.pullPhone(bad)
		if got := ch.next(t, "phoneClipboard"); got["body"] != nil || got["kind"] != "error" {
			t.Fatal("accepted invalid target")
		}
	}
	a.pullPhone(req)
	got := ch.next(t, "phoneClipboard")
	a.workers.Wait()
	if calls.Load() != 1 || got["kind"] != "text" || got["body"] != base64.StdEncoding.EncodeToString([]byte("合成内容\n ")) || got["id"] != req.ID || got["target"] != req.Target || got["session"] != float64(7) || got["groupEpoch"] != float64(0) || len(ch) != 0 {
		t.Fatal("expected one private correlated response")
	}
}

func TestMacPhoneManualIdentity(t *testing.T) {
	a, _, req := phoneFixture(t, "http://127.0.0.1:1")
	c := a.store.Network()
	id := req.Target
	c.Routes = map[string]config.Route{id: {Address: "127.0.0.1:1", Fingerprint: "pin", Mask: config.Local}}
	a.discovered = map[string]protocol.DeviceInfo{id: manualPeer(id, c.Routes[id])}
	source := a.pullSourceLocked(c, id)
	if !source.available || source.phone.Platform != "android" || !source.phone.LANOnly || source.phone.LANCertFP != "pin" {
		t.Fatal("lost the verified manual endpoint or live platform")
	}
	delete(a.netState.devices, id)
	if a.pullSourceLocked(c, id).available {
		t.Fatal("inferred platform from a device ID prefix")
	}
}

func TestMacPhonePinnedLANImage(t *testing.T) {
	var payload bytes.Buffer
	var changePin atomic.Bool
	a, ch, req := phoneFixture(t, "")
	if err := png.Encode(&payload, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/lan/ping" {
			_, _ = w.Write([]byte(`{"ok":true,"device_id":"and-chosen"}`))
			return
		}
		if r.URL.Path != "/api/v1/lan/clipboard" || r.Header.Get(protocol.HeaderToID) != "and-chosen" {
			t.Error("unexpected LAN request")
		}
		if changePin.Load() {
			a.peerMu.Lock()
			peer := a.discovered[req.Target]
			peer.LANCertFP = strings.Repeat("b", 64)
			a.discovered[req.Target] = peer
			a.peerMu.Unlock()
		}
		w.Header().Set(protocol.HeaderFromID, "and-chosen")
		w.Header().Set(protocol.HeaderKind, "image")
		w.Header().Set(protocol.HeaderMime, "image/png")
		_, _ = w.Write(payload.Bytes())
	}))
	defer srv.Close()
	a.netState.devices = nil
	a.updatePeers([]protocol.DeviceInfo{{DeviceID: req.Target, Platform: "android", LANCertFP: lan.CertFingerprintDER(srv.Certificate().Raw), LANAddrs: []string{strings.TrimPrefix(srv.URL, "https://")}}})
	rows := ch.next(t, "devices")["devices"].([]any)
	req.PullKey = rows[0].(map[string]any)["pullKey"].(string)
	if rows[0].(map[string]any)["canPull"] != true {
		t.Fatal("missing LAN pull permission")
	}
	a.pullPhone(req)
	got := ch.next(t, "phoneClipboard")
	if got["kind"] != "image" || got["body"] != base64.StdEncoding.EncodeToString(payload.Bytes()) || got["paths"] != nil {
		t.Fatal("expected in-memory PNG")
	}
	changePin.Store(true)
	next := req
	next.ID = "changed-pin"
	a.pullPhone(next)
	if got := ch.next(t, "phoneClipboard"); got["kind"] != "error" || got["body"] != nil {
		t.Fatal("published after LAN identity changed")
	}
}

func TestMacPhoneLateResult(t *testing.T) {
	for _, change := range []string{"new", "cancel", "session", "epoch", "hide", "route", "pin", "conflict", "clear", "group"} {
		t.Run(change, func(t *testing.T) {
			started, resume := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					close(started)
					<-resume
					phoneText(w, "old")
					return
				}
				phoneText(w, "new")
			}))
			defer srv.Close()
			a, ch, req := phoneFixture(t, srv.URL)
			peer := a.netState.devices[req.Target]
			peer.LANCertFP = "before"
			a.netState.devices[req.Target] = peer
			a.publishDevices(a.store.Get())
			ch.next(t, "devices")
			setPull(t, a, ch, req.Target, "")
			req.PullKey, req.UseDefault = a.pullChoices[req.Target].key, true
			a.pullPhone(req)
			select {
			case <-started:
			case <-time.After(4 * time.Second):
				close(resume)
				t.Fatal("request never started")
			}
			switch change {
			case "cancel":
				a.cancelPhone(req.ID)
			case "new":
				req.ID = "second"
				a.pullPhone(req)
				a.cancelPhone("first")
			case "pin", "conflict":
				// Change presence directly, without first refreshing the UI key.
				a.peerMu.Lock()
				peer.LANCertFP = "after"
				if change == "pin" {
					a.netState.devices[req.Target] = peer
				} else {
					a.discovered = map[string]protocol.DeviceInfo{req.Target: peer}
				}
				a.peerMu.Unlock()
			case "session", "epoch":
				a.peerMu.Lock()
				if change == "session" {
					a.netState.session++
				} else {
					a.groupEpoch++
				}
				a.peerMu.Unlock()
			default:
				if _, err := a.store.Update(func(c *config.Config) {
					switch change {
					case "hide":
						c.HiddenDeviceIDs = []string{req.Target}
					case "group":
						c.Token = config.GenerateToken()
					case "clear":
						c.SetPullSource("", "")
					default:
						c.Routes = map[string]config.Route{req.Target: {Mask: config.Direct}}
					}
				}); err != nil {
					t.Error(err)
				}
			}
			close(resume)
			a.workers.Wait()
			if change == "new" {
				if e := ch.next(t, "phoneClipboard"); e["id"] != "second" || e["body"] != base64.StdEncoding.EncodeToString([]byte("new")) {
					t.Fatal("superseded request won")
				}
			}
			for len(ch) > 0 {
				if e := <-ch; e["body"] != nil || e["kind"] != "error" || change == "new" || change == "cancel" {
					t.Fatal("late result escaped")
				}
			}
		})
	}
}
