package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func replaceRelayReceipt(resp *http.Response, status int) {
	resp.Body.Close()
	resp.StatusCode, resp.Body, resp.ContentLength = status, http.NoBody, 0
	resp.Header.Del("Content-Length")
}

// Hold the upstream reply, not the request. Always unblock the proxy before
// cleanup waits for the sender or closes the test server.
type receiptBarrier struct {
	reached, release chan struct{}
}

func newReceiptBarrier() receiptBarrier {
	return receiptBarrier{make(chan struct{}, 1), make(chan struct{})}
}

func (b receiptBarrier) unblock() {
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b receiptBarrier) hold(t *testing.T) {
	select {
	case b.reached <- struct{}{}:
	default:
		t.Error("duplicate upstream reply")
	}
	select {
	case <-b.release:
	case <-time.After(10 * time.Second):
		t.Error("proxy release timeout")
	}
}

func (b receiptBarrier) cancel(t *testing.T, a *engine, id string) {
	t.Helper()
	select {
	case <-b.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("upstream reply timeout")
	}
	a.control(command{Op: "cancel", ID: id})
	a.report(true) // A monitor tick must not settle the cancelled item again.
	b.unblock()
}

func checkRelayTerminal(t *testing.T, a *engine, out events, id, target, phase string, uncertain bool) event {
	t.Helper()
	end := waitForEvent(t, out, func(e event) bool {
		if uncertain && e["event"] == "status" && e["message"] == "已取消发送" {
			t.Fatal("premature cancellation notice")
		}
		if e["event"] == "waiting" && e["storageOffer"] != nil {
			t.Fatal("unexpected consent prompt")
		}
		return e["event"] == "transfer" && e["phase"] != "running"
	})
	if end["id"] != id || end["target"] != target || end["phase"] != phase || (end["unconfirmed"] == true) != uncertain || end["cancellable"] != false {
		t.Fatalf("unexpected terminal phase=%s unconfirmed=%v message=%v", end["phase"], end["unconfirmed"], end["message"])
	}
	if phase == "cancelled" {
		if end["message"] != "已取消传输" || out.next(t, "status")["message"] != "已取消发送" {
			t.Fatal("wrong cancellation notice")
		}
	} else if phase == "failed" && !uncertain {
		if out.next(t, "error")["message"] != directFailure {
			t.Fatal("missing direct failure notice")
		}
	} else if uncertain {
		if end["route"] != "stream" || end["message"] != sender.ErrDeliveryUnconfirmed.Error() || out.next(t, "error")["message"] != end["message"] {
			t.Fatal("ambiguous receipt not reported consistently")
		}
	}
	a.control(command{Op: "cancel", ID: id})
	a.report(true)
	for len(out) > 0 {
		e := <-out
		if e["event"] == "transfer" || e["event"] == "error" || uncertain && e["event"] == "status" {
			t.Fatal("extra result", e["event"], e["phase"], e["message"])
		}
	}
	return end
}

