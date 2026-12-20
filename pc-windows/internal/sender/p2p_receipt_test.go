package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// Forward the two local UDP endpoints unchanged except for FILE_END_ACKs.
// Both roles punch the same socket, so the proxy learns both return addresses.
func fileEndProxy(t *testing.T, dropAll bool) (string, *atomic.Int32) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var acks atomic.Int32
	go func() {
		var from, to *net.UDPAddr
		var buf [2048]byte
		for {
			n, addr, err := conn.ReadFromUDP(buf[:])
			if err != nil {
				return
			}
			if n < 6 {
				continue
			}
			var dest *net.UDPAddr
			switch buf[5] {
			case p2p.RoleInitiator:
				from, dest = addr, to
			case p2p.RoleResponder:
				to, dest = addr, from
				// The receiver sends the first ACK in triplicate.
				if buf[4] == p2p.FrameFileEndAck && (acks.Add(1) <= 3 || dropAll) {
					continue
				}
			}
			if dest != nil {
				_, _ = conn.WriteToUDP(buf[:n], dest)
			}
		}
	}()
	return conn.LocalAddr().String(), &acks
}

type rejectP2P struct{}

func (rejectP2P) Ingest(protocol.TransferMeta, io.Reader) (int64, error) {
	return 0, errors.New("not committed")
}

func TestP2PFileEndReceipt(t *testing.T) {
	for _, scenario := range []string{"lost", "recovered", "rejected"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
			defer cancel()
			addr, acks := fileEndProxy(t, scenario == "lost")
			payload := bytes.Repeat([]byte("\x00\xff混合+"), 2049)
			want := sha256.Sum256(payload)
			path := filepath.Join(t.TempDir(), "sample.bin")
			if err := os.WriteFile(path, payload, 0600); err != nil {
				t.Fatal(err)
			}
			inbox := &captureIngestor{}
			var sink p2p.TransferIngestor = inbox
			if scenario == "rejected" {
				sink = rejectP2P{}
			}
			var relays atomic.Int32
			const token = "test-p2p-file-end"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/p2p/offer":
					var req protocol.P2POfferRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
						return
					}
					ready := make(chan struct{})
					go func() {
						_ = p2p.HandleOffer(ctx, p2p.OfferOptions{
							SessionID: req.SessionID, Token: token, FromDeviceID: req.FromDeviceID,
							RemoteCandidates: []string{addr}, STUNServers: []string{}, IncludeLoopback: true,
							Ingestor: sink, SendAnswer: func(string, []string) error { close(ready); return nil },
						})
					}()
					select {
					case <-ready:
						_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: req.SessionID, Candidates: []string{addr}})
					case <-r.Context().Done():
					}
				case "/api/v1/relay/push":
					relays.Add(1)
					b, err := io.ReadAll(r.Body)
					if err != nil || len(b) != len(payload) || sha256.Sum256(b) != want {
						t.Error("relay payload mismatch", err)
					}
					_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: protocol.ModeStream, Bytes: int64(len(b))})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config.DefaultConfig()
			cfg.Token, cfg.ServerURL, cfg.SendLANOnly = token, srv.URL, false
			s := New(func() config.Config { return cfg })
			s.p2pSTUNServers, s.p2pIncludeLoopback = []string{}, true
			var task *transfer.Task
			s.OnTask = func(job *transfer.Task, _, _ string) { task = job }
			res, err := s.SendFiles(ctx, protocol.DeviceInfo{DeviceID: "phone", Online: true}, []string{path}, protocol.SyncSourceShare)
			if acks.Load() < 4 {
				t.Fatalf("FILE_END not retried: ACKs=%d err=%v", acks.Load(), err)
			}
			t.Logf("route=%s ACKs=%d relays=%d bytes=%d SHA256=%x", task.View().Route, acks.Load(), relays.Load(), len(payload), want)
			if scenario == "rejected" {
				if !errors.Is(err, p2p.ErrRejected) || relays.Load() != 0 || task.View().Fallback != "" || task.View().Note != p2p.ErrRejected.Error() {
					t.Fatalf("FILE_END rejection after body must not replay: %+v %v", res, err)
				}
				return
			}
			inbox.mu.Lock()
			defer inbox.mu.Unlock()
			if len(inbox.items) != 1 || inbox.items[0].meta.Mode != protocol.ModeP2P || len(inbox.items[0].body) != len(payload) || sha256.Sum256(inbox.items[0].body) != want {
				t.Fatal("expected exactly one intact P2P delivery")
			}
			if relays.Load() != 0 {
				t.Fatalf("committed P2P file replayed via relay %d times", relays.Load())
			}
			if scenario == "lost" {
				if !errors.Is(err, ErrDeliveryUnconfirmed) || task.State() != transfer.Failed || task.View().Retryable || task.View().Note != FriendlyError(err) {
					t.Fatalf("missing unconfirmed state: %+v %v", task.View(), err)
				}
			} else if err != nil || res.Mode != protocol.ModeP2P || res.Bytes != int64(len(payload)) {
				t.Fatalf("retry should recover over P2P: %+v %v", res, err)
			}
		})
	}
}
