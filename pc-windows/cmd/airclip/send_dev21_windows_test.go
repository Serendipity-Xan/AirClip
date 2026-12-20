package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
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
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

func checkDev21Outcome(t *testing.T, fault string, on, live, clicked bool, res sender.PushResult, err error, notices []testNotification, checks, permits, pushes, quotas int32) {
	t.Helper()
	var want error
	wantChecks, wantPermits, wantPushes := int32(2), int32(1), int32(1)
	switch fault {
	case "httpMissing", "timeoutPersistent":
		want = errSendUnknown
		wantChecks = 3
	case "disconnect":
		want = errSendServer
	case "changedCert":
		want = errSendIdentity
	case "revoked":
		want = errSendChanged
	case "denied":
		want = errSendPermission
	case "slowQuota":
		if quotas != 2 {
			t.Fatal("quota must be read once for each independent decision")
		}
		wantChecks = 3
	case "conflict", "timeoutThenReady", "httpGap":
		wantChecks = 3
	case "lateSwitch":
		wantChecks = 3
		if on {
			want = errSendWentOffline
		}
	case "afterInit":
		wantChecks = 3
		want = sender.ErrOnlinePeerOffline
	case "afterPermit":
		wantChecks = 3
		if on {
			want = sender.ErrOnlinePeerOffline
		} else {
			wantPermits = 2
		}
	}
	if want != nil {
		wantPushes = 0
		if fault != "afterPermit" && fault != "afterInit" {
			wantPermits = 0
		}
	}
	t.Logf("checks=%d quotas=%d permits=%d pushes=%d result=%s", checks, quotas, permits, pushes, sendFault(err))
	if !clicked || !errors.Is(err, want) || checks != wantChecks || permits != wantPermits || pushes != wantPushes || len(notices) == 0 {
		t.Fatalf("unexpected result: %s notices=%d", sendFault(err), len(notices))
	}
	n := notices[len(notices)-1]
	if strings.Contains(n.title, "AirClip") || strings.Contains(n.body, "synthetic-") {
		t.Fatal("duplicated brand or exposed content")
	}
	if err != nil {
		if len(notices) != 1 || !(strings.Contains(n.title, sendReason(err)) || strings.Contains(n.body, sendReason(err))) {
			t.Fatal("wrong failure reason")
		}
		return
	}
	mode, title := protocol.ModeOffline, "已暂存，等待对方领取"
	if live {
		mode, title = protocol.ModeStream, "已送达"
	}
	if res.Mode != mode || res.Count != 1 || n.title != title || !live && quotas < 2 {
		t.Fatal("wrong receipt or missing quota check")
	}
}

