package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"airclip/server/internal/config"
	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
	"airclip/server/internal/store"
)

const (
	DefaultReceiverTimeout      = 20 * time.Second
	DefaultP2POfferTimeout      = 2500 * time.Millisecond
	DefaultClipboardPullTimeout = 10 * time.Second
	DefaultCleanInterval        = 5 * time.Minute
	streamCopyBufSize           = 64 * 1024
	helloReadTimeout            = 15 * time.Second
	maxClipboardPullBodyBytes   = 25 * 1024 * 1024 // 25 MiB cap for live screenshot/text clipboard pull
)

var errReceiverTimeout = errors.New("receiver did not claim stream in time")

// Server implements the AirClip HTTP REST and WebSocket signaling/relay API.
type Server struct {
	configMu             sync.Mutex
	controls             controlStore
	storagePermits       storagePermits
	receipts             receiptStore
	relayV2              *relayStore
	cfg                  *config.Config
	devices              *store.DeviceStore
	offline              *store.OfflineStore
	hub                  *relay.Hub
	logger               *slog.Logger
	handler              http.Handler
	upgrader             websocket.Upgrader
	receiverTimeout      time.Duration
	p2pOfferTimeout      time.Duration
	clipboardPullTimeout time.Duration
	cleanInterval        time.Duration
	multipartMu          sync.Mutex
	multipart            map[string]*multipartSession
	multipartIdleTTL     time.Duration
	shutdownCh           chan struct{}
	shutdownOnce         sync.Once
}

// NewServer constructs a fully wired AirClip server with persistent stores.
func NewServer(cfg *config.Config, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}

	deviceStore, err := store.NewDeviceStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("init device store: %w", err)
	}

	// Read a persisted TTL before opening the store, which sweeps files on startup.
	ttl := cfg.OfflineTTL
	var runtimeCfg persistedRuntimeConfig
	if raw, e := os.ReadFile(filepath.Join(cfg.DataDir, "server_config.json")); e == nil && json.Unmarshal(raw, &runtimeCfg) == nil && validTTL(runtimeCfg.OfflineTTLSeconds) {
		ttl = time.Duration(runtimeCfg.OfflineTTLSeconds) * time.Second
	}
	offlineStore, err := store.NewOfflineStore(
		cfg.DataDir,
		cfg.MaxOfflineFileBytes,
		cfg.MaxOfflineTotalBytes,
		ttl,
	)
	if err != nil {
		return nil, fmt.Errorf("init offline store: %w", err)
	}

	s := &Server{
		cfg:                  cfg,
		devices:              deviceStore,
		offline:              offlineStore,
		hub:                  relay.NewHub(),
		relayV2:              newRelayStore(),
		logger:               logger,
		receiverTimeout:      DefaultReceiverTimeout,
		p2pOfferTimeout:      DefaultP2POfferTimeout,
		clipboardPullTimeout: DefaultClipboardPullTimeout,
		cleanInterval:        DefaultCleanInterval,
		multipart:            make(map[string]*multipartSession),
		multipartIdleTTL:     DefaultMultipartIdleTTL,
		shutdownCh:           make(chan struct{}),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				return true
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("POST /api/v1/routes", s.requireAuth(s.syncRoutes))
	mux.HandleFunc("GET /api/v1/server/config", s.requireAuth(s.handleGetServerConfig))
	mux.HandleFunc("PUT /api/v1/server/config", s.requireAuth(s.handleUpdateServerConfig))
	mux.HandleFunc("POST /api/v1/devices/register", s.requireAuth(s.handleRegisterDevice))
	mux.HandleFunc("GET /api/v1/devices", s.requireAuth(s.handleListDevices))
	mux.HandleFunc("GET /api/v1/ws", s.requireWSAuth(s.handleWS))
	mux.HandleFunc("POST /api/v1/p2p/offer", s.requireAuth(s.handleP2POffer))
	mux.HandleFunc("POST /api/v1/clipboard/pull", s.requireAuth(s.handleClipboardPull))
	mux.HandleFunc("HEAD /api/v1/clipboard/pull/{request_id}", s.requireAuth(s.handleClipboardPending))
	mux.HandleFunc("POST /api/v1/clipboard/pull/{request_id}", s.requireAuth(s.handleClipboardPullRespond))
	mux.HandleFunc("POST /api/v1/relay/control", s.requireAuth(s.handleControl))
	mux.HandleFunc("POST /api/v1/relay/authorize", s.requireAuth(s.handleRelayAuthorize))
	mux.HandleFunc("POST /api/v1/relay/push", s.requireAuth(s.handleRelayPush))
	mux.HandleFunc("POST /api/v1/relay/multipart/init", s.requireAuth(s.handleMultipartInit))
	mux.HandleFunc("PUT /api/v1/relay/multipart/{transfer_id}/{chunk_index}", s.requireAuth(s.handleMultipartChunk))
	mux.HandleFunc("POST /api/v1/relay/multipart/{transfer_id}/complete", s.requireAuth(s.handleMultipartComplete))
	mux.HandleFunc("GET /api/v1/relay/outgoing", s.requireAuth(s.handleOutgoing))
	mux.HandleFunc("DELETE /api/v1/relay/outgoing/{transfer_id}", s.requireAuth(s.handleRevoke))
	mux.HandleFunc("GET /api/v1/relay/pending", s.requireAuth(s.handleRelayPending))
	mux.HandleFunc("GET /api/v1/relay/pull/{transfer_id}", s.requireAuth(s.handleRelayPull))
	mux.HandleFunc("DELETE /api/v1/relay/ack/{transfer_id}", s.requireAuth(s.handleRelayAck))
	mux.HandleFunc("POST /api/v1/relay/commit/{transfer_id}", s.requireAuth(s.handleRelayCommit))

	mux.HandleFunc("POST /api/v2/relay/init", s.requireAuth(s.initRelay))
	mux.HandleFunc("PUT /api/v2/relay/{id}/chunk/{index}", s.requireAuth(s.putRelayChunk))
	mux.HandleFunc("GET /api/v2/relay/{id}/chunk/{index}", s.requireAuth(s.getRelayChunk))
	mux.HandleFunc("POST /api/v2/relay/{id}/ack", s.requireAuth(s.ackRelay))
	mux.HandleFunc("GET /api/v2/relay/{id}/status", s.requireAuth(s.statusRelay))
	mux.HandleFunc("DELETE /api/v2/relay/{id}", s.requireAuth(s.deleteRelay))

	s.loadPersistedRuntimeConfig()
	s.handler = s.stripBasePathMiddleware(mux)
	s.startMultipartJanitor()
	return s, nil
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Hub returns the underlying WebSocket/stream hub.
func (s *Server) Hub() *relay.Hub {
	return s.hub
}

// OfflineStore returns the offline spool store.
func (s *Server) OfflineStore() *store.OfflineStore {
	return s.offline
}

// DeviceStore returns the device registry store.
func (s *Server) DeviceStore() *store.DeviceStore {
	return s.devices
}

// SetReceiverTimeout overrides the wait time for an online target to pull a live stream.
func (s *Server) SetReceiverTimeout(d time.Duration) {
	if d > 0 {
		s.receiverTimeout = d
	}
}

// SetP2POfferTimeout overrides the wait time for a P2P answer frame (default 2.5s).
func (s *Server) SetP2POfferTimeout(d time.Duration) {
	if d > 0 {
		s.p2pOfferTimeout = d
	}
}

// SetMultipartIdleTTL overrides the idle expiry duration for abandoned multipart uploads (default 2m).
func (s *Server) SetMultipartIdleTTL(d time.Duration) {
	if d > 0 {
		s.multipartMu.Lock()
		s.multipartIdleTTL = d
		s.multipartMu.Unlock()
	}
}

// StartCleaner launches the periodic background offline TTL cleaner until ctx is cancelled.
func (s *Server) StartCleaner(ctx context.Context) {
	interval := s.cleanInterval
	if interval <= 0 {
		interval = DefaultCleanInterval
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if removed := s.offline.CleanExpired(); removed > 0 {
					s.logger.Info("cleaned expired offline transfers", "removed", removed)
				}
			}
		}
	}()
}

