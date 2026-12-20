package sender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"golang.org/x/sys/windows"
)

// EnableLANRecovery is for a fresh, single-operation LAN sender, before use.
// Never turn a direct/storage grant or a route-negotiating sender into one.
func (s *Sender) EnableLANRecovery() {
	if s.lanRecovery != nil || s.direct != nil || s.storage != nil || s.store != nil {
		return
	}
	get := s.getConfig
	s.getConfig = func() config.Config {
		cfg := get()
		cfg.ServerURL = "" // No WAN fallback, even if the peer overrides SendLANOnly.
		return cfg
	}
	s.lanRecovery = s.beginLANRecovery
}

type windowsLANSession struct {
	s        *Sender
	cfg      config.Config
	peer     string
	item     uploadItem
	file     *os.File
	mu       sync.Mutex
	retrying int
	aborted  bool
}

func (s *Sender) beginLANRecovery(cfg config.Config, target protocol.DeviceInfo, item uploadItem) (lanRecoverySession, error) {
	u := &windowsLANSession{s: s, cfg: cfg, peer: target.DeviceID, item: item}
	if err := u.check(); err != nil {
		return nil, err
	}
	if item.sourcePath != "" {
		// Hold a read-only sharing lease across all workers, including backoff.
		// Keep using the original openRange for picker/clipboard approval checks.
		name, err := windows.UTF16PtrFromString(item.sourcePath)
		if err != nil {
			return nil, errSourceChanged
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return nil, errors.New("源文件不可用或正在写入，请稍后重新选择")
		}
		u.file = os.NewFile(uintptr(h), item.sourcePath)
		info, err := u.file.Stat()
		if err != nil || item.source == nil || !info.Mode().IsRegular() || !os.SameFile(info, item.source) || info.Size() != item.size || !info.ModTime().Equal(item.source.ModTime()) {
			u.close()
			return nil, errSourceChanged
		}
	}
	return u, nil
}

// Parallel workers share one status line. A successful unrelated PUT must
// not erase the reconnect message while another chunk is still retrying.
func (u *windowsLANSession) beginRetry() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.retrying++
	if u.retrying == 1 {
		u.item.task.Note("等待局域网恢复，正在重试未确认的分片")
		u.item.task.ReportReconnect(true)
	}
}

func (u *windowsLANSession) endRetry(verified bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// Any failed worker ends this session. A sibling can still ACK before
	// cancellation reaches it; that must not look like a recovery.
	u.aborted = u.aborted || !verified
	u.retrying--
	if u.retrying == 0 {
		u.item.task.Note("")
		if !u.aborted {
			u.item.task.ReportReconnect(false)
		}
	}
}

func (u *windowsLANSession) close() {
	if u.file != nil {
		u.file.Close()
	}
}

func (u *windowsLANSession) check() error {
	now := u.s.getConfig()
	if now.Token == "" || !now.SameRoutePeer(u.cfg, u.peer) || now.Hidden(u.peer) || now.Allowed(u.peer)&config.Local == 0 {
		return ErrNoAllowedRoute
	}
	return nil
}

// Android rewrites the same offset and counts an index once; desktop compares
// a duplicate against staging. Only identical bytes at the original URL are safe.
func (u *windowsLANSession) put(ctx context.Context, client *http.Client, endpoint string, idx int, offset, length int64) error {
	if err := u.item.task.Wait(ctx); err != nil {
		return err
	}
	src, err := u.item.openRange(offset, length)
	if err != nil {
		return err
	}
	if u.file != nil {
		r, ok := src.(*sectionFileCloser)
		if !ok {
			src.Close()
			return errSourceChanged
		}
		info, err := r.file.Stat()
		if err != nil || !os.SameFile(info, u.item.source) {
			src.Close()
			return errSourceChanged
		}
	}
	data := make([]byte, length)
	_, err = io.ReadFull(src, data)
	src.Close()
	if err != nil {
		return fmt.Errorf("读取源分片失败: %w", err)
	}

	// Both receivers expire idle sessions after two minutes. Bound even a
	// stalled socket write / response body, not only the response headers.
	const window = 90 * time.Second
	remaining, delay := window, 250*time.Millisecond
	reconnecting, verified := false, false
	tr, _ := client.Transport.(trackedTransport)
	var failedAt time.Time
	for {
		if err := u.item.task.Wait(ctx); err != nil {
			return err
		}
		if err := u.check(); err != nil {
			return err
		}
		start := time.Now()
		attempt, cancel := context.WithTimeout(ctx, min(remaining, 25*time.Second))
		var received bool
		if reconnecting && tr.rejoin != nil {
			received, err = tr.rejoin.verify(attempt, failedAt, idx)
		} else {
			err = nil
		}
		if err == nil && !received {
			err = u.tryPUT(attempt, client, endpoint, idx, data)
		}
		failedAt = time.Now()
		cancel()
		if err == nil {
			verified = true // valid PUT acknowledgement or a verified rejoin bitmap
			u.item.task.Add(length)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !temporaryLANFailure(err) && !errors.Is(err, errRejoinOffline) {
			return err
		}
		if !reconnecting {
			u.beginRetry()
			defer func() { u.endRetry(verified) }()
			reconnecting = true
		}
		remaining -= time.Since(start) + delay
		if remaining <= 0 {
			return errors.New("局域网分片恢复超时，请重新发送")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 4*time.Second)
	}
}

func temporaryLANFailure(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Code == "" && (api.StatusCode == 502 || api.StatusCode == 503 || api.StatusCode == 504)
	}
	var op *net.OpError
	var n net.Error
	// Concurrent TLS writes may return net.ErrClosed directly through url.Error
	// when an endpoint goes away, without a net.OpError. The caller still
	// checks cancellation and the original session before resuming any PUT.
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) ||
		errors.As(err, &n) && n.Timeout() || errors.As(err, &op) && (op.Op == "dial" || op.Op == "read" || op.Op == "write")
}

// Inspect only the first byte. Even a partial error message remains a refusal;
// an interrupted read before any data can only trigger a session lookup.
func trackedChunkError(resp *http.Response) error {
	var first [1]byte
	n, err := io.ReadFull(resp.Body, first[:])
	if n == 0 && temporaryLANFailure(err) {
		return errRejoinOffline
	}
	copy := *resp
	copy.Body = io.NopCloser(io.MultiReader(bytes.NewReader(first[:n]), resp.Body))
	return parseAPIError(&copy)
}

func (u *windowsLANSession) tryPUT(ctx context.Context, client *http.Client, endpoint string, idx int, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.GetBody = nil // Retry only after the explicit session and permission checks above.
	req.Header.Set("Authorization", "Bearer "+u.cfg.Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A peer losing its old address can send the error header for an
		// interrupted PUT and lose the socket before sending any JSON. Only
		// the tracked path revalidates the original session and chunk bitmap.
		tr, _ := client.Transport.(trackedTransport)
		if tr.rejoin != nil && resp.StatusCode == http.StatusBadRequest && resp.ContentLength > 0 {
			return trackedChunkError(resp)
		}
		return parseAPIError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return err
	}
	var ack struct {
		OK    bool `json:"ok"`
		Index *int `json:"chunk_index"`
		Bytes int  `json:"bytes"`
	}
	if len(body) > 4096 || json.Unmarshal(body, &ack) != nil || !uniqueReceiptFields(body) || !ack.OK || ack.Index == nil || *ack.Index != idx || ack.Bytes != len(data) {
		return errors.New("局域网分片回执无效")
	}
	return nil
}
