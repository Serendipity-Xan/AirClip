package lan

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

type digestProbe struct {
	*receiver.Aggregator
	commit    func()
	verified  [32]byte
	delivered []receiver.DeliveryEvent
}

func (p *digestProbe) WriteText(string) error     { panic("unexpected text") }
func (p *digestProbe) WriteImageDIB([]byte) error { panic("unexpected image") }
func (p *digestProbe) WriteFiles([]string) error  { return nil }
func (p *digestProbe) IngestVerifiedFile(meta protocol.TransferMeta, path string, size int64, sum [32]byte, check func() error) error {
	p.verified = sum
	if p.commit != nil {
		p.commit()
	}
	return p.Aggregator.IngestVerifiedFile(meta, path, size, sum, check)
}

// Cancel while the final PUT is hashing previously staged, out-of-order data.
type cancelGapHash struct {
	hash.Hash
	cancel func()
}

func (h cancelGapHash) Write(b []byte) (int, error) {
	h.cancel()
	return h.Hash.Write(b)
}

func TestMultipartBatchCommit(t *testing.T) {
	for _, tc := range []string{"replay", "cancel", "switch", "cancel-gap"} {
		t.Run(tc, func(t *testing.T) {
			store, err := config.NewStore(filepath.Join(t.TempDir(), "settings.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if _, err := store.Update(func(c *config.Config) { c.ReceiveDir = dir }); err != nil {
				t.Fatal(err)
			}
			cache, err := receiver.NewCacheManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			p := &digestProbe{}
			p.Aggregator = receiver.NewAggregator(receiver.AggregatorOptions{Cache: cache, Clipboard: p, GetConfig: store.Get, GroupLock: store.GroupLock.RLocker(), EchoGuard: clipboard.NewEchoGuard(0), OnDelivered: func(ev receiver.DeliveryEvent) { p.delivered = append(p.delivered, ev) }})
			defer p.Close()
			store.OnChange(p.GroupChanged)
			srv := &Server{ingestor: p, getConfig: store.Get, mpSessions: map[string]*lanMultipartSession{}}
			const chunk = minLANMultipartChunkSize
			data := append(bytes.Repeat([]byte("ab-cd"), chunk), 123)
			id := ""
			call := func(op string, index int, payload []byte, wantOK bool) {
				t.Helper()
				req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
				req.Header.Set("Authorization", "Bearer "+store.Get().Token)
				req.Header.Set(protocol.HeaderKind, protocol.KindFile)
				req.Header.Set(protocol.HeaderFilename, "file.bin")
				req.Header.Set(protocol.HeaderBatchID, "probe")
				req.Header.Set(protocol.HeaderFromID, "phone")
				req.Header.Set(protocol.HeaderToID, store.Get().DeviceID)
				req.Header.Set(protocol.HeaderChunkSize, fmt.Sprint(chunk))
				req.Header.Set(protocol.HeaderSize, fmt.Sprint(len(data)))
				w := httptest.NewRecorder()
				switch op {
				case "init":
					srv.handleMultipartInit(w, req)
					var init protocol.MultipartInitResponse
					if err := json.Unmarshal(w.Body.Bytes(), &init); err != nil || init.TransferID == "" {
						t.Fatalf("init %v %s", err, w.Body.String())
					}
					id = init.TransferID
				case "put":
					req.Method = http.MethodPut
					srv.handleMultipartChunk(w, req, id, index)
				case "complete":
					srv.handleMultipartComplete(w, req, id)
				case "push":
					srv.handlePush(w, req)
				}
				if (w.Code == http.StatusOK) != wantOK {
					t.Fatalf("%s %d returned %d %s", op, index, w.Code, w.Body.String())
				}
			}
			call("init", 0, nil, true)
			session := srv.mpSessions[id]
			defer func() {
				if _, ok := srv.mpSessions[id]; ok {
					session.abortAndRemove()
				}
			}()
			for i := len(data) / chunk; i > 0; i-- {
				call("put", i, data[i*chunk:min((i+1)*chunk, len(data))], true)
			}
			if tc == "cancel-gap" {
				session.digest = cancelGapHash{session.digest, func() { session.task.Control(transfer.Cancelled) }}
				call("put", 0, data[:chunk], false)
				if session.hashed != 1 {
					t.Fatalf("cancelled after wrong number of chunks: %d", session.hashed)
				}
				session.abortAndRemove()
			} else {
				call("put", 0, data[:chunk], true)
				call("put", 0, data[:chunk], true)
				switch tc {
				case "cancel":
					p.commit = func() { session.task.Control(transfer.Cancelled) }
				case "switch":
					p.commit = func() {
						if _, err := store.Update(func(c *config.Config) { c.Token = config.GenerateToken() }); err != nil {
							t.Fatal(err)
						}
					}
				}
				call("complete", 0, nil, tc == "replay")
				if p.verified != sha256.Sum256(data) {
					t.Fatal("out-of-order digest mismatch")
				}
			}
			want := 0
			if tc == "replay" {
				call("push", 0, data, true)
				conflict := bytes.Clone(data)
				conflict[len(data)-1] ^= 1
				call("push", 0, conflict, false)
				want = 1
				got, err := os.ReadFile(filepath.Join(dir, "file.bin"))
				if err != nil || len(got) != len(data) || sha256.Sum256(got) != p.verified || len(p.delivered) != 1 || p.delivered[0].FromDeviceID != "phone" {
					t.Fatal("unexpected publication or source", err)
				}
				t.Logf("peer=phone bytes=%d SHA256=%x", len(got), p.verified)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != want || len(p.delivered) != want {
				t.Fatalf("published files=%d events=%d (%v)", len(entries), len(p.delivered), err)
			}
			tmp, err := os.ReadDir(cache.Root())
			if err != nil || len(tmp) != 0 {
				t.Fatalf("left staging files: %v %v", tmp, err)
			}
		})
	}
}
