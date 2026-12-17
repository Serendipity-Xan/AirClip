package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func (p *relayPull) request(ctx context.Context, method, suffix string) (*http.Response, error) {
	if p.client.allowRelay != nil && !p.allowed(p.client.opts.GetConfig()) {
		return nil, context.Canceled
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+suffix, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	if p.pullID != "" && (method == http.MethodPost || method == http.MethodGet && suffix != "/status") {
		req.Header.Set("X-AirClip-Pull-Id", p.pullID)
	}
	resp, err := p.client.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", errTemporary, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	switch {
	case code == http.StatusGone:
		return nil, transfer.ErrCancelled
	case code == http.StatusNoContent:
		return nil, errTemporary
	case code == http.StatusRequestTimeout || code == http.StatusTooEarly || code == http.StatusTooManyRequests || code >= 500:
		return nil, fmt.Errorf("%w：HTTP %d", errTemporary, code)
	default:
		return nil, fmt.Errorf("%w：HTTP %d", errSession, code)
	}
}

func (p *relayPull) deleteSession() {
	ctx, cancel := context.WithTimeout(p.ctx, 2500*time.Millisecond)
	defer cancel()
	if resp, err := p.request(ctx, http.MethodDelete, ""); err == nil {
		resp.Body.Close()
	}
}

// Reconcile authoritative progress before (re)starting requests. Never skip
// bytes acknowledged by a different client or an earlier process.
func (p *relayPull) reconcile(ctx context.Context, ack bool) error {
	if err := p.wait(ctx); err != nil {
		return err
	}
	method, suffix := http.MethodGet, "/status"
	if ack {
		if p.written == p.count && !p.delivered {
			return fmt.Errorf("%w：文件尚未交付", errSession)
		}
		method, suffix = http.MethodPost, "/ack?next="+strconv.FormatInt(p.written, 10)
	}
	ctx, cancel := context.WithTimeout(ctx, ackRequestTimeout)
	defer cancel()
	resp, err := p.request(ctx, method, suffix)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var state struct {
		OK        bool   `json:"ok"`
		Mode      string `json:"mode"`
		ID        string `json:"transfer_id"`
		ChunkSize int    `json:"chunk_size"`
		Next      int64  `json:"next"`
		Done      bool   `json:"done"`
	}
	state.Next = -1
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&state); err != nil {
		return fmt.Errorf("%w：读取中转回执失败：%v", errTemporary, err)
	}
	if !state.OK || state.Mode != protocol.ModeStream || state.ID != p.meta.TransferID || state.ChunkSize != relayChunkSize ||
		state.Next < p.confirmed || state.Next > p.written || state.Done != (state.Next == p.count) || (state.Done && !p.delivered) {
		return fmt.Errorf("%w：本地断点与中转回执不符", errSession)
	}
	if ack && state.Next != p.written {
		return fmt.Errorf("%w：等待中转确认", errTemporary)
	}
	if state.Next > p.confirmed {
		p.lastProgress = time.Now()
		p.confirmed = state.Next
		p.task.Note("")
		if state.Done {
			p.task.SetBytes(p.meta.Size)
		} else {
			p.task.SetBytes(p.confirmed * relayChunkSize)
		}
	}
	return nil
}

type chunkResult struct {
	data   []byte
	digest string
	err    error
}

func (p *relayPull) chunk(ctx context.Context, index int64) chunkResult {
	if err := p.task.Wait(ctx); err != nil {
		return chunkResult{err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	resp, err := p.request(ctx, http.MethodGet, "/chunk/"+strconv.FormatInt(index, 10))
	if err != nil {
		return chunkResult{err: err}
	}
	defer resp.Body.Close()
	size := min(int64(relayChunkSize), p.meta.Size-index*relayChunkSize)
	data := make([]byte, size)
	if _, err = io.ReadFull(resp.Body, data); err != nil {
		return chunkResult{err: fmt.Errorf("%w：第 %d 块未读完：%v", errTemporary, index+1, err)}
	}
	var extra [1]byte
	if n, err := io.ReadFull(resp.Body, extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		return chunkResult{err: fmt.Errorf("%w：第 %d 块长度不符", errTemporary, index+1)}
	}
	return chunkResult{data: data, digest: resp.Header.Get("X-AirClip-SHA256")}
}

// Each slot carries exactly one response. Retire slots in index order and
// immediately refill them, overlapping ACK latency with the next downloads.
func (p *relayPull) fetch(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	var slots [relayPrefetch]chan chunkResult
	launch := func(index int64) {
		if index >= p.count {
			return
		}
		ch := make(chan chunkResult, 1)
		slots[index%relayPrefetch] = ch
		workers.Go(func() { ch <- p.chunk(ctx, index) })
	}
	for i := range int64(relayPrefetch) {
		launch(p.written + i)
	}
	for p.written < p.count {
		index := p.written
		result := <-slots[index%relayPrefetch]
		// A slow or interrupted head chunk must not discard successful prefetches.
		// Keep the original no-progress deadline and retry only this slot.
		for delay := 250 * time.Millisecond; errors.Is(result.err, errTemporary); delay = min(delay*2, 5*time.Second) {
			if err := p.wait(ctx); err != nil {
				return err
			}
			left := p.retryWindow - time.Since(p.lastProgress)
			if left <= delay {
				return result.err
			}
			if result.err == errTemporary {
				p.task.Note("等待发送端上传分块")
			} else {
				p.task.Note("分块下载中断，正在重试")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			if err := p.wait(ctx); err != nil {
				return err
			}
			left = p.retryWindow - time.Since(p.lastProgress)
			if left <= 0 {
				return result.err
			}
			retryCtx, stop := context.WithTimeout(ctx, left)
			result = p.chunk(retryCtx, index)
			stop()
		}
		if result.err != nil {
			return result.err
		}
		p.task.Note("")
		if err := p.wait(ctx); err != nil {
			return err
		}
		sum := sha256.Sum256(result.data)
		if hex.EncodeToString(sum[:]) != result.digest {
			return fmt.Errorf("第 %d 块 SHA-256 校验失败", index+1)
		}
		if _, err := p.file.WriteAt(result.data, index*relayChunkSize); err != nil {
			return err
		}
		p.digest.Write(result.data)
		p.written++
		launch(index + relayPrefetch)
		if p.written == p.count {
			break // The final ACK is reserved for successful publication.
		}
		if p.written-p.confirmed >= relayPrefetch || len(slots[p.written%relayPrefetch]) == 0 {
			if err := p.reconcile(ctx, true); err != nil {
				return err
			}
		}
	}
	return nil
}
