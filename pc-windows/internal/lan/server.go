package lan

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	lanTCPSocketBufBytes         = 2 * 1024 * 1024 // 2 MiB SO_RCVBUF / SO_SNDBUF
	defaultLANMultipartChunkSize = 4 * 1024 * 1024 // 4 MiB default chunk
	minLANMultipartChunkSize     = 256 * 1024      // 256 KiB min
	maxLANMultipartChunkSize     = 16 * 1024 * 1024
	maxLANMultipartChunks        = 65536
	maxLANMultipartSessions      = 16
	defaultMultipartIdleTimeout  = 2 * time.Minute
	defaultMultipartJanitorTick  = 30 * time.Second
)

// TransferIngestor receives an incoming transfer stream.
type TransferIngestor interface {
	Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error)
}

// CachedFileIngestor is optionally implemented by TransferIngestor (e.g., receiver.Aggregator)
// to enable zero-copy preallocated random-offset writes for LAN multipart uploads.
type CachedFileIngestor interface {
	CreateCacheFile(batchID, filename string) (*os.File, string, error)
	IngestCachedFile(meta protocol.TransferMeta, absPath string, size int64) error
}

// TransferObserver is optional. Native clients can bind controls to an
// individual transfer and reject requests authenticated before a group switch.
type TransferObserver interface {
	OnIncoming(meta protocol.TransferMeta, group string) *transfer.Task
	OnClipboardSent(peer, kind string, size int, err error)
}

// Register only after native admission. A rejected task with a reused wire
// key must never temporarily replace the current receiver's control binding.
func (s *Server) incoming(meta protocol.TransferMeta, group string) *transfer.Task {
	if obs, ok := s.ingestor.(TransferObserver); ok {
		return obs.OnIncoming(meta, group)
	}
	return transfer.Incoming(meta)
}

type tunedTCPListener struct {
	net.Listener
}

func (l *tunedTCPListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetReadBuffer(lanTCPSocketBufBytes)
		_ = tc.SetWriteBuffer(lanTCPSocketBufBytes)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
	return c, nil
}

// Only explicitly enabled receivers advertise or handle durable receipts.
type receiptHooks struct {
	source   any // platform-specific read-only view; not part of the wire protocol
	shutdown func()
	gap      func(http.ResponseWriter, *http.Request, config.Config)
	begin    func(http.ResponseWriter, *http.Request, config.Config, protocol.TransferMeta) (receiptEntry, func(), bool)
	lookup   func(http.ResponseWriter, *http.Request, string)
}

var (
	errReceiptRoute    = errors.New("LAN receipt permission revoked")
	errReceiptMismatch = errors.New("LAN receipt payload mismatch")
)

func receiptFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errReceiptRoute):
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
	case errors.Is(err, errReceiptMismatch):
		writeJSON(w, 409, protocol.ErrorResponse{Code: "RECEIPT_CONFLICT"})
	default:
		writeJSON(w, 500, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
	}
}

type receiptEntry interface {
	batchTask(protocol.TransferMeta) *transfer.Task
	check() error
	push(protocol.TransferMeta, io.Reader, func() error) error
	publish(protocol.TransferMeta, string, [sha256.Size]byte, func() error) error
}

type lanMultipartSession struct {
	receipt        receiptEntry
	task           *transfer.Task
	id             string
	meta           protocol.TransferMeta
	file           *os.File
	filePath       string
	isTempFallback bool
	totalSize      int64
	chunkSize      int64
	chunkCount     int

	mu            sync.Mutex
	received      []bool
	receivedCount int
	lastActivity  time.Time
	hashMu        sync.Mutex
	digest        hash.Hash
	hashed        int

	rotation   sync.RWMutex // exclusive across ID changes; shared only through block admission/write
	fileMu     sync.RWMutex
	chunkLocks [32]sync.Mutex
	closed     bool
	endReceive func()
}

func (sess *lanMultipartSession) canWrite() bool {
	v := sess.task.View()
	return v.State == transfer.Running && !v.RemotePaused && !v.WholePaused
}