func TestDev21PublicOfferRefresh(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	q.status = func() relay.Status { return relay.Status{Connected: true} }
	done := beginSend(t, q, nil, sendWait)
	id := offerForTest(t, q, "")
	defer func() {
		if o := q.waiting(); o != nil {
			q.decide(o.ID, false)
		}
	}()
	// Leave the prompt open through a refresh tick with no push row.
	select {
	case err := <-done:
		t.Fatalf("offer vanished: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	o := q.waiting()
	if o == nil || !o.CanWAN || o.ID != id || o.Unknown {
		t.Fatal("valid HTTP offer overwritten by missing push")
	}
	if err := q.chooseRoute(id, explicitWAN); err != nil {
		t.Fatal(err)
	}
	awaitOutcome(t, done, nil)
	if f.auth.Load() != 1 || f.pushes.Load() != 1 {
		t.Fatal("wrong transfer count")
	}
}

func TestDev21PublicTrace(t *testing.T) {
	var out bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(orig)
	trace := newSendTrace("private-peer-id")
	trace.record("online", "http", time.Now(), sender.ErrPresenceMissing)
	trace.record("permit", "http", time.Now(), nil)
	trace.bodyStarted()
	trace.finish(errors.New(`private-body C:\private-path token`))
	for _, part := range []string{"batch=", "target=", "elapsed_ms=", "first=online/missing", "permit_started=true body_started=true"} {
		if !strings.Contains(out.String(), part) {
			t.Fatal("missing diagnostic field", part)
		}
	}
	if strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "token") {
		t.Fatal("leaked private data")
	}
}

// Use the actual loopback HTTP flow, synthetic press/release and private
// notice sink. No native windows, shell, clipboard or external services.
func TestDev21PublicClick(t *testing.T) {
	for _, on := range []bool{true, false} {
		for _, file := range []bool{true, false} {
			faults := []string{"stable", "pushMissing", "httpGap", "httpMissing", "slow", "timeoutThenReady", "conflict", "disconnect", "changedCert", "revoked", "denied", "lateSwitch", "afterPermit"}
			if !on {
				faults = append(faults, "slowQuota")
			}
			if on && file {
				faults = append(faults, "timeoutPersistent", "afterInit")
			}
			for _, fault := range faults {
				t.Run(fmt.Sprintf("online=%t/file=%t/%s", on, file, fault), func(t *testing.T) {
					f := newSendFixture(t, on)
					q, notices := testNotices(t, f)
					content := clipboard.Content{Kind: clipboard.ContentText, Text: "synthetic-body"}
					payload := []byte(content.Text)
					if file {
						payload = bytes.Repeat([]byte("test"), 256)
						path := filepath.Join(t.TempDir(), "synthetic-private.bin")
						if err := os.WriteFile(path, payload, 0600); err != nil {
							t.Fatal(err)
						}
						content = clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{path}}
					}
					digest := sha256.Sum256(payload)
					var clicked, dropped atomic.Bool
					var checks, permits, pushes, quotas atomic.Int32
					current := q.status
					q.status = func() relay.Status {
						st := current()
						if dropped.Load() {
							st.Connected = false
						}
						if clicked.Load() {
							switch fault {
							case "pushMissing", "changedCert":
								st.Devices = st.Devices[:1]
							case "conflict":
								st.Devices[1].Online = !on
							}
						}
						return st
					}
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.Path {
						case "/api/v1/routes":
							io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
						case "/api/v1/devices":
							n := checks.Add(1)
							live, fp := f.online.Load(), "original"
							if clicked.Load() {
								switch fault {
								case "httpMissing", "httpGap":
									if fault == "httpMissing" || n == 2 {
										io.WriteString(w, `{"ok":true,"devices":[{"device_id":"other","online":true}]}`)
										return
									}
								case "timeoutThenReady", "timeoutPersistent":
									if n == 2 || fault == "timeoutPersistent" {
										<-r.Context().Done()
										return
									}
								case "slow":
									if n == 2 {
										time.Sleep(2650 * time.Millisecond)
									}
								case "disconnect":
									dropped.Store(true)
								case "changedCert":
									fp = "replacement"
								case "revoked":
									if _, err := q.store.Update(func(c *config.Config) { c.Token = "different-group" }); err != nil {
										t.Error(err)
									}
								case "denied":
									w.WriteHeader(http.StatusForbidden)
									return
								case "lateSwitch":
									if n == 2 {
										f.online.Store(!on)
									}
								}
							}
							fmt.Fprintf(w, `{"ok":true,"devices":[{"device_id":"phone","online":%t,"lan_cert_fp":%q}]}`, live, fp)
						case "/api/v1/server/config":
							quotas.Add(1)
							if clicked.Load() && fault == "slowQuota" {
								time.Sleep(3176 * time.Millisecond)
							}
							io.WriteString(w, `{"ok":true,"max_offline_file_bytes":1024,"max_offline_total_bytes":2048,"offline_ttl_seconds":86400}`)
						case "/api/v1/relay/control":
						case "/api/v1/relay/authorize":
							n := permits.Add(1)
							requested := r.Header.Get("X-AirClip-Storage")
							if !clicked.Load() || r.ContentLength != 0 || r.Header.Get(protocol.HeaderToID) != "phone" || (requested == "online") != f.online.Load() || requested != "online" && requested != "allow" {
								t.Error("invalid permit scope")
							}
							if fault == "afterPermit" && n == 1 {
								f.online.Store(!on)
							}
							if requested == "online" {
								fmt.Fprintf(w, `{"ok":true,"online_only":true,"permit":"%064x"}`, n)
							} else {
								fmt.Fprintf(w, `{"ok":true,"permit":"%064x"}`, n)
							}
						case "/api/v2/relay/init":
							if !file || !f.online.Load() || r.Header.Get("X-AirClip-Permit") == "" {
								t.Error("invalid negotiation")
							}
							if fault == "afterInit" {
								f.online.Store(false)
							}
							io.WriteString(w, `{"ok":true,"mode":"legacy"}`)
						case "/api/v1/relay/push":
							pushes.Add(1)
							b, err := io.ReadAll(r.Body)
							if err != nil || sha256.Sum256(b) != digest || r.Header.Get(protocol.HeaderToID) != "phone" || r.Header.Get("X-AirClip-Permit") != fmt.Sprintf("%064x", permits.Load()) {
								t.Error("wrong payload or destination")
							}
							if f.online.Load() {
								fmt.Fprintf(w, `{"ok":true,"mode":"stream","bytes":%d,"delivered":true}`, len(b))
							} else {
								w.WriteHeader(202)
								fmt.Fprintf(w, `{"ok":true,"mode":"offline","transfer_id":"stored","bytes":%d}`, len(b))
							}
						default:
							t.Error("unexpected endpoint")
							w.WriteHeader(404)
						}
					}))
					defer srv.Close()
					c, err := q.store.Update(func(c *config.Config) { c.ServerURL = srv.URL })
					if err != nil || c.Allowed("phone") != config.Relay {
						t.Fatal("fixture not relay only")
					}
					q.prompt = func(q *windowsSends, w *sendSelection) error {
						o := q.waiting()
						if o == nil || o.Unknown || o.Online != on || clicked.Swap(true) {
							t.Fatal("wrong offer")
						}
						v := channelModel(*o)
						d := channelDialog{q: q, w: w, view: v, pressedID: v.id, pressedButton: channelConfirm, confirm: channelConfirm, cancel: channelCancel}
						if !d.release(channelConfirm) || d.release(channelConfirm) || q.waiting() != nil || permits.Load()+pushes.Load() != 0 {
							t.Fatal("click did not close once before I/O")
						}
						return nil
					}
					res, err := q.send(t.Context(), c, "phone", content, time.Time{})
					drainNotices(q.notices)
					checkDev21Outcome(t, fault, on, f.online.Load(), clicked.Load(), res, err, *notices, checks.Load(), permits.Load(), pushes.Load(), quotas.Load())
				})
			}
		}
	}
}
