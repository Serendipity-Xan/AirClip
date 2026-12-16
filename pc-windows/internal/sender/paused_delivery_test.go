package sender

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// A real TLS receiver and parallel range reads, with a barrier after the first
// wave so the test does not depend on the machine's network or disk speed.
func TestMultipartPauseWithoutReplay(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint("cancel=", cancelled), func(t *testing.T) {
			cert, e := lan.LoadOrCreateCert(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			cfg := config.DefaultConfig()
			cfg.DeviceID = "sender"
			peer := cfg
			peer.DeviceID = "receiver"
			inbox := &captureIngestor{}
			srv, e := lan.StartServer(0, cert, func() config.Config { return peer }, inbox)
			if e != nil {
				t.Fatal(e)
			}
			defer srv.Close(context.Background())
			addr := fmt.Sprintf("127.0.0.1:%d", srv.Port())
			target := protocol.DeviceInfo{DeviceID: peer.DeviceID, LANCertFP: cert.Fingerprint}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			client := newPinnedLANClient(cert.Fingerprint, 0)
			defer client.CloseIdleConnections()
			s := New(func() config.Config { return cfg })
			body := bytes.Repeat([]byte("abcde"), 5<<20)
			task := transfer.Begin("outgoing", 0, 1, "bytes.bin", "peer", int64(len(body)), true)
			defer task.Finish(false)
			var mu sync.Mutex
			seen := map[int64]int{}
			started := make(chan struct{}, 8)
			release := make(chan struct{})
			item := uploadItem{task: task, filename: "bytes.bin", kind: protocol.KindFile, mimeType: "application/octet-stream", size: int64(len(body)), batchID: "incoming", batchTotal: 1, syncSource: protocol.SyncSourceShare,
				openRange: func(off, n int64) (io.ReadCloser, error) {
					mu.Lock()
					seen[off]++
					mu.Unlock()
					started <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return io.NopCloser(bytes.NewReader(body[off : off+n])), nil
				}}
			result := make(chan error, 1)
			go func() { _, err := s.pushLANItem(ctx, cfg, target, addr, protocol.ModeLAN, client, item); result <- err }()
			for i := 0; i < 4; i++ {
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal("workers did not start")
				}
			}
			transfer.Control([]string{"outgoing:0"}, transfer.Paused)
			close(release)
			select {
			case <-started:
				t.Fatal("started a new range while paused")
			case err := <-result:
				t.Fatal("premature completion", err)
			case <-time.After(250 * time.Millisecond):
			}
			action := transfer.Running
			if cancelled {
				action = transfer.Cancelled
			}
			transfer.Control([]string{"outgoing:0"}, action)
			err := <-result
			if cancelled {
				if !errors.Is(err, transfer.ErrCancelled) {
					t.Fatal(err)
				}
				if len(inbox.items) != 0 {
					t.Fatal("delivered cancelled transfer")
				}
				// Exercise the receiver cancellation endpoint with its independent local key.
				req, _ := http.NewRequestWithContext(ctx, "POST", "https://"+addr+"/api/v1/lan/control", nil)
				req.Header.Set("Authorization", "Bearer "+cfg.Token)
				req.Header.Set("X-AirClip-Task", "incoming:0")
				req.Header.Set("X-AirClip-State", "cancelled")
				resp, e := client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				resp.Body.Close()
				if resp.StatusCode != 200 || srv.ActiveMultipartSessions() != 0 {
					t.Fatal("partial data was not released")
				}
				return
			}
			if err != nil || len(inbox.items) != 1 || !bytes.Equal(inbox.items[0].body, body) {
				t.Fatal("invalid delivery", err)
			}
			for off, count := range seen {
				if count != 1 {
					t.Fatal("replayed range", off, count)
				}
			}
		})
	}
}