// Caller holds mpMu. Queries never renew the idle timeout.
func (s *Server) expired(sess *lanMultipartSession) bool {
	timeout := s.mpIdleTimeout
	if timeout <= 0 {
		timeout = defaultMultipartIdleTimeout
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return time.Since(sess.lastActivity) > timeout
}

func (sess *lanMultipartSession) touch() {
	sess.mu.Lock()
	sess.lastActivity = time.Now()
	sess.mu.Unlock()
}

func (sess *lanMultipartSession) abortAndRemove() {
	sess.task.Finish(false)
	sess.fileMu.Lock()
	if !sess.closed {
		sess.closed = true
		if sess.endReceive != nil {
			sess.endReceive()
		}
		if sess.file != nil {
			_ = sess.file.Close()
		}
		if sess.filePath != "" {
			_ = os.Remove(sess.filePath)
		}
	}
	sess.fileMu.Unlock()
}

// Server is the embedded LAN HTTPS receiver (GET /api/v1/lan/ping, POST /api/v1/lan/push,
// POST/PUT /api/v1/lan/multipart/*, GET /api/v1/lan/clipboard).
type Server struct {
	httpServer    *http.Server
	listener      net.Listener
	port          int
	cert          *CertBundle
	getConfig     func() config.Config
	store         *config.Store
	ingestor      TransferIngestor
	receipts      atomic.Pointer[receiptHooks]
	exiting       atomic.Bool
	clipMu        sync.RWMutex
	getClipboard  func(string, bool, config.Config) protocol.ClipboardSnapshot
	liveClipboard LiveClipboardProvider

	mpMu             sync.Mutex
	mpSessions       map[string]*lanMultipartSession
	mpIdleTimeout    time.Duration
	mpJanitorTick    time.Duration
	chunkBufPool     sync.Pool
	stopJanitorCh    chan struct{}
	janitorWakeCh    chan struct{}
	janitorWG        sync.WaitGroup
	closeJanitorOnce sync.Once
}

// StartServer starts the embedded HTTPS receiver on preferredPort (falling back to any free port if busy).
func StartServer(preferredPort int, cert *CertBundle, getConfig func() config.Config, ingestor TransferIngestor, stores ...*config.Store) (*Server, error) {
	return new(Server).start(preferredPort, cert, getConfig, ingestor, stores...)
}

func (s *Server) start(preferredPort int, cert *CertBundle, getConfig func() config.Config, ingestor TransferIngestor, stores ...*config.Store) (*Server, error) {
	if cert == nil {
		return nil, errors.New("TLS certificate bundle is required")
	}

	var ln net.Listener
	var err error
	if preferredPort > 0 {
		ln, err = net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", preferredPort))
	}
	if ln == nil {
		ln, err = net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			return nil, fmt.Errorf("listen LAN HTTPS port: %w", err)
		}
	}

	tcpAddr := ln.Addr().(*net.TCPAddr)
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert.TLSCert},
		MinVersion:   tls.VersionTLS12,
	}
	tlsLn := tls.NewListener(&tunedTCPListener{Listener: ln}, tlsCfg)

	s.listener, s.port, s.cert = tlsLn, tcpAddr.Port, cert
	s.getConfig, s.ingestor = getConfig, ingestor
	s.mpSessions = make(map[string]*lanMultipartSession)
	s.mpIdleTimeout, s.mpJanitorTick = defaultMultipartIdleTimeout, defaultMultipartJanitorTick
	s.stopJanitorCh, s.janitorWakeCh = make(chan struct{}), make(chan struct{}, 1)
	s.chunkBufPool.New = func() any {
		b := make([]byte, defaultLANMultipartChunkSize)
		return &b
	}

	mux := http.NewServeMux()
	if len(stores) > 0 && stores[0] != nil {
		s.store = stores[0]
		mux.HandleFunc("POST "+PeerRoutePath, s.handlePeerRoute)
	}
	mux.HandleFunc("/api/v1/lan/ping", s.handlePing)
	mux.HandleFunc("/api/v1/lan/receipt", s.handleReceipt)
	mux.HandleFunc("POST /api/v1/lan/control", s.handleLANControl)
	mux.HandleFunc("/api/v1/lan/push", s.handlePush)
	mux.HandleFunc("/api/v1/lan/clipboard", s.handleClipboardPull)
	mux.HandleFunc("/api/v1/lan/clipboard/confirm", s.handlePullConfirm)
	mux.HandleFunc("/api/v1/lan/clipboard/pending", s.handlePullConfirm)
	mux.HandleFunc("/api/v1/lan/multipart/init", s.handleMultipartInit)
	mux.HandleFunc("/api/v1/lan/multipart/", s.handleMultipartSubroute)

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		// Keep LAN HTTPS on HTTP/1.1 so parallel multipart workers always get independent TCP sockets.
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
	}

	s.janitorWG.Add(1)
	go s.multipartJanitor()

	go func() {
		_ = s.httpServer.Serve(tlsLn)
	}()

	return s, nil
}

// Port returns the actual bound TCP port.
func (s *Server) Port() int {
	return s.port
}

// CertFingerprint returns the 64-char lowercase hex SHA-256 leaf cert fingerprint.
func (s *Server) CertFingerprint() string {
	return s.cert.Fingerprint
}

// SetClipboardProvider sets the on-demand local clipboard reader used by GET /api/v1/lan/clipboard.
func (s *Server) SetClipboardProvider(fn func(string, bool) protocol.ClipboardSnapshot) {
	if fn == nil {
		s.SetAuthenticatedClipboardProvider(nil)
		return
	}
	s.SetAuthenticatedClipboardProvider(func(peer string, local bool, _ config.Config) protocol.ClipboardSnapshot {
		return fn(peer, local)
	})
}

