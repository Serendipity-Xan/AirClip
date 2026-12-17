package api

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"airclip/server/internal/protocol"
)

// Keep the sender's stream response pending, never the receiver's GET: the
// receiver must be able to observe EOF before it commits the local result.
const receiptIDHeader = "X-AirClip-Receipt-Id"

type relayReceipt struct {
	claim     string
	meta      protocol.TransferMeta
	committed chan bool
	release   func() // offline pull lease, held until commit or expiry
	expires   time.Time
	timer     *time.Timer
}

type receiptStore struct {
	mu     sync.Mutex
	byID   map[string]*relayReceipt
	closed bool
}

func (rs *receiptStore) register(meta protocol.TransferMeta, release func(), ttl time.Duration, claim string) <-chan bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	id := meta.TransferID
	if rs.closed || rs.byID[id] != nil || len(rs.byID) >= relayMaxRecords {
		return nil
	}
	if rs.byID == nil {
		rs.byID = make(map[string]*relayReceipt)
	}
	x := &relayReceipt{meta: meta, claim: claim, release: release, expires: time.Now().Add(ttl), committed: make(chan bool, 1)}
	rs.byID[id] = x
	x.timer = time.AfterFunc(ttl, func() {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		if rs.byID[id] == x {
			rs.removeLocked(x, false)
		}
	})
	return x.committed
}

func (rs *receiptStore) removeLocked(x *relayReceipt, committed bool) {
	delete(rs.byID, x.meta.TransferID)
	x.timer.Stop()
	// A successful offline commit keeps the exclusive lease until Delete
	// atomically removes the item and its lease under the store lock.
	if x.release != nil && !committed {
		x.release()
	}
	x.committed <- committed
}

func (rs *receiptStore) shutdown() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.closed = true
	for _, x := range rs.byID {
		rs.removeLocked(x, false)
	}
}

func (rs *receiptStore) commit(id string, h http.Header) (protocol.TransferMeta, int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	x := rs.byID[id]
	if x == nil || !time.Now().Before(x.expires) {
		return protocol.TransferMeta{}, http.StatusNotFound
	}
	m := x.meta
	if m.Mode == protocol.ModeOffline && (x.claim == "" || len(h.Values(receiptIDHeader)) != 1 || h.Get(receiptIDHeader) != x.claim) {
		return protocol.TransferMeta{}, http.StatusConflict
	}
	for key, expected := range map[string]string{
		protocol.HeaderFromID: m.ToDeviceID, protocol.HeaderToID: m.FromDeviceID,
		protocol.HeaderBatchID: m.BatchID, protocol.HeaderBatchIndex: strconv.Itoa(m.BatchIndex),
		protocol.HeaderBatchTotal: strconv.Itoa(m.BatchTotal), protocol.HeaderSize: strconv.FormatInt(m.Size, 10),
	} {
		if values := h.Values(key); len(values) != 1 || expected == "" || values[0] != expected {
			return protocol.TransferMeta{}, http.StatusConflict
		}
	}
	rs.removeLocked(x, true)
	return m, http.StatusOK
}

func (s *Server) handleRelayCommit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("transfer_id")
	if !protocol.IsSafeID(id) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid transfer id or non-empty commit")
		return
	}
	m, status := s.receipts.commit(id, r.Header)
	if status == http.StatusConflict {
		writeError(w, status, protocol.ErrCodeBadRequest, "commit does not match transfer")
		return
	}
	if status != http.StatusOK {
		writeError(w, status, protocol.ErrCodeTransferNotFound, "no matching pending receipt")
		return
	}
	if m.Mode == protocol.ModeOffline {
		if !s.offline.Delete(id) {
			writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "offline transfer no longer available")
			return
		}
		s.hub.SendJSON(m.FromDeviceID, protocol.WSIncomingTransferMessage{Type: "relay_committed", Transfer: m})
	}
	writeJSON(w, http.StatusOK, protocol.AckResponse{OK: true})
}

func wantsCommit(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get(protocol.HeaderReceipt) == protocol.ReceiptCommitV1
}

func beginPull(w http.ResponseWriter, r *http.Request, m protocol.TransferMeta) bool {
	protocol.WriteTransferHeaders(w.Header(), m)
	receipt := wantsCommit(r) && m.FromDeviceID != ""
	if receipt {
		w.Header().Set(protocol.HeaderReceipt, protocol.ReceiptCommitV1)
		// A later claim may reuse the same offline transfer ID after expiry.
		if m.Mode == protocol.ModeOffline {
			w.Header().Set(receiptIDHeader, protocol.NewID("rc_"))
		}
		// A client reading Content-Length bytes could commit before registration.
		// Use HTTP end-of-stream framing and keep the expected X-AirClip-Size.
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(http.StatusOK)
	if receipt || m.Mode == protocol.ModeStream {
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
	return receipt
}

func (s *Server) finishLiveRelay(w http.ResponseWriter, r *http.Request, id string, n int64, committed <-chan bool) {
	if committed != nil {
		select {
		case ok := <-committed:
			if !ok {
				writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeDeliveryUnconfirmed, "receiver commit not confirmed")
				return
			}
		case <-r.Context().Done():
			s.receipts.mu.Lock()
			if x := s.receipts.byID[id]; x != nil && x.committed == committed {
				s.receipts.removeLocked(x, false)
			}
			s.receipts.mu.Unlock()
			return
		}
	}
	writeJSON(w, http.StatusOK, protocol.RelayPushResponse{
		OK: true, TransferID: id, Mode: protocol.ModeStream, Bytes: n, Delivered: committed != nil,
	})
}
