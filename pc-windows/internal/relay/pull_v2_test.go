package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const testBase = "/api/v2/relay/test"

func testIncoming(t *testing.T, size int64, mux *http.ServeMux) (*Client, config.Config, protocol.TransferMeta, *recordingIngestor) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("missing auth on %s", r.URL.Path)
			w.WriteHeader(401)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cfg := config.Config{DeviceID: "pc", Token: "test", ServerURL: server.URL}
	meta := protocol.TransferMeta{TransferID: "test", BatchID: t.Name(), BatchTotal: 1, FromDeviceID: "mobile", ToDeviceID: "pc", Kind: protocol.KindFile, Filename: "test.bin", Mode: protocol.ModeStream, Size: size, RelayV: 2, ChunkSize: relayChunkSize}
	ing := &recordingIngestor{ch: make(chan struct{}, 2)}
	client := NewClient(Options{GetConfig: func() config.Config { return cfg }, GetLANAddrs: func() []string { return nil }, Ingestor: ing})
	t.Cleanup(client.Close)
	return client, cfg, meta, ing
}

func writeStatus(w http.ResponseWriter, next int, count int) {
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "mode": "stream", "transfer_id": "test", "chunk_size": relayChunkSize, "next": next, "done": next == count})
}

func writeChunk(w http.ResponseWriter, data []byte) {
	w.Header().Set("X-AirClip-SHA256", fmt.Sprintf("%x", sha256.Sum256(data)))
	_, _ = w.Write(data)
}

func TestRelayV2LostAcknowledgementsAndWSReplay(t *testing.T) {
	const count = 9
	data := make([]byte, (count-1)*relayChunkSize+19)
	for i := range data {
		data[i] = byte(1 + i/relayChunkSize)
	}
	mux := http.NewServeMux()
	client, cfg, meta, ing := testIncoming(t, int64(len(data)), mux)
	var upgrader websocket.Upgrader
	var next, statuses, finals, firstWave, chunkZero atomic.Int32
	var dropped atomic.Bool
	waveReady := make(chan struct{})
	mux.HandleFunc("GET /api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AirClip-Relay") != "2" {
			t.Error("missing capability")
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var hello protocol.WSHello
		if conn.ReadJSON(&hello) != nil {
			return
		}
		msg := protocol.WSServerMessage{Type: "incoming_transfer", Transfer: &meta}
		_ = conn.WriteJSON(msg)
		_ = conn.WriteJSON(msg)
		// HTTP must survive this disconnect and further replays.
	})
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) {
		statuses.Add(1)
		writeStatus(w, int(next.Load()), count)
	})
	mux.HandleFunc("GET "+testBase+"/chunk/{index}", func(w http.ResponseWriter, r *http.Request) {
		i, _ := strconv.Atoi(r.PathValue("index"))
		if i == 0 {
			chunkZero.Add(1)
		}
		if i < relayPrefetch && firstWave.Add(1) == relayPrefetch {
			close(waveReady)
		}
		select {
		case <-waveReady:
		case <-r.Context().Done():
			return
		}
		writeChunk(w, data[i*relayChunkSize:min(len(data), (i+1)*relayChunkSize)])
	})
	mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("next"))
		if n < int(next.Load()) || n > count {
			t.Errorf("invalid ack %d", n)
		}
		if n == count {
			ing.mu.Lock()
			if len(ing.items) != 1 || !bytes.Equal([]byte(ing.items[0].body), data) {
				t.Error("ACK before verified delivery")
			}
			ing.mu.Unlock()
			if finals.Add(1) == 1 {
				w.WriteHeader(503)
				return
			} // lost before commit
		}
		next.Store(int32(n))
		if !dropped.Swap(true) || n == count {
			w.WriteHeader(503)
			return
		} // lost after commit
		writeStatus(w, n, count)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	client.Start(ctx)
	key := newPullKey(cfg.ServerURL, cfg.Token, meta)
	for {
		client.mu.RLock()
		_, done := client.completedPull[key]
		client.mu.RUnlock()
		if done {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("transfer did not finish")
		case <-time.After(10 * time.Millisecond):
		}
	}
	client.pullTransfer(ctx, cfg, meta)
	ing.mu.Lock()
	defer ing.mu.Unlock()
	if len(ing.items) != 1 || chunkZero.Load() != 1 || finals.Load() != 2 || statuses.Load() < 4 {
		t.Fatalf("items=%d chunk0=%d final=%d status=%d", len(ing.items), chunkZero.Load(), finals.Load(), statuses.Load())
	}
}