// SetAuthenticatedClipboardProvider passes the exact group snapshot admitted by
// the handler, so a reverse transfer cannot be queued under a newer group.
func (s *Server) SetAuthenticatedClipboardProvider(fn func(string, bool, config.Config) protocol.ClipboardSnapshot) {
	s.clipMu.Lock()
	defer s.clipMu.Unlock()
	s.getClipboard = fn
	s.liveClipboard = nil
}

// Close gracefully shuts down the LAN HTTPS server and cleans up any unfinished multipart sessions.
func (s *Server) Close(ctx context.Context) error {
	if s.receipts.Load() != nil {
		s.exiting.Store(true)
	}
	err := s.httpServer.Shutdown(ctx)
	s.closeJanitorOnce.Do(func() {
		close(s.stopJanitorCh)
		s.janitorWG.Wait()
		if h := s.receipts.Load(); h != nil && h.shutdown != nil {
			h.shutdown()
		}
		s.mpMu.Lock()
		sessions := make([]*lanMultipartSession, 0, len(s.mpSessions))
		for id, sess := range s.mpSessions {
			sessions = append(sessions, sess)
			delete(s.mpSessions, id)
		}
		s.mpMu.Unlock()
		for _, sess := range sessions {
			sess.abortAndRemove()
		}
	})
	return err
}

// ActiveMultipartSessions returns the number of currently active incomplete LAN multipart sessions.
func (s *Server) ActiveMultipartSessions() int {
	s.mpMu.Lock()
	defer s.mpMu.Unlock()
	return len(s.mpSessions)
}

func (s *Server) setMultipartIdleConfigForTest(idleTimeout, tickInterval time.Duration) {
	s.mpMu.Lock()
	if idleTimeout > 0 {
		s.mpIdleTimeout = idleTimeout
	}
	if tickInterval > 0 {
		s.mpJanitorTick = tickInterval
	}
	s.mpMu.Unlock()
	select {
	case s.janitorWakeCh <- struct{}{}:
	default:
	}
}

func (s *Server) multipartJanitor() {
	defer s.janitorWG.Done()
	for {
		s.mpMu.Lock()
		tick := s.mpJanitorTick
		s.mpMu.Unlock()
		if tick <= 0 {
			tick = defaultMultipartJanitorTick
		}
		timer := time.NewTimer(tick)
		select {
		case <-s.stopJanitorCh:
			timer.Stop()
			return
		case <-s.janitorWakeCh:
			timer.Stop()
			s.sweepExpiredMultipartSessions()
		case <-timer.C:
			s.sweepExpiredMultipartSessions()
		}
	}
}

// SweepMultipart removes cancelled transfers immediately, including paused sessions.
func (s *Server) SweepMultipart() { s.sweepExpiredMultipartSessions() }

func (s *Server) sweepExpiredMultipartSessions() {
	now := time.Now()
	s.mpMu.Lock()
	timeout := s.mpIdleTimeout
	var expired []*lanMultipartSession
	for id, sess := range s.mpSessions {
		cancelled := sess.task.State() == transfer.Cancelled
		if !cancelled && sess.task.Held() {
			// A resume poll clears Held before this sweep. Keep the last
			// live pause as activity so that poll cannot discard the file.
			sess.touch()
			continue
		}
		sess.mu.Lock()
		idle := now.Sub(sess.lastActivity)
		sess.mu.Unlock()
		if cancelled || idle > timeout {
			expired = append(expired, sess)
			delete(s.mpSessions, id)
		}
	}
	s.mpMu.Unlock()
	for _, sess := range expired {
		sess.abortAndRemove()
	}
}

func (s *Server) authenticate(r *http.Request) (config.Config, bool) {
	cfg := s.getConfig()
	if cfg.Token == "" {
		return cfg, false
	}
	got := protocol.BearerToken(r.Header.Get("Authorization"))
	return cfg, protocol.ConstantTimeTokenEqual(got, cfg.Token)
}

// PeerRoute is a control-plane exchange, independent of LAN file permissions.
const PeerRoutePath = "/api/v1/routes/peer"

type PeerRoute struct {
	Device string        `json:"device"`
	Target string        `json:"target"`
	Policy config.Policy `json:"policy"`
}

