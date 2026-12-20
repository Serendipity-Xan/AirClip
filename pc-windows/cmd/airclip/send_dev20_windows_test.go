package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	"airclip/pc-windows/internal/transfer"
)

func TestDev20SendDirectOffline(t *testing.T) {
	for _, started := range []bool{false, true} {
		f := newSendFixture(t, true)
		q, got := testNotices(t, f)
		a := q.notices.begin(q.store.Network(), "phone", clipboard.Content{Kind: clipboard.ContentText}, "", false)
		a.waitForUpload = true
		task := transfer.BeginForPeer(randomNoticeKey(), 0, 1, "sample", "phone", 6, true, "phone", "local")
		a.attach(task)
		err := p2p.ErrTargetOffline
		want := "待确认 0 · 未发送 1"
		if started {
			err = errors.Join(p2p.ErrTransfer, err)
			want = "待确认 1 · 未发送 0"
		}
		task.Fail("sample", nil)
		a.finish(err)
		drainNotices(q.notices)
		if len(*got) != 1 || !strings.Contains((*got)[0].body, want) || strings.Contains((*got)[0].title, "设备已离线") == started {
			t.Fatal(*got)
		}
	}
}

func TestDev20SendMixedReceipts(t *testing.T) {
	f := newSendFixture(t, true)
	q, got := testNotices(t, f)
	var grants, payloads [10]atomic.Int32
	var batch atomic.Pointer[string]
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/routes":
			io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
			return
		case "/api/v1/devices":
			io.WriteString(w, `{"ok":true,"devices":[{"device_id":"phone","online":true}]}`)
			return
		case "/api/v1/relay/control":
			return
		case "/api/v2/relay/init":
			io.WriteString(w, `{"ok":true,"mode":"legacy"}`)
			return
		}
		i, err := strconv.Atoi(r.Header.Get(protocol.HeaderBatchIndex))
		id := r.Header.Get(protocol.HeaderBatchID)
		batch.CompareAndSwap(nil, &id)
		if err != nil || i < 0 || i >= 10 || id == "" || *batch.Load() != id || r.Header.Get(protocol.HeaderToID) != "phone" || r.Header.Get(protocol.HeaderBatchTotal) != "10" {
			t.Error("wrong transfer scope")
			w.WriteHeader(400)
			return
		}
		permit := fmt.Sprintf("%064x", i+1)
		switch r.URL.Path {
		case "/api/v1/relay/authorize":
			grants[i].Add(1)
			if r.ContentLength != 0 || r.Header.Get("X-AirClip-Storage") != "online" {
				t.Error("invalid online authorization")
			}
			if i >= 7 {
				w.WriteHeader(403)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"online_only":true,"permit":"%s"}`, permit)
		case "/api/v1/relay/push":
			payloads[i].Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "sample" || r.Header.Get("X-AirClip-Permit") != permit {
				t.Error("wrong payload or reused grant")
			}
			if i == 6 {
				io.WriteString(w, `{`)
				return
			}
			io.WriteString(w, `{"ok":true,"mode":"stream","bytes":6,"delivered":true}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer s.Close()
	c, err := q.store.Update(func(c *config.Config) { c.ServerURL = s.URL })
	if err != nil {
		t.Fatal(err)
	}
	q.prompt = func(q *windowsSends, w *sendSelection) error {
		return q.chooseRoute(q.waiting().ID, explicitWAN)
	}
	var files []string
	for range 10 {
		files = append(files, sampleSelection(t)...)
	}
	_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Time{})
	drainNotices(q.notices)
	if !errors.Is(err, sender.ErrDeliveryUnconfirmed) || len(*got) == 0 || !strings.Contains((*got)[len(*got)-1].body, "已送达 6 · 待确认 1 · 未发送 3") {
		t.Fatal(err, *got)
	}
	for i := range grants {
		want := int32(1)
		if i >= 7 {
			want = 0
		}
		if grants[i].Load() != 1 || payloads[i].Load() != want {
			t.Fatal(i, grants[i].Load(), payloads[i].Load())
		}
	}
}

