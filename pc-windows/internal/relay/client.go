package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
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
}

// Options configures the VPS WebSocket & Relay client.
type Options struct {
	Store              *config.Store
	GetConfig          func() config.Config
	GetLANAddrs        func() []string
	CertFP             string
	Ingestor           TransferIngestor
	GetClipboard       func(string, bool, config.Config) protocol.ClipboardSnapshot
	OnStatusChange     func(Status)
	Logf               func(format string, args ...any)
	P2PSTUNServers     []string      // nil uses p2p.DefaultSTUNServers; empty non-nil skips STUN (tests)
	P2PIncludeLoopback bool          // for local loopback tests only
	P2PPunchTimeout    time.Duration // optional override
}

// Client maintains the persistent VPS WebSocket signaling connection, periodic LAN IP reporting,
// and streaming relay pulls / offline acks.
type Client struct {
	opts       Options
	httpClient *http.Client

	mu            sync.RWMutex
	status        Status
	inFlightPull  map[string]*relayPull // nil marks a legacy v1 pull
	completedPull map[string]time.Time

	reconfigCh chan struct{}
	cancelRun  context.CancelFunc
	wg         sync.WaitGroup
}

// NewClient creates a new VPS Relay client.
func NewClient(opts Options) *Client {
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
		opts: opts,
		// No overall client Timeout so large streamed files don't abort mid-download.
		httpClient:    &http.Client{Transport: transport},
		inFlightPull:  make(map[string]*relayPull),
		completedPull: make(map[string]time.Time),
		reconfigCh:    make(chan struct{}, 1),
	}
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
	out := c.status
	out.Devices = append([]protocol.DeviceInfo(nil), c.status.Devices...)
	return out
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
		c.opts.OnStatusChange(next)
	}
}

