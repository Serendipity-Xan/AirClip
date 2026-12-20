package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	initialBackoff    = 1 * time.Second
	maxBackoff        = 30 * time.Second
	lanWatchInterval  = 15 * time.Second
	wsReadDeadline    = 90 * time.Second
	wsWriteTimeout    = 15 * time.Second
	ackRequestTimeout = 15 * time.Second
	completedPullTTL  = 10 * time.Minute
	completedPullCap  = 256
)

// TransferIngestor consumes a pulled transfer body.
type TransferIngestor interface {
	Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error)
}

// Status summarizes the live VPS relay connection state for UI rendering.
type Status struct {
	Configured  bool
	Connected   bool
	OnlinePeers int
	Devices     []protocol.DeviceInfo
	LastError   string

	// A reconnect is asynchronous. A previously published list must never
	// be interpreted as a discovery in the next device group.
	deviceGeneration uint64
	deviceServer     string
	deviceGroup      string
}

func (s Status) ForDeviceGroup(c config.Config) Status {
	if s.deviceServer != "" && (s.deviceGeneration != c.GroupGeneration || s.deviceServer != c.ServerURL || c.Disconnect || s.deviceGroup != c.WindowsGroupKey()) {
		return Status{}
	}
	return s
}

// Options configures the VPS WebSocket & Relay client.
type Options struct {
	Platform           string // Defaults to Windows for existing desktop callers.
	Store              *config.Store
	GetConfig          func() config.Config
	GetLANAddrs        func() []string
	CertFP             string
	Ingestor           TransferIngestor
	GetClipboard       func(string, bool, config.Config) protocol.ClipboardSnapshot
	OnStatusChange     func(Status)
	OnRelayCommitted   func(protocol.TransferMeta)                                                          // Only NewSessionClient, after welcome.
	OnClipboardPull    func(context.Context, string, config.Config, func() bool) protocol.ClipboardSnapshot // Session-only Android request.
	OnClipboardSent    func(peer, kind string, size int, err error)                                         // One result per attempted live text/image response.
	Logf               func(format string, args ...any)
	P2PSTUNServers     []string      // nil uses p2p.DefaultSTUNServers; empty non-nil skips STUN (tests)
	P2PIncludeLoopback bool          // for local loopback tests only
	P2PPunchTimeout    time.Duration // optional override
}

// Transfer IDs are local to a relay. Keep the original scope across retries
// and reconnects without retaining the bearer token in the receipt cache.
type pullKey struct {
	server, from, to, id string
	group                [sha256.Size]byte
}

func newPullKey(server, token string, m protocol.TransferMeta) pullKey {
	return pullKey{
		server: strings.TrimRight(server, "/"), group: sha256.Sum256([]byte(token)),
		from: m.FromDeviceID, to: m.ToDeviceID, id: m.TransferID,
	}
}

// Client maintains the persistent VPS WebSocket signaling connection, periodic LAN IP reporting,
// and streaming relay pulls / offline acks.
type Client struct {
	controlOnly bool
	allowDirect func(config.Config, string) bool
	allowRelay  func(config.Config, protocol.TransferMeta) bool
	onInvite    func(protocol.TransferMeta)
	readTimeout time.Duration
	lanInterval time.Duration
	opts        Options
	httpClient  *http.Client

	mu                sync.RWMutex
	status            Status
	inFlightPull      map[pullKey]*relayPull // nil marks a legacy v1 pull
	completedPull     map[pullKey]time.Time
	clipboardRequests map[string]time.Time // accepted IDs survive WS reconnects
	clipboardSlots    chan struct{}

	reconfigCh chan struct{}
	cancelRun  context.CancelFunc
	wg         sync.WaitGroup
}

// NewClient creates a new VPS Relay client.
func NewClient(opts Options) *Client {
	if opts.Platform == "" {
		opts.Platform = protocol.PlatformWindows
	}
	if opts.GetLANAddrs == nil {
		opts.GetLANAddrs = func() []string { return nil }
	}
	transport := &http.Transport{
		Proxy: nil, // Ignore proxy environment variables.
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   relayPrefetch + 2,
	}
	return &Client{
		opts:        opts,
		readTimeout: wsReadDeadline,
		lanInterval: lanWatchInterval,
		// No overall client Timeout so large streamed files don't abort mid-download.
		httpClient:    &http.Client{Transport: transport},
		inFlightPull:  make(map[pullKey]*relayPull),
		completedPull: make(map[pullKey]time.Time),
		reconfigCh:    make(chan struct{}, 1),
	}
}

