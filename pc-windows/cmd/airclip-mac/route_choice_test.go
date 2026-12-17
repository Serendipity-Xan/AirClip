package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDirectWaitAfterFailedLANProbe(t *testing.T) {
	for _, when := range []string{"cached", "rediscovered"} {
		t.Run(when, func(t *testing.T) {
			q := qaSetup(t)
			a, target := q.a, q.p.DeviceID
			var offers atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var offer protocol.P2POfferRequest
				if r.URL.Path != "/api/v1/p2p/offer" || json.NewDecoder(r.Body).Decode(&offer) != nil || offer.ToDeviceID != target {
					t.Errorf("unexpected request %s for %q", r.URL.Path, offer.ToDeviceID)
				}
				offers.Add(1)
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
			}))
			defer srv.Close()
			if _, err := a.store.Update(func(c *config.Config) {
				c.ServerURL, c.SendLANOnly = srv.URL, false
				c.DefaultTargetID = "phone-B"
				c.SetRoute(target, config.Local|config.Direct, "")
			}); err != nil {
				t.Fatal(err)
			}
			a.stunServers, a.includeLoopback = []string{}, true
			a.netState = networkState{ctx: t.Context(), connected: true, devices: map[string]protocol.DeviceInfo{
				target:    {DeviceID: target, Name: q.p.Name},
				"phone-B": {DeviceID: "phone-B", Name: q.p.Name, Online: true},
			}}
			q.unavailable.Store(true)
			if when == "cached" {
				q.online()
				q.out.next(t, "devices")
			}
			a.send(command{Op: "send", Kind: "text", Target: target, Text: "original"})
			a.workers.Wait()
			a.peerMu.Lock()
			w := a.waiting
			a.peerMu.Unlock()
			if w == nil {
				t.Fatal("cached LAN endpoint bypassed the offline wait")
			}
			deadline := w.deadline
			q.online()
			a.workers.Wait()
			a.peerMu.Lock()
			preserved := a.waiting == w && w.deadline.Equal(deadline) && w.req.Target == target && w.offer.key == "" && !a.sending
			a.peerMu.Unlock()
			if !preserved || len(q.bodies) != 0 || offers.Load() != 0 {
				t.Fatal("failed LAN probe lost the original wait or sent while offline")
			}

			// The same target returns on P2P while the LAN cache is still stale.
			a.peerMu.Lock()
			a.netState.devices[target] = protocol.DeviceInfo{DeviceID: target, Online: true}
			a.resolveWaitLocked()
			a.peerMu.Unlock()
			a.workers.Wait()
			if offers.Load() != 1 || len(q.bodies) != 0 {
				t.Fatal("expected exactly one P2P offer after recovery", offers.Load())
			}
		})
	}
}

func TestDirectChoice(t *testing.T) {
	for _, action := range []string{"accept", "cancel", "expire", "taskCancel"} {
		t.Run(action, func(t *testing.T) {
			var offers, grants, pushes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/p2p/offer":
					offers.Add(1)
					w.WriteHeader(409)
					io.WriteString(w, `{"code":"TARGET_OFFLINE"}`)
				case "/api/v1/relay/authorize":
					grants.Add(1)
					json.NewEncoder(w).Encode(event{"ok": true, "permit": strings.Repeat("a", 64)})
				case "/api/v1/relay/push":
					pushes.Add(1)
					b, _ := io.ReadAll(r.Body)
					if string(b) != "abc" || r.Header.Get(protocol.HeaderToID) != "phone-A" {
						t.Error("wrong recipient or bytes")
					}
					w.WriteHeader(202)
					io.WriteString(w, `{"ok":true,"transfer_id":"stored","mode":"offline","bytes":3}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			a, out := storageTestEngine(t, srv.URL)
			a.stunServers = []string{}
			a.includeLoopback = true
			if _, err := a.store.Update(func(c *config.Config) { c.SetRoute("phone-A", config.Direct|config.Relay, "") }); err != nil {
				t.Fatal(err)
			}
			a.netState = networkState{ctx: t.Context(), connected: true, devices: map[string]protocol.DeviceInfo{"phone-A": {DeviceID: "phone-A", Online: true, Name: "same"}}}
			a.send(command{Op: "send", Kind: "text", Target: "phone-A", Text: "abc"})
			initial := out.next(t, "waiting")
			running := waitForEvent(t, out, func(e event) bool { return e["phase"] == "running" })
			id := running["id"].(string)
			next := waitForEvent(t, out, func(e event) bool { return e["event"] == "waiting" && e["id"] != "" })
			if next["deadlineMs"] != initial["deadlineMs"] || next["storageOffer"] == initial["storageOffer"] || offers.Load() != 1 || grants.Load() != 0 || pushes.Load() != 0 {
				t.Fatal("reused choice or automatic fallback")
			}
			choice := command{Op: "storeWait", ID: next["id"].(string), Target: "phone-A", StorageOffer: next["storageOffer"].(string)}
			switch action {
			case "cancel":
				a.cancelWait(choice.ID)
			case "expire":
				a.peerMu.Lock()
				a.waiting.deadline = a.waiting.deadline.Add(-offlineWait)
				a.resolveWaitLocked()
				a.peerMu.Unlock()
			case "taskCancel":
				a.control(command{Op: "cancel", ID: id})
			}
			a.storeWait(choice)
			a.storeWait(choice)
			a.workers.Wait()
			var want int32
			if action == "accept" {
				want = 1
				end := waitForEvent(t, out, func(e event) bool { return e["phase"] == "stored" })
				if end["id"] != id || end["target"] != "phone-A" {
					t.Fatal(end)
				}
			}
			if a.waiting != nil || a.sending || grants.Load() != want || pushes.Load() != want || offers.Load() != 1 {
				t.Fatal("unexpected retry", offers.Load(), grants.Load(), pushes.Load())
			}
		})
	}
}