// Shutdown closes active WebSocket clients, cleans up multipart sessions, and cancels unclaimed streams.
func (s *Server) Shutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
		s.relayV2.shutdown()
		s.receipts.shutdown()
		s.abortAllMultipart()
		s.hub.CloseAll()
	})
}

// stripBasePathMiddleware strips cfg.BasePath if present while still accepting already-stripped paths.
func (s *Server) stripBasePathMiddleware(next http.Handler) http.Handler {
	basePath := s.cfg.BasePath
	if basePath == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == basePath || strings.HasPrefix(r.URL.Path, basePath+"/") {
			r2 := r.Clone(r.Context())
			trimmed := strings.TrimPrefix(r.URL.Path, basePath)
			if trimmed == "" {
				trimmed = "/"
			}
			r2.URL.Path = trimmed
			if r.URL.RawPath != "" && strings.HasPrefix(r.URL.RawPath, basePath) {
				rawTrimmed := strings.TrimPrefix(r.URL.RawPath, basePath)
				if rawTrimmed == "" {
					rawTrimmed = "/"
				}
				r2.URL.RawPath = rawTrimmed
			}
			next.ServeHTTP(w, r2)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.checkToken(extractBearerToken(r)) {
			writeError(w, http.StatusUnauthorized, protocol.ErrCodeUnauthorized, "invalid or missing bearer token")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireWSAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := extractBearerToken(r)
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if !s.checkToken(token) {
			writeError(w, http.StatusUnauthorized, protocol.ErrCodeUnauthorized, "invalid or missing token")
			return
		}
		next(w, r)
	}
}

func (s *Server) checkToken(candidate string) bool {
	if candidate == "" || s.cfg.Token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.cfg.Token)) == 1
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		return ""
	}
	const prefix = "Bearer "
	if len(auth) <= len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(auth[len(prefix):])
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protocol.HealthResponse{
		OK:      true,
		Version: protocol.Version,
	})
}