func (s *Server) handlePeerRoute(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Code: "UNAUTHORIZED"})
		return
	}
	var msg PeerRoute
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil || json.Unmarshal(body, &msg) != nil || msg.Target != cfg.DeviceID ||
		strings.TrimSpace(msg.Device) == "" || msg.Device == cfg.DeviceID || len(msg.Device) > 160 || strings.ContainsRune(msg.Device, 0) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Code: "INVALID_PEER"})
		return
	}
	policy, err := s.store.ExchangePolicy(r.Context(), cfg, msg.Device, msg.Policy)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Code: "ROUTE_SYNC_CANCELLED"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Code: "ROUTE_SYNC_FAILED"})
		return
	}
	if policy.Mask == 0 {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Code: "INVALID_PEER"})
		return
	}
	writeJSON(w, http.StatusOK, PeerRoute{Device: cfg.DeviceID, Target: msg.Device, Policy: policy})
}

func (s *Server) handleLANControl(w http.ResponseWriter, r *http.Request) {
	if s.exiting.Load() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		w.WriteHeader(401)
		return
	}
	if h := s.receipts.Load(); h != nil && h.gap != nil && (strings.HasPrefix(r.Header.Get("X-AirClip-Task"), "gap:") || len(r.Header.Values("X-AirClip-Gap-End")) != 0) {
		h.gap(w, r, cfg)
		return
	}
	if s.receipts.Load() != nil && len(r.Header.Values("X-AirClip-Control-Version")) != 0 {
		if r.Header.Get(protocol.HeaderToID) != cfg.DeviceID || len(r.Header.Values("Authorization")) != 1 {
			w.WriteHeader(400)
			return
		}
		transfer.LANControlV1(w, r)
	} else {
		transfer.LANControl(w, r)
	}
	s.sweepExpiredMultipartSessions()
}

func (s *Server) incomingLAN(m protocol.TransferMeta, c config.Config) *transfer.Task {
	return s.incomingFile(m, c, nil)
}

func (s *Server) incomingFile(m protocol.TransferMeta, c config.Config, entry receiptEntry) *transfer.Task {
	// Never bypass a native observer's admission policy or register a
	// second task for the same file.
	if s.exiting.Load() {
		return nil
	}
	if _, native := s.ingestor.(TransferObserver); !native && entry != nil {
		if t := entry.batchTask(m); t != nil {
			return t
		}
	}
	t := s.incoming(m, c.Token)
	if t != nil && s.receipts.Load() != nil && m.FromDeviceID != "" && m.ToDeviceID == c.DeviceID && m.FromDeviceID != c.DeviceID {
		t.EnableLANControl(func() error {
			now := s.getConfig()
			peer := m.FromDeviceID
			if s.exiting.Load() || now.DeviceID != c.DeviceID || now.Token != c.Token || now.GroupGeneration != c.GroupGeneration || now.ReceiptEpoch != c.ReceiptEpoch || now.LANPeerVersion(peer) != c.LANPeerVersion(peer) || now.Hidden(peer) || now.Routes[peer].Conflict != 0 || now.Allowed(peer)&config.Local == 0 {
				return errReceiptRoute
			}
			return nil
		})
	}
	return t
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "GET required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}
	resp := struct {
		protocol.LANPingResponse
		Version int  `json:"receipt_version,omitempty"`
		Resume  int  `json:"resume_version,omitempty"`
		Gap     int  `json:"gap_version,omitempty"`
		Pull    bool `json:"clipboard_pull_supported,omitempty"`
	}{LANPingResponse: protocol.LANPingResponse{OK: true, DeviceID: cfg.DeviceID, Name: cfg.DeviceName, Platform: protocol.LocalPlatform()}}
	if s.receipts.Load() != nil {
		resp.Version, resp.Resume, resp.Gap = 1, 1, 1
	}
	s.clipMu.RLock()
	resp.Pull = s.liveClipboard != nil
	s.clipMu.RUnlock()
	writeJSON(w, 200, resp)
}

func (s *Server) handleReceipt(w http.ResponseWriter, r *http.Request) {
	if hooks := s.receipts.Load(); hooks != nil {
		hooks.lookup(w, r, "")
		return
	}
	http.NotFound(w, r)
}

