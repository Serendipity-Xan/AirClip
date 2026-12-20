package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"airclip/server/internal/protocol"
)

// ErrP2PSessionExists is returned when a duplicate P2P session_id is already pending.
var ErrP2PSessionExists = errors.New("p2p session already pending")

// ErrClipboardRequestExists is returned when a duplicate clipboard pull request_id is already pending.
var ErrClipboardRequestExists = errors.New("clipboard pull request already pending")

// ClipboardPullPayload holds an on-demand clipboard response (text or PNG image) transferred in memory.
type ClipboardPullPayload struct {
	Kind     string
	MimeType string
	Filename string
	Message  string
	Body     []byte
}

type clipboardWaiter struct {
	prompt                   chan string
	lastPrompt               string
	ctx                      context.Context
	fromDeviceID, toDeviceID string
	requireIDs               bool
	ch                       chan ClipboardPullPayload
}

const (
	DefaultPingInterval = 25 * time.Second
	DefaultPongTimeout  = 60 * time.Second
	DefaultWriteTimeout = 10 * time.Second
	clientSendQueueSize = 64
)

// Client represents a single authenticated WebSocket connection for a device.
type Client struct {
	deviceID  string
	relayV2   bool
	conn      *websocket.Conn
	send      chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

// NewClient wraps an upgraded WebSocket connection for a device.
func NewClient(deviceID string, conn *websocket.Conn, relayV2 bool) *Client {
	return &Client{
		deviceID: deviceID,
		relayV2:  relayV2,
		conn:     conn,
		send:     make(chan []byte, clientSendQueueSize),
		done:     make(chan struct{}),
	}
}

// DeviceID returns the device ID bound to this connection.
func (c *Client) DeviceID() string {
	return c.deviceID
}

// SendBytes enqueues a serialized JSON text frame without blocking.
func (c *Client) SendBytes(payload []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case <-c.done:
		return false
	case c.send <- payload:
		return true
	default:
		return false
	}
}

// Close closes the underlying WebSocket and signals the writer loop to exit.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// Done returns a channel that is closed when the client shuts down.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// StreamSession coordinates a zero-disk live buffered RingPipe transfer between push and pull handlers.
type StreamSession struct {
	Meta      protocol.TransferMeta
	pipe      *RingPipe
	claimed   atomic.Bool
	claimedCh chan struct{}
	doneCh    chan StreamResult
	finishOne sync.Once
}

// Writer returns the pipe writer used by the upload (push) handler.
func (s *StreamSession) Writer() io.Writer {
	return s.pipe
}

// Reader returns the pipe reader used by the download (pull) handler.
func (s *StreamSession) Reader() io.Reader {
	return s.pipe
}

// Claimed is closed once a receiver claims the stream via GET /api/v1/relay/pull/{transfer_id}.
func (s *StreamSession) Claimed() <-chan struct{} {
	return s.claimedCh
}

// StreamResult separates stream completion from an optional application commit.
type StreamResult struct {
	Err       error
	Committed <-chan bool
}

func (s *StreamSession) Done() <-chan StreamResult {
	return s.doneCh
}

// CloseWriter closes the write end of the pipe (with nil for clean EOF, or an error).
func (s *StreamSession) CloseWriter(err error) {
	_ = s.pipe.CloseWithError(err)
}

// CloseReader closes the read end of the pipe.
func (s *StreamSession) CloseReader(err error) {
	_ = s.pipe.CloseRead(err)
}

// Finish notifies the push handler that the pull handler has completed.
func (s *StreamSession) Finish(err error) {
	s.FinishWithReceipt(err, nil)
}

func (s *StreamSession) FinishWithReceipt(err error, committed <-chan bool) {
	s.finishOne.Do(func() {
		s.doneCh <- StreamResult{Err: err, Committed: committed}
	})
}

type p2pWaiter struct {
	toDeviceID string
	ch         chan []string
}

