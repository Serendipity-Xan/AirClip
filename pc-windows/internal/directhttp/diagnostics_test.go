package directhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
)

func TestObservationRedaction(t *testing.T) {
	ctx, obs := Capture(t.Context())
	Observe(ctx, &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 private message"}, nil)
	if obs.Source() != "http_503" {
		t.Fatal("only the numeric status may be recorded")
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "timeout"},
		{io.ErrUnexpectedEOF, "connection_closed"},
		{&net.OpError{Op: "dial", Err: io.EOF}, "connect"},
		{&net.OpError{Op: "dial", Err: &net.DNSError{Name: "private"}}, "dns"},
		{errors.New("private-error"), "transport"},
	} {
		ctx, obs := Capture(t.Context())
		Observe(ctx, nil, &url.Error{Op: "Get", URL: "https://private", Err: tc.err})
		if obs.Source() != tc.want {
			t.Fatalf("wrong redacted class, wanted %s", tc.want)
		}
	}
}
