package lan

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	pullAcceptFile   = "X-AirClip-Accept-File"
	pullAcceptFiles  = "X-AirClip-Accept-Files"
	pullTimeout      = "X-AirClip-Pull-Timeout-Ms"
	PullIDHeader     = "X-AirClip-Pull-Id"
	MaxLivePullFiles = 1000
)

// LivePullOptions describes the formats the requester can receive on this GET.
type LivePullOptions struct {
	AcceptFile, AcceptFiles bool
	RemoteAddr              string // connection endpoint, never a forwarded header
	PullID                  string // if set, confirm this specific request before reading
}

func (o LivePullOptions) FileKind(count int, firstSize int64) string {
	if o.AcceptFile && count == 1 && firstSize <= 25<<20 {
		return protocol.KindFile
	}
	if o.AcceptFile && o.AcceptFiles {
		return "files"
	}
	return "" // Pre-extension client: only the requester can receive a reverse transfer.
}

// LiveClipboardFile carries only a basename and an opener bound to an approved
// file. Local paths must never appear in response metadata or error messages.
type LiveClipboardFile struct {
	Name string
	Info os.FileInfo
	Open func() (*os.File, error)
}

type LiveClipboardResult struct {
	protocol.ClipboardSnapshot
	Files []LiveClipboardFile
}

// The provider's context expires at the admission deadline. Once streaming
// starts the HTTP request context governs the transfer instead.
type LiveClipboardProvider func(context.Context, string, config.Config, LivePullOptions) LiveClipboardResult

func (s *Server) SetLiveClipboardProvider(provider LiveClipboardProvider) {
	s.clipMu.Lock()
	defer s.clipMu.Unlock()
	s.liveClipboard, s.getClipboard = provider, nil
}

// LiveClipboardHandler exposes the same routes without starting a LAN listener.
func LiveClipboardHandler(getConfig func() config.Config, provider LiveClipboardProvider) http.Handler {
	s := &Server{getConfig: getConfig}
	s.SetLiveClipboardProvider(provider)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/lan/ping", s.handlePing)
	mux.HandleFunc("/api/v1/lan/clipboard", s.handleClipboardPull)
	mux.HandleFunc("/api/v1/lan/clipboard/confirm", s.handlePullConfirm)
	mux.HandleFunc("/api/v1/lan/clipboard/pending", s.handlePullConfirm)
	return mux
}

func livePullID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

// ValidPullID accepts only the canonical encoding of a 16-byte request ID.
func ValidPullID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func parseLivePull(r *http.Request, device string) (LivePullOptions, time.Duration, bool) {
	h := r.Header
	peer := h.Get(protocol.HeaderFromID)
	var opts LivePullOptions
	if r.URL.RequestURI() != "/api/v1/lan/clipboard" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		len(h.Values(protocol.HeaderFromID)) != 1 || !livePullID(peer) || !livePullID(device) || peer == device {
		return opts, 0, false
	}
	for _, name := range []string{pullAcceptFile, pullAcceptFiles} {
		if values := h.Values(name); len(values) > 1 || len(values) == 1 && values[0] != "1" {
			return opts, 0, false
		}
	}
	opts.AcceptFile, opts.AcceptFiles = h.Get(pullAcceptFile) == "1", h.Get(pullAcceptFiles) == "1"
	if opts.AcceptFiles && !opts.AcceptFile {
		return opts, 0, false
	}
	timeout := 15 * time.Second
	if values := h.Values(pullTimeout); len(values) != 0 {
		value, err := strconv.ParseUint(values[0], 10, 16)
		if len(values) != 1 || err != nil || value < 1 || value > 15000 || strconv.FormatUint(value, 10) != values[0] {
			return opts, 0, false
		}
		timeout = time.Duration(value) * time.Millisecond
	}
	// Older Android sends only From. All negotiated reads bind both IDs.
	to := h.Values(protocol.HeaderToID)
	if len(to) == 0 {
		for key := range h {
			if strings.HasPrefix(strings.ToLower(key), "x-airclip-") && !strings.EqualFold(key, protocol.HeaderFromID) {
				return opts, 0, false
			}
		}
	} else if len(to) != 1 || to[0] != device {
		return opts, 0, false
	}
	if ids := h.Values(PullIDHeader); len(ids) != 0 {
		if len(ids) != 1 || !ValidPullID(ids[0]) || len(to) != 1 || !opts.AcceptFile || len(h.Values(pullTimeout)) != 1 {
			return opts, 0, false
		}
		opts.PullID = ids[0]
	}
	return opts, timeout, true
}

func clipboardHeaders(h http.Header, cfg config.Config, kind, mimeType string) {
	h.Set("Content-Type", mimeType)
	h.Set("Cache-Control", "no-store")
	h.Set(protocol.HeaderKind, kind)
	h.Set(protocol.HeaderMime, mimeType)
	h.Set(protocol.HeaderFromID, cfg.DeviceID)
	h.Set(protocol.HeaderFromName, protocol.EncodeHeaderValue(cfg.DeviceName))
	h.Set("X-AirClip-Mode", protocol.ModeLAN)
}

// LivePullAllowed binds network checks, the read and streaming to the same
// group, device, route and local transfer permission.
func LivePullAllowed(c, auth config.Config, peer string) bool {
	return c.Token != "" && c.SameRoutePeer(auth, peer) && !c.WindowsRemoved(peer) && !c.Hidden(peer) &&
		c.Routes[peer].Conflict == 0 && c.Allowed(peer)&config.Local != 0
}

func (s *Server) serveLiveClipboard(w http.ResponseWriter, r *http.Request, cfg config.Config, provider LiveClipboardProvider, started time.Time) {
	if len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	opts, timeout, ok := parseLivePull(r, cfg.DeviceID)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	peer := r.Header.Get(protocol.HeaderFromID)
	allowed := func(c config.Config) bool {
		return !s.exiting.Load() && LivePullAllowed(c, cfg, peer)
	}
	deadline := started.Add(timeout)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	admit := func() bool {
		if !allowed(s.getConfig()) {
			w.WriteHeader(http.StatusForbidden)
			return false
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			w.WriteHeader(http.StatusGatewayTimeout)
			return false
		}
		return true
	}
	if !allowed(cfg) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if !admit() {
		return
	}
	opts.RemoteAddr = r.RemoteAddr
	result := provider(ctx, peer, cfg, opts)
	if !admit() {
		return
	}
	body := livePullWriter{w: w, active: func() bool { return r.Context().Err() == nil && allowed(s.getConfig()) }}
	w.Header().Set(protocol.HeaderToID, peer)
	if len(result.Files) != 0 || result.Kind == "files" || result.Kind == protocol.KindFile {
		writeLiveFiles(body, cfg, result, opts, admit)
		return
	}
	s.writeClipboardSnapshot(w, r, cfg, result.ClipboardSnapshot, body)
}
