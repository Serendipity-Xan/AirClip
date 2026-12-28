//go:build windows || darwin

package lan

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

// A pending fingerprint alone cannot prove that any staging file survived.
// The session table contains only active uploads, never a committing file.
func (e *lanReceipt) partial(ctx context.Context, oldID string, result map[string]any) bool {
	s := e.s
	s.mpMu.Lock()
	var sess *lanMultipartSession
	for id, candidate := range s.mpSessions {
		original, ok := candidate.receipt.(*lanReceipt)
		if ok && original.fingerprint == e.fingerprint && original.generation == e.generation && (oldID == "" || oldID == id) {
			sess = candidate
			break
		}
	}
	s.mpMu.Unlock()
	if sess == nil || !sess.canWrite() || !sess.stagingIntact() {
		return false
	}

	// Never wait for an upload or hash operation with the session table locked.
	// GET only snapshots completed writes; POST also fences previously admitted PUTs.
	if oldID != "" {
		sess.rotation.Lock()
		defer sess.rotation.Unlock()
	}
	s.mpMu.Lock()
	defer s.mpMu.Unlock()
	id := sess.id
	if s.mpSessions[id] != sess || (oldID != "" && oldID != id) || s.expired(sess) || !sess.canWrite() || sess.receipt.check() != nil || e.check() != nil || ctx.Err() != nil {
		return false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if oldID != "" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return false
		}
		id = "lanmp_" + hex.EncodeToString(nonce[:])
		if s.mpSessions[id] != nil {
			return false
		}
		delete(s.mpSessions, oldID)
		// Rotate only the wire capability. The observer and publication must
		// continue to identify the same locally admitted task.
		sess.id = id
		sess.lastActivity = time.Now()
		s.mpSessions[id] = sess
	}
	bits := make([]byte, (sess.chunkCount+7)/8)
	for i, received := range sess.received {
		if received {
			bits[i/8] |= 1 << uint(i%8)
		}
	}
	result["state"] = "partial"
	result["transfer_id"] = id
	result["chunk_count"] = sess.chunkCount
	result["chunk_size"] = sess.chunkSize
	result["received"] = hex.EncodeToString(bits)
	return true
}
