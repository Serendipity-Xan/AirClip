package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	receiptHeader   = "X-AirClip-Receipt"
	receiptIDHeader = "X-AirClip-Receipt-Id"
	commitV1        = "commit-v1"
)

// Match the server's transfer headers against the selection, including fields
// that ParseTransferMetaFromHeaders would otherwise fill with defaults.
func matchesSelection(resp *http.Response, m protocol.TransferMeta) bool {
	h := resp.Header
	for _, name := range []string{"X-AirClip-Transfer-Id", "X-AirClip-Mode", protocol.HeaderFromID, protocol.HeaderToID,
		protocol.HeaderBatchID, protocol.HeaderBatchIndex, protocol.HeaderBatchTotal, protocol.HeaderKind, protocol.HeaderFilename,
		protocol.HeaderSize, protocol.HeaderFromName, protocol.HeaderMime, protocol.HeaderSyncSource} {
		if len(h.Values(name)) != 1 {
			return false
		}
	}
	mime := m.MimeType
	if mime == "" {
		mime = "application/octet-stream"
	}
	return (m.Size == -1 || resp.ContentLength < 0 || resp.ContentLength == m.Size) &&
		h.Get("X-AirClip-Transfer-Id") == m.TransferID && h.Get("X-AirClip-Mode") == m.Mode &&
		h.Get(protocol.HeaderFromID) == m.FromDeviceID && h.Get(protocol.HeaderToID) == m.ToDeviceID &&
		protocol.DecodeHeaderValue(h.Get(protocol.HeaderFromName)) == m.FromDeviceName &&
		h.Get(protocol.HeaderBatchID) == m.BatchID && h.Get(protocol.HeaderBatchIndex) == strconv.Itoa(m.BatchIndex) &&
		h.Get(protocol.HeaderBatchTotal) == strconv.Itoa(m.BatchTotal) && h.Get(protocol.HeaderKind) == m.Kind &&
		h.Get(protocol.HeaderFilename) == protocol.EncodeHeaderValue(m.Filename) && h.Get(protocol.HeaderMime) == mime &&
		h.Get(protocol.HeaderSize) == strconv.FormatInt(m.Size, 10) && h.Get(protocol.HeaderSyncSource) == protocol.NormalizeSyncSource(m.SyncSource)
}

// The aggregator commits before Ingest returns. Never expose EOF for a short
// or oversized response, even with chunked encoding or a zero-byte selection.
type selectedBody struct {
	r          io.Reader
	size, read int64
	complete   bool
}

func (b *selectedBody) Read(buf []byte) (int, error) {
	if left := b.size - b.read; b.size >= 0 && int64(len(buf)) > left {
		buf = buf[:left+1]
	}
	n, err := b.r.Read(buf)
	b.read += int64(n)
	if b.size >= 0 && b.read > b.size {
		return 0, errors.New("中转正文大于所选大小")
	}
	if err == io.EOF {
		if b.size >= 0 && b.read != b.size {
			return n, io.ErrUnexpectedEOF
		}
		b.complete = true
	}
	return n, err
}

type checkedIngestor interface {
	IngestChecked(protocol.TransferMeta, io.Reader, func() error) (int64, error)
}

func (p *relayPull) ingestSelected(ctx context.Context, r io.Reader) (int64, error) {
	body := &selectedBody{r: p.task.Reader(ctx, r), size: p.meta.Size}
	check := func() error {
		if !body.complete {
			return io.ErrUnexpectedEOF
		}
		if p.task.State() == transfer.Cancelled {
			return transfer.ErrCancelled
		}
		if !p.allowed(p.client.opts.GetConfig()) {
			return context.Canceled
		}
		return ctx.Err()
	}
	if dst, ok := p.client.opts.Ingestor.(checkedIngestor); ok {
		n, err := dst.IngestChecked(p.local, body, check)
		if err == nil && (!body.complete || n != body.read) {
			return n, io.ErrShortWrite
		}
		return n, err
	}
	// A stream-only adapter cannot run the check under its publication lock.
	// Stage first so it can never see a malformed or incomplete response.
	f, err := os.CreateTemp("", "airclip-*.part")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := io.Copy(f, body); err != nil {
		return 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if err := check(); err != nil {
		return 0, err
	}
	n, err := p.client.opts.Ingestor.Ingest(p.local, f)
	if err == nil && n != body.read {
		return n, io.ErrShortWrite
	}
	return n, err
}

func (p *relayPull) receiveV1() error {
	ctx, cancel := p.task.Bind(p.ctx)
	defer cancel()
	if err := p.wait(ctx); err != nil {
		return err
	}
	base := strings.TrimRight(p.server, "/") + "/api/v1/relay/"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"pull/"+p.meta.TransferID, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set(receiptHeader, commitV1)
	stop := p.task.Sync(ctx, p.client.httpClient, base+"control", p.token)
	defer stop()
	resp, err := p.client.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w：HTTP %d", errSession, resp.StatusCode)
	}
	negotiated := resp.Header.Get(receiptHeader) == commitV1
	if !matchesSelection(resp, p.meta) || len(resp.Header.Values(receiptHeader)) > 0 && (!negotiated || len(resp.Header.Values(receiptHeader)) != 1) {
		return errors.New("中转响应与所选项目不符")
	}
	claim := resp.Header.Get(receiptIDHeader)
	if negotiated && p.meta.Mode == protocol.ModeOffline && (len(resp.Header.Values(receiptIDHeader)) != 1 || !relayID.MatchString(claim)) {
		return errors.New("暂存领取凭据无效")
	}
	n, err := p.ingestSelected(ctx, resp.Body)
	if err != nil {
		return err
	}
	p.delivered = true
	p.task.Finish(true)
	if !negotiated && p.meta.Mode != protocol.ModeOffline {
		return nil // legacy online server has no commit endpoint
	}
	if err := p.wait(ctx); err != nil {
		return err
	}
	return p.receiptV1(ctx, base, negotiated, n, claim)
}

func (p *relayPull) receiptV1(ctx context.Context, base string, negotiated bool, actual int64, claim string) error {
	ctx, cancel := context.WithTimeout(ctx, ackRequestTimeout)
	defer cancel()
	m := p.meta
	method, path := http.MethodDelete, "ack/"
	if negotiated {
		method, path = http.MethodPost, "commit/"
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path+m.TransferID, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	if negotiated {
		if m.Mode == protocol.ModeOffline {
			req.Header.Set(receiptIDHeader, claim)
		}
		req.Header.Set(protocol.HeaderFromID, m.ToDeviceID)
		req.Header.Set(protocol.HeaderToID, m.FromDeviceID)
		req.Header.Set(protocol.HeaderBatchID, m.BatchID)
		req.Header.Set(protocol.HeaderBatchIndex, strconv.Itoa(m.BatchIndex))
		req.Header.Set(protocol.HeaderBatchTotal, strconv.Itoa(m.BatchTotal))
		req.Header.Set(protocol.HeaderSize, strconv.FormatInt(actual, 10))
	}
	resp, err := p.client.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var ack struct {
		OK bool `json:"ok"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&ack) != nil || !ack.OK {
		return fmt.Errorf("中转回执未确认：HTTP %d", resp.StatusCode)
	}
	return nil
}