func TestDev20SendTransition(t *testing.T) {
	for _, action := range []string{"during quota", "after permit", "after click LAN", "during quota LAN", "after permit LAN", "no late LAN", "late denied", "stale click"} {
		t.Run(action, func(t *testing.T) {
			f := newSendFixture(t, action == "after permit")
			q, got := testNotices(t, f)
			var checks, permits, uploads, lanUploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/routes":
					io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
				case "/api/v1/devices":
					fmt.Fprintf(w, `{"ok":true,"devices":[{"device_id":"phone","online":%t}]}`, f.online.Load())
				case "/api/v1/server/config":
					if checks.Add(1) == 2 && action == "during quota" {
						f.online.Store(true)
					}
					io.WriteString(w, `{"ok":true,"max_offline_total_bytes":10,"max_offline_file_bytes":10,"offline_ttl_seconds":86400}`)
				case "/api/v1/relay/authorize":
					permits.Add(1)
					if action == "after permit LAN" || action == "no late LAN" || action == "late denied" {
						if r.Header.Get("X-AirClip-Storage") != "allow" || r.ContentLength != 0 {
							t.Error("invalid storage scope")
						}
						if action == "late denied" {
							w.WriteHeader(403)
							return
						}
						fmt.Fprintf(w, `{"ok":true,"permit":"%064x"}`, 1)
						return
					}
					if r.Header.Get("X-AirClip-Storage") != "online" || r.Header.Get(protocol.HeaderToID) != "phone" {
						t.Error("unexpected grant scope")
					}
					if action == "after permit" {
						f.online.Store(false)
					}
					fmt.Fprintf(w, `{"ok":true,"online_only":true,"permit":"%064x"}`, 1)
				case "/api/v1/relay/control":
				case "/api/v1/relay/push":
					uploads.Add(1)
					io.Copy(io.Discard, r.Body)
					io.WriteString(w, `{"ok":true,"mode":"stream","bytes":6,"delivered":true}`)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(403)
				}
			}))
			defer srv.Close()
			lan := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/lan/ping":
					io.WriteString(w, `{"ok":true,"device_id":"phone"}`)
				case "/api/v1/lan/control":
				case "/api/v1/lan/push":
					lanUploads.Add(1)
					io.Copy(io.Discard, r.Body)
					io.WriteString(w, `{"ok":true,"mode":"lan","bytes":6}`)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer lan.Close()
			c, err := q.store.Update(func(c *config.Config) {
				c.ServerURL = srv.URL
				c.Routes["phone"] = config.Route{Mask: config.Local | config.Relay}
			})
			if err != nil {
				t.Fatal(err)
			}
			opens := 0
			q.prompt = func(q *windowsSends, w *sendSelection) error {
				opens++
				o := q.waiting()
				if action == "stale click" {
					f.online.Store(true)
					p := f.target
					p.Online = true
					q.publish(w, p, false)
					if q.decide(o.ID, true) == nil || !q.waiting().CanWAN {
						t.Fatal("old press crossed a changed action")
					}
					return q.decide(q.waiting().ID, false)
				}
				if action == "no late LAN" || action == "late denied" {
					q.local = func() []protocol.DeviceInfo { return nil }
				}
				if action == "after click LAN" || action == "during quota LAN" || action == "after permit LAN" {
					q.local = func() []protocol.DeviceInfo {
						if action == "after permit LAN" && permits.Load() == 0 {
							return nil
						}
						if action == "during quota LAN" && checks.Load() < 2 {
							return nil
						}
						return []protocol.DeviceInfo{{DeviceID: "phone", LANAddrs: []string{lan.Listener.Addr().String()}, LANCertFP: fmt.Sprintf("%x", sha256.Sum256(lan.Certificate().Raw))}}
					}
				}
				return q.chooseRoute(o.ID, channelModel(*o).choice)
			}
			res, err := q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Time{})
			drainNotices(q.notices)
			if opens != 1 || q.waiting() != nil {
				t.Fatal("unexpected prompt lifetime")
			}
			switch action {
			case "after permit":
				if !errors.Is(err, sender.ErrOnlinePeerOffline) || len(*got) != 1 || !strings.Contains((*got)[0].body, "未发送 1") || permits.Load() != 1 || uploads.Load()+lanUploads.Load() != 0 {
					t.Fatal(err, *got)
				}
			case "after permit LAN":
				if err != nil || res.Mode != protocol.ModeLAN || permits.Load() != 1 || uploads.Load() != 0 || lanUploads.Load() != 1 || len(*got) == 0 || (*got)[len(*got)-1].title != "已送达" {
					t.Fatal(err, res, *got)
				}
			case "late denied":
				if !errors.Is(err, sender.ErrStorageUnavailable) || permits.Load() != 1 || uploads.Load()+lanUploads.Load() != 0 {
					t.Fatal(err)
				}
			case "after click LAN", "during quota LAN":
				if err != nil || res.Mode != protocol.ModeLAN || permits.Load()+uploads.Load() != 0 || lanUploads.Load() != 1 {
					t.Fatal(err, res)
				}
			case "stale click":
				if !errors.Is(err, context.Canceled) || uploads.Load()+lanUploads.Load()+permits.Load() != 0 {
					t.Fatal(err)
				}
			default:
				if err != nil || res.Mode != protocol.ModeStream || permits.Load() != 1 || uploads.Load() != 1 || lanUploads.Load() != 0 {
					t.Fatal(err, res)
				}
			}
		})
	}
}

