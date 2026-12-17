package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func registerPhone(t *testing.T, s *macRelayServer, id string) {
	t.Helper()
	b, _ := json.Marshal(protocol.DeviceInfo{DeviceID: id, Platform: "android", Name: "same"})
	r, err := http.NewRequestWithContext(t.Context(), "POST", s.base+"/api/v1/devices/register", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
}
func isolatedPeer(t *testing.T, a *engine, token, endpoint, target string, mask int) {
	t.Helper()
	if _, err := a.store.Update(func(c *config.Config) {
		c.Token = token
		c.ServerURL = endpoint
		c.SendLANOnly = false
		c.DefaultTargetID = "and-default"
		c.SetRoute(target, mask, "")
	}); err != nil {
		t.Fatal(err)
	}
	listen(t, a)
	a.stunServers = []string{}
	a.includeLoopback = true
	a.startNetwork()
	t.Cleanup(func() {
		a.peerMu.Lock()
		a.clearInvitesLocked()
		a.netState.cancel()
		a.peerMu.Unlock()
		a.workers.Wait()
	})
	networkEventually(t, "peer online", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return a.netState.connected })
}
func manualRefresh(a *engine) {
	a.peerMu.Lock()
	req := command{Op: "refreshRelay", Session: a.netState.session, GroupEpoch: a.groupEpoch}
	a.peerMu.Unlock()
	a.relayCommand(req)
}
func TestManualOfflineDelivery(t *testing.T) {
	s := newMacRelayServer(t)
	a, left := testEngine(t)
	b, right := testEngine(t)
	src, dst := a.store.Get().DeviceID, b.store.Get().DeviceID
	registerPhone(t, s, dst)
	registerPhone(t, s, "and-default")
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	reverse := httputil.NewSingleHostReverseProxy(origin)
	reverse.Transport = s.client.Transport
	var pulls, queries, commits, deletes atomic.Int32
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, testPrefix+"/api/v1/relay/")
		switch {
		case path == "pending" || path == "outgoing":
			queries.Add(1)
		case strings.HasPrefix(path, "pull/"):
			pulls.Add(1)
		case strings.HasPrefix(path, "commit/"):
			commits.Add(1)
		case r.Method == "DELETE":
			deletes.Add(1)
		}
		reverse.ServeHTTP(w, r)
	}))
	t.Cleanup(recorder.Close)
	endpoint := recorder.URL + testPrefix
	isolatedPeer(t, a, s.token, endpoint, dst, config.Relay)
	send := func(name string) (string, string) {
		data := strings.Repeat(name, 3000)
		p := qaFile(t, filepath.Join(t.TempDir(), name), data)
		a.send(command{Op: "send", Kind: "files", Target: dst, Paths: []string{p}})
		w := waitForEvent(t, left, func(e event) bool { return e["event"] == "waiting" && e["id"] != "" })
		a.storeWait(command{Op: "storeWait", ID: w["id"].(string), Target: dst, StorageOffer: w["storageOffer"].(string)})
		ev := waitForEvent(t, left, func(e event) bool { return e["phase"] == "stored" })
		return ev["id"].(string), p
	}
	id, p := send("first.bin")
	if queries.Load() != 0 {
		t.Fatal("automatic query")
	}
	list := func() map[string]any {
		manualRefresh(a)
		e := waitForEvent(t, left, func(e event) bool { return e["event"] == "relayOutgoing" })
		rows := e["outgoing"].([]any)
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		return rows[0].(map[string]any)
	}
	first := list()
	second := list()
	if first["id"] == second["id"] || second["target"] != dst {
		t.Fatal("stale handle")
	}
	revoke := func(h string) { a.relayCommand(command{Op: "revokeRelay", ID: h, Session: 1}) }
	revoke(first["id"].(string))
	revoke("../other")
	revoke(second["id"].(string))
	revoke(second["id"].(string))
	end := waitForEvent(t, left, func(e event) bool { return e["phase"] == "cancelled" })
	if end["id"] != id || end["unconfirmed"] != true || deletes.Load() != 1 {
		t.Fatal(end, deletes.Load())
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	id, p = send("final.bin")
	list()
	isolatedPeer(t, b, s.token, endpoint, src, config.Relay)
	invite := func() string {
		ev := waitForEvent(t, right, func(e event) bool { return e["event"] == "relayInvites" && len(e["items"].([]any)) > 0 })
		return ev["items"].([]any)[0].(map[string]any)["id"].(string)
	}
	old := invite()
	b.chooseRelay(command{Op: "ignoreRelay", ID: old})
	manualRefresh(b)
	fresh := invite()
	b.chooseRelay(command{Op: "receiveRelay", ID: old})
	if old == fresh || pulls.Load() != 0 || commits.Load() != 0 || deletes.Load() != 1 {
		t.Fatal("unexpected receipt before selection")
	}
	for range 2 {
		b.chooseRelay(command{Op: "receiveRelay", ID: fresh})
	}
	ok := func(e event) bool { return e["phase"] == "success" }
	in := waitForEvent(t, right, ok)
	out := waitForEvent(t, left, ok)
	data, err := os.ReadFile(in["path"].(string))
	original, _ := os.ReadFile(p)
	if err != nil || !bytes.Equal(data, original) || len(data) == 0 || out["id"] != id || out["target"] != dst || out["route"] != "offline" || pulls.Load() != 1 || commits.Load() != 1 || deletes.Load() != 1 {
		t.Fatal("wrong offline delivery", err, in, out)
	}
	for _, peer := range []string{dst, "and-default"} {
		var pending struct{ Items []protocol.TransferMeta }
		s.api("relay/pending?device_id="+peer, &pending)
		if len(pending.Items) != 0 {
			t.Fatal("pending", pending.Items)
		}
	}
	t.Logf("offline delivery bytes=%d SHA256=%x pulls=%d commits=%d revokes=%d", len(data), sha256.Sum256(data), pulls.Load(), commits.Load(), deletes.Load())
}
