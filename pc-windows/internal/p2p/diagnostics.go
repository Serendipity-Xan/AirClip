package p2p

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"time"
)

// DiagnosticID matches Android. Only use it for random session/batch IDs.
func DiagnosticID(id string) string {
	if id == "" {
		return "-"
	}
	digest := sha256.Sum256([]byte(id))
	return hex.EncodeToString(digest[:6])
}

// Owned by the session loop. Never pass untrusted strings or raw errors to event.
type sessionTrace struct {
	logf                 func(string, ...any)
	start                time.Time
	role, session, batch string
	stage                string
	confirmed            int
	failed               bool
}

func newSessionTrace(logf func(string, ...any), role, session, batch string) *sessionTrace {
	return &sessionTrace{logf: logf, start: time.Now(), role: role, session: DiagnosticID(session), batch: DiagnosticID(batch), stage: "setup"}
}

func (d *sessionTrace) event(stage, format string, args ...any) {
	if d == nil || d.logf == nil {
		return
	}
	d.stage = stage
	d.logf("p2p role=%s session=%s batch=%s stage=%s elapsed_ms=%d %s", d.role, d.session, d.batch, stage, time.Since(d.start).Milliseconds(), fmt.Sprintf(format, args...))
}

func (d *sessionTrace) candidates(stage string, candidates []string) {
	if d.logf == nil {
		return
	}
	var v4, v6 int
	for _, addr := range resolveCandidateAddrs(candidates) {
		if addr.IP.To4() != nil {
			v4++
		} else {
			v6++
		}
	}
	families := publicFamilies(candidates)
	d.event(stage, "v4=%d v6=%d public_v4=%t public_v6=%t", v4, v6, families&1 != 0, families&2 != 0)
}

func (d *sessionTrace) connected(addr *net.UDPAddr) {
	family := 6
	if addr.IP.To4() != nil {
		family = 4
	}
	d.event("punch_ok", "family=v%d", family)
}

func (d *sessionTrace) finish(err error) {
	reason := "ok"
	switch {
	case errors.Is(err, ErrDeliveryUnconfirmed):
		reason = FailureReason(err)
	case errors.Is(err, context.Canceled):
		reason = "cancelled"
	case errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrOfferTimeout):
		reason = "timeout"
	case err != nil:
		reason = FailureReason(err)
	case d.failed:
		reason = "receive_failed"
	case d.confirmed == 0:
		reason = "no_receipt"
	}
	d.event("end", "last=%s receipts=%d result=%s", d.stage, d.confirmed, reason)
}