func validTTL(sec int64) bool { return sec > 0 && sec <= int64((1<<63-1)/time.Second) }

type persistedRuntimeConfig struct {
	OfflineTTLSeconds    int64 `json:"offline_ttl_seconds,omitempty"`
	MaxOfflineFileBytes  int64 `json:"max_offline_file_bytes"`
	MaxOfflineTotalBytes int64 `json:"max_offline_total_bytes"`
}

func (s *Server) runtimeConfigPath() string {
	return filepath.Join(s.cfg.DataDir, "server_config.json")
}

func (s *Server) loadPersistedRuntimeConfig() {
	raw, err := os.ReadFile(s.runtimeConfigPath())
	if err != nil {
		return
	}
	var pc persistedRuntimeConfig
	if err := json.Unmarshal(raw, &pc); err != nil {
		return
	}
	if pc.MaxOfflineFileBytes < config.MinOfflineFileBytes {
		return
	}
	total := pc.MaxOfflineTotalBytes
	if total < pc.MaxOfflineFileBytes {
		total = config.ComputeDefaultTotalBytes(pc.MaxOfflineFileBytes)
	}
	s.offline.SetLimits(pc.MaxOfflineFileBytes, total)
}

func (s *Server) savePersistedRuntimeConfig(maxFileBytes, maxTotalBytes, ttl int64) error {
	data, err := json.MarshalIndent(persistedRuntimeConfig{
		OfflineTTLSeconds:    ttl,
		MaxOfflineFileBytes:  maxFileBytes,
		MaxOfflineTotalBytes: maxTotalBytes,
	}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := s.runtimeConfigPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.runtimeConfigPath())
}

func (s *Server) currentServerConfigResponse() protocol.ServerConfigResponse {
	maxFile, maxTotal := s.offline.Limits()
	maxMB := maxFile / (1024 * 1024)
	if maxMB < 1 && maxFile > 0 {
		maxMB = 1
	}
	return protocol.ServerConfigResponse{
		OK:                   true,
		MaxOfflineMB:         maxMB,
		MinOfflineMB:         config.MinOfflineMB,
		MaxOfflineFileBytes:  maxFile,
		MaxOfflineTotalBytes: maxTotal,
		OfflineTTLSeconds:    int64(s.offline.TTL() / time.Second),
	}
}

func (s *Server) offlineLimitLabel() string {
	maxFile := s.offline.MaxFileBytes()
	if maxFile >= 1024*1024 {
		return fmt.Sprintf("%dMB", maxFile/(1024*1024))
	}
	return fmt.Sprintf("%dB", maxFile)
}

func (s *Server) handleGetServerConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.currentServerConfigResponse())
}

func (s *Server) handleUpdateServerConfig(w http.ResponseWriter, r *http.Request) {
	var req protocol.ServerConfigUpdateRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16*1024))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	if req.MaxOfflineMB < config.MinOfflineMB {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, fmt.Sprintf("VPS 缓冲下限为 %d MB", config.MinOfflineMB))
		return
	}
	const maxSafeMB = int64(^uint64(0)>>1) / (1024 * 1024)
	if req.MaxOfflineMB > maxSafeMB {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "max_offline_mb out of int64 range")
		return
	}
	maxFileBytes := req.MaxOfflineMB * 1024 * 1024
	var maxTotalBytes int64
	if req.MaxOfflineTotalMB >= req.MaxOfflineMB && req.MaxOfflineTotalMB <= maxSafeMB {
		maxTotalBytes = req.MaxOfflineTotalMB * 1024 * 1024
	} else {
		maxTotalBytes = config.ComputeDefaultTotalBytes(maxFileBytes)
	}

	s.configMu.Lock()
	defer s.configMu.Unlock()
	ttl := req.OfflineTTLSeconds
	if ttl == 0 {
		ttl = int64(s.offline.TTL() / time.Second)
	} else if !validTTL(ttl) {
		writeError(w, 400, protocol.ErrCodeBadRequest, "invalid retention")
		return
	}
	if err := s.savePersistedRuntimeConfig(maxFileBytes, maxTotalBytes, ttl); err != nil {
		s.logger.Error("failed to persist server_config.json", "err", err)
		writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to save server config")
		return
	}
	s.offline.SetLimits(maxFileBytes, maxTotalBytes)
	s.offline.SetTTL(time.Duration(ttl) * time.Second)
	s.logger.Info("updated offline buffer config", "max_offline_mb", req.MaxOfflineMB, "max_total_mb", maxTotalBytes/(1024*1024))
	writeJSON(w, http.StatusOK, s.currentServerConfigResponse())
}

