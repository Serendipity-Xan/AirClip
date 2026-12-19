package lan

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/netip"
	"sync"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Only the process with the live GET can authorize a read. A background
// Android source first checks that the request exists before showing UI.
// That check is never permission to read. Confirmation consumes the ticket.
var pullTickets sync.Map

type PullTicket struct {
	ID            string
	from, to      string
	ip            netip.Addr
	check         func(config.Config) error
	mu            sync.Mutex
	pending, done bool
}

func NewPullTicket(from, to, address string, check func(config.Config) error) *PullTicket {
	var nonce [16]byte
	rand.Read(nonce[:])
	endpoint, _ := netip.ParseAddrPort(address)
	t := &PullTicket{ID: hex.EncodeToString(nonce[:]), from: from, to: to, ip: endpoint.Addr().Unmap(), check: check}
	pullTickets.Store(t.ID, t)
	return t
}

func (t *PullTicket) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = true
	pullTickets.Delete(t.ID)
}

// CancelWaiting stops a prompt only while the source is still awaiting
// permission. A confirmed file transfer must survive subsequent local copies.
func (t *PullTicket) CancelWaiting(changed func() error, cancel func(error)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending && !t.done {
		if err := changed(); err != nil {
			t.done = true
			cancel(err)
		}
	}
}

func (s *Server) handlePullConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.acceptPullCheck(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) acceptPullCheck(r *http.Request) bool {
	pending := r.RequestURI == "/api/v1/lan/clipboard/pending"
	if (!pending && r.RequestURI != "/api/v1/lan/clipboard/confirm") || r.Method != http.MethodHead || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || s.exiting.Load() {
		return false
	}
	for _, key := range []string{"Authorization", protocol.HeaderFromID, protocol.HeaderToID, PullIDHeader} {
		if len(r.Header.Values(key)) != 1 {
			return false
		}
	}
	cfg, ok := s.authenticate(r)
	if !ok {
		return false
	}
	value, ok := pullTickets.Load(r.Header.Get(PullIDHeader))
	if !ok {
		return false
	}
	t := value.(*PullTicket)
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || addr.Addr().Unmap() != t.ip || cfg.DeviceID != t.to || r.Header.Get(protocol.HeaderFromID) != t.from || r.Header.Get(protocol.HeaderToID) != t.to {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || pending && t.pending {
		return false
	}
	t.done = !pending
	t.pending = pending
	if t.check(cfg) != nil || r.Context().Err() != nil {
		t.done = true
		return false
	}
	return true
}