func (s *Server) admitLAN(w http.ResponseWriter, r *http.Request, cfg config.Config, meta protocol.TransferMeta) (receiptEntry, func(), bool) {
	if s.exiting.Load() {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return nil, nil, false
	}
	var release func()
	if hooks := s.receipts.Load(); hooks != nil {
		item, done, ok := hooks.begin(w, r, cfg, meta)
		if !ok || item != nil {
			return item, done, ok
		}
		release = done
	}
	if !cfg.Accept(meta.FromDeviceID, meta.BatchID, meta.BatchTotal, config.Local) {
		if release != nil {
			release()
		}
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED", Error: "局域网已关闭或通道待同步"})
		return nil, nil, false
	}
	return nil, release, true
}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "POST required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}

	meta, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeLAN)
	generation := cfg.GroupGeneration
	meta.GroupGeneration = &generation
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_HEADERS", Error: err.Error()})
		return
	}
	entry, release, ok := s.admitLAN(w, r, cfg, meta)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}

	if meta.Size < 0 {
		meta.Size = r.ContentLength
	}
	meta.TransferID = "lan_" + randomHex(16)
	task := s.incomingFile(meta, cfg, entry)
	if task == nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	ctx, cancel := task.Bind(r.Context())
	defer cancel()
	guard := s.watchRead(ctx, w, task)
	defer guard.Stop()
	body := &checkedBody{Reader: r.Body, remaining: meta.Size, task: task, ctx: ctx, guard: guard}
	var written int64
	if entry == nil {
		written, err = s.ingestor.Ingest(meta, body)
	} else {
		written = meta.Size
		err = entry.push(meta, body, ctx.Err)
	}
	task.Finish(err == nil)
	if err != nil {
		if ctx.Err() != nil {
			// Wait can reject before Body.Read and guard.Stop can win over
			// ctx.Done. Bound net/http's own drain of the unread body too,
			// before it flushes the error response to a stalled uploader.
			if err := http.NewResponseController(w).SetReadDeadline(time.Now()); err != nil {
				w.Header().Set("Connection", "close")
			}
		}
		if entry != nil {
			receiptFailure(w, err)
			return
		}
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "INGEST_FAILED", Error: "接收中断，请检查接收目录或网络"})
		return
	}

	writeJSON(w, http.StatusOK, protocol.LANPushResponse{
		OK:    true,
		Mode:  protocol.ModeLAN,
		Bytes: written,
	})
}

// Verify a declared size before the ingestor publishes its staging file.
// Unknown sizes are valid for streamed Android content URIs.
type checkedBody struct {
	io.Reader
	remaining int64
	task      *transfer.Task
	ctx       context.Context
	guard     *IdleGuard
}

func (b *checkedBody) Read(p []byte) (int, error) {
	if err := b.task.Wait(b.ctx); err != nil {
		return 0, err
	}
	n, err := b.Reader.Read(p)
	if n > 0 {
		b.guard.progress.Store(true)
	}
	b.task.Add(int64(n))
	if b.remaining >= 0 {
		b.remaining -= int64(n)
		if b.remaining < 0 || (err == io.EOF && b.remaining != 0) {
			return n, io.ErrUnexpectedEOF
		}
	}
	if err == io.EOF {
		if waitErr := b.task.Wait(b.ctx); waitErr != nil {
			return n, waitErr
		}
	}
	return n, err
}

func (s *Server) handleClipboardPull(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "GET required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}
	s.clipMu.RLock()
	provider, live := s.getClipboard, s.liveClipboard
	s.clipMu.RUnlock()
	if live != nil {
		s.serveLiveClipboard(w, r, cfg, live, started)
		return
	}

	snap := protocol.ClipboardSnapshot{Kind: "empty", Message: "电脑剪贴板为空"}
	if provider != nil {
		snap = provider(r.Header.Get(protocol.HeaderFromID), true, cfg)
	}
	if now := s.getConfig(); cfg.Token != now.Token || cfg.GroupGeneration != now.GroupGeneration {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.writeClipboardSnapshot(w, r, cfg, snap, w)
}

func (s *Server) writeClipboardSnapshot(w http.ResponseWriter, r *http.Request, cfg config.Config, snap protocol.ClipboardSnapshot, body io.Writer) {
	mimeType := snap.MimeType
	if mimeType == "" {
		if snap.Kind == protocol.KindImage {
			mimeType = "image/png"
		} else {
			mimeType = "text/plain; charset=utf-8"
		}
	}
	clipboardHeaders(w.Header(), cfg, snap.Kind, mimeType)
	if snap.Filename != "" {
		w.Header().Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(snap.Filename))
	}
	if snap.Message != "" {
		w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(snap.Message))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(snap.Body)))
	w.WriteHeader(http.StatusOK)
	_, err := body.Write(snap.Body)
	if obs, ok := s.ingestor.(TransferObserver); ok && (snap.Kind == protocol.KindText || snap.Kind == protocol.KindImage) {
		obs.OnClipboardSent(r.Header.Get(protocol.HeaderFromID), snap.Kind, len(snap.Body), err)
	}
}