func (s *Server) handleClipboardPull(w http.ResponseWriter, r *http.Request) {
	var req protocol.ClipboardPullRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 32*1024))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	req.FromDeviceID = strings.TrimSpace(req.FromDeviceID)
	req.ToDeviceID = strings.TrimSpace(req.ToDeviceID)
	if !protocol.IsSafeID(req.ToDeviceID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing to_device_id")
		return
	}
	if !s.hub.IsOnline(req.ToDeviceID) {
		writeError(w, http.StatusConflict, protocol.ErrCodeTargetOffline, "target device offline")
		return
	}

	from, to := r.Header.Values(protocol.HeaderFromID), r.Header.Values(protocol.HeaderToID)
	bound := len(from)+len(to) != 0
	if bound && (len(from) != 1 || len(to) != 1 || from[0] != req.FromDeviceID || to[0] != req.ToDeviceID || !protocol.IsSafeID(req.FromDeviceID) || req.FromDeviceID == req.ToDeviceID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid clipboard peers")
		return
	}
	requestID := protocol.NewID("cp_")
	// 30000 is the Dev21 capability value. Keep the 40s transport lease
	// for mixed versions. Dev22 phones cap the decision locally at 20s.
	// Neither HEAD probes nor changing hints restart this lease.
	timeout, consent := s.clipboardPullTimeout, 0
	if values := r.Header.Values("X-AirClip-Consent-Ms"); bound && len(values) == 1 && values[0] == "30000" {
		consent, timeout = 30000, 40*time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	respCh, err := s.hub.RegisterClipboardRequest(ctx, requestID, req.FromDeviceID, req.ToDeviceID, bound)
	if err != nil {
		writeError(w, http.StatusConflict, protocol.ErrCodeBadRequest, "duplicate clipboard pull request")
		return
	}

	hints := r.Header.Values("X-AirClip-Pull-Hints")
	detailed := len(hints) == 1 && hints[0] == "1"
	var prompt <-chan string
	if consent != 0 {
		prompt = s.hub.ObserveClipboardPrompt(requestID)
	}
	pushed := s.hub.SendJSON(req.ToDeviceID, protocol.WSClipboardPullRequestMessage{
		ConsentMS:    consent,
		Type:         "clipboard_pull_request",
		RequestID:    requestID,
		FromDeviceID: req.FromDeviceID,
		ToDeviceID:   req.ToDeviceID,
	})
	if !pushed {
		s.hub.CancelClipboardPull(requestID)
		writeError(w, http.StatusConflict, protocol.ErrCodeTargetOffline, "target device offline")
		return
	}

	for {
		select {
		case hint := <-prompt:
			if !detailed {
				prompt = nil // Dev21 clients only expect one pending event.
			}
			if !s.hub.PendingClipboardPull(requestID, req.FromDeviceID, req.ToDeviceID) {
				continue
			}
			if detailed && hint != "pending" {
				w.Header().Set("X-AirClip-Pull-Hint", hint)
			}
			w.Header().Set("X-AirClip-Pull-State", "pending")
			w.Header().Set(protocol.HeaderFromID, req.ToDeviceID)
			w.Header().Set(protocol.HeaderToID, req.FromDeviceID)
			w.WriteHeader(http.StatusProcessing)
			w.Header().Del("X-AirClip-Pull-State")
			w.Header().Del("X-AirClip-Pull-Hint")
			w.Header().Del(protocol.HeaderFromID)
			w.Header().Del(protocol.HeaderToID)
			continue
		case payload := <-respCh:
			targetName := req.ToDeviceID
			if dev, ok := s.devices.Get(req.ToDeviceID); ok && dev.Name != "" {
				targetName = dev.Name
			}
			mimeType := payload.MimeType
			if mimeType == "" {
				if payload.Kind == protocol.KindImage {
					mimeType = "image/png"
				} else {
					mimeType = "text/plain; charset=utf-8"
				}
			}
			w.Header().Set("Content-Type", mimeType)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set(protocol.HeaderKind, payload.Kind)
			w.Header().Set(protocol.HeaderMime, mimeType)
			w.Header().Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(payload.Filename))
			if payload.Message != "" {
				w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(payload.Message))
			}
			w.Header().Set(protocol.HeaderFromID, req.ToDeviceID)
			if bound {
				w.Header().Set(protocol.HeaderToID, req.FromDeviceID)
			}
			w.Header().Set(protocol.HeaderFromName, protocol.EncodeHeaderValue(targetName))
			w.Header().Set(protocol.HeaderMode, protocol.ModeStream)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload.Body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload.Body)
			return
		case <-ctx.Done():
			s.hub.CancelClipboardPull(requestID)
			if r.Context().Err() == nil {
				writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeClipboardTimeout, "目标设备读取剪贴板超时")
			}
			return
		}
	}
}