func TestDev20SendAuthority(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  error
		opens int
	}{
		{"slow", context.Canceled, 1}, {"quota changed", errSendLimit, 1},
		{"missing", errSendUnknown, 1}, {"missing online", errSendUnknown, 1},
		{"duplicate", errSendIdentity, 0}, {"pin", errSendIdentity, 0},
		{"duplicate online", errSendIdentity, 0},
		{"sync", errSendSync, 0}, {"server", errSendServer, 0},
		{"revoked", errSendChanged, 1}, {"quota malformed", errSendQuota, 0},
		{"cached duplicate", errSendIdentity, 0}, {"P2P offline", errSendWentOffline, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSendFixture(t, false)
			q := f.queue()
			var attempts, policies, rosters, quotas atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/routes":
					n := policies.Add(1)
					if tc.name == "sync" {
						w.WriteHeader(503)
						return
					}
					if tc.name == "revoked" && n == 2 {
						io.WriteString(w, `{"routes":{"phone":{"rev":8,"mask":1}}}`)
						return
					}
					if tc.name == "slow" {
						time.Sleep(600 * time.Millisecond)
					}
					io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
				case "/api/v1/devices":
					rosters.Add(1)
					rows := `{"device_id":"phone","online":false}`
					switch tc.name {
					case "missing":
						rows = `{"device_id":"other","online":false}`
					case "missing online":
						rows = `{"device_id":"phone"}`
					case "duplicate online":
						rows = `{"device_id":"phone","online":true,"online":false}`
					case "duplicate":
						rows += `,{"device_id":"phone","online":true}`
					case "pin":
						rows = `{"device_id":"phone","online":false,"lan_cert_fp":"new"}`
					case "server":
						w.WriteHeader(503)
						return
					case "slow":
						time.Sleep(600 * time.Millisecond)
					}
					fmt.Fprintf(w, `{"ok":true,"devices":[%s]}`, rows)
				case "/api/v1/server/config":
					n := quotas.Add(1)
					if tc.name == "quota malformed" {
						io.WriteString(w, `{}`)
						return
					}
					total := 100
					if tc.name == "quota changed" && n == 2 {
						total = 11
					}
					fmt.Fprintf(w, `{"ok":true,"max_offline_file_bytes":10,"max_offline_total_bytes":%d,"offline_ttl_seconds":86400}`, total)
				default:
					attempts.Add(1)
					w.WriteHeader(403)
				}
			}))
			defer s.Close()
			if tc.name == "cached duplicate" {
				q.status = func() relay.Status {
					return relay.Status{Connected: true, Devices: []protocol.DeviceInfo{f.target, f.target}}
				}
			}
			if tc.name == "pin" {
				f.target.LANCertFP = "original"
			}
			c, err := q.store.Update(func(c *config.Config) {
				c.ServerURL = s.URL
				if tc.name == "P2P offline" {
					c.Routes["phone"] = config.Route{Mask: config.Direct}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			opens := 0
			q.prompt = func(q *windowsSends, w *sendSelection) error {
				opens++
				o := q.waiting()
				if o == nil || !o.CanStore || o.Unknown != strings.HasPrefix(tc.name, "missing") || o.Detail != "2 件 · 12 B" {
					t.Fatal(o)
				}
				return q.decide(o.ID, tc.name != "slow")
			}
			files := append(sampleSelection(t), sampleSelection(t)...)
			_, err = q.send(t.Context(), c, "phone", clipboard.Content{Kind: clipboard.ContentFiles, Files: files}, time.Time{})
			if !errors.Is(err, tc.want) || opens != tc.opens || attempts.Load() != 0 || q.waiting() != nil {
				t.Fatal(err, opens, attempts.Load())
			}
			if tc.name == "slow" && (policies.Load() != 1 || rosters.Load() != 1 || quotas.Load() != 1) || tc.name == "revoked" && rosters.Load() != 1 {
				t.Fatal(policies.Load(), rosters.Load(), quotas.Load())
			}
		})
	}
}

