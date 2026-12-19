package lan

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func livePullRequest(t *testing.T) *http.Request {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/lan/clipboard", nil)
	r.Header.Set("Authorization", "Bearer synthetic")
	r.Header.Set(protocol.HeaderFromID, "requester")
	r.Header.Set(protocol.HeaderToID, "source")
	r.Header.Set(pullAcceptFile, "1")
	r.Header.Set(pullAcceptFiles, "1")
	r.Header.Set(pullTimeout, "15000")
	return r
}

func TestLivePullRefusesBeforeRead(t *testing.T) {
	for _, tc := range []struct{ name, header, value string }{
		{"duplicate-auth", "Authorization", "Bearer synthetic"}, {"bad-auth", "Authorization", "Bearer other"},
		{"duplicate-from", protocol.HeaderFromID, "requester"}, {"duplicate-to", protocol.HeaderToID, "source"},
		{"self", protocol.HeaderFromID, "source"}, {"wrong-to", protocol.HeaderToID, "other"},
		{"multiple", protocol.HeaderFromID, "requester,b"}, {"blank", protocol.HeaderFromID, " "},
		{"missing-from", protocol.HeaderFromID, ""}, {"missing-to", protocol.HeaderToID, ""},
		{"no-single", pullAcceptFile, ""}, {"bad-single", pullAcceptFile, "0"}, {"bad-many", pullAcceptFiles, "yes"},
		{"duplicate-single", pullAcceptFile, "1"}, {"duplicate-many", pullAcceptFiles, "1"},
		{"duplicate-timeout", pullTimeout, "15000"}, {"timeout-zero", pullTimeout, "0"}, {"timeout-high", pullTimeout, "15001"},
		{"timeout-noncanonical", pullTimeout, "001"}, {"timeout-sign", pullTimeout, "+1"}, {"timeout-blank", pullTimeout, " "}, {"timeout-float", pullTimeout, "1.5"},
		{"post", "", ""}, {"query", "", ""}, {"hidden", "", ""}, {"blocked", "", ""}, {"conflict", "", ""}, {"cancelled", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{DeviceID: "source", Token: "synthetic"}
			r := livePullRequest(t)
			if tc.header != "" {
				switch {
				case strings.HasPrefix(tc.name, "duplicate-"):
					r.Header.Add(tc.header, tc.value)
				case tc.value == "":
					r.Header.Del(tc.header)
				default:
					r.Header.Set(tc.header, tc.value)
				}
			}
			switch tc.name {
			case "post":
				r.Method = http.MethodPost
			case "query":
				r.URL.RawQuery = "unexpected=true"
			case "hidden":
				cfg.HiddenDeviceIDs = []string{"requester"}
			case "blocked":
				cfg.Routes = map[string]config.Route{"requester": {Mask: config.Relay}}
			case "conflict":
				cfg.Routes = map[string]config.Route{"requester": {Conflict: 1}}
			case "cancelled":
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				r = r.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			LiveClipboardHandler(func() config.Config { return cfg }, func(context.Context, string, config.Config, LivePullOptions) LiveClipboardResult {
				t.Fatal("invalid request initiated a read")
				return LiveClipboardResult{}
			}).ServeHTTP(w, r)
			if w.Code < 400 || w.Header().Get(protocol.HeaderKind) != "" {
				t.Fatal("invalid request was not rejected")
			}
		})
	}
}

func TestLivePullRequiresBoundRequestID(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct{ name, value, remove string }{
		{"empty", "", ""}, {"short", id[1:], ""}, {"long", id + "0", ""}, {"upper", strings.ToUpper(id), ""},
		{"nonhex", "g" + id[1:], ""}, {"space", id + " ", ""}, {"joined", id + "," + id, ""}, {"duplicate", id, ""},
		{"no-deadline", id, pullTimeout}, {"no-to", id, protocol.HeaderToID}, {"no-file", id, pullAcceptFile},
		{"valid", id, ""}, {"legacy", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := livePullRequest(t)
			r.Header.Del(pullAcceptFiles)
			if tc.name != "legacy" {
				r.Header.Set(PullIDHeader, tc.value)
			}
			if tc.name == "duplicate" {
				r.Header.Add(PullIDHeader, id)
			}
			if tc.remove != "" {
				r.Header.Del(tc.remove)
			}
			allowed := tc.name == "valid" || tc.name == "legacy"
			called := false
			w := httptest.NewRecorder()
			LiveClipboardHandler(func() config.Config { return config.Config{DeviceID: "source", Token: "synthetic"} }, func(_ context.Context, _ string, _ config.Config, opt LivePullOptions) LiveClipboardResult {
				called = true
				if !allowed || opt.PullID != tc.value || !opt.AcceptFile || opt.AcceptFiles || opt.RemoteAddr != r.RemoteAddr {
					t.Fatal("unexpected admission or altered options")
				}
				return LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "empty"}}
			}).ServeHTTP(w, r)
			if called != allowed || allowed && w.Code != http.StatusOK || !allowed && w.Code != http.StatusBadRequest {
				t.Fatalf("wrong admission, status %d", w.Code)
			}
		})
	}
}

