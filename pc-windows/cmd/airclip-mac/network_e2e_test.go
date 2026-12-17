package main

import (
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestMacNetworkEndToEnd(t *testing.T) {
	s := newMacRelayServer(t)
	home := t.TempDir()
	path := filepath.Join(home, "config.json")
	cfg := config.DefaultConfig()
	cfg.DeviceName = "loopback"
	cfg.Token = s.wrongToken
	cfg.MacNetworkInitialized = true
	cfg.ServerURL = s.proxy
	cfg.Disconnect = true
	cfg.SendLANOnly = false
	cfg.AutoSyncClipboardText, cfg.AutoSyncClipboardImage = true, true // obsolete flags must not enable content traffic
	if err := config.SaveToPath(path, cfg); err != nil {
		t.Fatal(err)
	}
	p := startMacProcess(t, home, s.token, s.wrongToken)
	p.wait("startup", func(e networkEvent) bool { return e.Event == "network" })
	if p.state.ServerURL != s.proxy || p.state.SendLANOnly || !p.state.Disconnected || p.state.Connected || s.count("requests") != 0 {
		t.Fatal("startup changed saved network preferences or contacted a disconnected server")
	}
	cert, err := lan.LoadOrCreateCert(home)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := peer.Update(func(c *config.Config) {
		c.DeviceName = cfg.DeviceName
		c.ServerURL = s.base
		c.Token = s.token
	})
	if err != nil {
		t.Fatal(err)
	}
	id, macID := other.DeviceID, cfg.DeviceID
	windows := relay.NewClient(relay.Options{Store: peer, GetConfig: peer.Network, GetLANAddrs: func() []string { return nil }, P2PSTUNServers: []string{}})
	windows.Start(t.Context())
	t.Cleanup(windows.Close)
	if d := s.device(id, true); d.Platform != protocol.PlatformWindows {
		t.Fatal("default relay client no longer registers as Windows")
	}
	// A genuine 401 from the backend must leave the helper offline, and
	// correcting the token must wake it immediately without a restart.
	p.request("reconnect", "network", nil)
	networkEventually(t, "rejected WebSocket handshake", func() bool { return s.count("unauthorized") > 0 })
	p.request("vpsGet", "error", nil)
	if p.state.Connected || s.count("received welcome") > 0 {
		t.Fatal("invalid token produced a live session")
	}
	epoch := p.state.GroupEpoch
	p.request("server", "network", event{"serverURL": s.proxy, "token": s.token, "disconnected": false, "sendLANOnly": false})
	if p.state.GroupEpoch == epoch {
		t.Fatal("saving a new token did not change the group epoch")
	}
	p.waitConnected(true)
	if d := s.device(macID, true); d.Platform != protocol.PlatformMacOS || d.Name != cfg.DeviceName || d.LANCertFP != cert.Fingerprint {
		t.Fatal("wrong platform, identity, or certificate in server registry")
	}
	p.waitPeer(id, true, -1, 0)
	networkEventually(t, "heartbeat", func() bool { return s.count("pong") > 0 })
	session := p.state.Session
	p.request("rename", "network", event{"text": "loopback-renamed"})
	p.wait("renamed session", func(e networkEvent) bool { return e.Event == "network" && e.Session != session && e.Connected })
	if d := s.device(macID, true); d.Name != "loopback-renamed" || d.LANCertFP != cert.Fingerprint {
		t.Fatal("rename lost the original device identity")
	}
	p.waitPeer(id, true, -1, 0)
	handshakes := s.count("GET ws")
	p.request("threads", "network", event{"relayMaxThreads": 9})
	p.request("limits", "error", event{"lanPort": 65536, "cacheDays": 7, "cacheMB": 2048})
	p.request("limits", "network", event{"lanPort": cfg.LANPort, "cacheDays": 9, "cacheMB": 2048})
	p.request("alias", "network", event{"target": id, "text": "local-alias"})
	p.request("route", "network", event{"target": id, "mask": 5})
	syncPeer := func(want int) {
		t.Helper()
		networkEventually(t, "peer policy", func() bool {
			if err := peer.SyncRoutes(t.Context()); err != nil {
				t.Fatal(err)
			}
			r := peer.Get().Routes[macID]
			return r.Effective() == want && r.Conflict == 0
		})
	}
	syncPeer(5)
	limits := event{"mb": 75, "hours": 3}
	reads := s.count("GET server/config")
	p.request("vpsSet", "error", limits)
	if r := p.request("vpsGet", "vps", nil); r.MB != 50 || r.Hours != 2 {
		t.Fatal("unexpected initial server limits")
	}
	p.request("vpsSet", "error", event{"mb": 49, "hours": 3})
	if r := p.request("vpsSet", "vps", limits); r.MB != 75 || r.Hours != 3 {
		t.Fatal("wrong saved server limits")
	}
	if s.count("GET ws") != handshakes || s.count("PUT server/config") != 1 || s.count("GET server/config") != reads+2 {
		t.Fatal("unexpected reconnect or missing server limit readback")
	}

	p.request("disconnect", "network", nil)
	s.device(macID, false)
	if !p.state.Disconnected || p.state.Connected || p.state.ServerURL != s.proxy {
		t.Fatal("disconnect must retain server settings")
	}
	before := s.count("requests")
	p.request("vpsGet", "error", nil)
	p.request("route", "network", event{"target": id, "mask": 3})
	p.waitPeer(id, false, 3, 0)
	// Force a concurrent edit without depending on the speed of the host clock.
	_, err = peer.Update(func(c *config.Config) {
		c.SetRoute(macID, 7, "")
		r := c.Routes[macID]
		r.At = 0
		c.Routes[macID] = r
	})
	if err != nil {
		t.Fatal(err)
	}
	syncPeer(7)
	var saved protocol.RelayPushResponse
	s.api("relay/push", &saved, id, macID)
	if saved.Mode != "offline" || saved.TransferID == "" {
		t.Fatal("offline fixture was not queued")
	}
	time.Sleep(1500 * time.Millisecond) // longer than relay's first retry interval
	if s.count("requests") != before {
		t.Fatal("helper made a request while disconnected")
	}
	p.request("reconnect", "network", nil)
	p.waitConnected(true)
	p.waitPeer(id, true, 3, 7)
	p.request("resolve", "network", event{"target": id, "mask": 5})
	syncPeer(5)
	p.request("vpsSet", "error", limits) // the old form must no longer authorize a write
	if s.count("pending welcome") == 0 {
		t.Fatal("server did not announce the queued fixture")
	}
	s.notify("relay/push", "incoming_transfer", id, macID)
	s.notify("clipboard/pull", "clipboard_pull_request", id, macID)
	s.notify("p2p/offer", "p2p_offer", id, macID)

	// Keep the recorder alive while the actual server is down, so retries and a
	// fresh handshake after restart are independently observable.
	handshakes = s.count("GET ws")
	s.stop()
	p.waitConnected(false)
	networkEventually(t, "retry while service is down", func() bool { return s.count("GET ws") > handshakes })
	s.start()
	p.waitConnected(true)
	s.device(macID, true)
	p.waitPeer(id, true, 5, 0)
	var got protocol.ServerConfigResponse
	s.api("server/config", &got)
	if got.MaxOfflineFileBytes != 75<<20 || got.OfflineTTLSeconds != 10800 || got.MaxOfflineTotalBytes <= got.MaxOfflineFileBytes {
		t.Fatal("server limits did not survive restart")
	}
	p.stop()
	s.device(macID, false)
	persisted, err := config.LoadFromPath(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ServerURL != s.proxy || persisted.Token != s.token || persisted.SendLANOnly || persisted.Disconnect || persisted.Routes[id].Effective() != 5 || persisted.Aliases[id] != "local-alias" || persisted.CacheRetentionDays != 9 {
		t.Fatal("wrong network preferences on disk")
	}
	p = startMacProcess(t, home, s.token, s.wrongToken)
	p.waitConnected(true)
	p.waitPeer(id, true, 5, 0)
	if p.state.DeviceID != macID || p.state.ServerURL != s.proxy || p.state.SendLANOnly || p.state.RelayMaxThreads != 9 || s.device(macID, true).LANCertFP != cert.Fingerprint {
		t.Fatal("helper did not restore preferences or identity")
	}
	windows.Close()
	p.waitPeer(id, false, 5, 0)
	p.stop()
	s.device(macID, false)
	var pending struct{ Items []protocol.TransferMeta }
	s.api("relay/pending?device_id="+url.QueryEscape(macID), &pending)
	if len(pending.Items) != 1 || pending.Items[0].TransferID != saved.TransferID || s.count("PUT server/config") != 1 {
		t.Fatal("pending fixture or server limits changed unexpectedly")
	}
	s.mu.Lock()
	t.Logf("helper traffic (no payloads): %v", s.counts)
	s.mu.Unlock()
}