func (s *Server) handleMultipartInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "POST required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}

	meta, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeLAN)
	generation := cfg.GroupGeneration
	meta.GroupGeneration = &generation
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_HEADERS", Error: err.Error()})
		return
	}
	entry, release, ok := s.admitLAN(w, r, cfg, meta)
	if !ok {
		return
	}
	registered := false
	var endReceive func()
	defer func() {
		if !registered {
			if endReceive != nil {
				endReceive()
			} else if release != nil {
				release()
			}
		}
	}()
	if meta.Kind == protocol.KindText {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_KIND", Error: "multipart is not supported for text transfers"})
		return
	}
	if meta.Size <= 0 {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_SIZE", Error: "positive X-AirClip-Size is required"})
		return
	}

	chunkSize := defaultLANMultipartChunkSize
	if raw := strings.TrimSpace(r.Header.Get(protocol.HeaderChunkSize)); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			chunkSize = parsed
		}
	}
	if chunkSize < minLANMultipartChunkSize {
		chunkSize = minLANMultipartChunkSize
	}
	if chunkSize > maxLANMultipartChunkSize {
		chunkSize = maxLANMultipartChunkSize
	}

	chunkCount64 := (meta.Size + int64(chunkSize) - 1) / int64(chunkSize)
	if chunkCount64 < 1 || chunkCount64 > maxLANMultipartChunks {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_CHUNK_COUNT", Error: "chunk count out of bounds"})
		return
	}
	chunkCount := int(chunkCount64)

	s.mpMu.Lock()
	activeCount := len(s.mpSessions)
	s.mpMu.Unlock()
	if activeCount >= maxLANMultipartSessions {
		writeJSON(w, http.StatusTooManyRequests, protocol.ErrorResponse{OK: false, Code: "TOO_MANY_SESSIONS", Error: "too many active LAN multipart sessions"})
		return
	}

	transferID := "lanmp_" + randomHex(16)
	meta.TransferID = transferID
	task := s.incomingFile(meta, cfg, entry)
	if task == nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if release != nil {
		endReceive = release
	}
	if tracker, ok := s.ingestor.(protocol.ReceiveTracker); ok {
		done := tracker.BeginReceive(meta)
		endReceive = func() {
			done()
			if release != nil {
				release()
			}
		}
	}
	if endReceive != nil {
		endReceive = sync.OnceFunc(endReceive)
	}
	defer func() {
		if !registered {
			task.Finish(false)
		}
	}()
	var f *os.File
	var absPath string
	var isTempFallback bool
	if cached, ok := s.ingestor.(CachedFileIngestor); ok {
		f, absPath, err = cached.CreateCacheFile(meta.BatchID, meta.Filename)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "CREATE_CACHE_FAILED", Error: "无法创建接收缓存"})
			return
		}
	} else {
		f, err = os.CreateTemp("", "airclip-lan-mp-*")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "CREATE_TEMP_FAILED", Error: "无法创建临时文件"})
			return
		}
		absPath = f.Name()
		isTempFallback = true
	}

	if err := f.Truncate(meta.Size); err != nil {
		_ = f.Close()
		_ = os.Remove(absPath)
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "PREALLOC_FAILED", Error: "无法预分配文件空间"})
		return
	}

	sess := &lanMultipartSession{
		receipt:        entry,
		endReceive:     endReceive,
		task:           task,
		id:             transferID,
		meta:           meta,
		file:           f,
		filePath:       absPath,
		isTempFallback: isTempFallback,
		totalSize:      meta.Size,
		chunkSize:      int64(chunkSize),
		chunkCount:     chunkCount,
		digest:         sha256.New(),
		received:       make([]bool, chunkCount),
		lastActivity:   time.Now(),
	}

	s.mpMu.Lock()
	if len(s.mpSessions) >= maxLANMultipartSessions {
		s.mpMu.Unlock()
		sess.abortAndRemove()
		writeJSON(w, http.StatusTooManyRequests, protocol.ErrorResponse{OK: false, Code: "TOO_MANY_SESSIONS", Error: "too many active LAN multipart sessions"})
		return
	}
	if s.exiting.Load() || task.State() == transfer.Cancelled {
		s.mpMu.Unlock()
		sess.abortAndRemove()
		w.WriteHeader(http.StatusConflict)
		return
	}
	registered = true
	s.mpSessions[transferID] = sess
	s.mpMu.Unlock()

	writeJSON(w, http.StatusOK, protocol.MultipartInitResponse{
		OK:         true,
		TransferID: transferID,
		Mode:       protocol.ModeLAN,
		ChunkSize:  chunkSize,
		ChunkCount: chunkCount,
	})
}

func (s *Server) handleMultipartSubroute(w http.ResponseWriter, r *http.Request) {
	if s.exiting.Load() {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/lan/multipart/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{OK: false, Code: "NOT_FOUND", Error: "invalid multipart path"})
		return
	}
	transferID, err := url.PathUnescape(parts[0])
	if err != nil || strings.TrimSpace(transferID) == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_TRANSFER_ID", Error: "invalid transfer id"})
		return
	}
	if hooks := s.receipts.Load(); hooks != nil && parts[1] == "resume" {
		hooks.lookup(w, r, transferID)
		return
	}
	if parts[1] == "complete" {
		s.handleMultipartComplete(w, r, transferID)
		return
	}
	chunkIdx, err := strconv.Atoi(parts[1])
	if err != nil || chunkIdx < 0 {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_CHUNK_INDEX", Error: "invalid chunk index"})
		return
	}
	s.handleMultipartChunk(w, r, transferID, chunkIdx)
}

