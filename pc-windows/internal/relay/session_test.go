package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

type sessionInbox struct {
	allowed           atomic.Bool
	starts, published atomic.Int32
	task              *transfer.Task
	data              []byte
	beforeCommit      func()
}

func (s *sessionInbox) BeginIncoming(m protocol.TransferMeta, group string) (protocol.TransferMeta, *transfer.Task) {
	if m.TransferID != "test" || group != "group" || m.GroupGeneration == nil {
		return protocol.TransferMeta{}, nil
	}
	s.starts.Add(1)
	m.TransferID = "local"
	s.task = transfer.Incoming(m)
	return m, s.task
}

func (s *sessionInbox) Ingest(m protocol.TransferMeta, r io.Reader) (int64, error) {
	return s.IngestChecked(m, r, nil)
}

func (s *sessionInbox) IngestChecked(m protocol.TransferMeta, r io.Reader, check func() error) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	if m.TransferID != "local" || m.GroupGeneration == nil || m.RelayV != 2 && check == nil {
		return 0, errors.New("missing local identity or publication guard")
	}
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	if check != nil {
		if err := check(); err != nil {
			return 0, err
		}
	}
	s.data = data
	s.published.Add(1)
	return int64(len(data)), nil
}

func newTestSession(t *testing.T, mux *http.ServeMux) (*Client, protocol.TransferMeta, *sessionInbox) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer group" {
			t.Error("missing bearer")
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	store, err := config.NewStore(filepath.Join(t.TempDir(), "session.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Update(func(c *config.Config) { *c = config.Config{Token: "group", ServerURL: server.URL, DeviceID: "mac"} })
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.TransferMeta{TransferID: "test", FromDeviceID: "peer", ToDeviceID: "mac", FromDeviceName: "发送 + 端", BatchID: "batch", BatchTotal: 3, BatchIndex: 1, Kind: protocol.KindFile, Filename: "领取 + 1.bin", MimeType: "application/octet-stream", Mode: protocol.ModeOffline, Size: 3, SyncSource: protocol.SyncSourceShare}
	in := &sessionInbox{}
	in.allowed.Store(true)
	c := NewSessionClient(Options{Store: store, GetConfig: func() config.Config { return cfg }, Ingestor: in, Platform: protocol.PlatformMacOS, P2PSTUNServers: []string{}}, nil, func(auth config.Config, m protocol.TransferMeta) bool {
		return in.allowed.Load() && auth.GroupGeneration == cfg.GroupGeneration && m.TransferID != "local"
	}, func(protocol.TransferMeta) {})
	t.Cleanup(c.Close)
	return c, m, in
}

func TestSessionWelcomeInvitesOnly(t *testing.T) {
	mux := http.NewServeMux()
	c, m, in := newTestSession(t, mux)
	invites, receipts := make(chan protocol.TransferMeta, 8), make(chan protocol.TransferMeta, 8)
	c.onInvite = func(m protocol.TransferMeta) { invites <- m }
	c.opts.OnRelayCommitted = func(m protocol.TransferMeta) { receipts <- m }
	v2 := m
	v2.RelayV, v2.ChunkSize, v2.TransferID, v2.Mode = 2, relayChunkSize, "online", protocol.ModeStream
	wrong := m
	wrong.ToDeviceID = "elsewhere"
	var requests atomic.Int32
	mux.HandleFunc("GET /api/v1/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AirClip-Relay") != "2" {
			t.Error("missing relay capability")
		}
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		var h protocol.WSHello
		if err := conn.ReadJSON(&h); err != nil {
			t.Error(err)
			return
		}
		for _, msg := range []protocol.WSServerMessage{
			{Type: "incoming_transfer", Transfer: &v2}, {Type: "relay_committed", Transfer: &v2},
			{Type: "welcome", PendingItems: []protocol.TransferMeta{wrong, m}},
			{Type: "incoming_transfer", Transfer: &v2}, {Type: "incoming_transfer", Transfer: &wrong},
			{Type: "clipboard_pull_request", RequestID: "req", FromDeviceID: "peer"},
			{Type: "relay_committed", Transfer: &m},
		} {
			if err := conn.WriteJSON(msg); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.ReadMessage()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		t.Errorf("unexpected content request %s", r.URL.Path)
	})
	c.Start(t.Context())
	if got := nextControlEvent(t, receipts); got != m {
		t.Fatalf("wrong receipt %+v", got)
	}
	for _, want := range []protocol.TransferMeta{m, v2} {
		got := nextControlEvent(t, invites)
		if got.GroupGeneration == nil || *got.GroupGeneration != c.opts.GetConfig().GroupGeneration {
			t.Fatal("missing generation")
		}
		got.GroupGeneration = nil
		if got != want {
			t.Fatalf("wrong invite %+v", got)
		}
	}
	if len(invites)+len(receipts) != 0 || requests.Load() != 0 || in.starts.Load() != 0 {
		t.Fatal("unexpected request, replay or task")
	}
	for _, client := range []*Client{NewClient(c.opts), NewDirectClient(c.opts, nil), NewControlClient(c.opts)} {
		if err := client.Receive(t.Context(), m); err == nil {
			t.Fatal("non-session client accepted explicit request")
		}
	}
}

