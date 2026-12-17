package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestWindowsReceiptBoundToAutomaticClaim(t *testing.T) {
	mux := http.NewServeMux()
	fixture, m, in := newTestSession(t, mux)
	cfg := fixture.opts.Store.Network()
	opts := fixture.opts
	opts.Platform = protocol.PlatformWindows
	opts.GetConfig = opts.Store.Network
	c := NewWindowsClient(opts)
	defer c.Close()
	var pulls, commits atomic.Int32
	mux.HandleFunc("GET /api/v1/relay/pull/test", func(w http.ResponseWriter, r *http.Request) {
		pulls.Add(1)
		if r.Header.Get(receiptHeader) != commitV1 {
			t.Error("no commit negotiation")
		}
		selectionHeaders(w.Header(), m)
		w.Header().Set(receiptHeader, commitV1)
		w.Header().Set(receiptIDHeader, "rc_windows")
		io.WriteString(w, "abc")
	})
	mux.HandleFunc("POST /api/v1/relay/commit/test", func(w http.ResponseWriter, r *http.Request) {
		if in.published.Load() != 1 || r.Header.Get(receiptIDHeader) != "rc_windows" {
			t.Error("missing bound commit")
		}
		commits.Add(1)
		w.WriteHeader(503)
	})
	mux.HandleFunc("DELETE /api/v1/relay/ack/test", func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected DELETE") })
	c.drainPendingItems(t.Context(), cfg, []protocol.TransferMeta{m, m})
	if pulls.Load() != 1 || in.published.Load() != 1 || commits.Load() != 1 {
		t.Fatalf("pull=%d publish=%d commit=%d", pulls.Load(), in.published.Load(), commits.Load())
	}
	m.RelayV = 2
	a := newRelayPull(t.Context(), c, cfg, m)
	defer a.cancel()
	b := newRelayPull(t.Context(), c, cfg, m)
	defer b.cancel()
	if len(a.pullID) != 32 || a.pullID == b.pullID {
		t.Fatal("missing unique pull ID")
	}
}

func TestWindowsSameTransferIDAfterServerSwitch(t *testing.T) {
	for _, version := range []string{"V1", "V2"} {
		t.Run(version, func(t *testing.T) {
			first, second := http.NewServeMux(), http.NewServeMux()
			fixture, m, _ := newTestSession(t, first)
			other := httptest.NewServer(second)
			defer other.Close()
			opts := fixture.opts
			in := &recordingIngestor{}
			opts.Ingestor, opts.GetConfig, opts.Platform = in, opts.Store.Network, protocol.PlatformWindows
			c := NewWindowsClient(opts)
			defer c.Close()
			m.BatchID, m.BatchTotal, m.BatchIndex = t.Name(), 1, 0
			if version == "V2" {
				m.Mode, m.RelayV, m.ChunkSize = protocol.ModeStream, 2, relayChunkSize
			}
			var receipts atomic.Int32
			for mux, body := range map[*http.ServeMux]string{first: "one", second: "two"} {
				mux.HandleFunc("GET /api/v1/relay/pull/test", func(w http.ResponseWriter, r *http.Request) {
					selectionHeaders(w.Header(), m)
					w.Header().Set(receiptHeader, commitV1)
					w.Header().Set(receiptIDHeader, "rc_"+body)
					io.WriteString(w, body)
				})
				mux.HandleFunc("POST /api/v1/relay/commit/test", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get(receiptIDHeader) != "rc_"+body {
						t.Error("wrong claim")
					}
					receipts.Add(1)
					io.WriteString(w, `{"ok":true}`)
				})
				mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, 0, 1) })
				mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) { writeChunk(w, []byte(body)) })
				mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
					receipts.Add(1)
					writeStatus(w, 1, 1)
				})
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			initial := opts.GetConfig()
			for _, url := range []string{initial.ServerURL, other.URL, initial.ServerURL} {
				cfg, err := opts.Store.Update(func(s *config.Config) { s.ServerURL = url })
				if err != nil || cfg.GroupGeneration != initial.GroupGeneration {
					t.Fatalf("server switch changed group or failed: %v", err)
				}
				c.drainPendingItems(ctx, cfg, []protocol.TransferMeta{m, m})
			}
			if len(in.items) != 2 || in.items[0].body != "one" || in.items[1].body != "two" || receipts.Load() != 2 {
				t.Fatalf("want one publication and receipt per server, got publications=%d receipts=%d", len(in.items), receipts.Load())
			}
		})
	}
}

func TestWindowsPendingBeforeRead(t *testing.T) {
	mux := http.NewServeMux()
	fixture, _, _ := newTestSession(t, mux)
	opts := fixture.opts
	var reads, checks atomic.Int32
	opts.OnClipboardPull = func(context.Context, string, config.Config, func() bool) protocol.ClipboardSnapshot {
		reads.Add(1)
		return protocol.ClipboardSnapshot{Kind: "empty"}
	}
	opts.GetConfig = opts.Store.Network
	c := NewWindowsClient(opts)
	c.setStatus(Status{Connected: true, Devices: []protocol.DeviceInfo{{DeviceID: "peer", Platform: "android"}}})
	mux.HandleFunc("HEAD /api/v1/clipboard/pull/{id}", func(w http.ResponseWriter, r *http.Request) { checks.Add(1); w.WriteHeader(404) })
	c.requestClipboard(t.Context(), opts.GetConfig(), "cp_0123456789abcdef01234567", "peer")
	c.Close()
	if checks.Load() != 1 || reads.Load() != 0 {
		t.Errorf("checks=%d reads=%d", checks.Load(), reads.Load())
	}
}