// NewControlClient only registers the device and tracks presence. Even if supplied,
// transfer and clipboard callbacks are never invoked. Use one client per identity,
// cancelling and closing it before starting the next one.
func NewControlClient(opts Options) *Client {
	c := NewClient(opts)
	c.controlOnly = true
	return c
}

// NewDirectClient keeps the presence-only allowlist, adding authenticated
// direct offers after welcome. No pending, pull, clipboard or relay handlers.
func NewDirectClient(opts Options, allow func(config.Config, string) bool) *Client {
	c := NewControlClient(opts)
	if opts.Store != nil && opts.Ingestor != nil {
		c.allowDirect = allow
	}
	return c
}

// Start launches the background connection loop.
func (c *Client) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	c.cancelRun = cancel
	c.wg.Add(1)
	go c.runLoop(ctx)
}

// Close terminates the relay client and waits for background goroutines to exit.
func (c *Client) Close() {
	if c.cancelRun != nil {
		c.cancelRun()
	}
	c.wg.Wait()
}

// NotifyConfigChanged signals the client to tear down any stale connection and reconnect immediately.
func (c *Client) NotifyConfigChanged() {
	cfg := c.opts.GetConfig()
	c.mu.RLock()
	for _, p := range c.inFlightPull {
		if p != nil && !p.allowed(cfg) {
			p.cancel()
		}
	}
	c.mu.RUnlock()
	select {
	case c.reconfigCh <- struct{}{}:
	default:
	}
}

// Status returns the latest connection status snapshot.
func (c *Client) Status() Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status.clone()
}

func (s Status) clone() Status {
	s.Devices = slices.Clone(s.Devices)
	for i := range s.Devices {
		s.Devices[i].LANAddrs = slices.Clone(s.Devices[i].LANAddrs)
	}
	return s
}

func (c *Client) logf(format string, args ...any) {
	if c.opts.Logf != nil {
		c.opts.Logf(format, args...)
	}
}

func (c *Client) setStatus(next Status) {
	c.mu.Lock()
	c.status = next
	c.mu.Unlock()
	if c.opts.OnStatusChange != nil {
		c.opts.OnStatusChange(next.clone())
	}
}

