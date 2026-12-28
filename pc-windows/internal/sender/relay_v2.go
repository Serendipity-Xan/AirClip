package sender

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const relayWindow = 16

// Only cache a missing endpoint. A legacy response for a particular peer
// says nothing about the capabilities of another peer on the same server.
type legacyRelayCache struct {
	sync.Mutex
	server string
	until  time.Time
}

func (c *legacyRelayCache) contains(server string) bool {
	c.Lock()
	defer c.Unlock()
	return server == c.server && time.Now().Before(c.until)
}

func (c *legacyRelayCache) remember(server string) {
	c.Lock()
	defer c.Unlock()
	c.server, c.until = server, time.Now().Add(time.Minute)
}

// On Windows a handle-based Stat captures the file ID immediately, even if
// the path is subsequently replaced with a file of the same size and time.
func relaySourceInfo(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

type relayUpload struct {
	sender            *Sender
	cfg               config.Config
	target            protocol.DeviceInfo
	item              uploadItem
	workers           int
	count, next       int64
	id                string
	attempted, legacy bool
	submitted         *atomic.Uint32 // Written PUTs in the final receiver window, low bit is the last chunk.
	lastProgress      time.Time
	stallTimeout      time.Duration
	// A successful PUT stays on this server until ACK or session expiry.
	// Keep only indices, never file contents, across transient retries.
	stored map[int64]bool
}

func (u *relayUpload) watch(parent context.Context) (context.Context, context.CancelCauseFunc) {
	// Stop the control loop too, even while paused in Task.Wait or while a
	// slow request is in flight. Every new request independently checks policy.
	ctx, cancel := context.WithCancelCause(parent)
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !u.allowed() {
					cancel(errRelayChanged)
					return
				}
			}
		}
	}()
	return ctx, cancel
}

