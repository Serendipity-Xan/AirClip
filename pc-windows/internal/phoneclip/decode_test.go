package phoneclip

import (
	"net/http"
	"strings"
	"testing"

	"airclip/pc-windows/internal/protocol"
)

func TestRejectMalformedPhonePayloads(t *testing.T) {
	for _, tc := range []struct{ kind, mime, body string }{
		{"queued", "text/plain", "ok"}, {"file", "text/plain", "file"}, {"error", "text/plain", "secret"}, {"empty", "text/plain", "secret"},
		{"text", "text/plain", ""}, {"text", "text/plain", "\xff"}, {"text", "text/plain", "one\x00two"}, {"text", "text/plain", "Copy AIRCLIP://Pair?token=private"},
		{"text", "text/plain;charset=gbk", "wrong"}, {"text", "image/png", "wrong"}, {"image", "image/png", "\x89PNG\r\n\x1a\n"},
		{"text", "text/plain", strings.Repeat("a", maxBytes+1)},
	} {
		h := make(http.Header)
		h.Set(protocol.HeaderKind, tc.kind)
		h.Set(protocol.HeaderMime, tc.mime)
		h.Set(protocol.HeaderMessage, "secret")
		got, err := decode(h, strings.NewReader(tc.body))
		if err == nil || got.Body != nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("accepted %s size %d", tc.kind, len(tc.body))
		}
	}
}
