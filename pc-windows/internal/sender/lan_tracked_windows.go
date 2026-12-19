package sender

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// TrackedFile describes an entry of the caller's durable manifest.
// Info should be obtained from an open file so Windows captures the original ID.
type TrackedFile struct {
	Index          int
	Path           string
	Info           os.FileInfo
	Digest         string
	Resume         bool   // Only for a pending, not cancelled item on explicit continue.
	PreviousDigest string // only from a locally confirmed, adjacent ledger entry
	PreviousSize   int64
}

// Keep receipt headers scoped to this one file. In particular they never go
// to control heartbeats, PUTs, complete, legacy clients or other transports.
type trackedTransport struct {
	next     http.RoundTripper
	endpoint receiptEndpoint
	digest   string
	rejoin   *lanRejoin
}

func (tr trackedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := tr.endpoint.check(); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	if tr.rejoin != nil {
		if addr := tr.rejoin.address.Load(); addr != nil && req.URL.Host != *addr {
			req = req.Clone(req.Context())
			req.URL.Host, req.Host = *addr, *addr
		}
	}
	init := req.URL.Path == "/api/v1/lan/multipart/init"
	if init || req.URL.Path == "/api/v1/lan/push" {
		req = req.Clone(req.Context())
		req.Header.Set(receiptHeader, "1")
		req.Header.Set(digestHeader, tr.digest)
		if id := tr.endpoint.restartAfter; id != "" {
			req.Header.Set("X-AirClip-Restart-After", id)
		}
		if id := tr.endpoint.previousGap; id != "" {
			req.Header.Set("X-AirClip-Previous-Gap", id)
		}
		if id := tr.endpoint.nextGap; id != "" {
			req.Header.Set("X-AirClip-Gap-Id", id)
		}
	}
	// The shared pause-aware timeout stops at response headers. Do not
	// wait forever if the receiver disconnects partway through a receipt.
	ctx, cancel := context.WithCancel(req.Context())
	resp, err := tr.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	if init && resp.StatusCode == http.StatusNotFound {
		// Disable the shared legacy init -> push fallback, even on a bare 404.
		cancel()
		resp.Body.Close()
		return nil, ErrDeliveryUnconfirmed
	}
	timer := time.AfterFunc(15*time.Second, cancel)
	resp.Body = &lanResponseBody{ReadCloser: resp.Body, cancel: func(error) {
		timer.Stop()
		cancel()
	}}
	return resp, nil
}

// SendTrackedLAN never negotiates another route. The caller must atomically
// accept pending only from undispatched and persist it before returning nil.
// A failed or cancelled context alone is not proof of a user's cancellation.
func (s *Sender) SendTrackedLAN(ctx context.Context, p protocol.DeviceInfo, batch string, total int, files []TrackedFile, mark func(int, string) error) (result PushResult, resultErr error) {
	return s.SendTrackedLANWithCancel(ctx, p, batch, total, files, mark, LANBatchHooks{})
}

type LANBatchHooks struct {
	RequireGap bool
	Negotiated func() error
	Stop       func(index int, whole bool) error
}

