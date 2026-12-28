//go:build windows || darwin

package lan

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	restartHeader = "X-AirClip-Restart-After"
	batchPrefix   = "negotiated:v1:"
	// Distinguish a receipt in a verified chain from a pre-existing unsequenced
	// receipt at a later index. Never infer continuity from an old batch ID.
	sequencedDelivery = "delivered-gap:"
)

// PauseForExit is irreversible for this listener. No task/transport lock or
// I/O here: a publication already in progress must still be able to confirm.
func (s *Server) PauseForExit() { s.exiting.Store(true) }

// The hashed cancellation binding already includes group, epoch, both device
// identities and batch. An independent record is not evidence of cancellation.
func batchRecord(path string) string {
	return filepath.Join(filepath.Dir(path), "negotiated-"+strings.TrimPrefix(filepath.Base(path), "cancel-"))
}

func noClaim(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// gapMu serializes both issuing and consuming a restart ID with admission.
// Bind it to this listener and the current policy version, not the address.
func (b *receiptBook) restartID(c config.Config, m protocol.TransferMeta, fingerprint string) string {
	p := c.Routes[m.FromDeviceID]
	mac := hmac.New(sha256.New, b.restartKey[:])
	fmt.Fprintf(mac, "restart1:%s:%d:%d:%d:%d:%d:%d", fingerprint, m.BatchTotal, c.GroupGeneration, c.LANPeerVersion(m.FromDeviceID), p.A, p.B, p.Revision)
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (e *lanReceipt) offerRestart(c config.Config, m protocol.TransferMeta, result map[string]any) {
	if e.closed || e.check() != nil || m.BatchIndex >= m.BatchTotal-1 || e.active[e.cancelPath].count != 0 || e.pendingGap(c, m) != nil {
		return
	}
	if n, err := readBatchRecord(batchRecord(e.cancelPath), batchPrefix); err != nil || n != m.BatchTotal {
		return
	}
	next := m
	next.BatchIndex++
	if noClaim(e.item(c, next, "").path) {
		result["restart_id"] = e.restartID(c, m, e.fingerprint)
	}
}

// Read only the exact adjacent confirmed fingerprint. Pending means unknown,
// never permission to replay the interrupted file or to skip over it.
func (e *lanReceipt) verifyRestart(c config.Config, m protocol.TransferMeta, id string) bool {
	if m.BatchIndex <= 0 || e.active[e.cancelPath].count != 0 || !noClaim(e.path) {
		return false
	}
	m.BatchIndex--
	prev := e.item(c, m, "")
	e.mu.RLock()
	data, err := os.ReadFile(prev.path)
	e.mu.RUnlock()
	fingerprint, ok := strings.CutPrefix(string(data), sequencedDelivery)
	if err != nil || !ok || !receiptDigest.MatchString(fingerprint) || e.check() != nil {
		return false
	}
	return hmac.Equal([]byte(id), []byte(e.restartID(e.s.getConfig(), m, fingerprint)))
}