func TestRelayV2RetryOnlyMissingChunk(t *testing.T) {
	mux := http.NewServeMux()
	client, cfg, meta, ing := testIncoming(t, relayChunkSize+1, mux)
	var first, last, statuses atomic.Int32
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) {
		statuses.Add(1)
		writeStatus(w, 0, 2)
	})
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) {
		switch first.Add(1) {
		case 1:
			w.WriteHeader(http.StatusNoContent)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			writeChunk(w, make([]byte, relayChunkSize))
		}
	})
	mux.HandleFunc("GET "+testBase+"/chunk/1", func(w http.ResponseWriter, r *http.Request) {
		last.Add(1)
		writeChunk(w, []byte("x"))
	})
	mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("next"))
		writeStatus(w, n, 2)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client.pullTransfer(ctx, cfg, meta)
	if first.Load() != 3 || last.Load() != 1 || statuses.Load() != 1 || len(ing.items) != 1 || !strings.HasSuffix(ing.items[0].body, "x") {
		t.Fatal("unexpected retry or delivery", first.Load(), last.Load(), statuses.Load(), len(ing.items))
	}
}

func TestRelayV2IntegrityFailureRetainsCheckpoint(t *testing.T) {
	mux := http.NewServeMux()
	client, cfg, meta, ing := testIncoming(t, relayChunkSize+1, mux)
	var next, first, last atomic.Int32
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, int(next.Load()), 2) })
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		writeChunk(w, make([]byte, relayChunkSize))
	})
	mux.HandleFunc("GET "+testBase+"/chunk/1", func(w http.ResponseWriter, r *http.Request) {
		if last.Add(1) == 1 {
			w.Header().Set("X-AirClip-SHA256", strings.Repeat("0", 64))
			_, _ = w.Write([]byte("x"))
			return
		}
		writeChunk(w, []byte("x"))
	})
	mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("next"))
		next.Store(int32(n))
		writeStatus(w, n, 2)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); client.pullTransfer(ctx, cfg, meta) }()
	id := transfer.Key(meta.BatchID, meta.BatchIndex)
	for {
		if transfer.Resolve(id, "retry") == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no retry for corrupt data")
		case <-time.After(10 * time.Millisecond):
		}
	}
	<-done
	if first.Load() != 1 || last.Load() != 2 || next.Load() != 2 || len(ing.items) != 1 || !strings.HasSuffix(ing.items[0].body, "x") {
		t.Fatal("retry failed to retain verified prefix")
	}
}

func TestRelayV2PauseCancelAndPolicy(t *testing.T) {
	mux := http.NewServeMux()
	client, cfg, meta, ing := testIncoming(t, 1, mux)
	id := transfer.Key(meta.BatchID, 0)
	paused := make(chan struct{})
	var deletes, chunks atomic.Int32
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) {
		transfer.Control([]string{id}, transfer.Paused)
		close(paused)
		writeStatus(w, 0, 1)
	})
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) { chunks.Add(1); writeChunk(w, []byte("x")) })
	mux.HandleFunc("DELETE "+testBase, func(w http.ResponseWriter, r *http.Request) { deletes.Add(1) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client.opts.GetConfig = func() config.Config {
		c := cfg
		c.Routes = map[string]config.Route{"mobile": {Mask: config.Local}}
		return c
	}
	client.pullTransfer(ctx, cfg, meta)
	client.opts.GetConfig = func() config.Config { return cfg }
	done := make(chan struct{})
	go func() { defer close(done); client.pullTransfer(ctx, cfg, meta) }()
	select {
	case <-paused:
	case <-ctx.Done():
		t.Fatal("no incoming transfer")
	}
	transfer.Control([]string{id}, transfer.Cancelled)
	<-done
	if deletes.Load() != 1 || chunks.Load() != 0 || len(ing.items) != 0 {
		t.Fatalf("delete=%d chunks=%d deliveries=%d", deletes.Load(), chunks.Load(), len(ing.items))
	}
}