func (s *Server) handleMultipartChunk(w http.ResponseWriter, r *http.Request, transferID string, chunkIdx int) {
	if r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "PUT required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}

	s.mpMu.Lock()
	sess, exists := s.mpSessions[transferID]
	if exists && sess.receipt != nil && s.expired(sess) {
		exists = false
	}
	s.mpMu.Unlock()
	if !exists || cfg.GroupGeneration != *sess.meta.GroupGeneration {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{OK: false, Code: "SESSION_NOT_FOUND", Error: "multipart session not found or expired"})
		return
	}
	if sess.receipt != nil && sess.receipt.check() != nil {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return
	}
	if chunkIdx < 0 || chunkIdx >= sess.chunkCount {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_CHUNK_INDEX", Error: "chunk index out of range"})
		return
	}

	offset := int64(chunkIdx) * sess.chunkSize
	expectedLen := sess.chunkSize
	if offset+expectedLen > sess.totalSize {
		expectedLen = sess.totalSize - offset
	}
	sess.touch()
	if err := sess.task.Wait(r.Context()); err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}

	// Read and TLS-decrypt the entire chunk lock-free so multiple connections scale across CPU cores.
	var pooled *[]byte
	var buf []byte
	if expectedLen == defaultLANMultipartChunkSize {
		pooled = s.chunkBufPool.Get().(*[]byte)
		buf = *pooled
	} else {
		buf = make([]byte, expectedLen)
	}
	defer func() {
		if pooled != nil {
			s.chunkBufPool.Put(pooled)
		}
	}()

	guard := s.watchRead(r.Context(), w, sess.task)
	defer guard.Stop()
	n, readErr := io.ReadFull(r.Body, buf)
	if readErr != nil || int64(n) != expectedLen {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			OK:    false,
			Code:  "CHUNK_SIZE_MISMATCH",
			Error: fmt.Sprintf("chunk %d expected %d bytes, got %d", chunkIdx, expectedLen, n),
		})
		return
	}
	var extra [1]byte
	if en, _ := r.Body.Read(extra[:]); en > 0 {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 64*1024))
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			OK:    false,
			Code:  "CHUNK_SIZE_MISMATCH",
			Error: fmt.Sprintf("chunk %d exceeded expected %d bytes", chunkIdx, expectedLen),
		})
		return
	}

	// Serialize only colliding indices. An identical PUT retry is harmless,
	// but a conflicting retry must never overwrite a previously accepted part.
	lock := &sess.chunkLocks[chunkIdx%len(sess.chunkLocks)]
	lock.Lock()
	defer lock.Unlock()
	sess.fileMu.RLock()
	if sess.closed {
		sess.fileMu.RUnlock()
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{OK: false, Code: "SESSION_NOT_FOUND", Error: "multipart session already closed"})
		return
	}
	defer sess.fileMu.RUnlock()
	// A PUT may have started reading before the ID changed. Fence only the
	// disk write and bitmap update, not the body, pause wait or response.
	if sess.receipt != nil {
		sess.rotation.RLock()
		if sess.id != transferID || sess.receipt.check() != nil || !sess.canWrite() {
			sess.rotation.RUnlock()
			writeJSON(w, 409, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
			return
		}
	}
	err := sess.writeChunk(chunkIdx, offset, buf[:n])
	if sess.receipt != nil {
		sess.rotation.RUnlock()
	}
	if errors.Is(err, errReceiptMismatch) {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Code: "CHUNK_CONFLICT", Error: "分片与已接收内容不一致"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "WRITE_FAILED", Error: "分片写入失败"})
		return
	}
	if err := sess.hashReady(r.Context(), chunkIdx, buf[:n]); err != nil {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Code: "CHUNK_VERIFY_FAILED", Error: "分片校验中断"})
		return
	}
	writeJSON(w, http.StatusOK, protocol.MultipartChunkResponse{OK: true, ChunkIndex: chunkIdx, Bytes: expectedLen})
}

func (sess *lanMultipartSession) writeChunk(chunkIdx int, offset int64, buf []byte) error {
	n := len(buf)
	expectedLen := int64(n)
	sess.mu.Lock()
	replay := sess.received[chunkIdx]
	sess.mu.Unlock()
	var nw int
	var werr error
	if replay {
		// CachedFileIngestor may provide a write-only handle.
		prior := make([]byte, n)
		var file *os.File
		file, werr = os.Open(sess.filePath)
		if werr == nil {
			nw, werr = file.ReadAt(prior, offset)
			_ = file.Close()
		}
		if werr == nil && !bytes.Equal(buf[:n], prior) {
			return errReceiptMismatch
		}
	} else {
		nw, werr = sess.file.WriteAt(buf[:n], offset)
	}
	if werr != nil || int64(nw) != expectedLen {
		return io.ErrShortWrite
	}

	sess.mu.Lock()
	if !sess.received[chunkIdx] {
		sess.task.Add(expectedLen)
		sess.received[chunkIdx] = true
		sess.receivedCount++
	}
	sess.lastActivity = time.Now()
	sess.mu.Unlock()
	return nil
}