func TestLivePullDiscardsLateRead(t *testing.T) {
	for _, stage := range []string{"expired", "disconnect", "generation", "route"} {
		t.Run(stage, func(t *testing.T) {
			cfg := config.Config{DeviceID: "source", Token: "synthetic"}
			r := livePullRequest(t)
			conn, disconnect := context.WithCancel(r.Context())
			defer disconnect()
			if stage == "expired" {
				r.Header.Set(pullTimeout, "5")
			}
			w := httptest.NewRecorder()
			LiveClipboardHandler(func() config.Config { return cfg }, func(ctx context.Context, _ string, _ config.Config, _ LivePullOptions) LiveClipboardResult {
				switch stage {
				case "expired":
					<-ctx.Done()
				case "disconnect":
					disconnect()
				case "generation":
					cfg.GroupGeneration++
				case "route":
					cfg.HiddenDeviceIDs = []string{"requester"}
				}
				return LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: protocol.KindText, Body: []byte("discard")}}
			}).ServeHTTP(w, r.WithContext(conn))
			if w.Code < 400 || w.Body.Len() != 0 || w.Header().Get(protocol.HeaderKind) != "" {
				t.Fatal("late content escaped")
			}
		})
	}
}

func TestLivePullLegacyAndPing(t *testing.T) {
	s := &Server{getConfig: func() config.Config { return config.Config{DeviceID: "source", Token: "synthetic"} }}
	r := livePullRequest(t)
	for _, h := range []string{protocol.HeaderToID, pullAcceptFile, pullAcceptFiles, pullTimeout} {
		r.Header.Del(h)
	}
	ping := func(want bool) {
		w := httptest.NewRecorder()
		s.handlePing(w, r)
		var got map[string]any
		if json.Unmarshal(w.Body.Bytes(), &got) != nil || (want && got["clipboard_pull_supported"] != true) || (!want && got["clipboard_pull_supported"] != nil) {
			t.Fatal("wrong pull capability")
		}
	}
	ping(false)
	s.SetLiveClipboardProvider(func(_ context.Context, peer string, _ config.Config, opts LivePullOptions) LiveClipboardResult {
		if peer != "requester" || opts.AcceptFile || opts.AcceptFiles {
			t.Fatal("legacy requester negotiated unexpected capabilities")
		}
		return LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "queued"}}
	})
	ping(true)
	w := httptest.NewRecorder()
	s.handleClipboardPull(w, r)
	if w.Code != 200 || w.Header().Get(protocol.HeaderKind) != "queued" || w.Header().Get(protocol.HeaderFromID) != "source" || w.Header().Get(protocol.HeaderToID) != "requester" {
		t.Fatal("legacy identity mismatch")
	}
	s.SetClipboardProvider(func(string, bool) protocol.ClipboardSnapshot { return protocol.ClipboardSnapshot{Kind: "empty"} })
	ping(false)
}

type liveFaultWriter struct {
	*httptest.ResponseRecorder
	fail func() error
}

func (w liveFaultWriter) Write(p []byte) (int, error) {
	if string(p) == "first" {
		if err := w.fail(); err != nil {
			return 0, err
		}
	}
	return w.ResponseRecorder.Write(p)
}

func TestLivePullStreamFailureHasNoEndBoundary(t *testing.T) {
	for _, stage := range []string{"write", "revoked", "changed"} {
		t.Run(stage, func(t *testing.T) {
			cfg := config.Config{DeviceID: "source", Token: "synthetic"}
			dir := t.TempDir()
			var files []LiveClipboardFile
			for _, name := range []string{"first", "second"} {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, LiveClipboardFile{Name: name, Info: info, Open: func() (*os.File, error) { return os.Open(path) }})
			}
			w := liveFaultWriter{httptest.NewRecorder(), func() error {
				switch stage {
				case "write":
					return io.ErrClosedPipe
				case "revoked":
					cfg.GroupGeneration++
				case "changed":
					files[1].Open = func() (*os.File, error) { return nil, errors.New("replaced") }
				}
				return nil
			}}
			LiveClipboardHandler(func() config.Config { return cfg }, func(context.Context, string, config.Config, LivePullOptions) LiveClipboardResult {
				return LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "files"}, Files: files}
			}).ServeHTTP(w, livePullRequest(t))
			kind, params, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
			if err != nil || kind != "multipart/mixed" || w.Body.Len() == 0 || strings.Contains(w.Body.String(), "--"+params["boundary"]+"--") || strings.Contains(w.Body.String(), "second") {
				t.Fatal("failed batch was finalized or continued")
			}
		})
	}
}
