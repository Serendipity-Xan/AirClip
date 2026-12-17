package protocol

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestFilenameHeaderCompatibility(t *testing.T) {
	for _, name := range []string{"a+b.txt", "a +b.txt", "100% 进度+%2B.txt", "空 格%20.bin"} {
		canonical := EncodeHeaderValue(name)
		if strings.ContainsAny(canonical, "+ ") {
			t.Errorf("ambiguous encoding %q", canonical)
		}
		for _, enc := range []string{canonical, url.PathEscape(name)} {
			h := make(http.Header)
			h.Set(HeaderFilename, enc)
			h.Set(HeaderKind, KindFile)
			h.Set(HeaderFromName, url.QueryEscape("手机 1+"))
			meta, err := ParseTransferMetaFromHeaders(h, ModeLAN)
			if err != nil || meta.Filename != name || meta.FromDeviceName != "手机 1+" {
				t.Errorf("%q decoded to %q by %q: %v", enc, meta.Filename, meta.FromDeviceName, err)
			}
		}
	}
}

func TestZeroByteReceiptAndLocalGeneration(t *testing.T) {
	wire, err := json.Marshal(RelayPushResponse{OK: true})
	if err != nil || !strings.Contains(string(wire), `"bytes":0`) {
		t.Fatalf("missing empty-file size %s: %v", wire, err)
	}
	var meta TransferMeta
	if err := json.Unmarshal([]byte(`{"GroupGeneration":42,"group_generation":42}`), &meta); err != nil || meta.GroupGeneration != nil {
		t.Fatalf("local generation supplied by remote peer: %v", err)
	}
}