func (s *Server) handleClipboardPending(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	from, to, state := r.Header.Values(protocol.HeaderFromID), r.Header.Values(protocol.HeaderToID), r.Header.Values("X-AirClip-Pull-State")
	if len(from) != 1 || len(to) != 1 || len(state) > 1 || len(state) == 1 && state[0] != "pending" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	prompt := ""
	if len(state) == 1 {
		prompt = "pending"
		// A proxy or old phone may omit the optional detail. Forward only
		// known, unambiguous hints, never arbitrary remote strings.
		if values := r.Header.Values("X-AirClip-Pull-Hint"); len(values) == 1 {
			switch values[0] {
			case "locked", "open", "confirm":
				prompt = values[0]
			}
		}
	}
	left, valid := s.hub.CheckClipboardPrompt(r.PathValue("request_id"), from[0], to[0], prompt)
	if !valid {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if left > 0 {
		w.Header().Set("X-AirClip-Pull-Remaining-Ms", strconv.FormatInt(left.Milliseconds(), 10))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleClipboardPullRespond(w http.ResponseWriter, r *http.Request) {
	requestID := strings.TrimSpace(r.PathValue("request_id"))
	if !protocol.IsSafeID(requestID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid request_id")
		return
	}

	from, to := r.Header.Values(protocol.HeaderFromID), r.Header.Values(protocol.HeaderToID)
	if len(from)+len(to) != 0 && (len(from) != 1 || len(to) != 1 || !s.hub.PendingClipboardPull(requestID, to[0], from[0])) {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "clipboard request expired or peers changed")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(r.Header.Get(protocol.HeaderKind)))
	if kind == "" {
		kind = "empty"
	}
	mimeType := strings.TrimSpace(r.Header.Get(protocol.HeaderMime))
	filename := protocol.DecodeFilename(strings.TrimSpace(r.Header.Get(protocol.HeaderFilename)))
	msg := protocol.DecodeHeaderValue(strings.TrimSpace(r.Header.Get(protocol.HeaderMessage)))

	body, err := io.ReadAll(io.LimitReader(r.Body, maxClipboardPullBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "failed to read clipboard payload")
		return
	}
	if int64(len(body)) > maxClipboardPullBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, protocol.ErrCodeBadRequest, "剪贴板内容超过 25MB 实时拉取上限")
		return
	}

	delivered := s.hub.DeliverClipboardReply(requestID, r.Header.Get(protocol.HeaderFromID), r.Header.Get(protocol.HeaderToID), relay.ClipboardPullPayload{
		Kind:     kind,
		MimeType: mimeType,
		Filename: filename,
		Message:  msg,
		Body:     body,
	})
	if !delivered {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "clipboard pull request expired or not found")
		return
	}
	writeJSON(w, http.StatusOK, protocol.AckResponse{OK: true})
}

func (s *Server) handleRegisterDevice(w http.ResponseWriter, r *http.Request) {
	var req protocol.RegisterDeviceRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 64*1024))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	if req.DeviceID == "" {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "device_id is required")
		return
	}

	if _, err := s.devices.Register(req); err != nil {
		s.logger.Error("failed to register device", "device_id", req.DeviceID, "err", err)
		writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to persist device")
		return
	}

	devices := s.devices.List()
	s.hub.BroadcastJSON(protocol.WSDevicesUpdatedMessage{
		Type:    "devices_updated",
		Devices: devices,
	})

	writeJSON(w, http.StatusOK, protocol.DevicesResponse{
		OK:      true,
		Devices: devices,
	})
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protocol.DevicesResponse{
		OK:      true,
		Devices: s.devices.List(),
	})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Warn("websocket upgrade failed", "err", err)
		return
	}
	conn.SetReadLimit(256 * 1024)

	// Step 1: Read mandatory initial hello frame.
	_ = conn.SetReadDeadline(time.Now().Add(helloReadTimeout))
	var hello protocol.WSClientMessage
	if err := conn.ReadJSON(&hello); err != nil {
		_ = conn.Close()
		return
	}
	hello.DeviceID = strings.TrimSpace(hello.DeviceID)
	if hello.Type != "hello" || hello.DeviceID == "" {
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "first frame must be hello with device_id"),
			time.Now().Add(2*time.Second),
		)
		_ = conn.Close()
		return
	}

	// Step 2: Mark device online and send welcome directly before entering hub broadcasts.
	if _, err := s.devices.SetOnline(protocol.DeviceInfo{
		DeviceID:  hello.DeviceID,
		Name:      strings.TrimSpace(hello.Name),
		Platform:  strings.TrimSpace(hello.Platform),
		LanAddrs:  hello.LanAddrs,
		LanCertFP: strings.TrimSpace(hello.LanCertFP),
	}); err != nil {
		s.logger.Error("failed to mark device online", "device_id", hello.DeviceID, "err", err)
		_ = conn.Close()
		return
	}

	devices := s.devices.List()
	pending := s.offline.PendingForDevice(hello.DeviceID)
	welcome := protocol.WSWelcomeMessage{
		Type:         "welcome",
		Devices:      devices,
		PendingItems: pending,
	}

	_, pongTimeout, writeTimeout := s.hub.Timeouts()
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := conn.WriteJSON(welcome); err != nil {
		if !s.hub.IsOnline(hello.DeviceID) {
			_, _ = s.devices.SetOffline(hello.DeviceID)
		}
		_ = conn.Close()
		return
	}

	// Step 3: Register client, start writer goroutine, notify peers.
	client := relay.NewClient(hello.DeviceID, conn, r.Header.Get("X-AirClip-Relay") == "2")
	s.hub.RegisterClient(client)
	go s.hub.RunWriter(client)
	s.replayRelayTransfers(client)

	s.logger.Info("device connected", "device_id", hello.DeviceID, "name", hello.Name, "pending", len(pending))
	s.hub.BroadcastJSONExcept(hello.DeviceID, protocol.WSDevicesUpdatedMessage{
		Type:    "devices_updated",
		Devices: devices,
	})

	defer func() {
		client.Close()
		if s.hub.UnregisterClient(client) {
			if _, err := s.devices.SetOffline(hello.DeviceID); err != nil {
				s.logger.Error("failed to mark device offline", "device_id", hello.DeviceID, "err", err)
			}
			s.logger.Info("device disconnected", "device_id", hello.DeviceID)
			s.hub.BroadcastJSON(protocol.WSDevicesUpdatedMessage{
				Type:    "devices_updated",
				Devices: s.devices.List(),
			})
		}
	}()

	// Step 4: Configure heartbeat pong deadline & read subsequent control frames.
	_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongTimeout))
	})

	for {
		var msg protocol.WSClientMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		// Any valid inbound message also confirms liveness.
		_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))

		switch msg.Type {
		case "update_lan":
			if _, ok, err := s.devices.UpdateLAN(hello.DeviceID, msg.LanAddrs, strings.TrimSpace(msg.LanCertFP)); err != nil {
				s.logger.Error("failed to update LAN info", "device_id", hello.DeviceID, "err", err)
			} else if ok {
				s.hub.BroadcastJSON(protocol.WSDevicesUpdatedMessage{
					Type:    "devices_updated",
					Devices: s.devices.List(),
				})
			}
		case "p2p_answer":
			sessionID := strings.TrimSpace(msg.SessionID)
			if protocol.IsSafeID(sessionID) {
				s.hub.DeliverP2PAnswer(sessionID, hello.DeviceID, msg.Candidates)
			}
		case "ping":
			// Optional application-level keepalive.
		}
	}
}