// The roster is stale: the helper sees an online peer, but the real server
// only has its offline registration. Never fabricate a successful permit.
func TestDirectConsentEndToEnd(t *testing.T) {
	for _, action := range []string{"direct-only", "decline", "accept", "lost-receipt", "cancel-before-push", "cancel-202", "cancel-502"} {
		t.Run(action, func(t *testing.T) {
			s := newMacRelayServer(t)
			const target = "phone-A"
			registerPhone(t, s, target)
			origin, _ := url.Parse(s.base)
			origin.Path = ""
			proxy := httputil.NewSingleHostReverseProxy(origin)
			proxy.Transport = s.client.Transport
			const payload = "synthetic consent fixture"
			barrier := newReceiptBarrier()
			defer barrier.unblock()
			var offers, grants, inits, pushes, commits atomic.Int32
			var approved atomic.Bool
			proxy.ModifyResponse = func(resp *http.Response) error {
				if strings.HasSuffix(resp.Request.URL.Path, "/p2p/offer") && resp.StatusCode != http.StatusConflict {
					t.Error("expected offline offer conflict", resp.StatusCode)
				}
				if action == "cancel-before-push" && strings.HasSuffix(resp.Request.URL.Path, "/relay/authorize") && resp.StatusCode == http.StatusOK {
					barrier.hold(t)
				}
				if strings.HasSuffix(resp.Request.URL.Path, "/relay/push") {
					if resp.StatusCode != http.StatusAccepted {
						t.Error("expected real offline commit", resp.StatusCode)
						return nil
					}
					commits.Add(1)
					if action == "cancel-202" || action == "cancel-502" {
						barrier.hold(t)
					}
					// The spool entry is durable, but the gateway lost the reply.
					if action == "lost-receipt" || action == "cancel-502" {
						replaceRelayReceipt(resp, http.StatusBadGateway)
					}
				}
				return nil
			}
			recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, testPrefix+"/api/")
				body, err := io.ReadAll(r.Body)
				r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(body))
				if err != nil || (path != "v1/relay/push" && bytes.Contains(body, []byte(payload))) {
					t.Error("invalid control body", path, err)
				}
				switch path {
				case "v1/p2p/offer":
					offers.Add(1)
					var offer protocol.P2POfferRequest
					if json.Unmarshal(body, &offer) != nil || offer.ToDeviceID != target {
						t.Error("misdirected signal")
					}
				case "v1/relay/control":
					if len(body) != 0 {
						t.Error("nonempty control")
					}
				case "v1/relay/authorize", "v2/relay/init", "v1/relay/push":
					if !approved.Load() || r.Header.Get(protocol.HeaderToID) != target {
						t.Error("unauthorized request", path)
					}
					if path == "v2/relay/init" {
						inits.Add(1)
					}
					if path == "v1/relay/authorize" {
						grants.Add(1)
					}
					if path == "v1/relay/push" {
						pushes.Add(1)
						if string(body) != payload {
							t.Error("wrong payload")
						}
					} else if len(body) != 0 {
						t.Error("nonempty preflight")
					}
				default:
					t.Error("unexpected request", path)
					http.NotFound(w, r)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(recorder.Close)
			a, out := storageTestEngine(t, recorder.URL+testPrefix)
			mask := config.Direct
			if action != "direct-only" {
				mask |= config.Relay
			}
			// Windows restores the new group's routes when the token changes.
			if _, err := a.store.Update(func(c *config.Config) { c.Token = s.token }); err != nil {
				t.Fatal(err)
			}
			if _, err := a.store.Update(func(c *config.Config) { c.SetRoute(target, mask, "") }); err != nil {
				t.Fatal(err)
			}
			if got := a.store.Get().Routes[target].Effective(); got != mask {
				t.Fatalf("effective route mask = %d, want %d", got, mask)
			}
			a.stunServers, a.includeLoopback = []string{}, true
			a.netState = networkState{ctx: t.Context(), connected: true, devices: map[string]protocol.DeviceInfo{target: {DeviceID: target, Online: true}}}
			file := qaFile(t, filepath.Join(t.TempDir(), "fixture.bin"), payload)
			a.send(command{Op: "send", Kind: "files", Target: target, Paths: []string{file}})
			initial := out.next(t, "waiting")
			running := waitForEvent(t, out, func(e event) bool { return e["phase"] == "running" })
			var wantGrants int32
			phase := "failed"
			if action != "direct-only" {
				next := waitForEvent(t, out, func(e event) bool { return e["event"] == "waiting" && e["id"] != "" })
				choice := command{ID: next["id"].(string), Target: target, StorageOffer: next["storageOffer"].(string)}
				if choice.StorageOffer == initial["storageOffer"] || next["deadlineMs"] != initial["deadlineMs"] || offers.Load() != 1 {
					t.Fatal("fallback reused a prompt or changed its deadline")
				}
				a.storeWait(command{ID: initial["id"].(string), Target: target, StorageOffer: initial["storageOffer"].(string)})
				if action == "decline" {
					a.cancelWait(choice.ID)
					phase = "cancelled"
				} else {
					approved.Store(true)
					wantGrants = 1
					if action == "accept" {
						phase = "stored"
					}
				}
				a.storeWait(choice)
				a.storeWait(choice)
			} else if initial["storageOffer"] != nil {
				t.Fatal("direct-only offered storage")
			}
			id := running["id"].(string)
			if strings.HasPrefix(action, "cancel-") {
				barrier.cancel(t, a, id)
			}
			a.workers.Wait()
			wantPush := wantGrants
			if action == "cancel-before-push" {
				wantPush = 0
				phase = "cancelled"
			}
			var pending struct{ Items []protocol.TransferMeta }
			s.api("relay/pending?device_id="+target, &pending)
			t.Logf("mask=%d offer409=%d grants=%d init=%d pushes=%d commits=%d pending=%d", mask, offers.Load(), grants.Load(), inits.Load(), pushes.Load(), commits.Load(), len(pending.Items))
			if offers.Load() != 1 || grants.Load() != wantGrants || inits.Load() != wantPush || pushes.Load() != wantPush || commits.Load() != wantPush || len(pending.Items) != int(wantPush) {
				t.Fatal("unexpected traffic")
			}
			end := checkRelayTerminal(t, a, out, id, target, phase, wantPush == 1 && action != "accept")
			if end["path"] != file {
				t.Fatal("wrong source path")
			}
			t.Logf("phase=%s unconfirmed=%t", end["phase"], end["unconfirmed"] == true)
		})
	}
}

