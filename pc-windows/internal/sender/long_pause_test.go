package sender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// Hold the HTTP response only after the sender has written the entire request.
func TestLANLongPauseResponseHeader(t *testing.T) {
	for _, action := range []string{"resume", "peer", "cancel", "stall"} {
		t.Run(action, func(t *testing.T) {
			cfg := config.DefaultConfig()
			const data = "synthetic-file"
			batch := "header-" + action
			task := transfer.Begin(batch, 0, 1, "test.bin", "receiver", int64(len(data)), true)
			defer task.Release()
			defer task.Finish(false)
			var pushes atomic.Int32
			var paused atomic.Bool
			written, release := make(chan struct{}), make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/lan/control" {
					if paused.Load() {
						io.WriteString(w, `{"state":"paused"}`)
					} else {
						io.WriteString(w, `{"state":"running"}`)
					}
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != data || r.Header.Get(protocol.HeaderToID) != "receiver" || pushes.Add(1) != 1 {
					t.Errorf("bad or duplicate upload %q: %v", body, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				close(written)
				select {
				case <-release:
					fmt.Fprintf(w, `{"ok":true,"bytes":%d}`, len(data))
				case <-r.Context().Done():
				}
			}))
			defer server.Close()
			peer := protocol.DeviceInfo{DeviceID: "receiver", LANCertFP: lan.CertFingerprintDER(server.Certificate().Raw)}
			client := newPinnedLANClient(peer.LANCertFP, 0)
			defer client.CloseIdleConnections()
			transport := client.Transport.(*lanUploadTransport)
			if action != "resume" || os.Getenv("AIRCLIP_TEST_LONG_PAUSE") != "1" {
				transport.headerTimeout = 300 * time.Millisecond
			}
			if action == "peer" {
				// Allow enough time to receive the first 450ms control poll.
				transport.headerTimeout = time.Second
			}
			idle := transport.headerTimeout
			hold := idle + min(idle, 3*time.Second)
			ctx, cancel := context.WithTimeout(t.Context(), hold+5*time.Second)
			defer cancel()
			item := uploadItem{task: task, batchID: batch, batchTotal: 1, kind: protocol.KindFile, size: int64(len(data)), filename: "test.bin",
				openBody: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil }}
			s := New(func() config.Config { return cfg })
			result := make(chan error, 1)
			go func() {
				r, err := s.pushLANItem(ctx, cfg, peer, server.Listener.Addr().String(), client, item)
				if err == nil && (r.Mode != protocol.ModeLAN || r.Bytes != int64(len(data))) {
					err = fmt.Errorf("wrong receipt %+v", r)
				}
				result <- err
			}()
			select {
			case <-written:
			case err := <-result:
				t.Fatal("upload did not reach peer", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var want error
			switch action {
			case "resume", "peer":
				if action == "peer" {
					paused.Store(true)
				} else {
					task.Control(transfer.Paused)
				}
				select {
				case err := <-result:
					t.Fatal("ended while waiting for paused peer", err)
				case <-time.After(hold):
				}
				if action == "peer" {
					if !task.View().RemotePaused {
						t.Fatal("missing remote pause")
					}
					paused.Store(false)
				} else {
					task.Control(transfer.Running)
				}
				close(release)
			case "cancel":
				task.Control(transfer.Paused)
				task.Control(transfer.Cancelled)
				// The full POST reached the peer; stopping cannot rule out a save.
				want = ErrDeliveryUnconfirmed
			case "stall":
				want = ErrDeliveryUnconfirmed
			}
			select {
			case err := <-result:
				if errors.Is(want, ErrDeliveryUnconfirmed) && (task.State() != transfer.Failed || task.View().Retryable) {
					t.Fatal("ambiguous POST offered for replay")
				}
				if !errors.Is(err, want) || pushes.Load() != 1 {
					t.Fatalf("pushes=%d err=%v want=%v", pushes.Load(), err, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("request did not terminate")
			}
		})
	}
}