// Exercise the actual release handler and transport with synthetic controls,
// a private notice sink, and loopback HTTP. Never create a window or toast.
func TestDev20SendClick(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		online, after, missing bool
		want                   error
	}{
		{"store", false, false, false, nil},
		{"wake", false, true, false, nil},
		{"lost receipt", false, true, false, sender.ErrDeliveryUnconfirmed},
		{"unknown then online", false, true, true, nil},
		{"still unknown", false, false, true, errSendUnknown},
		{"WAN never stores", true, false, false, errSendWentOffline},
		{"cancel", true, true, false, context.Canceled},
		{"permit refused", false, false, false, sender.ErrStorageUnavailable},
		{"offline at permit", true, true, false, sender.ErrOnlinePeerOffline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSendFixture(t, tc.online)
			if tc.after {
				f.intent = "online"
			}
			f.lost, f.reject = tc.name == "lost receipt", tc.name == "permit refused" || tc.name == "offline at permit"
			q, notices := testNotices(t, f)
			if tc.missing {
				// Unknown requires missing HTTP evidence as well as a push gap.
				f.missingOffline.Store(true)
				status := q.status
				q.status = func() relay.Status {
					if f.online.Load() {
						return status()
					}
					return relay.Status{Connected: true, Devices: []protocol.DeviceInfo{{DeviceID: "other", Online: true}}}
				}
			}
			opens := 0
			q.prompt = func(q *windowsSends, w *sendSelection) error {
				opens++
				view := channelModel(*q.waiting())
				if opens != 1 || view.detail != "1 件 · 6 B" || view.peer == "" || w.offer.Unknown != tc.missing ||
					tc.missing && view.title != "暂时查不到对方状态" || tc.online && view.action != "使用公网" ||
					!tc.online && (view.action != "公网暂存" || !strings.Contains(view.explanation, "上线则直接送达")) {
					t.Fatal(view)
				}
				button := uintptr(channelConfirm)
				if tc.name == "cancel" {
					button = channelCancel
				}
				d := channelDialog{q: q, w: w, view: view, pressedID: view.id, pressedButton: button, confirm: channelConfirm, cancel: channelCancel}
				f.online.Store(tc.after)
				if !d.release(button) || d.release(button) || q.chooseRoute(view.id, view.choice) == nil || q.waiting() != nil {
					t.Fatal("gesture was not consumed exactly once")
				}
				select {
				case <-w.promptDone:
				default:
					t.Fatal("window survived click")
				}
				if f.auth.Load()+f.offers.Load()+f.pushes.Load() != 0 {
					t.Fatal("transport ran inside the dialog")
				}
				return nil
			}
			res, err := q.send(t.Context(), q.store.Network(), "phone", clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, time.Time{})
			drainNotices(q.notices)
			if !errors.Is(err, tc.want) || opens != 1 || f.offers.Load() != 0 {
				t.Fatal(err, opens, *notices)
			}
			wantAuth, wantPush := int32(0), int32(0)
			if err == nil || f.lost {
				wantAuth, wantPush = 1, 1
			} else if f.reject {
				wantAuth = 1
			}
			if f.auth.Load() != wantAuth || f.pushes.Load() != wantPush {
				t.Fatal(f.auth.Load(), f.pushes.Load())
			}
			if err == nil {
				mode, label := protocol.ModeOffline, "已暂存，等待对方领取"
				if tc.after {
					mode, label = protocol.ModeStream, "已送达"
				}
				if res.Mode != mode || res.Count != 1 || len(*notices) == 0 || !strings.Contains((*notices)[len(*notices)-1].title, label) {
					t.Fatal(res, *notices)
				}
			} else if tc.name == "cancel" {
				if len(*notices) != 0 {
					t.Fatal(*notices)
				}
			} else if f.lost {
				if len(*notices) == 0 || !strings.Contains((*notices)[len(*notices)-1].body, "待确认 1") {
					t.Fatal(*notices)
				}
			} else {
				if len(*notices) != 1 || !strings.Contains((*notices)[0].title, err.Error()) || !strings.Contains((*notices)[0].body, "未发送 1") {
					t.Fatal(*notices)
				}
				link, ok := q.notices.find((*notices)[0].key, q.store.Network())
				if !ok || len(link.Refs) != 1 {
					t.Fatal("missing failure link")
				}
				for _, task := range transfer.Snapshot() {
					if task.Batch == link.Refs[0].Batch && task.State == transfer.Failed && task.Bytes == 0 && !task.Retryable && task.Note == err.Error() {
						return
					}
				}
				t.Fatal("missing non-retryable failure record")
			}
		})
	}
}
