package lan

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// TransferIngestor receives an incoming transfer stream.
type TransferIngestor interface {
	Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error)
}

// Server is the embedded LAN HTTPS receiver (GET /api/v1/lan/ping, POST /api/v1/lan/push, GET /api/v1/lan/clipboard).
type Server struct {
	httpServer   *http.Server
	listener     net.Listener
	port         int
	cert         *CertBundle
	getConfig    func() config.Config
	ingestor     TransferIngestor
	clipMu       sync.RWMutex
	getClipboard func() protocol.ClipboardSnapshot
}

// StartServer starts the embedded HTTPS receiver on preferredPort (falling back to any free port if busy).
func StartServer(preferredPort int, cert *CertBundle, getConfig func() config.Config, ingestor TransferIngestor) (*Server, error) {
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
	tlsLn := tls.NewListener(ln, tlsCfg)

	s := &Server{
		listener:  tlsLn,
		port:      tcpAddr.Port,
		cert:      cert,
		getConfig: getConfig,
		ingestor:  ingestor,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/lan/ping", s.handlePing)
	mux.HandleFunc("/api/v1/lan/push", s.handlePush)
	mux.HandleFunc("/api/v1/lan/clipboard", s.handleClipboardPull)

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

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
func (s *Server) SetClipboardProvider(fn func() protocol.ClipboardSnapshot) {
	s.clipMu.Lock()
	defer s.clipMu.Unlock()
	s.getClipboard = fn
}

// Close gracefully shuts down the LAN HTTPS server.
func (s *Server) Close(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) authenticate(r *http.Request) (config.Config, bool) {
	cfg := s.getConfig()
	if cfg.Token == "" {
		return cfg, false
	}
	got := protocol.BearerToken(r.Header.Get("Authorization"))
	return cfg, protocol.ConstantTimeTokenEqual(got, cfg.Token)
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
	writeJSON(w, http.StatusOK, protocol.LANPingResponse{
		OK:       true,
		DeviceID: cfg.DeviceID,
		Name:     cfg.DeviceName,
		Platform: protocol.PlatformWindows,
	})
}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, protocol.ErrorResponse{OK: false, Code: "METHOD_NOT_ALLOWED", Error: "POST required"})
		return
	}
	_, ok := s.authenticate(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{OK: false, Code: "UNAUTHORIZED", Error: "invalid or missing bearer token"})
		return
	}

	meta, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeLAN)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{OK: false, Code: "INVALID_HEADERS", Error: err.Error()})
		return
	}

	written, err := s.ingestor.Ingest(meta, r.Body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{OK: false, Code: "INGEST_FAILED", Error: err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, protocol.LANPushResponse{
		OK:    true,
		Mode:  protocol.ModeLAN,
		Bytes: written,
	})
}

func (s *Server) handleClipboardPull(w http.ResponseWriter, r *http.Request) {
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
	provider := s.getClipboard
	s.clipMu.RUnlock()

	snap := protocol.ClipboardSnapshot{Kind: "empty", Message: "电脑剪贴板为空"}
	if provider != nil {
		snap = provider()
	}
	mimeType := snap.MimeType
	if mimeType == "" {
		if snap.Kind == protocol.KindImage {
			mimeType = "image/png"
		} else {
			mimeType = "text/plain; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(protocol.HeaderKind, snap.Kind)
	w.Header().Set(protocol.HeaderMime, mimeType)
	if snap.Filename != "" {
		w.Header().Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(snap.Filename))
	}
	if snap.Message != "" {
		w.Header().Set(protocol.HeaderMessage, protocol.EncodeHeaderValue(snap.Message))
	}
	w.Header().Set(protocol.HeaderFromID, cfg.DeviceID)
	w.Header().Set(protocol.HeaderFromName, protocol.EncodeHeaderValue(cfg.DeviceName))
	w.Header().Set("X-AirClip-Mode", protocol.ModeLAN)
	w.Header().Set("Content-Length", strconv.Itoa(len(snap.Body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(snap.Body)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
