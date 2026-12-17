package sender

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"time"

	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/transfer"
)

type lanTaskKey struct{}

type lanUploadTransport struct {
	*http.Transport
	headerTimeout time.Duration
}

// Match ResponseHeaderTimeout's scope: start after the full upload and stop
// as soon as headers arrive. The receipt reader still owns the body context.
func (tr *lanUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	task, _ := req.Context().Value(lanTaskKey{}).(*transfer.Task)
	ctx, cancel := context.WithCancelCause(req.Context())
	guard := lan.NewIdleGuard(ctx, task, tr.headerTimeout, func() { cancel(context.DeadlineExceeded) })
	defer guard.Stop()
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			guard.Start()
		}
	}}
	resp, err := tr.Transport.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	if err != nil {
		cancel(err)
		return nil, err
	}
	resp.Body = &lanResponseBody{resp.Body, cancel}
	return resp, nil
}

type lanResponseBody struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (b *lanResponseBody) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}