// SendTrackedLANWithCancel binds explicit desktop actions to the exact ledger
// instance, not to a later scan of possibly reused task IDs.
func (s *Sender) SendTrackedLANWithCancel(ctx context.Context, p protocol.DeviceInfo, batch string, total int, files []TrackedFile, mark func(int, string) error, hooks LANBatchHooks) (result PushResult, resultErr error) {
	if mark == nil || len(files) == 0 {
		return PushResult{}, errInvalidTrackedItem
	}
	items := make([]uploadItem, len(files))
	last := -1
	for i, f := range files {
		if f.Index <= last || f.Path == "" || f.Info == nil || !f.Info.Mode().IsRegular() || !validTrackedItem(batch, f.Index, total, f.Info.Size(), f.Digest) {
			return PushResult{}, errInvalidTrackedItem
		}
		last = f.Index
		name := filepath.Base(f.Path)
		kind, mime := DetectKindAndMime(name)
		items[i] = uploadItem{batchID: batch, batchIndex: f.Index, batchTotal: total, filename: name, kind: kind, mimeType: mime, size: f.Info.Size(), source: f.Info, sourcePath: f.Path, syncSource: protocol.SyncSourceShare}
	}
	ep, err := s.receiptPeer(ctx, p)
	if err != nil {
		return PushResult{}, err
	}
	if !ep.capable {
		return PushResult{}, errors.New("对方不支持查询局域网回执，未发送")
	}
	canControl := ep.gapCapable && s.lanRediscovery != nil && total > 1
	if hooks.RequireGap && !canControl {
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	if canControl && !files[0].Resume && len(files) == total && hooks.Negotiated != nil {
		if err := hooks.Negotiated(); err != nil {
			return PushResult{}, err
		}
	}
	stop := hooks.Stop
	if stop != nil {
		ep.onStop = func(index int, delivered bool) error {
			if err := stop(index, true); err != nil {
				return err
			}
			if delivered {
				return mark(index, "delivered")
			}
			return nil
		}
	}
	client := newPinnedLANClient(ep.peer.LANCertFP, 0)
	defer client.CloseIdleConnections()
	for i := range items {
		it := &items[i]
		index := it.batchIndex
		it.task = transfer.BeginTrackedLAN(batch, index, total, it.filename, p.DisplayName(), it.size, p.DeviceID, ep.cfg.DeviceID, ep.check, func(whole bool) error {
			if stop != nil {
				return stop(index, whole)
			}
			return nil
		}, canControl)
	}
	// Group cancellation affects not-yet-started tasks too. Fail and detach
	// everything else on exit: only the caller's ledger can offer recovery.
	defer func() {
		for _, it := range items {
			it.task.Fail("请在首页核对局域网发送记录", nil)
			switch it.task.State() {
			case transfer.Cancelled:
				if err := it.task.LANStopError(); err != nil {
					resultErr = errors.Join(resultErr, err)
				}
				if err := mark(it.batchIndex, "cancelled"); err != nil {
					resultErr = errors.Join(resultErr, err)
				}
			case transfer.Failed:
				it.task.Release()
			}
		}
	}()
	if s.OnTask != nil {
		for _, it := range items {
			s.OnTask(it.task, it.kind, it.sourcePath)
		}
	}
	result = PushResult{Mode: protocol.ModeLAN, BatchID: batch, TargetName: displayTargetName(p)}
	// A manual continue may encounter a live receiver after this sender died.
	// Re-obtain its random control key only from the exact previous proof.
	// Never invent a new key for an already published predecessor.
	controlled := canControl && !files[0].Resume && len(files)+files[0].Index == total
	if f := files[0]; controlled && f.Index > 0 {
		controlled = false
		if f.PreviousDigest != "" {
			if !validTrackedItem(batch, f.Index-1, total, f.PreviousSize, f.PreviousDigest) {
				return result, errInvalidTrackedItem
			}
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			previous := uploadItem{batchID: batch, batchIndex: f.Index - 1, batchTotal: total, size: f.PreviousSize}
			var status lanGapStatus
			delivered, _, err := ep.inspectGap(probe, client, previous, f.PreviousDigest, nil, &status)
			cancel()
			if err == nil && status.cancelled {
				return result, ErrLANBatchCancelled
			}
			ep.nextGap, ep.restartAfter = status.id, status.restart
			if err != nil {
				return result, err
			}
			if !delivered {
				return result, ErrDeliveryUnconfirmed
			}
			controlled = ep.nextGap != "" || ep.restartAfter != ""
		}
	}
	var cancelled bool
	defer func() {
		if controlled && resultErr != nil {
			ep.endGap(client, cancelled)
		}
	}()
	// Serialize *files* so a missing receipt leaves a precise untouched tail.
	// Multipart PUTs for the current file retain their parallelism and retries.
	for i, it := range items {
		if i > 0 && !controlled && files[i-1].Resume && ep.gapCapable && s.lanRediscovery != nil && it.batchIndex == files[i-1].Index+1 && len(items)-i == total-it.batchIndex {
			// Completing a manually rotated multipart item can open its original
			// successor. The upload response alone does not identify that slot.
			prev := items[i-1]
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			var status lanGapStatus
			delivered, _, err := ep.inspectGap(probe, client, prev, files[i-1].Digest, nil, &status)
			cancel()
			if err == nil && status.cancelled {
				return result, ErrLANBatchCancelled
			}
			ep.nextGap, ep.restartAfter = status.id, status.restart
			if err != nil {
				return result, err
			}
			if !delivered {
				return result, ErrDeliveryUnconfirmed
			}
			controlled = ep.nextGap != "" || ep.restartAfter != ""
		}
		// Never probe a new admission with a file body after the receiver
		// lost its slot. Only manual recovery of a contiguous tail can
		// present the exact predecessor's fresh restart proof.
		if hooks.RequireGap && !controlled && !files[i].Resume {
			return result, ErrLANHandoffMissing
		}
		if controlled {
			ep.previousGap, ep.nextGap = ep.nextGap, ""
			if it.batchIndex+1 < total {
				var id [16]byte
				rand.Read(id[:])
				ep.nextGap = hex.EncodeToString(id[:])
			}
		}
		gap := (i > 0 || ep.previousGap != "") && ep.resumable && s.lanRediscovery != nil
		res, err := ep.sendTrackedItem(ctx, client, it, files[i].Digest, files[i].Resume, gap, mark)
		ep.restartAfter = "" // never carry the predecessor proof to another ordinal
		if errors.Is(err, ErrLANBatchCancelled) {
			cancelled = true
			return result, err
		}
		if it.task.State() == transfer.Cancelled {
			cancelled = it.task.WholeLANCancel()
			return result, transfer.ErrCancelled
		}
		if err != nil {
			return result, err
		}
		if it.task.State() != transfer.Done {
			return result, ErrDeliveryUnconfirmed
		}
		if err := mark(it.batchIndex, "delivered"); err != nil {
			return result, err
		}
		result.Count++
		result.Bytes += res.Bytes
		result.TransferID = res.TransferID
	}
	return result, nil
}

func (ep *receiptEndpoint) sendTrackedItem(ctx context.Context, base *http.Client, it uploadItem, digest string, resume, gap bool, mark func(int, string) error) (PushResult, error) {
	if gap {
		var stop func()
		ctx, stop = ep.watchGap(ctx, it.task)
		defer stop()
	}
	var ctrl *transfer.GapControl
	var checked time.Time
	wait := func() error {
		if ctrl == nil {
			return it.task.Wait(ctx)
		}
		if time.Since(checked) < 350*time.Millisecond && it.task.State() == transfer.Running && !it.task.Held() {
			return ctx.Err()
		}
		if err := ep.awaitGap(ctx, base, it.task, ctrl); err != nil {
			return err
		}
		checked = time.Now()
		return nil
	}
	if ep.previousGap != "" {
		ctrl = it.task.StartGapControl(ep.previousGap)
		defer func() {
			if ctrl != nil {
				ctrl.Close()
			}
		}()
	}
	if err := wait(); err != nil {
		return PushResult{}, err
	}
	// Hold a write/delete-denying handle from digest verification through
	// commit. Use sections of that handle, never a second path lookup.
	lease, err := ep.s.beginLANRecovery(ep.cfg, ep.peer, it)
	if err != nil {
		return PushResult{}, err
	}
	defer lease.close()
	file := lease.(*windowsLANSession).file
	h := sha256.New()
	reader := io.NewSectionReader(file, 0, it.size)
	for left := it.size; left > 0; {
		if err := wait(); err != nil {
			return PushResult{}, err
		}
		n, err := io.CopyN(h, reader, min(left, 4<<20))
		if err != nil {
			return PushResult{}, errSourceChanged
		}
		left -= n
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return PushResult{}, errSourceChanged
	}
	if err := wait(); err != nil {
		return PushResult{}, err
	}
	if err := ep.check(); err != nil {
		return PushResult{}, err
	}
	if ctrl != nil {
		ctrl.Close()
		ctrl = nil
	} else if gap {
		addr, err := ep.waitForNext(ctx, base, it.task)
		if err != nil {
			return PushResult{}, err
		}
		ep.addr = addr
	}
	if !resume {
		if err := mark(it.batchIndex, "pending"); err != nil {
			return PushResult{}, err
		}
	}
	it.openRange = func(offset, length int64) (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(file, offset, length)), nil
	}
	it.openBody = func() (io.ReadCloser, error) { return it.openRange(0, it.size) }
	// The outer lease already owns the handle. No second lease/reopen is
	// needed by the shared multipart session, which reads via openRange.
	it.sourcePath = ""
	worker := &Sender{getConfig: ep.s.getConfig, lanRecovery: ep.s.beginLANRecovery}
	client := *base
	tr := trackedTransport{next: base.Transport, endpoint: *ep, digest: digest}
	if ep.resumable && ep.s.lanRediscovery != nil && (resume || EffectiveLANMultipartWorkers(it.size, it.kind) > 1) {
		tr.rejoin = &lanRejoin{ep: *ep, item: it, digest: digest, gate: make(chan struct{}, 1)}
	}
	client.Transport = tr
	var res PushResult
	if resume {
		res, err = ep.resumeItem(ctx, &client, it, digest)
	} else {
		res, err = worker.pushLANItem(ctx, ep.cfg, ep.peer, ep.addr, &client, it)
	}
	if err != nil {
		if errors.Is(err, ErrLANBatchCancelled) {
			return PushResult{}, err
		}
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	if err := ep.check(); err != nil {
		return PushResult{}, err
	}
	if tr.rejoin != nil {
		if moved := tr.rejoin.address.Load(); moved != nil {
			ep.addr = *moved
		}
	}
	return res, nil
}