func (s *Server) handleP2POffer(w http.ResponseWriter, r *http.Request) {
	var req protocol.P2POfferRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 64*1024))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid JSON body")
		return
	}

	req.SessionID = strings.TrimSpace(req.SessionID)
	req.FromDeviceID = strings.TrimSpace(req.FromDeviceID)
	req.ToDeviceID = strings.TrimSpace(req.ToDeviceID)
	if !protocol.IsSafeID(req.SessionID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing session_id")
		return
	}
	if !protocol.IsSafeID(req.FromDeviceID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing from_device_id")
		return
	}
	if !protocol.IsSafeID(req.ToDeviceID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing to_device_id")
		return
	}
	if req.Candidates == nil {
		req.Candidates = make([]string, 0)
	}

	if !s.hub.IsOnline(req.ToDeviceID) {
		writeError(w, http.StatusConflict, protocol.ErrCodeTargetOffline, "target device offline")
		return
	}

	answerCh, err := s.hub.RegisterP2POffer(req.SessionID, req.ToDeviceID)
	if err != nil {
		writeError(w, http.StatusConflict, protocol.ErrCodeBadRequest, "duplicate p2p session_id")
		return
	}
	defer s.hub.CancelP2POffer(req.SessionID)

	pushed := s.hub.SendJSON(req.ToDeviceID, protocol.WSP2POfferMessage{
		Type:         "p2p_offer",
		SessionID:    req.SessionID,
		FromDeviceID: req.FromDeviceID,
		Candidates:   req.Candidates,
	})
	if !pushed {
		writeError(w, http.StatusConflict, protocol.ErrCodeTargetOffline, "target device offline")
		return
	}

	timer := time.NewTimer(s.p2pOfferTimeout)
	defer timer.Stop()

	select {
	case candidates := <-answerCh:
		if candidates == nil {
			candidates = make([]string, 0)
		}
		writeJSON(w, http.StatusOK, protocol.P2POfferResponse{
			OK:         true,
			SessionID:  req.SessionID,
			Candidates: candidates,
		})
	case <-timer.C:
		writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeP2PTimeout, "p2p answer timeout")
	case <-r.Context().Done():
		return
	}
}

func (s *Server) handleRelayPush(w http.ResponseWriter, r *http.Request) {
	meta, err := parsePushHeaders(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, err.Error())
		return
	}

	permission, ok := s.admitRelay(w, r, meta)
	if !ok {
		return
	}

	// Online path: zero-disk live io.Pipe streaming relay.
	if s.hub.IsOnline(meta.ToDeviceID) {
		meta.Mode = protocol.ModeStream
		sess := s.hub.CreateStream(meta)

		pushed := s.hub.SendJSON(meta.ToDeviceID, protocol.WSIncomingTransferMessage{
			Type:     "incoming_transfer",
			Transfer: meta,
		})
		if pushed {
			s.serveLiveStreamPush(w, r, sess)
			return
		}

		// Target dropped right as we attempted to signal it; cancel stream and fall back to offline spool.
		s.hub.CancelStream(meta.TransferID, errors.New("target disconnected before signal"))
	}

	if !permission.canStore(w) {
		return
	}
	s.serveOfflinePush(w, r, meta)
}