// Hub tracks active WebSocket clients, P2P signaling waiters, and live streaming relay sessions.
type Hub struct {
	mu               sync.RWMutex
	clients          map[string]*Client
	streams          map[string]*StreamSession
	p2pWaiters       map[string]*p2pWaiter
	clipboardWaiters map[string]*clipboardWaiter
	pingInterval     time.Duration
	pongTimeout      time.Duration
	writeTimeout     time.Duration
}

// NewHub creates a Hub with default heartbeat settings (25s ping / 60s pong timeout).
func NewHub() *Hub {
	return &Hub{
		clients:          make(map[string]*Client),
		streams:          make(map[string]*StreamSession),
		p2pWaiters:       make(map[string]*p2pWaiter),
		clipboardWaiters: make(map[string]*clipboardWaiter),
		pingInterval:     DefaultPingInterval,
		pongTimeout:      DefaultPongTimeout,
		writeTimeout:     DefaultWriteTimeout,
	}
}

// SetTimeouts customizes heartbeat intervals (primarily for tests).
func (h *Hub) SetTimeouts(pingInterval, pongTimeout, writeTimeout time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if pingInterval > 0 {
		h.pingInterval = pingInterval
	}
	if pongTimeout > 0 {
		h.pongTimeout = pongTimeout
	}
	if writeTimeout > 0 {
		h.writeTimeout = writeTimeout
	}
}

// Timeouts returns the configured ping, pong, and write durations.
func (h *Hub) Timeouts() (pingInterval, pongTimeout, writeTimeout time.Duration) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.pingInterval, h.pongTimeout, h.writeTimeout
}

// RegisterClient binds client to its device ID, closing any superseded connection.
func (h *Hub) RegisterClient(c *Client) {
	h.mu.Lock()
	old := h.clients[c.deviceID]
	h.clients[c.deviceID] = c
	h.mu.Unlock()

	if old != nil && old != c {
		old.Close()
	}
}

// UnregisterClient removes c only if it is still the active connection for its device ID.
// Returns true if the device now has no active WebSocket connection.
func (h *Hub) UnregisterClient(c *Client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.deviceID] == c {
		delete(h.clients, c.deviceID)
		return true
	}
	return false
}

// IsOnline reports whether the device currently has an active WebSocket connection.
func (h *Hub) IsOnline(deviceID string) bool {
	h.mu.RLock()
	_, ok := h.clients[deviceID]
	h.mu.RUnlock()
	return ok
}

// RelayV2Client returns the exact connection that advertised v2. Sending via
// that pointer prevents signalling an old client that replaced it mid-request.
func (h *Hub) RelayV2Client(deviceID string) *Client {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if c := h.clients[deviceID]; c != nil && c.relayV2 {
		return c
	}
	return nil
}

// SendJSON sends a JSON message to a specific connected device.
func (h *Hub) SendJSON(deviceID string, v any) bool {
	payload, err := json.Marshal(v)
	if err != nil {
		return false
	}
	h.mu.RLock()
	c := h.clients[deviceID]
	h.mu.RUnlock()
	if c == nil {
		return false
	}
	return c.SendBytes(payload)
}

// BroadcastJSON sends a JSON message to all connected devices.
func (h *Hub) BroadcastJSON(v any) {
	h.BroadcastJSONExcept("", v)
}

// BroadcastJSONExcept sends a JSON message to all connected devices except excludeDeviceID.
func (h *Hub) BroadcastJSONExcept(excludeDeviceID string, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.RLock()
	targets := make([]*Client, 0, len(h.clients))
	for id, c := range h.clients {
		if excludeDeviceID != "" && id == excludeDeviceID {
			continue
		}
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		c.SendBytes(payload)
	}
}

// RunWriter runs the dedicated write/ping loop for a WebSocket client until c.Close().
func (h *Hub) RunWriter(c *Client) {
	pingInterval, _, writeTimeout := h.Timeouts()
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				c.Close()
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.Close()
				return
			}
		}
	}
}

