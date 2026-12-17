package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestClipboardSessionChange(t *testing.T) {
	for _, stage := range []string{"current", "before-read", "during-read", "disconnect", "hidden", "no-relay"} {
		t.Run(stage, func(t *testing.T) {
			var posts atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				data, err := io.ReadAll(r.Body)
				if r.URL.Path != "/api/v1/clipboard/pull/demo" || r.Header.Get(protocol.HeaderKind) != "text" || string(data) != "sample" || err != nil {
					t.Error("invalid relay reply")
				}
			}))
			defer s.Close()
			auth := config.DefaultConfig()
			auth.ServerURL = s.URL
			auth.SendLANOnly = false
			current := auth
			reads := 0
			if stage == "before-read" {
				current.GroupGeneration += 2
			}
			c := NewClient(Options{GetConfig: func() config.Config { return current }, GetClipboard: func(peer string, local bool, cfg config.Config) protocol.ClipboardSnapshot {
				if cfg.GroupGeneration != auth.GroupGeneration || cfg.Token != auth.Token {
					t.Error("different authenticated session")
				}
				reads++
				if peer != "phone" || local {
					t.Error("wrong clipboard requester")
				}
				switch stage {
				case "during-read":
					current.GroupGeneration += 2
				case "disconnect":
					current.ServerURL = ""
				case "hidden":
					current.HiddenDeviceIDs = []string{peer}
				case "no-relay":
					current.SetRoute(peer, config.Direct, "")
				}
				return protocol.ClipboardSnapshot{Kind: "text", Body: []byte("sample")}
			}})
			defer c.Close()
			c.handleClipboardPullRequest(t.Context(), auth, "demo", "phone")
			if (stage == "before-read" && reads != 0) || (stage != "before-read" && reads != 1) || (stage == "current" && posts.Load() != 1) || (stage != "current" && posts.Load() != 0) {
				t.Errorf("reads=%d posts=%d", reads, posts.Load())
			}
		})
	}
}