func (s *Server) serveLiveStreamPush(w http.ResponseWriter, r *http.Request, sess *relay.StreamSession) {
	timer := time.NewTimer(s.receiverTimeout)
	defer timer.Stop()

	select {
	case <-sess.Claimed():
		// Receiver connected to pull endpoint; start streaming.
	case <-timer.C:
		if s.hub.CancelStream(sess.Meta.TransferID, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer within 20s")
			return
		}
		// Receiver won the claim race at the same instant; proceed.
	case <-r.Context().Done():
		if !s.hub.CancelStream(sess.Meta.TransferID, r.Context().Err()) {
			sess.CloseWriter(r.Context().Err())
		}
		return
	}

	// Cancel blocked pipe write if sender disconnects mid-stream.
	copyDone := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			sess.CloseWriter(r.Context().Err())
		case <-copyDone:
		}
	}()

	buf := make([]byte, streamCopyBufSize)
	written, copyErr := io.CopyBuffer(sess.Writer(), r.Body, buf)
	close(copyDone)

	if copyErr != nil {
		sess.CloseWriter(copyErr)
	} else {
		sess.CloseWriter(nil)
	}

	// Wait until receiver finishes reading & flushing all bytes.
	var result relay.StreamResult
	select {
	case result = <-sess.Done():
	case <-r.Context().Done():
		return
	}

	if copyErr != nil || result.Err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "live stream aborted before completion")
		return
	}

	s.finishLiveRelay(w, r, sess.Meta.TransferID, written, result.Committed)
}

func (s *Server) serveOfflinePush(w http.ResponseWriter, r *http.Request, meta protocol.TransferMeta) {
	meta.Mode = protocol.ModeOffline
	// Preserve the existing quota error for oversized declarations. For
	// chunked bodies the store enforces the exact byte count during copying.
	if meta.Size >= 0 && meta.Size <= s.offline.MaxFileBytes() && r.ContentLength >= 0 && r.ContentLength != meta.Size {
		s.writeOfflineStoreError(w, store.ErrOfflineSizeMismatch)
		return
	}
	saved, err := s.offline.Save(r.Context(), meta, r.Body)
	if err != nil {
		s.writeOfflineStoreError(w, err)
		return
	}

	writeJSON(w, http.StatusAccepted, protocol.RelayPushResponse{
		OK:         true,
		TransferID: saved.TransferID,
		Mode:       protocol.ModeOffline,
		Bytes:      saved.Size,
	})
}

func (s *Server) handleRelayPending(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	if !protocol.IsSafeID(deviceID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing device_id")
		return
	}
	items := s.offline.PendingForDevice(deviceID)
	if items == nil {
		items = make([]protocol.TransferMeta, 0)
	}
	writeJSON(w, http.StatusOK, protocol.RelayPendingResponse{
		OK:    true,
		Items: items,
	})
}

func (s *Server) handleRelayPull(w http.ResponseWriter, r *http.Request) {
	transferID := strings.TrimSpace(r.PathValue("transfer_id"))
	if !protocol.IsSafeID(transferID) {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "transfer not found")
		return
	}

	// 1. Check live stream sessions first.
	if sess, ok := s.hub.ClaimStream(transferID); ok {
		defer sess.CloseReader(nil)

		receipt := beginPull(w, r, sess.Meta)

		pullDone := make(chan struct{})
		go func() {
			select {
			case <-r.Context().Done():
				sess.CloseReader(r.Context().Err())
			case <-pullDone:
			}
		}()

		buf := make([]byte, streamCopyBufSize)
		n, copyErr := io.CopyBuffer(w, sess.Reader(), buf)
		close(pullDone)

		if copyErr == nil && r.Context().Err() != nil {
			copyErr = r.Context().Err()
		}
		var committed <-chan bool
		if receipt && copyErr == nil {
			m := sess.Meta
			if m.Size >= 0 && n != m.Size {
				copyErr = io.ErrUnexpectedEOF
			} else {
				m.Size = n
				committed = s.receipts.register(m, nil, s.receiverTimeout, "")
				if committed == nil {
					copyErr = io.ErrClosedPipe
				}
			}
		}
		if copyErr != nil {
			sess.CloseReader(copyErr)
		}
		sess.FinishWithReceipt(copyErr, committed)
		if receipt && copyErr != nil {
			panic(http.ErrAbortHandler) // Do not send clean EOF on a truncated GET.
		}
		return
	}

	// 2. Fallback to offline spool files with exclusive pull lease so concurrent
	// pull/pending requests never deliver duplicate copies of the same transfer.
	meta, f, release, err := s.offline.ClaimOpen(transferID, wantsCommit(r))
	if err != nil {
		if errors.Is(err, store.ErrOfflineNotFound) {
			writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "transfer not found")
			return
		}
		if errors.Is(err, store.ErrOfflineInProgress) {
			writeError(w, http.StatusConflict, protocol.ErrCodeTransferInProgress, "transfer is already being pulled")
			return
		}
		s.logger.Error("failed to open offline transfer", "transfer_id", transferID, "err", err)
		writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to read offline transfer")
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	defer f.Close()

	receipt := beginPull(w, r, meta)
	buf := make([]byte, streamCopyBufSize)
	n, err := io.CopyBuffer(w, f, buf)
	if receipt {
		if err != nil || r.Context().Err() != nil || n != meta.Size || s.receipts.register(meta, release, s.receiverTimeout, w.Header().Get(receiptIDHeader)) == nil {
			panic(http.ErrAbortHandler)
		}
		release = nil // The pending receipt now owns this lease.
	}
}