// RegisterP2POffer registers a one-shot answer channel for the given session_id.
func (h *Hub) RegisterP2POffer(sessionID, toDeviceID string) (<-chan []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.p2pWaiters[sessionID]; exists {
		return nil, ErrP2PSessionExists
	}
	ch := make(chan []string, 1)
	h.p2pWaiters[sessionID] = &p2pWaiter{
		toDeviceID: toDeviceID,
		ch:         ch,
	}
	return ch, nil
}

// CancelP2POffer removes any pending P2P offer waiter for sessionID.
func (h *Hub) CancelP2POffer(sessionID string) {
	h.mu.Lock()
	delete(h.p2pWaiters, sessionID)
	h.mu.Unlock()
}

// DeliverP2PAnswer delivers responder candidates to a waiting POST /api/v1/p2p/offer call
// and cleans up the map entry.
func (h *Hub) DeliverP2PAnswer(sessionID, fromDeviceID string, candidates []string) bool {
	h.mu.Lock()
	w, ok := h.p2pWaiters[sessionID]
	if !ok {
		h.mu.Unlock()
		return false
	}
	if w.toDeviceID != "" && fromDeviceID != "" && w.toDeviceID != fromDeviceID {
		h.mu.Unlock()
		return false
	}
	delete(h.p2pWaiters, sessionID)
	h.mu.Unlock()

	out := make([]string, len(candidates))
	copy(out, candidates)
	select {
	case w.ch <- out:
	default:
	}
	return true
}

// RegisterClipboardPull registers a one-shot waiter for an on-demand remote clipboard pull.
func (h *Hub) RegisterClipboardPull(ctx context.Context, requestID, fromDeviceID, toDeviceID string) (<-chan ClipboardPullPayload, error) {
	return h.RegisterClipboardRequest(ctx, requestID, fromDeviceID, toDeviceID, false)
}

// RegisterClipboardRequest binds paired-ID clients to an explicit reverse reply.
// Legacy phones request desktop data without these optional request headers.
func (h *Hub) RegisterClipboardRequest(ctx context.Context, requestID, fromDeviceID, toDeviceID string, requireIDs bool) (<-chan ClipboardPullPayload, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.clipboardWaiters[requestID]; exists {
		return nil, ErrClipboardRequestExists
	}
	ch := make(chan ClipboardPullPayload, 1)
	h.clipboardWaiters[requestID] = &clipboardWaiter{
		requireIDs:   requireIDs,
		ctx:          ctx,
		fromDeviceID: fromDeviceID,
		toDeviceID:   toDeviceID,
		ch:           ch,
	}
	return ch, nil
}

// Check the deadline under the hub lock even if the timer or handler has
// not run yet. HEAD and delivery must agree on the same request lifetime.
func (h *Hub) liveClipboardPullLocked(id string) *clipboardWaiter {
	w := h.clipboardWaiters[id]
	if w == nil || w.ctx.Err() != nil {
		return nil
	}
	if deadline, ok := w.ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return nil
	}
	return w
}

// PendingClipboardPull lets a responder verify that an HTTP request is
// still waiting. The check does not consume the response slot.
func (h *Hub) PendingClipboardPull(id, requester, responder string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.liveClipboardPullLocked(id)
	return w != nil && requester != "" && requester != responder && w.fromDeviceID == requester && w.toDeviceID == responder
}

// ObserveClipboardPrompt is installed before the request is sent. The
// hints are advisory and never consume or extend the reply slot.
func (h *Hub) ObserveClipboardPrompt(id string) <-chan string {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.liveClipboardPullLocked(id)
	if w == nil || !w.requireIDs || w.prompt != nil {
		return nil
	}
	w.prompt = make(chan string, 4)
	return w.prompt
}