// Lose the sender's HTTP receipt only after the real receiver has committed.
// The receiver must still publish once, without a second push or spool entry.
func TestLiveRelayLostReceiptEndToEnd(t *testing.T) {
	t.Run("lost-504", func(t *testing.T) { liveRelayReceipt(t, false) })
	t.Run("cancel-delivered", func(t *testing.T) { liveRelayReceipt(t, true) })
}

func liveRelayReceipt(t *testing.T, cancel bool) {
	s := newMacRelayServer(t)
	a, sent := testEngine(t)
	b, received := testEngine(t)
	src, dst := a.store.Get().DeviceID, b.store.Get().DeviceID
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = s.client.Transport
	barrier := newReceiptBarrier()
	defer barrier.unblock()
	var grants, pushes, delivered, pulls, commits atomic.Int32
	proxy.ModifyResponse = func(resp *http.Response) error {
		if strings.HasSuffix(resp.Request.URL.Path, "/relay/push") {
			var receipt struct{ OK, Delivered bool }
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(body))
			if err != nil || resp.StatusCode != http.StatusOK || json.Unmarshal(body, &receipt) != nil || !receipt.OK || !receipt.Delivered {
				t.Error("missing real delivered receipt")
				return nil
			}
			delivered.Add(1)
			if cancel {
				barrier.hold(t)
			} else {
				replaceRelayReceipt(resp, http.StatusGatewayTimeout)
			}
		}
		return nil
	}
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/relay/authorize"):
			grants.Add(1)
		case strings.HasSuffix(r.URL.Path, "/relay/push"):
			pushes.Add(1)
		case strings.Contains(r.URL.Path, "/relay/pull/"):
			pulls.Add(1)
		case strings.Contains(r.URL.Path, "/relay/commit/"):
			commits.Add(1)
		case strings.HasSuffix(r.URL.Path, "/relay/init"), strings.HasSuffix(r.URL.Path, "/p2p/offer"):
			t.Error("unexpected alternate route")
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(recorder.Close)
	isolatedPeer(t, a, s.token, recorder.URL+testPrefix, dst, config.Relay)
	isolatedPeer(t, b, s.token, recorder.URL+testPrefix, src, config.Relay)
	networkEventually(t, "online receiver", func() bool {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		return a.netState.devices[dst].Online
	})
	const payload = "synthetic live receipt"
	a.send(command{Op: "send", Kind: "text", Text: payload, Target: dst})
	w := waitForEvent(t, sent, func(e event) bool { return e["storageOffer"] != nil })
	a.storeWait(command{ID: w["id"].(string), StorageOffer: w["storageOffer"].(string), Target: dst})
	running := waitForEvent(t, sent, func(e event) bool { return e["phase"] == "running" })
	invite := waitForEvent(t, received, func(e event) bool { return e["event"] == "relayInvites" && len(e["items"].([]any)) != 0 })
	b.chooseRelay(command{Op: "receiveRelay", ID: invite["items"].([]any)[0].(map[string]any)["id"].(string)})
	id := running["id"].(string)
	if cancel {
		barrier.cancel(t, a, id)
	}
	pub := waitForEvent(t, received, func(e event) bool { return e["event"] == "publish" })
	in := waitForEvent(t, received, func(e event) bool {
		if e["event"] == "publish" {
			t.Fatal("duplicate publication")
		}
		return e["phase"] == "success"
	})
	checkDeliveryIDs(t, pub, []string{in["id"].(string)})
	if pub["text"] != payload || in["route"] != "stream" || in["target"] != src {
		t.Fatal("wrong delivery")
	}
	checkRelayTerminal(t, a, sent, id, dst, "failed", true)
	// Both peers also run long-lived network workers. Stop them after the
	// sender notice and receiver success, before checking for extra traffic.
	for _, peer := range []*engine{a, b} {
		peer.peerMu.Lock()
		peer.netState.cancel()
		peer.peerMu.Unlock()
		peer.workers.Wait()
	}
	for len(sent) > 0 {
		e := <-sent
		if e["event"] == "transfer" || e["event"] == "error" || e["event"] == "status" {
			t.Fatal("duplicate send result", e["event"], e["phase"])
		}
	}
	var pending struct{ Items []protocol.TransferMeta }
	s.api("relay/pending?device_id="+dst, &pending)
	t.Logf("grants=%d pushes=%d pulls=%d commits=%d delivered=%d pending=%d", grants.Load(), pushes.Load(), pulls.Load(), commits.Load(), delivered.Load(), len(pending.Items))
	if grants.Load() != 1 || pushes.Load() != 1 || pulls.Load() != 1 || commits.Load() != 1 || delivered.Load() != 1 || len(pending.Items) != 0 {
		t.Fatal("unexpected live delivery")
	}
	for len(received) > 0 {
		e := <-received
		if e["event"] == "publish" || e["event"] == "transfer" {
			t.Fatal("duplicate live delivery")
		}
	}
	t.Log("route=stream published=1 phase=failed unconfirmed=true")
}