func (c *Client) runLoop(ctx context.Context) {
	defer c.wg.Done()
	if c.controlOnly {
		defer func() {
			c.mu.Lock()
			c.status = Status{}
			c.mu.Unlock()
		}()
	}
	backoff := initialBackoff

	for {
		if ctx.Err() != nil {
			return
		}

		// Drain before taking the snapshot so an update during GetConfig is preserved.
		select {
		case <-c.reconfigCh:
			backoff = initialBackoff
		default:
		}
		cfg := c.opts.GetConfig()
		if cfg.Disconnect || strings.TrimSpace(cfg.ServerURL) == "" || strings.TrimSpace(cfg.Token) == "" {
			c.setStatus(Status{
				Configured: false,
				Connected:  false,
			})
			select {
			case <-ctx.Done():
				return
			case <-c.reconfigCh:
				backoff = initialBackoff
				continue
			case <-time.After(5 * time.Second):
				continue
			}
		}

		sessionCtx, sessionCancel := context.WithCancel(ctx)
		watchDone := make(chan struct{})
		var reconfigTriggered bool
		go func() {
			defer close(watchDone)
			select {
			case <-c.reconfigCh:
				reconfigTriggered = true
				sessionCancel()
			case <-sessionCtx.Done():
			}
		}()

		wasConnected, err := c.runSession(ctx, sessionCtx, cfg)
		sessionCancel()
		<-watchDone // An old watcher must never consume the next session's signal.

		if ctx.Err() != nil {
			return
		}
		if reconfigTriggered {
			if c.controlOnly && wasConnected {
				c.setStatus(Status{Configured: true})
			}
			backoff = initialBackoff
			continue
		}
		if wasConnected {
			backoff = initialBackoff
		}

		errMsg := ""
		if err != nil {
			errMsg = err.Error()
			if c.controlOnly {
				// A server can echo arbitrary text (including credentials) in a close frame.
				errMsg = "服务器连接中断"
				if errors.Is(err, errUnauthorized) {
					errMsg = "服务器认证失败，请检查组密钥"
				}
			}
			c.logf("relay session ended: %s", errMsg)
		}
		c.setStatus(Status{
			Configured: true,
			Connected:  false,
			LastError:  errMsg,
		})

		select {
		case <-ctx.Done():
			return
		case <-c.reconfigCh:
			backoff = initialBackoff
		case <-time.After(backoff):
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

var errUnauthorized = errors.New("relay authentication failed")

// BuildWSURL converts an HTTP(S) server_url into its /api/v1/ws WebSocket URL.
func BuildWSURL(serverURL string) (string, error) {
	raw := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if raw == "" {
		return "", errors.New("server_url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse server_url: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported server_url scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/ws"
	return u.String(), nil
}

func (c *Client) runSession(clientCtx, ctx context.Context, cfg config.Config) (bool, error) {
	wsURL, err := BuildWSURL(cfg.ServerURL)
	if err != nil {
		return false, err
	}

	dialer := websocket.Dialer{
		Proxy:            nil, // Ignore proxy environment variables.
		HandshakeTimeout: 15 * time.Second,
	}
	// Gorilla's handshake timeout bounds ReadResponse, but cancelling DialContext
	// alone cannot interrupt that read. Bind the raw socket to the session (not
	// Gorilla's shorter-lived dial context), including TLS and HTTP upgrade.
	var stopClose func() bool
	dialer.NetDialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(dialCtx, network, addr)
		if err == nil {
			stopClose = context.AfterFunc(ctx, func() { _ = raw.Close() })
		}
		return raw, err
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+cfg.Token)
	if !c.controlOnly || c.allowRelay != nil {
		headers.Set("X-AirClip-Relay", "2")
	}

	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if stopClose != nil {
		defer stopClose()
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if c.controlOnly && resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return false, errUnauthorized
		}
		return false, fmt.Errorf("ws dial %s: %w", wsURL, err)
	}
	var lanWG sync.WaitGroup
	defer lanWG.Wait()
	defer conn.Close()

	if err := ctx.Err(); err != nil {
		return false, err
	}

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
		return conn.WriteJSON(v)
	}

	_ = conn.SetReadDeadline(time.Now().Add(c.readTimeout))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(c.readTimeout))
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(wsWriteTimeout))
	})

	initialLAN := c.opts.GetLANAddrs()
	if initialLAN == nil {
		initialLAN = []string{}
	}
	hello := protocol.WSHello{
		Type:      "hello",
		DeviceID:  cfg.DeviceID,
		Name:      cfg.DeviceName,
		Platform:  c.opts.Platform,
		LANAddrs:  initialLAN,
		LANCertFP: c.opts.CertFP,
	}
	if err := writeJSON(hello); err != nil {
		return false, fmt.Errorf("send hello: %w", err)
	}

	// Clipboard requests and the LAN watcher expire with this socket, even
	// while runSession is waiting for the watcher to shut down.
	socketCtx, cancelSocket := context.WithCancel(ctx)
	defer cancelSocket()
	lanWG.Go(func() {
		lastAddrs := append([]string(nil), initialLAN...)
		ticker := time.NewTicker(c.lanInterval)
		defer ticker.Stop()
		for {
			select {
			case <-socketCtx.Done():
				return
			case <-ticker.C:
				curr := c.opts.GetLANAddrs()
				if curr == nil {
					curr = []string{}
				}
				if slices.Equal(curr, lastAddrs) {
					continue
				}
				update := protocol.WSUpdateLAN{
					Type:      "update_lan",
					LANAddrs:  curr,
					LANCertFP: c.opts.CertFP,
				}
				if err := writeJSON(update); err != nil {
					_ = conn.Close() // Unblock the reader so the session can reconnect.
					return
				}
				lastAddrs = append([]string(nil), curr...)
				c.logf("updated LAN addresses count=%d", len(curr))
			}
		}
	})

	connected := false
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return connected, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(c.readTimeout))

		if err := ctx.Err(); err != nil {
			return connected, err
		}
		if c.controlOnly {
			// Keep presence independent of optional payloads. Only an explicit
			// session can inspect invitations, never pull them from this loop.
			var msg struct {
				Type         string                `json:"type"`
				Devices      []protocol.DeviceInfo `json:"devices"`
				SessionID    string                `json:"session_id"`
				RequestID    string                `json:"request_id"`
				ToDeviceID   string                `json:"to_device_id"`
				FromDeviceID string                `json:"from_device_id"`
				Candidates   []string              `json:"candidates"`
			}
			if json.Unmarshal(payload, &msg) != nil {
				continue
			}
			if msg.Type == "welcome" || connected && msg.Type == "devices_updated" {
				connected = true
				c.publishDeviceList(cfg, msg.Devices)
			}
			if connected && c.allowRelay != nil && (msg.Type == "welcome" || msg.Type == "incoming_transfer" || msg.Type == "relay_committed") {
				c.sessionMessage(cfg, payload)
			} else if connected && msg.Type == "clipboard_pull_request" && c.clipboardSlots != nil && (msg.ToDeviceID == "" || msg.ToDeviceID == cfg.DeviceID) {
				c.requestClipboard(socketCtx, cfg, msg.RequestID, msg.FromDeviceID)
			} else if connected && msg.Type == "p2p_offer" && msg.SessionID != "" && len(msg.Candidates) > 0 && c.allowDirect != nil && c.allowDirect(cfg, msg.FromDeviceID) {
				c.answerDirect(clientCtx, cfg, protocol.WSServerMessage{SessionID: msg.SessionID, FromDeviceID: msg.FromDeviceID, Candidates: msg.Candidates}, writeJSON)
			}
			continue
		}

		var msg protocol.WSServerMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			c.logf("ignore malformed ws message: %v", err)
			continue
		}

		if msg.Type == "welcome" || msg.Type == "devices_updated" {
			markRosterPresence(payload, msg.Devices)
		}
		switch msg.Type {
		case "welcome":
			connected = true
			c.publishDeviceList(cfg, msg.Devices)
			if len(msg.PendingItems) > 0 {
				items := append([]protocol.TransferMeta(nil), msg.PendingItems...)
				c.wg.Go(func() { c.drainPendingItems(ctx, cfg, items) })
			}

		case "devices_updated":
			c.publishDeviceList(cfg, msg.Devices)

		case "incoming_transfer":
			if msg.Transfer != nil {
				tr := *msg.Transfer
				if tr.RelayV == 2 {
					// A WS reconnect must not tear down a resumable HTTP pull.
					c.wg.Add(1)
					go func() {
						defer c.wg.Done()
						c.pullTransfer(clientCtx, cfg, tr)
					}()
				} else {
					c.wg.Go(func() { c.pullTransfer(ctx, cfg, tr) })
				}
			}

		case "p2p_offer":
			if msg.SessionID != "" {
				c.answerDirect(clientCtx, cfg, msg, writeJSON)
			}

		case "clipboard_pull_request":
			if c.allowRelay != nil {
				if connected && c.clipboardSlots != nil && (msg.ToDeviceID == "" || msg.ToDeviceID == cfg.DeviceID) {
					c.requestClipboard(socketCtx, cfg, msg.RequestID, msg.FromDeviceID)
				}
			} else if msg.RequestID != "" {
				reqID := msg.RequestID
				go c.handleClipboardPullRequest(clientCtx, cfg, reqID, msg.FromDeviceID)
			}
		}
	}
}

