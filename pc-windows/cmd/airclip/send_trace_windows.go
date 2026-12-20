package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// These labels are local diagnostics only. Never log the wire batch ID,
// peer ID, request, content, file path, URL or arbitrary transport error.
var traceSalt = rand.Text()

type sendTrace struct {
	mu                   sync.Mutex
	batch, target, first string
	start                time.Time
	permit, body, direct bool
}

func newSendTrace(peer string) *sendTrace {
	digest := sha256.Sum256([]byte(traceSalt + peer))
	return &sendTrace{batch: rand.Text()[:12], target: fmt.Sprintf("%x", digest[:6]), start: time.Now(), first: "none"}
}

func sendFault(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, sender.ErrPresenceMissing):
		return "missing"
	case errors.Is(err, sender.ErrPresenceInvalid):
		return "invalid"
	case errors.Is(err, errSendServer), errors.Is(err, sender.ErrPresenceServer):
		return "unreachable"
	case errors.Is(err, errSendIdentity), errors.Is(err, sender.ErrPresenceConflict):
		return "identity"
	case errors.Is(err, errSendPermission), errors.Is(err, sender.ErrPresenceDenied):
		return "denied"
	case errors.Is(err, errSendSync):
		return "sync"
	case errors.Is(err, errSendUnknown):
		return "unknown"
	case errors.Is(err, errSendChanged), errors.Is(err, sender.ErrStorageDenied):
		return "changed"
	case errors.Is(err, errSendWentOffline), errors.Is(err, sender.ErrOnlinePeerOffline):
		return "offline"
	case errors.Is(err, errSendQuota):
		return "quota_unknown"
	case errors.Is(err, errSendLimit):
		return "quota_limit"
	case errors.Is(err, sender.ErrStorageUnavailable), errors.Is(err, sender.ErrOnlineUnavailable):
		return "permit_denied"
	case errors.Is(err, sender.ErrDeliveryUnconfirmed):
		return "unconfirmed"
	}
	return "failed"
}

func (d *sendTrace) record(stage, source string, start time.Time, err error) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if stage == "permit" {
		d.permit = true
	}
	if stage == "payload" {
		d.body = true
	}
	fault := sendFault(err)
	if err != nil && fault != "canceled" && d.first == "none" {
		d.first = stage + "/" + fault
	}
	log.Printf("send batch=%s target=%s stage=%s source=%s elapsed_ms=%d result=%s first=%s permit_started=%t body_started=%t", d.batch, d.target, stage, source, time.Since(start).Milliseconds(), fault, d.first, d.permit, d.body)
}

// P2PLogf supplies fixed diagnostic fields. Use the local random send ID
// to correlate setup, a permitted fallback and its actual transfer outcome.
func (d *sendTrace) directLogf(format string, args ...any) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.direct = true
	log.Printf("send attempt=%s %s", d.batch, fmt.Sprintf(format, args...))
}

func (d *sendTrace) finishRoute(result sender.PushResult, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	route := "none"
	if err == nil {
		switch result.Mode {
		case protocol.ModeP2P, protocol.ModeLAN, protocol.ModeStream, protocol.ModeOffline:
			route = result.Mode
		default:
			route = "unknown"
		}
	}
	log.Printf("send attempt=%s stage=final direct_attempted=%t route=%s elapsed_ms=%d result=%s", d.batch, d.direct, route, time.Since(d.start).Milliseconds(), sendFault(err))
}

func (d *sendTrace) bodyStarted() {
	if d != nil {
		d.record("payload", "task", d.start, nil)
	}
}
func (d *sendTrace) finish(err error) {
	if d != nil {
		d.record("finish", "batch", d.start, err)
	}
}
