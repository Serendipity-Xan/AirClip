package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	relayChunkSize   = 512 << 10
	relayPrefetch    = 6
	relayRetryWindow = 90 * time.Second
)

var (
	errTemporary = errors.New("等待网络或发送端")
	errSession   = errors.New("中转会话无效，请重新发送")
)

// The Windows aggregator can publish a verified file without copying it a
// second time. Stream-only ingestors receive the verified data through Ingest.
type relayFileIngestor interface {
	CreateRelayTemp() (*os.File, error)
	IngestRelayFile(protocol.TransferMeta, string) error
}

// Only run mutates the checkpoint. Workers fetch independent chunks. A lost
// ACK can leave written ahead of confirmed, even after successful delivery.
type relayPull struct {
	client                    *Client
	ctx                       context.Context
	cancel                    context.CancelFunc
	meta, local               protocol.TransferMeta // wire identity and local publication identity
	base, token, server       string
	pullID                    string
	task                      *transfer.Task
	count, written, confirmed int64
	path                      string
	file                      *os.File
	digest                    hash.Hash
	delivered                 bool
	lastProgress              time.Time
	retryWindow               time.Duration
}

func validRelayMeta(m protocol.TransferMeta, device string) bool {
	return m.RelayV == 2 && m.Mode == protocol.ModeStream && m.ChunkSize == relayChunkSize &&
		m.Size > 0 && m.Kind != protocol.KindText && m.BatchID != "" && m.BatchIndex >= 0 && m.BatchIndex < m.BatchTotal &&
		m.FromDeviceID != "" && m.FromDeviceID != device && m.ToDeviceID == device &&
		m.TransferID != "" && m.TransferID != "." && m.TransferID != ".." && !strings.ContainsAny(m.TransferID, `/\`)
}

func newRelayPull(parent context.Context, c *Client, cfg config.Config, m protocol.TransferMeta) *relayPull {
	ctx, cancel := context.WithCancel(parent)
	var pullID string
	if c.allowRelay != nil && m.RelayV == 2 {
		var nonce [16]byte
		rand.Read(nonce[:])
		pullID = hex.EncodeToString(nonce[:])
	}
	return &relayPull{
		pullID: pullID,
		ctx:    ctx, cancel: cancel, client: c, meta: m, local: m, server: cfg.ServerURL, token: cfg.Token,
		base:  strings.TrimRight(cfg.ServerURL, "/") + "/api/v2/relay/" + url.PathEscape(m.TransferID),
		count: 1 + (m.Size-1)/relayChunkSize, digest: sha256.New(), retryWindow: relayRetryWindow,
	}
}

func (p *relayPull) allowed(cfg config.Config) bool {
	if p.client.allowRelay != nil {
		return cfg.GroupGeneration == *p.meta.GroupGeneration && cfg.ServerURL == p.server && cfg.Token == p.token && cfg.DeviceID == p.meta.ToDeviceID && p.client.relayAllowed(cfg, p.meta)
	}
	return cfg.GroupGeneration == *p.meta.GroupGeneration && cfg.ServerURL == p.server && cfg.Token == p.token && cfg.DeviceID == p.meta.ToDeviceID &&
		cfg.Accept(p.meta.FromDeviceID, p.meta.BatchID, p.meta.BatchTotal, config.Relay)
}

func (p *relayPull) cleanup() {
	if p.file != nil {
		_ = p.file.Close()
	}
	if p.path != "" {
		_ = os.Remove(p.path)
	}
	if p.delivered {
		p.client.recordCompletedPull(newPullKey(p.server, p.token, p.meta))
	}
}

func (p *relayPull) run() {
	defer p.cancel()
	defer p.cleanup()
	var resumed chan struct{}
	for p.ctx.Err() == nil && p.allowed(p.client.opts.GetConfig()) {
		p.task = transfer.Incoming(p.meta)
		if resumed != nil {
			close(resumed)
			resumed = nil
		}
		p.task.SetBytes(p.confirmed * relayChunkSize)
		err := p.attempt()
		if p.delivered && p.client.allowRelay != nil {
			if err != nil {
				p.client.logf("relay %s published, receipt unconfirmed: %v", p.meta.TransferID, err)
			}
			return
		}
		if err == nil {
			p.task.Finish(true)
			return
		}
		if p.task.State() == transfer.Cancelled || errors.Is(err, transfer.ErrCancelled) {
			if p.task.State() != transfer.Cancelled {
				transfer.Control([]string{transfer.Key(p.meta.BatchID, p.meta.BatchIndex)}, transfer.Cancelled)
			} else if p.ctx.Err() == nil && p.allowed(p.client.opts.GetConfig()) {
				p.deleteSession()
			}
			return
		}
		if p.ctx.Err() != nil || !p.allowed(p.client.opts.GetConfig()) {
			p.task.Fail("公网配置已更改或中转已关闭", nil)
			return
		}
		p.client.logf("relay v2 %s: %v", p.meta.TransferID, err)
		if errors.Is(err, errSession) {
			p.task.Fail(err.Error(), nil)
			return
		}
		// Keep ownership of the same transfer ID while the user decides.
		// A WS replay cannot start another writer or double-publish the file.
		retry := make(chan chan struct{})
		p.task.RetryCleanup(p.cancel)
		p.task.Fail(err.Error(), func() {
			// Keep the old card non-removable until the replacement owns the
			// checkpoint. Its cleanup callback cancels this entire pull.
			ready := make(chan struct{})
			select {
			case retry <- ready:
				select {
				case <-ready:
				case <-p.ctx.Done():
				}
			case <-p.ctx.Done():
			}
		})
		select {
		case <-p.ctx.Done():
			return
		case resumed = <-retry:
		}
	}
}

func (p *relayPull) attempt() error {
	ctx, cancel := p.task.Bind(p.ctx)
	defer cancel()
	stop := p.task.Sync(ctx, p.client.httpClient, strings.TrimRight(p.server, "/")+"/api/v1/relay/control", p.token)
	defer stop()
	p.lastProgress = time.Now()
	backoff := 250 * time.Millisecond
	for {
		if err := p.wait(ctx); err != nil {
			return err
		}
		start := p.confirmed
		err := p.resume(ctx)
		if p.delivered && p.client.allowRelay != nil {
			// A lost final ACK is not a failed local delivery. Reconcile once
			// to cover loss on either side of the server's commit.
			if errors.Is(err, errTemporary) && ctx.Err() == nil {
				return p.resume(ctx)
			}
			return err
		}
		if !errors.Is(err, errTemporary) || ctx.Err() != nil {
			return err
		}
		if e := p.wait(ctx); e != nil {
			return e
		}
		left := p.retryWindow - time.Since(p.lastProgress)
		if left <= 0 {
			return err
		}
		if start != p.confirmed {
			backoff = 250 * time.Millisecond
		}
		p.task.Note("等待网络或发送端，正在自动重试")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(backoff, left)):
		}
		if time.Since(p.lastProgress) >= p.retryWindow {
			return err
		}
		backoff = min(5*time.Second, backoff*2)
	}
}

func (p *relayPull) wait(ctx context.Context) error {
	start := time.Now()
	if err := p.task.Wait(ctx); err != nil {
		return err
	}
	// Pausing is intentional and does not consume the network retry window.
	p.lastProgress = p.lastProgress.Add(time.Since(start))
	if !p.allowed(p.client.opts.GetConfig()) {
		p.cancel()
		return context.Canceled
	}
	return nil
}

func (p *relayPull) resume(ctx context.Context) error {
	if err := p.reconcile(ctx, false); err != nil {
		return err
	}
	if p.confirmed == p.count {
		return nil
	}
	if p.written < p.count {
		if p.confirmed < p.written {
			if err := p.reconcile(ctx, true); err != nil {
				return err
			}
		}
		if p.file == nil {
			var err error
			if dst, ok := p.client.opts.Ingestor.(relayFileIngestor); ok {
				p.file, err = dst.CreateRelayTemp()
			} else {
				p.file, err = os.CreateTemp("", "airclip-*.part")
			}
			if err != nil {
				return err
			}
			p.path = p.file.Name()
		}
		if err := p.fetch(ctx); err != nil {
			return err
		}
	}
	if !p.delivered {
		if err := p.publish(ctx); err != nil {
			return err
		}
		p.delivered = true
		if p.client.allowRelay != nil {
			p.task.Finish(true)
		}
	}
	return p.reconcile(ctx, true)
}

func (p *relayPull) publish(ctx context.Context) error {
	if err := p.wait(ctx); err != nil {
		return err
	}
	p.task.Note("正在校验文件")
	if p.file != nil {
		if err := p.file.Sync(); err != nil {
			return err
		}
		err := p.file.Close()
		p.file = nil
		if err != nil {
			return err
		}
	}
	f, err := os.Open(p.path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Re-read the on-disk content against the stream of verified chunks,
	// including any prefix retained across disconnects and manual retries.
	digest := sha256.New()
	var n int64
	buf := make([]byte, relayChunkSize)
	for {
		if err := p.wait(ctx); err != nil {
			return err
		}
		read, err := f.Read(buf)
		n += int64(read)
		digest.Write(buf[:read])
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if n != p.meta.Size || !bytes.Equal(digest.Sum(nil), p.digest.Sum(nil)) {
		return fmt.Errorf("%w：本地临时文件校验失败", errSession)
	}
	if err := p.wait(ctx); err != nil {
		return err
	}
	if dst, ok := p.client.opts.Ingestor.(relayFileIngestor); ok {
		if err := f.Close(); err != nil {
			return err
		}
		if verified, ok := dst.(protocol.VerifiedFileIngestor); ok {
			var sum [sha256.Size]byte
			digest.Sum(sum[:0])
			err = verified.IngestVerifiedFile(p.local, p.path, p.meta.Size, sum, func() error {
				if p.client.allowRelay != nil && !p.allowed(p.client.opts.GetConfig()) {
					return context.Canceled
				}
				if p.task != nil && p.task.State() == transfer.Cancelled {
					return transfer.ErrCancelled
				}
				return ctx.Err()
			})
		} else {
			err = dst.IngestRelayFile(p.local, p.path)
		}
		if err != nil {
			return err
		}
		p.path = "" // ownership transferred to the receiver
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	n, err = p.client.opts.Ingestor.Ingest(p.local, f)
	if err == nil && n != p.meta.Size {
		return io.ErrShortWrite
	}
	return err
}