// The protocol's bool defaults to false for omitted/null fields. Preserve the
// distinction for display without changing the transport or routing model.
func markRosterPresence(payload []byte, devices []protocol.DeviceInfo) {
	var msg struct {
		Devices []struct {
			Online *bool `json:"online"`
		} `json:"devices"`
	}
	if len(devices) == 0 || json.Unmarshal(payload, &msg) != nil || len(msg.Devices) != len(devices) {
		return
	}
	for i, d := range msg.Devices {
		devices[i].PublicKnown = d.Online != nil
	}
}

func (c *Client) publishDevices(selfID string, devices []protocol.DeviceInfo) {
	c.publishDeviceList(config.Config{DeviceID: selfID}, devices)
}

func (c *Client) publishDeviceList(cfg config.Config, devices []protocol.DeviceInfo) {
	c.setStatus(Status{
		Configured:       true,
		Connected:        true,
		OnlinePeers:      countOnlinePeers(devices, cfg.DeviceID),
		Devices:          devices,
		deviceGeneration: cfg.GroupGeneration,
		deviceServer:     cfg.ServerURL,
		deviceGroup:      cfg.WindowsGroupKey(),
	})
}

func countOnlinePeers(devices []protocol.DeviceInfo, selfID string) int {
	n := 0
	for _, d := range devices {
		if d.Online && d.DeviceID != selfID {
			n++
		}
	}
	return n
}

