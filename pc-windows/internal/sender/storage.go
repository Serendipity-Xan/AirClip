package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
)

const permitHeader = "X-AirClip-Permit"

var (
	ErrOnlinePeerOffline  = errors.New("设备已离线，该项未发送，请重新发送")
	ErrOnlineUnavailable  = errors.New("未获得在线中转许可，该项未发送")
	ErrStorageDenied      = errors.New("本次公网暂存授权已失效，请检查设备和通道设置后重新选择")
	ErrStorageUnavailable = errors.New("服务器未授权公网暂存或不支持此功能，未上传该项内容")
	permitPattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// storageGrant holds the identity and admission decision at the time of the
// click. Keep no mutable route map or hidden-device list from the snapshot.
type storageGrant struct {
	device, token, server, target string
	generation                    uint64
	allowed                       bool
	batch                         atomic.Pointer[string]
	revoked                       atomic.Bool
	onlineRelay                   atomic.Bool
	onlineOnly                    bool     // The permit must explicitly forbid offline storage.
	usedPermits                   sync.Map // SHA-256 fingerprints, scoped to this batch
	current                       func() config.Config
	transport                     http.RoundTripper
	beforeBatch                   func(context.Context) error
	beforeUpload                  func(context.Context, bool) (bool, error)
	firstBody                     sync.Once
	bodyEvent                     func()
	trace                         func(stage, source string, start time.Time, err error)
	permitFailure                 func(int) // optional, before any payload for this ordinal
}

// NewStorageSender is for a single explicit user choice to allow storage for
// one batch. It never probes other routes or shares permits with other sends.
func NewStorageSender(getConfig func() config.Config, snapshot config.Config, target string) *Sender {
	s := New(getConfig)
	s.storage = &storageGrant{
		device: snapshot.DeviceID, token: snapshot.Token, server: snapshot.ServerURL,
		generation: snapshot.GroupGeneration, target: target,
		allowed: getConfig != nil && storageAllowed(snapshot, target),
		current: getConfig, transport: s.relayClient.Transport,
	}
	s.relayClient.Transport = s.storage
	s.relayClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return s
}

// NewOnlineSender serves an authenticated request to return content to the
// requesting online peer. Its permit can never be upgraded to allow storage.
func NewOnlineSender(getConfig func() config.Config, snapshot config.Config, target string) *Sender {
	s := NewStorageSender(getConfig, snapshot, target)
	s.storage.onlineOnly = true
	s.EnableOnlineRelay()
	return s
}

// EnableOnlineRelay opts an explicitly authorized sender into V2 negotiation
// for online binary items. Offline items and text still use permitted V1.
func (s *Sender) EnableOnlineRelay() {
	if s.storage != nil && s.storage.batch.Load() == nil {
		s.storage.onlineRelay.Store(true)
	}
}

func storageAllowed(cfg config.Config, target string) bool {
	return target != "" && strings.TrimSpace(target) == target && target != cfg.DeviceID &&
		strings.TrimSpace(cfg.DeviceID) != "" && strings.TrimSpace(cfg.Token) != "" && strings.TrimSpace(cfg.ServerURL) != "" &&
		!cfg.Disconnect && !cfg.Hidden(target) && cfg.Routes[target].Conflict == 0 && cfg.Allowed(target)&config.Relay != 0
}

func (g *storageGrant) live(cfg config.Config) bool {
	if !g.allowed || g.device != cfg.DeviceID || g.token != cfg.Token || g.server != cfg.ServerURL ||
		g.generation != cfg.GroupGeneration || !storageAllowed(cfg, g.target) {
		g.revoked.Store(true)
	}
	return !g.revoked.Load()
}

func (g *storageGrant) valid(cfg config.Config, target protocol.DeviceInfo, batchID string) bool {
	batch := g.batch.Load()
	return batch != nil && *batch == batchID && !target.LANOnly && (!g.onlineOnly || target.Online) && target.DeviceID == g.target && g.live(cfg)
}

// Bind the click exactly once, including when an existing direct batch is
// handed over. Failure consumes the click as well.
func (g *storageGrant) claim(id string, target protocol.DeviceInfo) bool {
	return id != "" && g.batch.CompareAndSwap(nil, &id) && g.allowed && g.valid(g.current(), target, id)
}

func (s *Sender) newBatchID(ctx context.Context, target protocol.DeviceInfo) (string, error) {
	id := generateBatchID()
	if g := s.storage; g != nil {
		if !g.claim(id, target) {
			return "", ErrStorageDenied
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	return id, nil
}

// The HTTP client is exclusive to one batch. Drain idle sockets as soon as
// the last upload and its controls have finished.
func (g *storageGrant) CloseIdleConnections() {
	if tr, ok := g.transport.(interface{ CloseIdleConnections() }); ok {
		tr.CloseIdleConnections()
	}
}

// Check at the HTTP boundary, including every concurrent PUT, complete and
// control request. Task cancellation also cancels the bound request context.
func (g *storageGrant) RoundTrip(req *http.Request) (*http.Response, error) {
	if g.batch.Load() == nil || !g.live(g.current()) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, ErrStorageDenied
	}
	if req.Body != nil && req.Body != http.NoBody {
		req = req.WithContext(req.Context())
		payload := req.Method == http.MethodPut || strings.HasSuffix(req.URL.Path, "/relay/push")
		req.Body = storageBody{req.Body, g, payload}
	}
	return g.transport.RoundTrip(req)
}

type storageBody struct {
	io.ReadCloser
	grant   *storageGrant
	payload bool
}

func (b storageBody) Read(p []byte) (int, error) {
	// The task reader may have been paused while permissions changed.
	n, err := b.ReadCloser.Read(p)
	if n > 0 && !b.grant.live(b.grant.current()) {
		return 0, ErrStorageDenied
	}
	if n > 0 && b.payload && b.grant.bodyEvent != nil {
		b.grant.firstBody.Do(b.grant.bodyEvent)
	}
	return n, err
}

func (s *Sender) pushStorage(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, item uploadItem, workers int) (PushResult, error) {
	// Bind the task before asking permission, but start remote controls only
	// once the server has accepted this specific item.
	res, err := item.controlled(ctx, nil, "", "", protocol.ModeStream, func(ctx context.Context) (PushResult, error) {
		if !s.storage.valid(cfg, target, item.batchID) {
			return PushResult{}, ErrStorageDenied
		}
		onlineOnly := s.storage.onlineOnly
		permit, err := item.permit, item.permitErr
		for {
			if permit == "" && err == nil {
				permit, err = s.authorizeStorage(ctx, cfg, target, item, onlineOnly)
			}
			if err != nil {
				if report := s.storage.permitFailure; report != nil {
					report(item.batchIndex)
					if onlineOnly && errors.Is(err, ErrStorageUnavailable) {
						return PushResult{}, ErrOnlineUnavailable
					}
				}
				return PushResult{}, err
			}
			if err := item.task.Wait(ctx); err != nil {
				return PushResult{}, err
			}
			if check := s.storage.beforeUpload; check != nil {
				online, err := check(ctx, onlineOnly)
				if err != nil {
					s.storage.permitFailure(item.batchIndex)
					return PushResult{}, err
				}
				// Discard an unused storage permit when the original peer wakes.
				// Narrow this item once, before opening any body or starting controls.
				if online && !onlineOnly {
					onlineOnly = true
					permit = ""
					continue
				}
			}
			if !s.storage.valid(s.getConfig(), target, item.batchID) {
				if report := s.storage.permitFailure; report != nil {
					report(item.batchIndex)
				}
				return PushResult{}, ErrStorageDenied
			}
			item.permit, item.onlineOnly = permit, onlineOnly
			break
		}
		stop := item.task.Sync(ctx, s.relayClient, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/relay/control", cfg.Token)
		defer stop()
		var res PushResult
		started := time.Now()
		if s.storage.onlineRelay.Load() && target.Online && item.kind != protocol.KindText && item.size > 0 && item.openRange != nil {
			u := relayUpload{sender: s, cfg: cfg, target: target, item: item, workers: NormalizeRelayMaxThreads(workers), count: (item.size-1)/MultipartChunkSize + 1}
			res, err = u.runAuthorized(ctx)
		} else {
			res, err = s.pushRelayLegacy(ctx, cfg, target, item, workers)
		}
		if err != nil && s.storage.trace != nil {
			s.storage.trace("upload", "relay", started, err)
		}
		if onlineOnly && err == nil && res.Mode != protocol.ModeStream {
			// A contradictory reply after submission is never a normal success
			// or permission to try another upload.
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		return res, err
	})
	// A sibling may have a different failure or a lost receipt. Record this
	// item's own outcome before sendBatchRelay selects a batch-level error.
	if err != nil {
		item.task.Fail(FriendlyError(err), nil)
	}
	return res, err
}

// An init response may arrive after a pause, disconnect or roster change.
// The server may already have consumed this permit. Do not re-authorize,
// downgrade a route or resend anything from this point on.
func (s *Sender) checkNegotiatedRelay(ctx context.Context, item uploadItem) error {
	g := s.storage
	if g == nil {
		return nil
	}
	if err := item.task.Wait(ctx); err != nil {
		return err
	}
	if g.beforeUpload == nil {
		return nil
	}
	online, err := g.beforeUpload(ctx, item.onlineOnly)
	if err == nil && online != item.onlineOnly {
		err = ErrStorageDenied
	}
	if err != nil {
		g.permitFailure(item.batchIndex)
	}
	return err
}

func (s *Sender) authorizeStorage(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, item uploadItem, onlineOnly bool) (_ string, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/relay/authorize", nil)
	if err != nil {
		return "", ErrStorageDenied
	}
	applyAirClipHeaders(req.Header, cfg, target, item)
	if onlineOnly {
		req.Header.Set("X-AirClip-Storage", "online")
	} else {
		req.Header.Set("X-AirClip-Storage", "allow")
	}
	var resp *http.Response
	if trace := s.storage.trace; trace != nil {
		start := time.Now()
		trace("permit", "start", start, nil)
		defer func() { trace("permit", directhttp.Outcome(resp, err), start, resultErr) }()
	}
	resp, err = s.relayClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrStorageDenied) {
			return "", ErrStorageDenied
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrStorageUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if onlineOnly && s.storage.beforeUpload != nil && resp.StatusCode == http.StatusConflict {
			var api *APIError
			if errors.As(parseAPIError(resp), &api) && api.Code == "TARGET_OFFLINE" {
				return "", ErrOnlinePeerOffline
			}
		}
		return "", ErrStorageUnavailable
	}
	const limit = 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || !json.Valid(body) {
		return "", ErrStorageUnavailable
	}
	permit := storageDecision(body, "permit", onlineOnly)
	if !permitPattern.MatchString(permit) {
		return "", ErrStorageUnavailable
	}
	if _, reused := s.storage.usedPermits.LoadOrStore(sha256.Sum256([]byte(permit)), struct{}{}); reused {
		return "", ErrStorageUnavailable
	}
	return permit, nil
}

// The caller supplies one validated JSON value. Only an explicit affirmative
// decision with one canonical field can authorize an upload or a V1 fallback.
// Ordinary struct decoding accepts duplicate keys and case-insensitive overrides.
func storageDecision(body []byte, field string, requireOnline bool) string {
	d := json.NewDecoder(bytes.NewReader(body))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return ""
	}
	var ok, onlineOnly bool
	var value string
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return ""
		}
		switch key {
		case "ok":
			if ok || d.Decode(&ok) != nil || !ok {
				return ""
			}
		case "online_only":
			if !requireOnline || onlineOnly || d.Decode(&onlineOnly) != nil || !onlineOnly {
				return ""
			}
		case field:
			if value != "" || d.Decode(&value) != nil || value == "" {
				return ""
			}
		default:
			return ""
		}
	}
	if !ok || requireOnline != onlineOnly {
		return ""
	}
	return value
}