func (s *Server) handleRelayAck(w http.ResponseWriter, r *http.Request) {
	transferID := strings.TrimSpace(r.PathValue("transfer_id"))
	if !protocol.IsSafeID(transferID) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid transfer_id")
		return
	}
	if err := s.offline.AckLegacy(transferID); err != nil {
		writeError(w, http.StatusConflict, protocol.ErrCodeTransferInProgress, "transfer requires application commit")
		return
	}
	writeJSON(w, http.StatusOK, protocol.AckResponse{OK: true})
}

func parsePushHeaders(r *http.Request) (protocol.TransferMeta, error) {
	h := r.Header
	toID := strings.TrimSpace(h.Get(protocol.HeaderToID))
	if toID == "" {
		return protocol.TransferMeta{}, errors.New("X-AirClip-To-Id header is required")
	}

	fromID := strings.TrimSpace(h.Get(protocol.HeaderFromID))
	if fromID == toID {
		return protocol.TransferMeta{}, errors.New("cannot send to self")
	}
	fromName := protocol.DecodeHeaderValue(strings.TrimSpace(h.Get(protocol.HeaderFromName)))
	if fromName == "" {
		fromName = fromID
	}

	batchID := strings.TrimSpace(h.Get(protocol.HeaderBatchID))
	if batchID == "" {
		batchID = protocol.NewID("b_")
	}

	batchIndex := 0
	if v := strings.TrimSpace(h.Get(protocol.HeaderBatchIndex)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return protocol.TransferMeta{}, errors.New("X-AirClip-Batch-Index must be a non-negative integer")
		}
		batchIndex = n
	}

	batchTotal := 1
	if v := strings.TrimSpace(h.Get(protocol.HeaderBatchTotal)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return protocol.TransferMeta{}, errors.New("X-AirClip-Batch-Total must be >= 1")
		}
		batchTotal = n
	}
	if batchIndex >= batchTotal {
		return protocol.TransferMeta{}, errors.New("X-AirClip-Batch-Index must be < X-AirClip-Batch-Total")
	}

	kind := strings.ToLower(strings.TrimSpace(h.Get(protocol.HeaderKind)))
	if kind == "" {
		kind = protocol.KindFile
	}
	if !protocol.IsValidKind(kind) {
		return protocol.TransferMeta{}, fmt.Errorf("invalid X-AirClip-Kind %q", kind)
	}

	filename := protocol.DecodeFilename(strings.TrimSpace(h.Get(protocol.HeaderFilename)))
	if filename == "" {
		if kind == protocol.KindText {
			filename = "clipboard.txt"
		} else {
			filename = "unnamed"
		}
	}

	mimeType := strings.TrimSpace(h.Get(protocol.HeaderMime))
	if mimeType == "" {
		if kind == protocol.KindText {
			mimeType = "text/plain; charset=utf-8"
		} else {
			mimeType = "application/octet-stream"
		}
	}

	size := r.ContentLength // -1 if unknown
	if v := strings.TrimSpace(h.Get(protocol.HeaderSize)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < -1 {
			return protocol.TransferMeta{}, errors.New("X-AirClip-Size must be an integer >= -1")
		}
		size = n
	}

	syncSource := strings.ToLower(strings.TrimSpace(h.Get(protocol.HeaderSyncSource)))
	if syncSource == "" {
		syncSource = protocol.SyncSourceShare
	}
	if !protocol.IsValidSyncSource(syncSource) {
		return protocol.TransferMeta{}, fmt.Errorf("invalid X-AirClip-Sync-Source %q", syncSource)
	}

	return protocol.TransferMeta{
		TransferID:     protocol.NewID("tr_"),
		BatchID:        batchID,
		BatchIndex:     batchIndex,
		BatchTotal:     batchTotal,
		FromDeviceID:   fromID,
		FromDeviceName: fromName,
		ToDeviceID:     toID,
		Kind:           kind,
		Filename:       filename,
		MimeType:       mimeType,
		Size:           size,
		SyncSource:     syncSource,
		CreatedAt:      time.Now().Unix(),
	}, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, protocol.ErrorResponse{
		OK:    false,
		Code:  code,
		Error: message,
	})
}
