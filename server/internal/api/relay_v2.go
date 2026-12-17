package api

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
)

const (
	relayChunkSize  = 512 << 10
	relayWindow     = 16
	relayMaxBytes   = 64 << 20
	relayMaxActive  = 32
	relayMaxRecords = 4096 // includes completion receipts and cancellation markers
	relayTTL        = 10 * time.Minute
	relayHashHeader = "X-AirClip-SHA256"
)

type relayKey struct {
	from, to, batch string
	index           int
}

func fileKey(m protocol.TransferMeta) relayKey {
	return relayKey{m.FromDeviceID, m.ToDeviceID, m.BatchID, m.BatchIndex}
}

// All state transitions, including memory reservations, hold mu. No network
// reads, writes or long polls run under mu. Chunk data is immutable after PUT.
type relayStore struct {
	mu            sync.Mutex
	byID          map[string]*relaySession
	byFile        map[relayKey]*relaySession
	active, bytes int
	closed        bool
}

func newRelayStore() *relayStore {
	return &relayStore{byID: make(map[string]*relaySession), byFile: make(map[relayKey]*relaySession)}
}

type relaySession struct {
	meta        protocol.TransferMeta
	count, next int64
	chunks      map[int64]*relayChunk
	changed     chan struct{}
	progress    time.Time
	cancelled   bool
	legacyPull  bool
	pullID      string            // first chunk GET binds this session to its receiver until expiry
	permitHash  [sha256.Size]byte // Identical retry after a lost init response.
}

type relayChunk struct {
	data    []byte
	hash    string
	fetched bool
	refs    int // one for the window plus any in-flight GETs
}

func (rs *relayStore) release(c *relayChunk) {
	c.refs--
	if c.refs == 0 {
		rs.bytes -= len(c.data)
	}
}

func (x *relaySession) active() bool { return !x.cancelled && x.next < x.count }

func (x *relaySession) signal() {
	close(x.changed)
	x.changed = make(chan struct{})
}

func (rs *relayStore) cancel(x *relaySession) {
	if !x.active() {
		return
	}
	for _, c := range x.chunks {
		rs.release(c)
	}
	x.chunks = nil
	x.cancelled = true
	x.progress = time.Now()
	rs.active--
	x.signal()
}

func (rs *relayStore) cancelTask(key string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, x := range rs.byID {
		if x.active() && taskKey(x.meta) == key {
			rs.cancel(x)
		}
	}
}

func (rs *relayStore) remove(x *relaySession) {
	rs.cancel(x)
	delete(rs.byID, x.meta.TransferID)
	delete(rs.byFile, fileKey(x.meta))
}

func (rs *relayStore) cleanExpired() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := time.Now()
	for _, x := range rs.byID {
		if now.Sub(x.progress) >= relayTTL {
			rs.remove(x)
		}
	}
}

func (rs *relayStore) shutdown() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.closed = true
	for _, x := range rs.byID {
		rs.remove(x)
	}
}

func (rs *relayStore) lookup(id string) (*relaySession, int) {
	x := rs.byID[id]
	if x == nil {
		return nil, http.StatusNotFound
	}
	if time.Since(x.progress) >= relayTTL {
		rs.remove(x)
		return nil, http.StatusNotFound
	}
	if x.cancelled {
		return nil, http.StatusGone
	}
	return x, 0
}

type relayStatus struct {
	OK         bool   `json:"ok"`
	Mode       string `json:"mode"`
	TransferID string `json:"transfer_id"`
	ChunkSize  int    `json:"chunk_size"`
	Next       int64  `json:"next"`
	Done       bool   `json:"done"`
}

func (x *relaySession) status() relayStatus {
	return relayStatus{true, protocol.ModeStream, x.meta.TransferID, relayChunkSize, x.next, x.next == x.count}
}

func relayReply(w http.ResponseWriter, status int, result any) {
	w.Header().Set("Cache-Control", "no-store")
	switch status {
	case 0:
		writeJSON(w, http.StatusOK, result)
	case http.StatusNotFound:
		writeError(w, status, protocol.ErrCodeTransferNotFound, "relay session not found or expired")
	case http.StatusGone:
		writeError(w, status, protocol.ErrCodeStreamAborted, "relay cancelled")
	case http.StatusTooEarly, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		writeError(w, status, protocol.ErrCodeTransferInProgress, "relay busy or outside current window")
	default:
		writeError(w, status, protocol.ErrCodeBadRequest, http.StatusText(status))
	}
}