// CheckClipboardPrompt revalidates both peers at the time of each HEAD.
// A plain lease probe has an empty prompt and cannot clear the current hint.
func (h *Hub) CheckClipboardPrompt(id, requester, responder, prompt string) (time.Duration, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.liveClipboardPullLocked(id)
	if w == nil || requester == "" || requester == responder || w.fromDeviceID != requester || w.toDeviceID != responder {
		return 0, false
	}
	if prompt != "" && w.prompt != nil && prompt != w.lastPrompt {
		w.lastPrompt = prompt
		// Never block the hub on a slow HTTP writer. Only this lock's owner
		// can enqueue, so dropping the oldest event guarantees space.
		if len(w.prompt) == cap(w.prompt) {
			select {
			case <-w.prompt:
			default:
			}
		}
		w.prompt <- prompt
	}
	if deadline, ok := w.ctx.Deadline(); ok {
		return time.Until(deadline), true
	}
	return 0, true
}

// CancelClipboardPull removes a pending clipboard pull waiter.
func (h *Hub) CancelClipboardPull(requestID string) {
	h.mu.Lock()
	delete(h.clipboardWaiters, requestID)
	h.mu.Unlock()
}

// DeliverClipboardPull delivers an in-memory clipboard payload to the waiting pull HTTP handler.
func (h *Hub) DeliverClipboardPull(requestID string, payload ClipboardPullPayload) bool {
	return h.DeliverClipboardReply(requestID, "", "", payload)
}

// DeliverClipboardReply checks identity and consumes the slot under one lock.
func (h *Hub) DeliverClipboardReply(requestID, from, to string, payload ClipboardPullPayload) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.liveClipboardPullLocked(requestID)
	if w == nil || (w.requireIDs || from != "" || to != "") && (w.fromDeviceID != to || w.toDeviceID != from) {
		return false
	}
	delete(h.clipboardWaiters, requestID)
	w.ch <- payload // One buffered slot, consumed exactly once under h.mu.
	return true
}

// CreateStream registers a new unclaimed live stream session backed by a 4 MiB RingPipe.
func (h *Hub) CreateStream(meta protocol.TransferMeta) *StreamSession {
	sess := &StreamSession{
		Meta:      meta,
		pipe:      NewRingPipe(DefaultRingPipeSize),
		claimedCh: make(chan struct{}),
		doneCh:    make(chan StreamResult, 1),
	}

	h.mu.Lock()
	h.streams[meta.TransferID] = sess
	h.mu.Unlock()
	return sess
}

// ClaimStream atomically claims a pending live stream session for a pull request.
func (h *Hub) ClaimStream(transferID string) (*StreamSession, bool) {
	h.mu.Lock()
	sess, ok := h.streams[transferID]
	if !ok {
		h.mu.Unlock()
		return nil, false
	}
	if !sess.claimed.CompareAndSwap(false, true) {
		h.mu.Unlock()
		return nil, false
	}
	delete(h.streams, transferID)
	close(sess.claimedCh)
	h.mu.Unlock()
	return sess, true
}

// CancelStream atomically cancels an unclaimed stream session.
// Returns true if the stream was cancelled before being claimed; false if already claimed.
func (h *Hub) CancelStream(transferID string, err error) bool {
	h.mu.Lock()
	sess, ok := h.streams[transferID]
	if !ok {
		h.mu.Unlock()
		return false
	}
	if !sess.claimed.CompareAndSwap(false, true) {
		h.mu.Unlock()
		return false
	}
	delete(h.streams, transferID)
	h.mu.Unlock()

	sess.CloseWriter(err)
	return true
}

// CloseAll disconnects all active WebSocket clients and cancels all pending streams.
func (h *Hub) CloseAll() {
	h.mu.Lock()
	clients := make([]*Client, 0, len(h.clients))
	for id, c := range h.clients {
		clients = append(clients, c)
		delete(h.clients, id)
	}
	streams := make([]*StreamSession, 0, len(h.streams))
	for id, s := range h.streams {
		if s.claimed.CompareAndSwap(false, true) {
			streams = append(streams, s)
		}
		delete(h.streams, id)
	}
	for id := range h.p2pWaiters {
		delete(h.p2pWaiters, id)
	}
	for id := range h.clipboardWaiters {
		delete(h.clipboardWaiters, id)
	}
	h.mu.Unlock()

	for _, c := range clients {
		c.Close()
	}
	for _, s := range streams {
		s.CloseWriter(io.ErrClosedPipe)
	}
}