func selectionHeaders(h http.Header, m protocol.TransferMeta) {
	h.Set("X-AirClip-Transfer-Id", m.TransferID)
	h.Set("X-AirClip-Mode", m.Mode)
	h.Set(protocol.HeaderFromID, m.FromDeviceID)
	h.Set(protocol.HeaderFromName, protocol.EncodeHeaderValue(m.FromDeviceName))
	h.Set(protocol.HeaderToID, m.ToDeviceID)
	h.Set(protocol.HeaderBatchID, m.BatchID)
	h.Set(protocol.HeaderBatchIndex, strconv.Itoa(m.BatchIndex))
	h.Set(protocol.HeaderBatchTotal, strconv.Itoa(m.BatchTotal))
	h.Set(protocol.HeaderKind, m.Kind)
	h.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(m.Filename))
	h.Set(protocol.HeaderMime, m.MimeType)
	h.Set(protocol.HeaderSize, strconv.FormatInt(m.Size, 10))
	h.Set(protocol.HeaderSyncSource, m.SyncSource)
}

func TestSessionReceiptFollowsPublication(t *testing.T) {
	for _, mode := range []string{protocol.ModeStream, protocol.ModeOffline} {
		for _, modern := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/modern=%v", mode, modern), func(t *testing.T) {
				mux := http.NewServeMux()
				c, m, in := newTestSession(t, mux)
				m.Mode = mode
				if mode == protocol.ModeStream && modern {
					m.Size = -1 // commit must carry the actual size, even for unknown-length streams
				}
				var pulls, acks atomic.Int32
				mux.HandleFunc("GET /api/v1/relay/pull/test", func(w http.ResponseWriter, r *http.Request) {
					pulls.Add(1)
					if r.Header.Get(receiptHeader) != commitV1 {
						t.Error("missing negotiation")
					}
					selectionHeaders(w.Header(), m)
					if modern {
						w.Header().Set(receiptHeader, commitV1)
						if m.Mode == protocol.ModeOffline {
							w.Header().Set(receiptIDHeader, "rc_test")
						}
					}
					_, _ = io.WriteString(w, "abc")
				})
				mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
					acks.Add(1)
					if in.published.Load() != 1 || r.ContentLength != 0 {
						t.Error("early or nonempty receipt")
					}
					h := r.Header
					if modern {
						if m.Mode == protocol.ModeOffline && h.Get(receiptIDHeader) != "rc_test" || r.Method != "POST" || r.URL.Path != "/api/v1/relay/commit/test" || h.Get(protocol.HeaderFromID) != "mac" || h.Get(protocol.HeaderToID) != "peer" || h.Get(protocol.HeaderBatchID) != "batch" || h.Get(protocol.HeaderBatchIndex) != "1" || h.Get(protocol.HeaderBatchTotal) != "3" || h.Get(protocol.HeaderSize) != "3" {
							t.Error("wrong bound receipt")
						}
						w.WriteHeader(503) // lost confirmation must not trigger a legacy DELETE
						return
					}
					if r.Method != "DELETE" || r.URL.Path != "/api/v1/relay/ack/test" || mode != protocol.ModeOffline {
						t.Error("unexpected legacy request")
					}
					_, _ = io.WriteString(w, `{"ok":true}`)
				})
				for range 2 {
					if err := c.Receive(t.Context(), m); err != nil {
						t.Fatal(err)
					}
				}
				var want int32
				if modern || mode == protocol.ModeOffline {
					want = 1
				}
				if pulls.Load() != 1 || acks.Load() != want || in.published.Load() != 1 || in.starts.Load() != 1 || string(in.data) != "abc" || in.task.View().State != transfer.Done || in.task.View().Bytes != 3 {
					t.Fatal("duplicate or missing delivery")
				}
			})
		}
	}
}