func (x *relaySession) notify(client *relay.Client) bool {
	type transfer struct {
		protocol.TransferMeta
		RelayVersion int `json:"relay_v"`
		ChunkSize    int `json:"chunk_size"`
	}
	b, err := json.Marshal(struct {
		Type     string   `json:"type"`
		Transfer transfer `json:"transfer"`
	}{"incoming_transfer", transfer{x.meta, 2, relayChunkSize}})
	return err == nil && client.SendBytes(b)
}

func (s *Server) replayRelayTransfers(client *relay.Client) {
	rs := s.relayV2
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if s.hub.RelayV2Client(client.DeviceID()) != client {
		return
	}
	for _, x := range rs.byID {
		if x.active() && x.pullID == "" && x.meta.ToDeviceID == client.DeviceID() && time.Since(x.progress) < relayTTL {
			if !x.notify(client) {
				// Force reconnect if a saturated connection cannot take its replay.
				client.Close()
				return
			}
		}
	}
}

func (s *Server) initRelay(w http.ResponseWriter, r *http.Request) {
	m, err := parsePushHeaders(r)
	if err != nil || r.ContentLength != 0 || m.Size <= 0 || m.Kind == protocol.KindText ||
		strings.TrimSpace(r.Header.Get(protocol.HeaderBatchID)) == "" || r.Header.Get(protocol.HeaderBatchIndex) == "" ||
		!protocol.IsSafeID(m.BatchID) || !protocol.IsSafeID(m.ToDeviceID) || !protocol.IsSafeID(m.FromDeviceID) ||
		len(m.Filename)+len(m.MimeType)+len(m.FromDeviceName) > 4096 {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid relay file metadata or non-empty init")
		return
	}
	if _, exists := s.devices.Get(m.ToDeviceID); !exists {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTargetNotFound, "target device not found")
		return
	}
	m.Mode = protocol.ModeStream
	result, code := s.beginRelay(r, m)
	if code == http.StatusConflict {
		switch result {
		case protocol.ErrCodeStorageConsentRequired:
			storageConsentRequired(w)
			return
		case protocol.ErrCodeTargetOffline:
			targetOffline(w)
			return
		}
	}
	relayReply(w, code, result)
}

func (s *Server) beginRelay(r *http.Request, m protocol.TransferMeta) (any, int) {
	rs := s.relayV2
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.closed {
		return nil, http.StatusServiceUnavailable
	}
	permits := r.Header.Values(protocol.HeaderPermit)
	var hash [sha256.Size]byte
	if len(permits) > 0 {
		if len(permits) != 1 || len(permits[0]) != 64 {
			return protocol.ErrCodeStorageConsentRequired, http.StatusConflict
		}
		hash = sha256.Sum256([]byte(permits[0]))
	}
	key := fileKey(m)
	if x := rs.byFile[key]; x != nil {
		if _, code := rs.lookup(x.meta.TransferID); code != 0 {
			return nil, code
		}
		m.TransferID, m.CreatedAt = x.meta.TransferID, x.meta.CreatedAt
		if m != x.meta {
			return nil, http.StatusConflict
		}
		if len(permits) != 0 && hash != x.permitHash {
			return protocol.ErrCodeStorageConsentRequired, http.StatusConflict
		}
		return x.status(), 0
	}
	client := s.hub.RelayV2Client(m.ToDeviceID)
	if client == nil {
		if len(permits) != 0 {
			switch s.storagePermits.check(permits[0], storageScopeFor(r, m), false) {
			case noPermit:
				return protocol.ErrCodeStorageConsentRequired, http.StatusConflict
			case onlineOnly:
				if !s.hub.IsOnline(m.ToDeviceID) {
					return protocol.ErrCodeTargetOffline, http.StatusConflict
				}
			}
		}
		return map[string]any{"ok": true, "mode": "legacy"}, 0
	}
	if rs.active >= relayMaxActive || len(rs.byID) >= relayMaxRecords || rs.byID[m.TransferID] != nil {
		return nil, http.StatusTooManyRequests
	}
	// The explicit legacy response leaves the permit intact for the V1 request.
	if len(permits) != 0 && s.storagePermits.consume(permits[0], storageScopeFor(r, m)) == noPermit {
		return protocol.ErrCodeStorageConsentRequired, http.StatusConflict
	}
	x := &relaySession{meta: m, permitHash: hash, count: (m.Size-1)/relayChunkSize + 1,
		chunks: make(map[int64]*relayChunk), changed: make(chan struct{}), progress: time.Now()}
	if !x.notify(client) {
		return nil, http.StatusServiceUnavailable
	}
	rs.byID[m.TransferID], rs.byFile[key] = x, x
	rs.active++
	return x.status(), 0
}