func (s *Server) handleMultipartComplete(w http.ResponseWriter, r *http.Request, transferID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "POST required"})
		return
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}

	s.mpMu.Lock()
	sess, exists := s.mpSessions[transferID]
	if !exists || cfg.GroupGeneration != *sess.meta.GroupGeneration {
		s.mpMu.Unlock()
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{OK: false, Code: "SESSION_NOT_FOUND", Error: "multipart session not found or expired"})
		return
	}
	if sess.receipt != nil && (s.expired(sess) || !sess.canWrite() || sess.receipt.check() != nil) {
		s.mpMu.Unlock()
		writeJSON(w, 409, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
		return
	}
	sess.mu.Lock()
	receivedCount := sess.receivedCount
	sess.mu.Unlock()
	if receivedCount < sess.chunkCount {
		s.mpMu.Unlock()
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			OK:    false,
			Code:  "INCOMPLETE_CHUNKS",
			Error: fmt.Sprintf("received %d of %d chunks", receivedCount, sess.chunkCount),
		})
		return
	}
	delete(s.mpSessions, transferID)
	s.mpMu.Unlock()

	committed := false
	if sess.endReceive != nil {
		defer sess.endReceive()
	}
	defer func() { sess.task.Finish(committed) }()
	if err := sess.task.Wait(r.Context()); err != nil {
		sess.abortAndRemove()
		w.WriteHeader(409)
		return
	}
	sess.fileMu.Lock()
	sess.closed = true
	// On a resumed upload, previously hashed bytes may have changed while
	// disconnected. Re-read the complete private staging file before the
	// existing receipt digest comparison. Keep the ordinary fast path.
	if sess.receipt != nil && sess.id != sess.meta.TransferID {
		sess.digest.Reset()
		sess.hashed = 0
	}
	// A disconnected PUT may have written the block but not yet finished
	// hashing the contiguous prefix. Finish it locally before closing staging.
	if sess.receipt != nil && sess.hashed < sess.chunkCount && sess.stagingIntact() {
		_ = sess.hashReady(r.Context(), -1, nil)
	}
	closeErr := sess.file.Close()
	sess.fileMu.Unlock()
	if closeErr != nil {
		_ = os.Remove(sess.filePath)
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "COMPLETE_FAILED", Error: "接收文件关闭失败"})
		return
	}

	var deliverErr error
	if err := sess.task.Wait(r.Context()); err != nil || s.getConfig().GroupGeneration != *sess.meta.GroupGeneration {
		_ = os.Remove(sess.filePath)
		w.WriteHeader(http.StatusConflict)
		return
	}
	if sess.hashed != sess.chunkCount {
		_ = os.Remove(sess.filePath)
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Code: "VERIFY_FAILED", Error: "分片校验未完成"})
		return
	}
	var digest [sha256.Size]byte
	sess.digest.Sum(digest[:0])
	check := func() error {
		if sess.task.State() == transfer.Cancelled {
			return transfer.ErrCancelled
		}
		return r.Context().Err()
	}
	if sess.receipt != nil {
		deliverErr = sess.receipt.publish(sess.meta, sess.filePath, digest, check)
	} else if verified, ok := s.ingestor.(protocol.VerifiedFileIngestor); ok && !sess.isTempFallback {
		deliverErr = verified.IngestVerifiedFile(sess.meta, sess.filePath, sess.totalSize, digest, check)
	} else if !sess.isTempFallback {
		cached := s.ingestor.(CachedFileIngestor)
		deliverErr = cached.IngestCachedFile(sess.meta, sess.filePath, sess.totalSize)
	} else {
		f, err := os.Open(sess.filePath)
		if err != nil {
			deliverErr = err
		} else {
			_, deliverErr = s.ingestor.Ingest(sess.meta, f)
			_ = f.Close()
		}
		_ = os.Remove(sess.filePath)
	}
	if deliverErr != nil {
		if sess.receipt != nil {
			receiptFailure(w, deliverErr)
			return
		}
		_ = os.Remove(sess.filePath)
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "INGEST_FAILED", Error: "接收失败，请检查接收目录"})
		return
	}

	committed = true
	writeJSON(w, http.StatusOK, protocol.RelayPushResponse{
		OK:         true,
		TransferID: transferID,
		Mode:       protocol.ModeLAN,
		Bytes:      sess.totalSize,
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