func TestSessionRejectsInvalidOrRevokedSelection(t *testing.T) {
	for _, scenario := range []string{"too-short", "too-long", "wrong-id", "wrong-batch", "duplicate-header", "revoked", "cancelled", "bad-version", "old-group", "denied"} {
		t.Run(scenario, func(t *testing.T) {
			mux := http.NewServeMux()
			c, m, in := newTestSession(t, mux)
			var pulls atomic.Int32
			mux.HandleFunc("GET /api/v1/relay/pull/test", func(w http.ResponseWriter, r *http.Request) {
				pulls.Add(1)
				selectionHeaders(w.Header(), m)
				w.Header().Set(receiptHeader, commitV1)
				if m.Mode == protocol.ModeOffline {
					w.Header().Set(receiptIDHeader, "rc_test")
				}
				body := "abc"
				switch scenario {
				case "too-short":
					body = "ab"
				case "too-long":
					body = "abcd"
				case "wrong-id":
					w.Header().Set("X-AirClip-Transfer-Id", "other")
				case "wrong-batch":
					w.Header().Set(protocol.HeaderBatchIndex, "2")
				case "duplicate-header":
					w.Header().Add(protocol.HeaderToID, "other")
				}
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, body)
			})
			mux.HandleFunc("POST /api/v1/relay/control", func(w http.ResponseWriter, r *http.Request) {})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { t.Errorf("unpublished item acknowledged %s", r.URL.Path) })
			want := int32(1)
			switch scenario {
			case "bad-version":
				m.RelayV = 3
				want = 0
			case "old-group":
				for _, token := range []string{"another", "group"} {
					if _, err := c.opts.Store.Update(func(cfg *config.Config) { cfg.Token = token }); err != nil {
						t.Fatal(err)
					}
				}
				want = 0
			case "denied":
				in.allowed.Store(false)
				want = 0
			case "revoked":
				in.beforeCommit = func() { in.allowed.Store(false) }
			case "cancelled":
				in.beforeCommit = func() { in.task.Control(transfer.Cancelled) }
			}
			if err := c.Receive(t.Context(), m); err == nil {
				t.Fatal("accepted invalid selection")
			}
			if in.published.Load() != 0 || pulls.Load() != want || in.starts.Load() != want {
				t.Fatalf("published=%d GET=%d starts=%d", in.published.Load(), pulls.Load(), in.starts.Load())
			}
		})
	}
}

func TestSessionV2InterruptedChunkAndLostReceipt(t *testing.T) {
	mux := http.NewServeMux()
	c, m, in := newTestSession(t, mux)
	data := bytes.Repeat([]byte("x"), relayChunkSize+29)
	m.Mode, m.RelayV, m.ChunkSize, m.Size = protocol.ModeStream, 2, relayChunkSize, int64(len(data))
	var attempts, last, final, confirmed atomic.Int32
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) {
		if final.Load() > 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeStatus(w, int(confirmed.Load()), 2)
	})
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			writeChunk(w, data[:13])
			return
		}
		writeChunk(w, data[:relayChunkSize])
	})
	mux.HandleFunc("GET "+testBase+"/chunk/1", func(w http.ResponseWriter, r *http.Request) {
		last.Add(1)
		writeChunk(w, data[relayChunkSize:])
	})
	mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("next") == "2" {
			if in.published.Load() != 1 {
				t.Error("acknowledged before publication")
			}
			final.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		confirmed.Store(1)
		writeStatus(w, 1, 2)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for range 2 {
		if err := c.Receive(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if ctx.Err() != nil || attempts.Load() != 2 || last.Load() != 1 || final.Load() != 1 || !bytes.Equal(data, in.data) || in.published.Load() != 1 || in.starts.Load() != 1 || in.task.View().State != transfer.Done || in.task.View().Bytes != m.Size {
		t.Fatal("failed to resume or duplicated delivery")
	}
}

func TestSessionV2RestartCannotRepublishSingleChunk(t *testing.T) {
	mux := http.NewServeMux()
	first, m, original := newTestSession(t, mux)
	restarted, _, other := newTestSession(t, mux)
	m.Mode, m.RelayV, m.ChunkSize = protocol.ModeStream, 2, relayChunkSize
	var owner atomic.Pointer[string]
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, 0, 1) })
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-AirClip-Pull-Id")
		if len(id) != 32 {
			t.Error("missing receiver ID")
		}
		if !owner.CompareAndSwap(nil, &id) && *owner.Load() != id {
			w.WriteHeader(http.StatusConflict)
			return
		}
		writeChunk(w, []byte("abc"))
	})
	mux.HandleFunc("POST "+testBase+"/ack", func(w http.ResponseWriter, r *http.Request) {
		if id := owner.Load(); id == nil || *id != r.Header.Get("X-AirClip-Pull-Id") || original.published.Load() != 1 {
			t.Error("wrong receiver or early ACK")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := first.Receive(ctx, m); err != nil || original.published.Load() != 1 {
		t.Fatalf("first delivery: %v", err)
	}
	if err := restarted.Receive(ctx, m); !errors.Is(err, errSession) || other.published.Load() != 0 {
		t.Fatalf("replayed delivery after restart: %v", err)
	}
}

func TestSessionV2BadDigestReturnsImmediately(t *testing.T) {
	mux := http.NewServeMux()
	c, m, in := newTestSession(t, mux)
	m.Mode, m.RelayV, m.ChunkSize = protocol.ModeStream, 2, relayChunkSize
	mux.HandleFunc("GET "+testBase+"/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, 0, 1) })
	mux.HandleFunc("GET "+testBase+"/chunk/0", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "abc") })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := c.Receive(ctx, m); err == nil || ctx.Err() != nil || in.published.Load() != 0 || in.task.View().Retryable || in.task.State() != transfer.Failed {
		t.Fatalf("incorrect terminal error %v", err)
	}
}