// The caller has already bound the task and started controls after permit
// issuance. Resume only in this live session. Never install a retry closure.
func (u *relayUpload) runAuthorized(parent context.Context) (PushResult, error) {
	ctx, cancel := u.watch(parent)
	defer cancel(nil)
	u.submitted = new(atomic.Uint32)
	res, err := u.run(ctx)
	if err == nil || u.legacy {
		return res, err
	}
	// Only a complete set of written chunks could have committed. Anything
	// preceding the final window must already be ACKed to schedule its tail.
	remaining := u.count - u.next
	if errors.Is(err, ErrDeliveryUnconfirmed) || remaining <= relayWindow && u.submitted.Load()&((1<<remaining)-1) == (1<<remaining)-1 {
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	if u.item.task.State() == transfer.Cancelled {
		u.discard()
		return PushResult{}, transfer.ErrCancelled
	}
	if !u.allowed() || errors.Is(context.Cause(ctx), errRelayChanged) {
		return PushResult{}, ErrStorageDenied
	}
	u.discard()
	return PushResult{}, err
}

func (u relayUpload) send(parent context.Context) (PushResult, error) {
	ctx, cancel := u.watch(parent)
	defer cancel(nil)
	endpoint := strings.TrimRight(u.cfg.ServerURL, "/") + "/api/v1/relay/control"
	res, err := u.item.controlled(ctx, u.sender.relayClient, endpoint, u.cfg.Token, protocol.ModeStream, u.run)
	t := u.item.task
	if u.legacy || t == nil {
		return res, err
	}
	if t.State() == transfer.Cancelled {
		u.discard()
		return res, err
	}
	if err == nil || parent.Err() != nil {
		return res, err
	}
	if errors.Is(context.Cause(ctx), errRelayChanged) {
		err = errRelayChanged
	}
	if routeRejected(err) {
		if u.id == "" {
			return res, err // rejected before admission, allow normal route selection
		}
		err = errRelayChanged // never re-route a partially delivered file
	}
	var api *APIError
	if errors.As(err, &api) {
		switch api.StatusCode {
		case http.StatusGone:
			transfer.Control([]string{transfer.Key(u.item.batchID, u.item.batchIndex)}, transfer.Cancelled)
			if u.item.batchTotal > 1 {
				return PushResult{}, nil
			}
			return PushResult{}, transfer.ErrCancelled
		case http.StatusNotFound:
			if u.id != "" {
				err = errors.New("中转会话已失效，请先确认对端是否已接收")
			}
		}
	}
	var retry func()
	if errors.Is(err, errRelayTransient) {
		t.RetryCleanup(u.discard)
		retry = func() {
			copy := u
			it := &copy.item
			it.task = transfer.BeginForPeer(it.batchID, it.batchIndex, it.batchTotal, it.filename, copy.target.DisplayName(), it.size, true, copy.target.DeviceID, copy.cfg.DeviceID)
			_, retryErr := copy.send(context.Background())
			it.task.Finish(retryErr == nil)
		}
	} else if !errors.Is(err, errRelayChanged) {
		u.discard()
	}
	t.Fail(FriendlyError(err), retry)
	return PushResult{}, err
}

func (u *relayUpload) wait(ctx context.Context) error {
	start := time.Now()
	if err := u.item.task.Wait(ctx); err != nil {
		return err
	}
	// User pauses are not network stalls.
	u.lastProgress = u.lastProgress.Add(time.Since(start))
	if time.Since(u.lastProgress) >= u.stallTimeout {
		return fmt.Errorf("%w，等待接收端确认超时", errRelayTransient)
	}
	return nil
}

func (u *relayUpload) note(s string) {
	if u.item.task != nil {
		u.item.task.Note(s)
	}
}

func (u *relayUpload) acknowledge(next int64) {
	if next > u.next {
		u.next, u.lastProgress = next, time.Now()
		for index := range u.stored {
			if index < next {
				delete(u.stored, index)
			}
		}
		u.note("")
	}
	if t := u.item.task; t != nil {
		n := u.item.size
		if u.next < u.count {
			n = u.next * MultipartChunkSize
		}
		t.SetBytes(n)
	}
}

func (u *relayUpload) run(ctx context.Context) (PushResult, error) {
	if u.stallTimeout == 0 {
		u.stallTimeout = 90 * time.Second
	}
	u.lastProgress = time.Now()
	u.acknowledge(u.next)
	backoff := 300 * time.Millisecond
	for {
		if err := u.wait(ctx); err != nil {
			return PushResult{}, err
		}
		before := u.next
		var state relayReply
		var err error
		if u.id == "" {
			state, err = u.request(ctx, http.MethodPost, "init", nil)
			u.attempted = true
			if u.sender.storage != nil && err != nil {
				// An ambiguous init might already have consumed its permit.
				return PushResult{}, err
			}
			if err == nil && u.sender.storage != nil {
				if state.Mode != "legacy" {
					u.id = state.TransferID
				}
				if err := u.sender.checkNegotiatedRelay(ctx, u.item); err != nil {
					return PushResult{}, err
				}
			}
			if err == nil && state.Mode == "legacy" {
				if !u.allowed() {
					return PushResult{}, errRelayChanged
				}
				u.legacy = true
				return u.sender.pushRelayLegacy(ctx, u.cfg, u.target, u.item, u.workers)
			}
			if err == nil {
				u.id = state.TransferID
			}
		} else {
			state, err = u.request(ctx, http.MethodGet, "/status", nil)
		}
		if err == nil {
			if *state.Next < u.next {
				return PushResult{}, errRelayInvalid
			}
			u.item.task.ReportReconnect(false)
			u.acknowledge(*state.Next)
			u.note("")
			err = u.stream(ctx)
		}
		if err == nil {
			return PushResult{TransferID: u.id, Mode: protocol.ModeStream, Bytes: u.item.size, peerConfirmed: true}, nil
		}
		if !errors.Is(err, errRelayTransient) || time.Since(u.lastProgress) >= u.stallTimeout {
			return PushResult{}, err
		}
		if u.next > before {
			backoff = 300 * time.Millisecond
		}
		if ctx.Err() == nil {
			u.item.task.ReportReconnect(true)
		}
		u.note("等待网络，正在自动重试 · " + FriendlyError(err))
		select {
		case <-ctx.Done():
			return PushResult{}, ctx.Err()
		case <-time.After(min(backoff, u.stallTimeout-time.Since(u.lastProgress))):
		}
		backoff = min(5*time.Second, 2*backoff)
	}
}

// Only the coordinator advances the window. Concurrent PUT replies may
// arrive out of order. A successful PUT never increments progress by itself.
func (u *relayUpload) stream(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	type result struct {
		index int64
		reply relayReply
		err   error
	}
	if u.stored == nil {
		u.stored = make(map[int64]bool, relayWindow)
	}
	results := make(chan result, u.workers)
	cursor, active := u.next, 0
	for u.next < u.count {
		if err := u.wait(ctx); err != nil {
			return err
		}
		cursor = max(cursor, u.next)
		for active < u.workers && cursor < min(u.count, u.next+relayWindow) {
			idx := cursor
			cursor++
			if u.stored[idx] {
				continue
			}
			active++
			wg.Go(func() {
				state, err := u.put(ctx, idx)
				results <- result{idx, state, err}
			})
		}
		var r result
		if active == 0 {
			u.note("等待接收端确认")
			r.reply, r.err = u.request(ctx, http.MethodGet, "/status?after="+strconv.FormatInt(u.next, 10), nil)
		} else {
			r = <-results
			active--
			if r.err == nil && r.index >= u.next {
				u.stored[r.index] = true
			}
		}
		if r.err != nil {
			return r.err
		}
		if *r.reply.Next > u.next {
			u.acknowledge(*r.reply.Next)
		}
	}
	return nil
}