func (c *Client) runLoop(ctx context.Context) {
	defer c.wg.Done()
	backoff := initialBackoff

	for {
		if ctx.Err() != nil {
			return
		}

		cfg := c.opts.GetConfig()
		if strings.TrimSpace(cfg.ServerURL) == "" || strings.TrimSpace(cfg.Token) == "" {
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

		// Drain any pending reconfig signal before dialing.
		select {
		case <-c.reconfigCh:
		default:
		}

		sessionCtx, sessionCancel := context.WithCancel(ctx)
		var reconfigTriggered atomic.Bool
		go func() {
			select {
			case <-c.reconfigCh:
				reconfigTriggered.Store(true)
				sessionCancel()
			case <-sessionCtx.Done():
			}
		}()

		wasConnected, err := c.runSession(ctx, sessionCtx, cfg)
		sessionCancel()

		if ctx.Err() != nil {
			return
		}
		if reconfigTriggered.Load() {
			backoff = initialBackoff
			continue
		}
		if wasConnected {
			backoff = initialBackoff
		}

		errMsg := ""
		if err != nil {
			errMsg = err.Error()
			c.logf("relay session ended: %v", err)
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
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+cfg.Token)
	headers.Set("X-AirClip-Relay", "2")

	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, fmt.Errorf("ws dial %s: %w", wsURL, err)
	}
	defer conn.Close()

	// Ensure context cancellation immediately unblocks ReadMessage.
	doneWatch := make(chan struct{})
	defer close(doneWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-doneWatch:
		}
	}()

	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
		return conn.WriteJSON(v)
	}

	_ = conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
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
		Platform:  protocol.PlatformWindows,
		LANAddrs:  initialLAN,
		LANCertFP: c.opts.CertFP,
	}
	if err := writeJSON(hello); err != nil {
		return false, fmt.Errorf("send hello: %w", err)
	}

	// Periodic LAN IP change watcher (every 15s).
	lanCtx, lanCancel := context.WithCancel(ctx)
	defer lanCancel()
	go func() {
		lastAddrs := append([]string(nil), initialLAN...)
		ticker := time.NewTicker(lanWatchInterval)
		defer ticker.Stop()
		for {
			select {
			case <-lanCtx.Done():
				return
			case <-ticker.C:
				curr := c.opts.GetLANAddrs()
				if curr == nil {
					curr = []string{}
				}
				if reflect.DeepEqual(curr, lastAddrs) {
					continue
				}
				update := protocol.WSUpdateLAN{
					Type:      "update_lan",
					LANAddrs:  curr,
					LANCertFP: c.opts.CertFP,
				}
				if err := writeJSON(update); err != nil {
					return
				}
				lastAddrs = append([]string(nil), curr...)
				c.logf("updated LAN addrs to server: %v", curr)
			}
		}
	}()

	connected := false
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return connected, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsReadDeadline))

		var msg protocol.WSServerMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			c.logf("ignore malformed ws message: %v", err)
			continue
		}

		switch msg.Type {
		case "welcome":
			connected = true
			c.setStatus(Status{
				Configured:  true,
				Connected:   true,
				OnlinePeers: countOnlinePeers(msg.Devices, cfg.DeviceID),
				Devices:     msg.Devices,
			})
			if len(msg.PendingItems) > 0 {
				items := append([]protocol.TransferMeta(nil), msg.PendingItems...)
				go c.drainPendingItems(ctx, cfg, items)
			}

		case "devices_updated":
			c.setStatus(Status{
				Configured:  true,
				Connected:   true,
				OnlinePeers: countOnlinePeers(msg.Devices, cfg.DeviceID),
				Devices:     msg.Devices,
			})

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
					go c.pullTransfer(ctx, cfg, tr)
				}
			}

		case "p2p_offer":
			if msg.SessionID != "" {
				sessionID := msg.SessionID
				fromID := msg.FromDeviceID
				// Check file permissions after the encrypted FILE_START can carry
				// a more recent policy. This offer alone admits no file data.
				if fromID == "" || fromID == cfg.DeviceID || c.opts.GetConfig().Disconnect {
					continue
				}
				remoteCandidates := append([]string(nil), msg.Candidates...)
				generation := cfg.GroupGeneration
				c.wg.Add(1)
				go func() {
					defer c.wg.Done()
					err := p2p.HandleOffer(clientCtx, p2p.OfferOptions{
						Store:            c.opts.Store,
						GetConfig:        c.opts.GetConfig,
						SessionID:        sessionID,
						Token:            cfg.Token,
						FromDeviceID:     fromID,
						GroupGeneration:  &generation,
						RemoteCandidates: remoteCandidates,
						SendAnswer: func(sid string, candidates []string) error {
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
					if err != nil && clientCtx.Err() == nil {
						c.logf("p2p responder session %s ended: %v", sessionID, err)
					}
				}()
			}

		case "clipboard_pull_request":
			if msg.RequestID != "" {
				reqID := msg.RequestID
				go c.handleClipboardPullRequest(clientCtx, cfg, reqID, msg.FromDeviceID)
			}
		}
	}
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

	c.mu.Lock()
	if _, dup := c.inFlightPull[meta.TransferID]; dup {
		c.mu.Unlock()
		return
	}
	if ts, done := c.completedPull[meta.TransferID]; done {
		if time.Since(ts) < completedPullTTL {
			c.mu.Unlock()
			if meta.Mode == protocol.ModeOffline {
				c.ackOfflineTransfer(cfg, meta.TransferID)
			}
			return
		}
		delete(c.completedPull, meta.TransferID)
	}
	var p *relayPull
	if meta.RelayV == 2 {
		p = newRelayPull(ctx, c, cfg, meta)
	}
	c.inFlightPull[meta.TransferID] = p
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.inFlightPull, meta.TransferID)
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

	c.recordCompletedPull(meta.TransferID)
	if meta.Mode == protocol.ModeOffline {
		c.ackOfflineTransfer(cfg, meta.TransferID)
	}
}

func (c *Client) recordCompletedPull(transferID string) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completedPull[transferID] = now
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

	postURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/clipboard/pull/" + url.PathEscape(requestID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, postURL, bytes.NewReader(snap.Body))
	if err != nil {
		c.logf("build clipboard pull response %s: %v", requestID, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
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
		c.logf("post clipboard pull response %s failed: %v", requestID, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.logf("post clipboard pull response %s status %d", requestID, resp.StatusCode)
	}
}
