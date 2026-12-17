package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"airclip/server/internal/protocol"
)

const (
	storagePermitTTL  = time.Minute
	maxStoragePermits = 4096
)

// A permit is scoped to one authenticated group and one batch item. Keep
// credentials and permits out of TransferMeta (WS, pending lists and disk).
// The group authenticates via Bearer. Device IDs are sender declarations.
type storageScope struct {
	group, from, to, batch [sha256.Size]byte
	index, total           int
	size                   int64
	kind                   string
}

func storageScopeFor(r *http.Request, meta protocol.TransferMeta) storageScope {
	return storageScope{
		group: sha256.Sum256([]byte(extractBearerToken(r))),
		from:  sha256.Sum256([]byte(meta.FromDeviceID)),
		to:    sha256.Sum256([]byte(meta.ToDeviceID)),
		batch: sha256.Sum256([]byte(meta.BatchID)),
		index: meta.BatchIndex, total: meta.BatchTotal,
		size: meta.Size, kind: strings.Clone(meta.Kind),
	}
}

// Only the permission recorded at issue time controls disk access. A later
// push/init cannot promote an online-only ticket by changing its headers.
type storagePermission uint8

const (
	noPermit storagePermission = iota
	onlineOnly
	allowStorage
)

func (p storagePermission) canStore(w http.ResponseWriter) bool {
	switch p {
	case allowStorage:
		return true
	case onlineOnly:
		targetOffline(w)
	default:
		storageConsentRequired(w)
	}
	return false
}

type storagePermit struct {
	permission storagePermission
	scope      storageScope
	expires    time.Time
}

type storagePermits struct {
	mu      sync.Mutex
	pending map[string]storagePermit
}

func (p *storagePermits) issue(scope storageScope, permission storagePermission) string {
	var random [32]byte
	rand.Read(random[:])
	ticket := hex.EncodeToString(random[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.pending == nil {
		p.pending = make(map[string]storagePermit)
	}
	if len(p.pending) >= maxStoragePermits {
		for key, permit := range p.pending {
			if !now.Before(permit.expires) {
				delete(p.pending, key)
			}
		}
		if len(p.pending) >= maxStoragePermits {
			return ""
		}
	}
	p.pending[ticket] = storagePermit{scope: scope, permission: permission, expires: now.Add(storagePermitTTL)}
	return ticket
}

func (p *storagePermits) consume(ticket string, scope storageScope) storagePermission {
	return p.check(ticket, scope, true)
}

// V2 capability negotiation can validate the permit without consuming it
// when the peer requires V1. The V1 request still validates it atomically.
func (p *storagePermits) check(ticket string, scope storageScope, consume bool) storagePermission {
	p.mu.Lock()
	defer p.mu.Unlock()
	permit, ok := p.pending[ticket]
	valid := ok && time.Now().Before(permit.expires) && permit.scope == scope
	if consume || !valid {
		delete(p.pending, ticket) // A mismatched attempt also exhausts the permit.
	}
	if !valid {
		return noPermit
	}
	return permit.permission
}

func (s *Server) handleRelayAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "authorization requires an empty body")
		return
	}
	values := r.Header.Values(protocol.HeaderStorage)
	if len(values) != 1 || (values[0] != "allow" && values[0] != "online") {
		storageConsentRequired(w)
		return
	}
	meta, err := parsePushHeaders(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, err.Error())
		return
	}
	if meta.FromDeviceID == "" || strings.TrimSpace(r.Header.Get(protocol.HeaderBatchID)) == "" || strings.TrimSpace(r.Header.Get(protocol.HeaderSize)) == "" {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "sender, batch ID and size are required")
		return
	}
	if _, exists := s.devices.Get(meta.ToDeviceID); !exists {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTargetNotFound, "target device not found")
		return
	}
	permission := allowStorage
	if values[0] == "online" {
		if !s.hub.IsOnline(meta.ToDeviceID) {
			targetOffline(w)
			return
		}
		permission = onlineOnly
	}
	ticket := s.storagePermits.issue(storageScopeFor(r, meta), permission)
	if ticket == "" {
		writeError(w, http.StatusTooManyRequests, protocol.ErrCodeStoragePermitLimit, "too many pending storage permits")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, protocol.RelayAuthorizeResponse{OK: true, Permit: ticket, OnlineOnly: permission == onlineOnly})
}

// Consume a supplied permit before signalling even an online target. Legacy
// requests can still stream. Both handlers recheck permission on fallback.
func (s *Server) admitRelay(w http.ResponseWriter, r *http.Request, meta protocol.TransferMeta) (storagePermission, bool) {
	permission := noPermit
	if values := r.Header.Values(protocol.HeaderPermit); len(values) != 0 {
		if len(values) == 1 {
			permission = s.storagePermits.consume(values[0], storageScopeFor(r, meta))
		}
		if permission == noPermit {
			storageConsentRequired(w)
			return noPermit, false
		}
	}
	if _, exists := s.devices.Get(meta.ToDeviceID); !exists {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTargetNotFound, "target device not found")
		return noPermit, false
	}
	return permission, true
}

func targetOffline(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, protocol.ErrCodeTargetOffline, "target unavailable for online-only relay")
}

func storageConsentRequired(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, protocol.ErrCodeStorageConsentRequired, "a valid one-time storage permit is required")
}
