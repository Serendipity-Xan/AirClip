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

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func replaceRelayReceipt(resp *http.Response, status int) {
	resp.Body.Close()
	resp.StatusCode, resp.Body, resp.ContentLength = status, http.NoBody, 0
	resp.Header.Del("Content-Length")
}

// The roster is stale: the helper sees an online peer, but the real server
// only has its offline registration. Never fabricate a successful permit.
func TestDirectConsentEndToEnd(t *testing.T) {
	for _, action := range []string{"direct-only", "decline", "accept", "lost-receipt"} {
		t.Run(action, func(t *testing.T) {
			s := newMacRelayServer(t)
			const target = "phone-A"
			registerPhone(t, s, target)
			origin, _ := url.Parse(s.base)
			origin.Path = ""
			proxy := httputil.NewSingleHostReverseProxy(origin)
			proxy.Transport = s.client.Transport
			const payload = "synthetic consent fixture"
			var offers, grants, pushes atomic.Int32
			var approved atomic.Bool
			proxy.ModifyResponse = func(resp *http.Response) error {
				if strings.HasSuffix(resp.Request.URL.Path, "/p2p/offer") && resp.StatusCode == http.StatusConflict {
					offers.Add(1)
				}
				if action == "lost-receipt" && strings.HasSuffix(resp.Request.URL.Path, "/relay/push") {
					if resp.StatusCode != http.StatusAccepted {
						t.Error("expected real offline commit", resp.StatusCode)
					}
					// The spool entry is durable, but the gateway lost the reply.
					replaceRelayReceipt(resp, http.StatusBadGateway)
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
			var want int32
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
					want = 1
					if action == "accept" {
						phase = "stored"
					}
				}
				a.storeWait(choice)
				a.storeWait(choice)
			} else if initial["storageOffer"] != nil {
				t.Fatal("direct-only offered storage")
			}
			a.workers.Wait()
			var pending struct{ Items []protocol.TransferMeta }
			s.api("relay/pending?device_id="+target, &pending)
			if offers.Load() != 1 || grants.Load() != want || pushes.Load() != want || len(pending.Items) != int(want) {
				t.Fatal("unexpected traffic", offers.Load(), grants.Load(), pushes.Load(), len(pending.Items))
			}
			end := waitForEvent(t, out, func(e event) bool {
				if e["event"] == "waiting" && e["storageOffer"] != nil {
					t.Fatal("unexpected consent prompt")
				}
				return e["event"] == "transfer" && e["phase"] != "running"
			})
			if end["phase"] != phase {
				t.Fatal("unexpected outcome", end["phase"])
			}
			if end["id"] != running["id"] || end["target"] != target {
				t.Fatal("wrong task")
			}
			if action == "lost-receipt" {
				if end["unconfirmed"] != true || end["message"] != sender.ErrDeliveryUnconfirmed.Error() || out.next(t, "error")["message"] != end["message"] {
					t.Fatal("gateway lost the receipt of a stored file; unsafe retry", end["message"])
				}
			}
			t.Logf("mask=%d offer409=1 grants=%d pushes=%d pending=%d phase=%s unconfirmed=%t", mask, grants.Load(), pushes.Load(), len(pending.Items), phase, end["unconfirmed"] == true)
		})
	}
}

// Lose the sender's HTTP receipt only after the real receiver has committed.
// The receiver must still publish once, without a second push or spool entry.
func TestLiveRelayLostReceiptEndToEnd(t *testing.T) {
	s := newMacRelayServer(t)
	a, sent := testEngine(t)
	b, received := testEngine(t)
	src, dst := a.store.Get().DeviceID, b.store.Get().DeviceID
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = s.client.Transport
	var pushes, commits atomic.Int32
	proxy.ModifyResponse = func(resp *http.Response) error {
		if strings.HasSuffix(resp.Request.URL.Path, "/relay/push") {
			pushes.Add(1)
			var receipt struct{ OK, Delivered bool }
			if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&receipt) == nil && receipt.OK && receipt.Delivered {
				commits.Add(1)
			}
			replaceRelayReceipt(resp, http.StatusGatewayTimeout)
		}
		return nil
	}
	recorder := httptest.NewServer(proxy)
	t.Cleanup(recorder.Close)
	isolatedPeer(t, a, s.token, recorder.URL+testPrefix, dst, config.Relay)
	isolatedPeer(t, b, s.token, s.base, src, config.Relay)
	networkEventually(t, "online receiver", func() bool {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		return a.netState.devices[dst].Online
	})
	const payload = "synthetic live receipt"
	a.send(command{Op: "send", Kind: "text", Text: payload, Target: dst})
	w := waitForEvent(t, sent, func(e event) bool { return e["storageOffer"] != nil })
	a.storeWait(command{ID: w["id"].(string), StorageOffer: w["storageOffer"].(string), Target: dst})
	invite := waitForEvent(t, received, func(e event) bool { return e["event"] == "relayInvites" && len(e["items"].([]any)) != 0 })
	b.chooseRelay(command{Op: "receiveRelay", ID: invite["items"].([]any)[0].(map[string]any)["id"].(string)})
	pub := waitForEvent(t, received, func(e event) bool { return e["event"] == "publish" })
	in := waitForEvent(t, received, func(e event) bool { return e["phase"] == "success" })
	checkDeliveryIDs(t, pub, []string{in["id"].(string)})
	out := waitForEvent(t, sent, func(e event) bool { return e["event"] == "transfer" && e["phase"] != "running" })
	if pub["text"] != payload || in["route"] != "stream" || in["target"] != src || out["target"] != dst || out["route"] != "stream" || out["phase"] != "failed" || out["unconfirmed"] != true || out["message"] != sender.ErrDeliveryUnconfirmed.Error() {
		t.Fatal("lost live receipt was not reported safely", in["phase"], out["phase"], out["message"])
	}
	var pending struct{ Items []protocol.TransferMeta }
	s.api("relay/pending?device_id="+dst, &pending)
	if pushes.Load() != 1 || commits.Load() != 1 || len(pending.Items) != 0 {
		t.Fatal("unexpected live delivery", pushes.Load(), commits.Load(), len(pending.Items))
	}
	t.Log("route=stream committed=1 proxy=504 unconfirmed=true pending=0")
}
