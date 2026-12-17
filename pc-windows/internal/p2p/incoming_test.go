package p2p

import (
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

// Exercise the real responder without an external signaller, STUN or clipboard.
type trackedInbox struct {
	*receiver.Aggregator
	store                         *config.Store
	requests, creates             int
	reject, failCache             bool
	tasks                         []*transfer.Task
	started, published, duplicate []protocol.TransferMeta
	path, staging                 string
	ready                         chan *transfer.Task
}

func (i *trackedInbox) BeginIncoming(m protocol.TransferMeta, token string) (protocol.TransferMeta, *transfer.Task) {
	i.requests++
	if i.reject || token != i.store.Get().Token {
		return protocol.TransferMeta{}, nil
	}
	m.TransferID = fmt.Sprintf("local-%d", i.requests)
	task := transfer.Incoming(m)
	i.tasks = append(i.tasks, task)
	if i.ready != nil {
		i.ready <- task
	}
	return m, task
}

func (i *trackedInbox) CreateCacheFile(batch, name string) (*os.File, string, error) {
	i.creates++
	if i.failCache || len(i.tasks) != i.creates {
		return nil, "", os.ErrPermission
	}
	f, path, err := i.Aggregator.CreateCacheFile(batch, name)
	i.staging = path
	return f, path, err
}

func (i *trackedInbox) BeginReceive(m protocol.TransferMeta) func() {
	i.started = append(i.started, m)
	return i.Aggregator.BeginReceive(m)
}

func newTrackedInbox(t *testing.T) *trackedInbox {
	t.Helper()
	store, err := config.NewStore(filepath.Join(t.TempDir(), "peer.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(func(c *config.Config) {
		c.DeviceID = "receiver"
		c.ServerURL = "http://127.0.0.1:1"
		c.Token = "loopback-token"
		c.SetRoute("peer", config.Direct, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	cache, err := receiver.NewCacheManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	i := &trackedInbox{store: store}
	i.Aggregator = receiver.NewAggregator(receiver.AggregatorOptions{
		Cache: cache, Clipboard: &noopClipboard{}, GetConfig: store.Get, GroupLock: store.GroupLock.RLocker(),
		OnPublished: func(m protocol.TransferMeta, path, _ string) { i.published = append(i.published, m); i.path = path },
		OnDuplicate: func(m protocol.TransferMeta) { i.duplicate = append(i.duplicate, m) },
	})
	t.Cleanup(func() {
		i.Close()
		for _, task := range i.tasks {
			task.Release()
		}
	})
	return i
}

type offerPeer struct {
	conn  *net.UDPConn
	aead  cipher.AEAD
	nonce uint32
	done  chan struct{}
	err   error
}

func startOffer(t *testing.T, i *trackedInbox) *offerPeer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	cfg := i.store.Get()
	opts := OfferOptions{SessionID: "test-session", FromDeviceID: "peer", Token: cfg.Token, Store: i.store,
		GroupGeneration: &cfg.GroupGeneration, STUNServers: []string{}, IncludeLoopback: true, Ingestor: i}
	addr := make(chan string, 1)
	opts.SendAnswer = func(_ string, candidates []string) error {
		for _, candidate := range candidates {
			if host, _, _ := net.SplitHostPort(candidate); host == "127.0.0.1" {
				addr <- candidate
				return nil
			}
		}
		return ErrNoCandidates
	}
	p := &offerPeer{done: make(chan struct{})}
	go func() { defer close(p.done); p.err = HandleOffer(ctx, opts) }()
	t.Cleanup(func() {
		cancel()
		<-p.done
		if p.conn != nil {
			_ = p.conn.Close()
		}
	})
	select {
	case target := <-addr:
		a, err := net.ResolveUDPAddr("udp4", target)
		if err != nil {
			t.Fatal(err)
		}
		p.conn, err = net.DialUDP("udp4", nil, a)
		if err != nil {
			t.Fatal(err)
		}
		p.aead, err = NewSessionAEAD(DeriveSessionKey(cfg.Token, opts.SessionID))
		if err != nil {
			t.Fatal(err)
		}
	case <-p.done:
		t.Fatal(p.err)
	}
	return p
}

func (p *offerPeer) send(t *testing.T, typ byte, item uint16, payload []byte) {
	t.Helper()
	p.nonce++
	_, err := p.conn.Write(SealFrame(p.aead, typ, RoleInitiator, item, 0, p.nonce, payload))
	if err != nil {
		t.Fatal(err)
	}
}

func (p *offerPeer) expect(t *testing.T, typ byte, item uint16) []byte {
	t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	for {
		n, err := p.conn.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		f, err := OpenFrame(p.aead, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		if f.FileIdx != item || f.Type == FrameSACK && typ != FrameSACK {
			continue
		}
		if f.Type != typ {
			t.Fatalf("expected %d, got %d", typ, f.Type)
		}
		return f.Payload
	}
}

func TestIncomingAdmission(t *testing.T) {
	for _, reason := range []string{"hidden", "offline", "wrongSender", "wrongTarget", "disabled", "conflict", "oldGroup", "denied", "cacheFailure"} {
		t.Run(reason, func(t *testing.T) {
			i := newTrackedInbox(t)
			i.reject = reason == "denied"
			i.failCache = reason == "cacheFailure"
			p := startOffer(t, i)
			start := FileStartMeta{FromDeviceID: "peer", ToDeviceID: "receiver", Kind: protocol.KindFile}
			cfg := i.store.Get()
			_, err := i.store.Update(func(c *config.Config) {
				switch reason {
				case "hidden":
					c.HiddenDeviceIDs = []string{"peer"}
				case "offline":
					c.Disconnect = true
				case "wrongSender":
					start.FromDeviceID = "wrong"
				case "wrongTarget":
					start.ToDeviceID = "wrong"
				case "disabled":
					c.SetRoute("peer", config.Relay, "")
				case "conflict":
					c.Routes["peer"] = config.Route{Mask: config.Direct, Conflict: config.Local}
				case "oldGroup":
					c.Token = "temporary-group"
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			payload, _ := json.Marshal(start)
			if reason == "oldGroup" {
				if _, err := i.store.Update(func(c *config.Config) { c.Token = cfg.Token }); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "oldGroup" || reason == "disabled" {
				policy := config.Policy{Mask: config.Direct | config.Relay, Source: "peer", A: 10, B: 10}
				payload, _ = json.Marshal(struct {
					FileStartMeta
					Policy config.Policy `json:"policy"`
				}{start, policy})
			}
			if reason == "oldGroup" {
				send := SendBatchOptions{Store: i.store, ServerURL: cfg.ServerURL, FromDeviceID: cfg.DeviceID, ToDeviceID: "peer", Token: cfg.Token, GroupGeneration: &cfg.GroupGeneration}
				if err := send.handleRouteReply(t.Context(), Frame{Payload: payload}); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			p.send(t, FrameFileStart, 0, payload)
			<-p.done
			if i.failCache {
				if !errors.Is(p.err, os.ErrPermission) || i.creates != 1 || len(i.tasks) != 1 || i.tasks[0].State() != transfer.Failed {
					t.Fatal(p.err, i.creates, i.tasks)
				}
				return
			}
			wantRequests := 0
			if i.reject {
				wantRequests = 1
			}
			if !errors.Is(p.err, ErrRouteDisabled) || i.creates != 0 || len(i.started) != 0 || i.requests != wantRequests {
				t.Fatal(p.err, i.creates, i.requests)
			}
			p.expect(t, FrameSessionClose, 0)
			if reason == "disabled" && i.store.Get().Routes["peer"].Effective() != config.Relay {
				t.Fatal("revoked route reopened")
			}
			if reason == "oldGroup" && i.store.Get().Routes["peer"] != cfg.Routes["peer"] {
				t.Fatal("stale policy merged")
			}
		})
	}
}

func TestIncomingInterrupted(t *testing.T) {
	for _, reason := range []string{"cancel", "disabled", "hiddenText"} {
		t.Run(reason, func(t *testing.T) {
			i := newTrackedInbox(t)
			i.ready = make(chan *transfer.Task, 1)
			p := startOffer(t, i)
			kind := protocol.KindFile
			if reason == "hiddenText" {
				kind = protocol.KindText
			}
			body := []byte("before cancellation")
			meta, _ := json.Marshal(FileStartMeta{FromDeviceID: "peer", ToDeviceID: "receiver", Kind: kind, Size: int64(len(body))})
			p.send(t, FrameFileStart, 0, meta)
			p.expect(t, FrameFileStartAck, 0)
			var task *transfer.Task
			select {
			case task = <-i.ready:
			case <-p.done:
				t.Fatal(p.err)
			}
			task.Control(transfer.Paused)
			p.send(t, FrameData, 0, body)
			p.send(t, FrameFileStart, 0, meta)
			p.expect(t, FrameFileStartAck, 0)
			if task.View().Bytes != 0 {
				t.Fatal("progressed while paused")
			}
			task.Control(transfer.Running)
			p.send(t, FrameData, 0, body)
			p.expect(t, FrameSACK, 0)
			if task.View().Bytes != int64(len(body)) {
				t.Fatal("no progress on resumed instance")
			}
			if reason == "cancel" {
				task.Control(transfer.Cancelled)
				<-p.done
				if !errors.Is(p.err, transfer.ErrCancelled) || task.State() != transfer.Cancelled {
					t.Fatal(p.err, task.View())
				}
			} else {
				_, err := i.store.Update(func(c *config.Config) {
					if reason == "disabled" {
						c.SetRoute("peer", config.Local, "")
					} else {
						c.HiddenDeviceIDs = []string{"peer"}
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				p.send(t, FrameFileEnd, 0, EncodeFileEnd(uint64(len(body)), sha256.Sum256(body)))
				if ack := p.expect(t, FrameFileEndAck, 0); len(ack) != 1 || ack[0] != FileEndErr {
					t.Fatal(ack)
				}
				p.send(t, FrameSessionClose, 0, nil)
				<-p.done
				if p.err != nil || task.State() != transfer.Failed {
					t.Fatal(p.err, task.View())
				}
			}
			if len(i.published) != 0 || len(i.tasks) != 1 {
				t.Fatal(i.published, len(i.tasks))
			}
			if i.staging != "" {
				if _, err := os.Stat(i.staging); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("staging copy survived", err)
				}
			}
		})
	}
}

func TestIncomingTaskAndDuplicate(t *testing.T) {
	for _, kind := range []string{" VIDEO ", " Text "} {
		t.Run(kind, func(t *testing.T) {
			i := newTrackedInbox(t)
			p := startOffer(t, i)
			body := []byte("loopback payload")
			meta, _ := json.Marshal(FileStartMeta{BatchID: "  ", FromDeviceID: "peer", ToDeviceID: "receiver", Kind: kind, Size: int64(len(body))})
			for item := uint16(0); item < 2; item++ {
				for range 2 {
					p.send(t, FrameFileStart, item, meta)
					p.expect(t, FrameFileStartAck, item)
				}
				p.send(t, FrameData, item, body)
				p.send(t, FrameFileEnd, item, EncodeFileEnd(uint64(len(body)), sha256.Sum256(body)))
				if ack := p.expect(t, FrameFileEndAck, item); len(ack) != 1 || ack[0] != FileEndOK {
					t.Fatal(ack)
				}
			}
			p.send(t, FrameSessionClose, 0, nil)
			<-p.done
			if p.err != nil || i.requests != 2 || len(i.started) != 2 || len(i.published) != 1 || len(i.duplicate) != 1 {
				t.Fatal(p.err, i.requests, i.started, i.published, i.duplicate)
			}
			wantKind, _ := protocol.NormalizeKind(kind)
			name := "clipboard.txt"
			if wantKind != protocol.KindText {
				name = "file.bin"
				if data, err := os.ReadFile(i.path); err != nil || string(data) != string(body) {
					t.Fatal(err, data)
				}
			}
			for n, m := range []protocol.TransferMeta{i.published[0], i.duplicate[0]} {
				v := i.tasks[n].View()
				if m.TransferID != fmt.Sprintf("local-%d", n+1) || i.started[n].TransferID != m.TransferID ||
					m.BatchID != "b_test-session" || m.BatchTotal != 1 || m.Kind != wantKind || m.Filename != name || m.FromDeviceName != "peer" ||
					v.Batch != m.BatchID || v.Route != protocol.ModeP2P || v.Name != m.Filename || v.State != transfer.Done || v.Bytes != int64(len(body)) {
					t.Fatal(m, v)
				}
			}
		})
	}
}