func (c *Client) drainPendingItems(ctx context.Context, cfg config.Config, items []protocol.TransferMeta) {
	for _, tr := range items {
		if ctx.Err() != nil {
			return
		}
		c.pullTransfer(ctx, cfg, tr)
	}
}

func (c *Client) pullTransfer(ctx context.Context, cfg config.Config, meta protocol.TransferMeta) {
	generation := cfg.GroupGeneration
	meta.GroupGeneration = &generation
	if generation != c.opts.GetConfig().GroupGeneration {
		return
	}
	if c.allowRelay != nil {
		if !validInvitation(meta, cfg.DeviceID) || !c.relayAllowed(cfg, meta) {
			return
		}
		if meta.RelayV != 2 {
			if err := c.receiveFor(ctx, cfg, meta); err != nil {
				c.logf("receive relay %s: %v", meta.TransferID, err)
			}
			return
		}
		// Keep the Windows V2 task and its explicit retry control.
	}
	if meta.RelayV >= 2 && !validRelayMeta(meta, cfg.DeviceID) {
		c.logf("ignore invalid relay metadata %q", meta.TransferID)
		return
	}
	if !c.opts.GetConfig().Accept(meta.FromDeviceID, meta.BatchID, meta.BatchTotal, config.Relay) {
		if c.opts.Store == nil {
			return
		}
		_ = c.opts.Store.SyncRoutes(ctx)
		now := c.opts.GetConfig()
		if now.Token != cfg.Token || now.ServerURL != cfg.ServerURL || !now.Accept(meta.FromDeviceID, meta.BatchID, meta.BatchTotal, config.Relay) {
			return
		}
	}
	if meta.TransferID == "" {
		return
	}

	key := newPullKey(cfg.ServerURL, cfg.Token, meta)
	c.mu.Lock()
	if _, dup := c.inFlightPull[key]; dup {
		c.mu.Unlock()
		return
	}
	if ts, done := c.completedPull[key]; done {
		if time.Since(ts) < completedPullTTL {
			c.mu.Unlock()
			if meta.Mode == protocol.ModeOffline {
				c.ackOfflineTransfer(cfg, meta.TransferID)
			}
			return
		}
		delete(c.completedPull, key)
	}
	var p *relayPull
	if meta.RelayV == 2 {
		p = newRelayPull(ctx, c, cfg, meta)
	}
	c.inFlightPull[key] = p
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.inFlightPull, key)
		c.mu.Unlock()
	}()

	if tracker, ok := c.opts.Ingestor.(protocol.ReceiveTracker); ok {
		defer tracker.BeginReceive(meta)()
	}
	if p != nil {
		p.run()
		return
	}

	pullURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/relay/pull/" + url.PathEscape(meta.TransferID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pullURL, nil)
	if err != nil {
		c.logf("build pull request %s: %v", meta.TransferID, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logf("pull transfer %s failed: %v", meta.TransferID, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		c.logf("pull transfer %s status %d: %s", meta.TransferID, resp.StatusCode, strings.TrimSpace(string(body)))
		return
	}

	// Fill any missing metadata fields from response X-AirClip-* headers if present.
	if hdrMeta, err := protocol.ParseTransferMetaFromHeaders(resp.Header, meta.Mode); err == nil {
		if meta.BatchID == "" {
			meta.BatchID = hdrMeta.BatchID
		}
		if meta.BatchTotal < 1 {
			meta.BatchTotal = hdrMeta.BatchTotal
		}
		if meta.Filename == "" {
			meta.Filename = hdrMeta.Filename
		}
		if meta.FromDeviceName == "" {
			meta.FromDeviceName = hdrMeta.FromDeviceName
		}
		if meta.Kind == "" {
			meta.Kind = hdrMeta.Kind
		}
		if meta.SyncSource == "" && hdrMeta.SyncSource != "" {
			meta.SyncSource = hdrMeta.SyncSource
		}
	}
	if meta.Mode == "" {
		meta.Mode = protocol.ModeStream
	}

	task := transfer.Incoming(meta)
	ctx, cancel := task.Bind(ctx)
	defer cancel()
	stop := task.Sync(ctx, c.httpClient, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/relay/control", cfg.Token)
	defer stop()
	_, err = c.opts.Ingestor.Ingest(meta, task.Reader(ctx, resp.Body))
	task.Finish(err == nil)
	if err != nil {
		if task.State() == transfer.Cancelled && meta.Mode == protocol.ModeOffline {
			c.ackOfflineTransfer(cfg, meta.TransferID)
		}
		c.logf("ingest relay transfer %s failed: %v", meta.TransferID, err)
		return
	}

	c.recordCompletedPull(key)
	if meta.Mode == protocol.ModeOffline {
		c.ackOfflineTransfer(cfg, meta.TransferID)
	}
}

func (c *Client) recordCompletedPull(key pullKey) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completedPull[key] = now
	if len(c.completedPull) > completedPullCap {
		for id, ts := range c.completedPull {
			if now.Sub(ts) >= completedPullTTL {
				delete(c.completedPull, id)
			}
		}
		if len(c.completedPull) > completedPullCap {
			for id := range c.completedPull {
				delete(c.completedPull, id)
				if len(c.completedPull) <= completedPullCap/2 {
					break
				}
			}
		}
	}
}

func (c *Client) ackOfflineTransfer(cfg config.Config, transferID string) {
	ackCtx, cancel := context.WithTimeout(context.Background(), ackRequestTimeout)
	defer cancel()

	ackURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/relay/ack/" + url.PathEscape(transferID)
	req, err := http.NewRequestWithContext(ackCtx, http.MethodDelete, ackURL, nil)
	if err != nil {
		c.logf("build ack request %s: %v", transferID, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logf("ack transfer %s failed: %v", transferID, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.logf("ack transfer %s unexpected status %d", transferID, resp.StatusCode)
	}
}

func (c *Client) handleClipboardPullRequest(ctx context.Context, cfg config.Config, requestID, peer string) {
	// A queued invitation belongs to its authenticated WebSocket session.
	// Do not read a new group's clipboard or post its contents to the old URL.
	current := func() (config.Config, bool) {
		now := c.opts.GetConfig()
		return now, ctx.Err() == nil && !now.Disconnect && now.ServerURL != "" && now.ServerURL == cfg.ServerURL &&
			now.Token != "" && now.Token == cfg.Token && now.DeviceID == cfg.DeviceID && now.GroupGeneration == cfg.GroupGeneration
	}
	auth, ok := current()
	if !ok {
		return
	}
	snap := protocol.ClipboardSnapshot{Kind: "empty", Message: "电脑剪贴板为空"}
	if c.opts.GetClipboard != nil {
		snap = c.opts.GetClipboard(peer, false, auth)
	}
	now, ok := current()
	if !ok || (len(snap.Body) != 0 && (now.Hidden(peer) || now.Allowed(peer)&config.Relay == 0)) {
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if err := c.postClipboard(reqCtx, cfg, requestID, peer, snap, nil); err != nil {
		c.logf("post clipboard pull response %s failed: %v", requestID, err)
	}
}

// Keep bytes.Reader's WriteTo and automatic HTTP replay off the session path.
// RoundTrip may return a response while the transport is still reading.
type clipboardBody struct {
	src      *bytes.Reader
	allowed  func() bool
	complete atomic.Bool
}

func (b *clipboardBody) Read(p []byte) (int, error) {
	if b.src == nil || !b.allowed() {
		b.src = nil
		return 0, errors.New("剪贴板回传授权已失效")
	}
	n, err := b.src.Read(p[:min(len(p), 32<<10)])
	if b.src.Len() == 0 {
		b.complete.Store(true)
	}
	return n, err
}

func (c *Client) postClipboard(ctx context.Context, cfg config.Config, requestID, peer string, snap protocol.ClipboardSnapshot, allowed func() bool) error {
	postURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/clipboard/pull/" + url.PathEscape(requestID)
	src := bytes.NewReader(snap.Body)
	var body io.Reader = src
	var guarded *clipboardBody
	if allowed != nil && len(snap.Body) != 0 {
		guarded = &clipboardBody{src: src, allowed: allowed}
		body = guarded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	if allowed != nil {
		req.Header.Set(protocol.HeaderFromID, cfg.DeviceID)
		req.Header.Set(protocol.HeaderToID, peer)
	}
	req.Header.Set(protocol.HeaderKind, snap.Kind)
	if snap.MimeType != "" {
		req.Header.Set(protocol.HeaderMime, snap.MimeType)
		req.Header.Set("Content-Type", snap.MimeType)
	}
	if snap.Filename != "" {
		req.Header.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(snap.Filename))
	}
	if snap.Message != "" {
		req.Header.Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(snap.Message))
	}
	req.ContentLength = int64(len(snap.Body))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("剪贴板回传未确认：HTTP %d", resp.StatusCode)
	}
	if guarded != nil && !guarded.complete.Load() {
		return errors.New("剪贴板回传正文未完整读取")
	}
	if c.clipboardSlots != nil {
		var ack struct {
			OK bool `json:"ok"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&ack) != nil || !ack.OK {
			return errors.New("剪贴板回传未确认")
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	}
	return nil
}

func (c *Client) answerDirect(clientCtx context.Context, cfg config.Config, msg protocol.WSServerMessage, writeJSON func(any) error) {
	sessionID := msg.SessionID
	fromID := msg.FromDeviceID
	// Check file permissions after the encrypted FILE_START can carry
	// a more recent policy. This offer alone admits no file data.
	if fromID == "" || fromID == cfg.DeviceID || c.opts.GetConfig().Disconnect {
		return
	}
	remoteCandidates := append([]string(nil), msg.Candidates...)
	generation := cfg.GroupGeneration
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		getConfig := c.opts.GetConfig
		if c.allowDirect != nil {
			if !c.allowDirect(cfg, fromID) {
				return
			}
			getConfig = c.opts.Store.Network
		}
		// HandleOffer emits a redacted terminal event. Transport errors can
		// include paths, addresses or private WebSocket details.
		_ = p2p.HandleOffer(clientCtx, p2p.OfferOptions{
			Store:            c.opts.Store,
			GetConfig:        getConfig,
			SessionID:        sessionID,
			Token:            cfg.Token,
			FromDeviceID:     fromID,
			GroupGeneration:  &generation,
			RemoteCandidates: remoteCandidates,
			SendAnswer: func(sid string, candidates []string) error {
				if c.allowDirect != nil && !c.allowDirect(cfg, fromID) {
					return context.Canceled
				}
				if candidates == nil {
					candidates = []string{}
				}
				return writeJSON(protocol.WSP2PAnswer{
					Type:       "p2p_answer",
					SessionID:  sid,
					Candidates: candidates,
				})
			},
			ControlURL:      strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/relay/control",
			Ingestor:        c.opts.Ingestor,
			STUNServers:     c.opts.P2PSTUNServers,
			IncludeLoopback: c.opts.P2PIncludeLoopback,
			PunchTimeout:    c.opts.P2PPunchTimeout,
			Logf:            c.opts.Logf,
		})
	}()
}
