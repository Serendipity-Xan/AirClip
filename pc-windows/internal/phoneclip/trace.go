package phoneclip

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net/http/httptrace"
	"sync"
	"time"
)

// Never emit clipboard data, raw addresses, names, tickets, pins or peer errors.
// Android hashes the same one-use ticket to correlate both sides of a LAN read.
type Trace struct {
	mu      sync.Mutex
	started time.Time
	op      int64
	target  string
	request string
	via     string
	first   string
	write   func(string)
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:6])
}

func NewTrace(op int64, target string, write func(string)) *Trace {
	return &Trace{started: time.Now(), op: op, target: digest(target), request: "-", via: "-", first: "-", write: write}
}

// Multiple pinned ping candidates may race. Only summarize the furthest
// reached step if all candidates fail. Never log a raw transport error.
type probeProgress struct {
	mu    sync.Mutex
	level int
}

func (p *probeProgress) advance(level int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.level = max(level, p.level)
}

func (p *probeProgress) reason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return [...]string{"no_local_endpoint", "connect", "tls_or_pin", "ping_response", "ping_identity"}[p.level]
}

func (p *probeProgress) observe(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectStart:      func(_, _ string) { p.advance(1) },
		TLSHandshakeStart: func() { p.advance(2) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				p.advance(3)
			}
		},
		GotFirstResponseByte: func() { p.advance(4) },
	})
}

func (t *Trace) bind(via, id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.via = via
	if id != "" {
		t.request = digest(id)
	}
}

// Stage and result are local constants. A zero deadline means no running budget.
func (t *Trace) Step(stage, result string, deadline time.Time, failed bool) {
	if t == nil || t.write == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	left := int64(-1)
	if !deadline.IsZero() {
		left = max(0, time.Until(deadline).Milliseconds())
	}
	if failed && t.first == "-" {
		t.first = stage + "/" + result
	}
	t.write(fmt.Sprintf("pull op=%d request=%s target=%s via=%s stage=%s result=%s elapsed_ms=%d left_ms=%d first=%s",
		t.op, t.request, t.target, t.via, stage, result, time.Since(t.started).Milliseconds(), left, t.first))
}
