package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestConnectionValidationAndSecret(t *testing.T) {
	a, out := testEngine(t)
	before := a.store.Get()
	for _, raw := range []string{"ws://localhost", "https://", "http://:80/a", "https://u@localhost", "https://host/?", "https://host/#", "https://host?x=y", "http://host:0", "https://host:65536", "http://host/a b"} {
		if a.networkCommand(command{Op: "server", ServerURL: raw}) == nil {
			t.Errorf("accepted address %q", raw)
		}
	}
	for _, token := range []string{"a b", "a\nb", strings.Repeat("x", 1025), qaPairLink} {
		if a.networkCommand(command{Op: "server", Token: token}) == nil {
			t.Fatal("accepted invalid token")
		}
	}
	for _, op := range []string{"generateToken", "showToken"} {
		if err := a.networkCommand(command{Op: op, ID: "req"}); err != nil {
			t.Fatal(err)
		}
		e := out.next(t, "secret")
		if e["id"] != "req" || (e["token"] == before.Token) != (op == "showToken") || a.store.Get().Token != before.Token {
			t.Fatal("secret request modified group or used wrong correlation")
		}
	}
	// Simulate a read-only/offline volume by replacing a parent with a file.
	if err := os.Remove(before.ReceiveDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(before.ReceiveDir, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.networkCommand(command{Op: "server", ServerURL: " https://[::1]:8080/team/ ", SendLANOnly: new(bool)}); err != nil {
		t.Fatal(err)
	}
	a.emitNetworkLocked(command{})
	out.next(t, "devices")
	e := out.next(t, "network")
	data, _ := json.Marshal(e)
	if e["serverURL"] != "https://[::1]:8080/team" || e["sendLANOnly"] != false || e["relayMaxThreads"] != float64(6) || strings.Contains(string(data), before.Token) || e["qr"] != nil || e["uri"] != nil || a.store.Get().Token != before.Token {
		t.Fatal("bad or sensitive network snapshot")
	}
	for _, threads := range []int{-1, 0, 1, 12, 13} {
		if err := a.networkCommand(command{Op: "threads", RelayMaxThreads: threads}); (err == nil) != (threads >= 1 && threads <= 12) {
			t.Errorf("thread validation for %d", threads)
		}
	}
}

func TestConnectionRotationIsTransactional(t *testing.T) {
	a, out := testEngine(t)
	a.startNetwork()
	defer func() { a.netState.cancel(); a.workers.Wait() }()
	out.next(t, "network")
	old := a.netState.ctx
	original := a.store.Get()
	if _, err := a.store.Update(func(c *config.Config) { c.DefaultTargetID = "phone"; c.SetRoute("phone", 1, "") }); err != nil {
		t.Fatal(err)
	}
	a.send(command{Op: "send", Kind: "text", Target: "phone", Text: "never send"})
	defer a.cancelWait("")
	out.next(t, "waiting")
	req := command{Op: "server", Session: 1, Token: config.GenerateToken()}
	if err := os.Mkdir(a.store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if a.networkCommand(req) == nil || a.netState.ctx != old || a.groupEpoch != 0 || a.waiting == nil || a.store.Get().Token != original.Token || len(out) > 0 {
		t.Fatal("failed write changed live state")
	}
	if err := os.Remove(a.store.Path() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	a.sending = true
	if a.networkCommand(req) == nil {
		t.Fatal("group changed during transfer")
	}
	a.sending = false
	if err := a.networkCommand(req); err != nil {
		t.Fatal(err)
	}
	if a.waiting != nil || old.Err() == nil || a.store.Get().DefaultTargetID != "" || len(a.store.Get().Routes) != 0 {
		t.Fatal("old wait/session/target survived rotation")
	}
	if err := a.networkCommand(command{Op: "server", GroupEpoch: 1, Session: 2, Token: original.Token}); err != nil {
		t.Fatal(err)
	}
	a.acceptStatus(old, relay.Status{Connected: true, Devices: []protocol.DeviceInfo{{DeviceID: "ghost", Online: true}}})
	if a.networkCommand(req) == nil || a.netState.connected || len(a.netState.devices) > 0 || a.store.Get().GroupGeneration != 2 || a.groupEpoch != 2 || a.store.Get().DeviceID != original.DeviceID {
		t.Fatal("stale callback or command revived after A-B-A")
	}
	if err := a.networkCommand(command{Op: "server", Session: 3, GroupEpoch: 2, Token: original.Token}); err != nil || a.netState.session != 3 || a.groupEpoch != 2 {
		t.Fatal("same token restarted session")
	}
}

func TestMacRouteControls(t *testing.T) {
	a, out := testEngine(t)
	p, q := qaPhones()
	p.LANCertFP = strings.Repeat("ab", 32)
	id := p.DeviceID
	a.updatePeers([]protocol.DeviceInfo{p, q})
	out.next(t, "devices")
	for _, raw := range []string{"hostname:80", "10.0.0.1:0", "::1:80", "127.0.0.1:65536"} {
		if a.networkCommand(command{Op: "address", Target: id, Address: &raw}) == nil {
			t.Fatal("accepted bad address")
		}
	}
	addr := "[::1]:18443"
	if err := a.networkCommand(command{Op: "address", Target: id, Address: &addr}); err != nil {
		t.Fatal(err)
	}
	if r := a.store.Get().Routes[id]; r.Effective() != 0 || r.Fingerprint != p.LANCertFP || r.Address != addr {
		t.Fatal("address edit changed policy or missed pin")
	}
	for _, mask := range []int{-1, 0, 2, 4, 6, 8} {
		if a.networkCommand(command{Op: "route", Target: id, Mask: mask}) == nil {
			t.Fatalf("accepted %d without server", mask)
		}
	}
	if _, err := a.store.Update(func(c *config.Config) { c.ServerURL = "http://127.0.0.1:1"; c.SendLANOnly = false }); err != nil {
		t.Fatal(err)
	}
	for mask := 1; mask <= 7; mask++ {
		if err := a.networkCommand(command{Op: "route", Target: id, Mask: mask}); err != nil {
			t.Fatal(err)
		}
		c := a.store.Get()
		r := c.Routes[id]
		if r.Effective() != mask || !r.Pending() || r.Address != addr || r.Fingerprint != p.LANCertFP || c.Routes[q.DeviceID].Effective() != 0 || a.lanConfig().Allowed(id) != mask&1 {
			t.Fatalf("mask %d lost, misrouted or enabled WAN", mask)
		}
	}
	p.LANCertFP = strings.Repeat("cd", 32)
	a.updatePeers([]protocol.DeviceInfo{p, q})
	if _, ok := a.peers[id]; ok {
		t.Fatal("accepted discovery with wrong pin")
	}
	empty := ""
	if err := a.networkCommand(command{Op: "address", Target: id, Address: &empty}); err != nil {
		t.Fatal(err)
	}
	if r := a.store.Get().Routes[id]; r.Fingerprint != "" || r.Address != "" || r.Effective() != 7 {
		t.Fatal("clearing address altered policy")
	}
	if err := a.deviceCommand(command{Op: "hide", ID: id}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{id, "unknown", a.store.Get().DeviceID} {
		if a.networkCommand(command{Op: "route", Target: target, Mask: 1}) == nil {
			t.Fatal("edited hidden, missing or local peer")
		}
	}
}

func TestDisconnectedLANDelivery(t *testing.T) {
	a, _, out, in, l, r := pairedEngines(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer srv.Close()
	if _, err := a.store.Update(func(c *config.Config) {
		c.ServerURL = srv.URL
		c.Disconnect = true
		c.SendLANOnly = false
		c.SetRoute(r.DeviceID, 7, "")
	}); err != nil {
		t.Fatal(err)
	}
	uri, _ := a.pairURI(a.store.Get())
	if u, err := url.Parse(uri); err != nil || u.Query().Get("url") != "" {
		t.Fatal("pairing disclosed disconnected server")
	}
	data := strings.Repeat("isolated LAN payload", 512)
	path := qaFile(t, filepath.Join(t.TempDir(), "sample.bin"), data)
	a.send(command{Op: "send", Kind: "files", Target: r.DeviceID, Paths: []string{path}})
	_, sent := out.completed(t, "send", 1)
	pub, received := in.completed(t, "receive", 1)
	a.workers.Wait()
	paths := pub["paths"].([]any)
	actual, err := os.ReadFile(paths[0].(string))
	if err != nil || len(paths) != 1 || sent[0]["target"] != r.DeviceID || received[0]["target"] != l.DeviceID || sent[0]["route"] != "lan" || received[0]["route"] != "lan" || len(actual) != len(data) || sha256.Sum256(actual) != sha256.Sum256([]byte(data)) || requests.Load() != 0 {
		t.Fatal("unexpected LAN delivery or server access")
	}
	t.Logf("route=lan receiver=%s copies=%d bytes=%d sha256=%x", r.DeviceID, len(paths), len(actual), sha256.Sum256(actual))
}

func TestLimitFormCancelledOnDisconnect(t *testing.T) {
	a, out := testEngine(t)
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
			t.Error("request not canceled")
		}
	}))
	defer srv.Close()
	if _, err := a.store.Update(func(c *config.Config) { c.ServerURL = srv.URL }); err != nil {
		t.Fatal(err)
	}
	a.netState.ctx, a.netState.cancel = context.WithCancel(a.ctx)
	a.netState.limitsRead = true
	defer func() { a.netState.cancel(); a.workers.Wait() }()
	for _, r := range []command{{Op: "vpsSet", MB: math.MaxInt64, Hours: 1}, {Op: "vpsSet", MB: 50, Hours: math.MaxInt64}, {Op: "vpsSet", MB: 50, Hours: 0}} {
		if a.networkCommand(r) == nil {
			t.Fatal("invalid limits accepted")
		}
	}
	if err := a.networkCommand(command{Op: "vpsGet"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no limits read")
	}
	if err := a.networkCommand(command{Op: "disconnect"}); err != nil {
		t.Fatal(err)
	}
	a.netState.cancel()
	a.workers.Wait()
	out.next(t, "network")
	out.next(t, "devices")
	if len(out) != 0 || a.netState.limitsRead || a.networkCommand(command{Op: "vpsSet", MB: 50, Hours: 1}) == nil {
		t.Fatal("expired limits form reinstated")
	}
}

// No UDP discovery loop. A saved, pinned virtual LAN address must work after
// a fresh engine opens the persisted config. Removing it must stop fresh sends.
func TestMacManualLANAfterRestart(t *testing.T) {
	a, _, out, in, _, r := pairedEngines(t)
	addr := r.LANAddrs[0]
	if err := a.networkCommand(command{Op: "address", Target: r.DeviceID, Address: &addr}); err != nil {
		t.Fatal(err)
	}
	out.next(t, "network")
	out.next(t, "devices")
	b, events := testEngine(t)
	var err error
	b.store, err = config.NewStore(a.store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.startNetwork()
	stop := func() { b.peerMu.Lock(); b.netState.cancel(); b.peerMu.Unlock(); b.workers.Wait() }
	defer stop()
	events.next(t, "network")
	row := events.next(t, "devices")["devices"].([]any)[0].(map[string]any)
	if row["id"] != r.DeviceID || row["lanOnline"] != true || row["serverOnline"] != false {
		t.Fatal("manual LAN ping failed")
	}
	stop()
	for len(events) > 0 {
		<-events
	}
	b.send(command{Op: "send", Kind: "text", Target: r.DeviceID, Text: "verified endpoint"})
	_, sent := events.completed(t, "send", 1)
	pub, received := in.completed(t, "receive", 1)
	b.workers.Wait()
	if sent[0]["route"] != "lan" || sent[0]["target"] != r.DeviceID || received[0]["route"] != "lan" || pub["text"] != "verified endpoint" {
		t.Fatal("manual send was not delivered once over LAN")
	}
	empty := ""
	if err := b.networkCommand(command{Op: "address", Target: r.DeviceID, Address: &empty, Session: 1}); err != nil {
		t.Fatal(err)
	}
	events.next(t, "network")
	events.next(t, "devices")
	b.send(command{Op: "send", Kind: "text", Target: r.DeviceID, Text: "must wait"})
	events.next(t, "waiting")
	b.cancelWait("")
	if len(in) != 0 {
		t.Fatal("removed address remained live")
	}
}

func TestManualRefreshRejectsPreviousRound(t *testing.T) {
	a, out := testEngine(t)
	p, _ := qaPhones()
	token := a.store.Get().Token
	a.acceptDiscoveryLocked(0, token, []protocol.DeviceInfo{p})
	out.next(t, "devices")
	a.refreshDiscovery()
	out.next(t, "network")
	a.acceptDiscoveryLocked(0, token, []protocol.DeviceInfo{p})
	if len(a.peers) != 0 || len(a.refreshHints) != 1 || len(out) > 0 {
		t.Fatal("manual refresh restored a stale endpoint")
	}
	a.acceptDiscoveryLocked(1, token, nil)
	if row := out.next(t, "devices")["devices"].([]any)[0].(map[string]any); row["id"] != p.DeviceID || row["lanOnline"] != false {
		t.Fatal("offline identity was lost or still shown online")
	}
	a.networkChanged()
	if len(a.refreshHints) != 0 {
		t.Fatal("old addresses survived network switch")
	}
}

func TestMacNoWANFallbackWithServerEnabled(t *testing.T) {
	q := qaSetup(t)
	var accessed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accessed.Store(true)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	q.p.Online = true
	q.online()
	q.out.next(t, "devices")
	q.unavailable.Store(true)
	// A failed ping and explicit relay policy must never expose file content
	// to the configured endpoint. No background control client in this fixture.
	for _, mask := range []int{4, 7} {
		if _, err := q.a.store.Update(func(c *config.Config) {
			c.ServerURL = srv.URL
			c.SendLANOnly = false
			c.SetRoute(q.p.DeviceID, mask, "")
		}); err != nil {
			t.Fatal(err)
		}
		q.a.send(command{Op: "send", Target: q.p.DeviceID, Kind: "text", Text: "synthetic"})
		e := q.out.next(t, "waiting")
		q.a.workers.Wait()
		q.a.peerMu.Lock()
		pending := q.a.waiting != nil
		q.a.peerMu.Unlock()
		if e["storageOffer"] == nil || e["target"] != q.p.DeviceID || !pending || accessed.Load() || len(q.bodies) > 0 {
			t.Fatal("expected a wait without an automatic upload, fallback or delivery")
		}
		q.a.cancelWait(e["id"].(string))
		if q.out.next(t, "waiting")["id"] != "" || len(q.phases()) != 0 || accessed.Load() || len(q.bodies) > 0 {
			t.Fatal("sent after cancellation")
		}
	}
}
