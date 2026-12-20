package directhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// Capture observes one synchronous request before callers replace transport
// errors with public sentinels. It retains no URL, headers or error strings.
type observationKey struct{}

type Observation struct {
	outcome   string
	tlsFailed atomic.Bool
}

func Capture(ctx context.Context) (context.Context, *Observation) {
	o := new(Observation)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) { o.tlsFailed.Store(err != nil) },
	})
	return context.WithValue(ctx, observationKey{}, o), o
}

func Observe(ctx context.Context, resp *http.Response, err error) {
	if o, ok := ctx.Value(observationKey{}).(*Observation); ok {
		o.outcome = Outcome(resp, err)
		if err != nil && o.tlsFailed.Load() {
			o.outcome = "tls_handshake"
		}
	}
}

func (o *Observation) Source() string {
	if o.outcome == "" {
		return "http"
	}
	return o.outcome
}

// Outcome is deliberately limited to fixed labels and numeric status codes.
func Outcome(resp *http.Response, err error) string {
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var header tls.RecordHeaderError
	var timeout net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &cert), errors.As(err, &header):
		return "tls_handshake"
	case errors.As(err, &op) && op.Op == "dial":
		return "connect"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_closed"
	case err != nil:
		return "transport"
	case resp != nil && resp.StatusCode >= 100 && resp.StatusCode <= 599:
		return fmt.Sprintf("http_%d", resp.StatusCode)
	default:
		return "http"
	}
}
