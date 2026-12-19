// Package phoneclip requests a live clipboard for an explicit desktop
// action. A failed read must never drain the inbox or retry a second device.
package phoneclip

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// ErrUnreachable is returned only before issuing a clipboard request. A
// refused read, lost response or late authorization must never trigger a picker.
var ErrUnreachable = errors.New("局域网探测未成功，请检查来源设备和通道设置")
var ErrUnsupported = errors.New("当前版本不支持拉取，请升级来源设备")
var errChanged = errors.New("配对、设备或通道已更改，请重新拉取")

type Result struct {
	protocol.ClipboardSnapshot
	Via                  int
	peer, device, server string
	generation           uint64
	group                [32]byte
	route                config.Route
	allowed              int
	peerVersion          uint64
}

// Valid must be checked again immediately before handing the bytes to the OS.
func (r Result) Valid(c config.Config) bool {
	route := c.Routes[r.peer]
	return r.peer != "" && (r.Via == config.Local || r.Via == config.Relay) &&
		c.DeviceID == r.device && c.GroupGeneration == r.generation && c.ServerURL == r.server &&
		sha256.Sum256([]byte(c.Token)) == r.group && !c.Hidden(r.peer) && route.Conflict == 0 &&
		!c.WindowsRemoved(r.peer) && c.WindowsPeerVersion(r.peer) == r.peerVersion &&
		route.Address == r.route.Address && route.Fingerprint == r.route.Fingerprint &&
		c.Allowed(r.peer)&r.allowed&r.Via != 0
}

func Pull(ctx context.Context, current func() config.Config, auth config.Config, phone protocol.DeviceInfo) (Result, error) {
	return pull(ctx, current, auth, phone, nil)
}

// PullLive opts into LAN desktop sources and streamed file replies. Existing
// callers of Pull retain their Android-only text and image contract.
func PullLive(ctx context.Context, current func() config.Config, auth config.Config, peer protocol.DeviceInfo, opt LiveOptions) (Result, error) {
	return pull(ctx, current, auth, peer, &opt)
}

func pull(ctx context.Context, current func() config.Config, auth config.Config, phone protocol.DeviceInfo, opt *LiveOptions) (Result, error) {
	id := phone.DeviceID
	android := strings.EqualFold(phone.Platform, "android")
	desktop := opt != nil && (strings.EqualFold(phone.Platform, protocol.PlatformWindows) || strings.EqualFold(phone.Platform, protocol.PlatformMacOS))
	if (!android && !desktop) || auth.WindowsRemoved(id) || id == "" || strings.TrimSpace(id) != id || id == auth.DeviceID || auth.DeviceID == "" || auth.Token == "" || auth.Hidden(id) || auth.Routes[id].Conflict != 0 {
		return Result{}, errors.New("请选择当前组内可用的来源设备")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	deadline := time.Now().Add(15 * time.Second)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	start := time.AfterFunc(time.Until(deadline), func() { cancel(context.DeadlineExceeded) })
	defer start.Stop()
	result := Result{
		peer: id, device: auth.DeviceID, server: auth.ServerURL, Via: config.Local,
		generation: auth.GroupGeneration, group: sha256.Sum256([]byte(auth.Token)),
		route: auth.Routes[id], allowed: auth.Allowed(id), peerVersion: auth.WindowsPeerVersion(id),
	}
	var client *http.Client
	var req *http.Request
	var err error
	if auth.Allowed(id)&config.Local != 0 && (opt == nil || !opt.RelayOnly) {
		if !result.Valid(current()) {
			return Result{}, errChanged
		}
		var addr string
		if opt != nil {
			var supported *bool
			until := time.Now().Add(time.Second)
			if !opt.ProbeDeadline.IsZero() && opt.ProbeDeadline.Before(until) {
				until = opt.ProbeDeadline
			}
			probe, done := context.WithDeadline(ctx, until)
			if probe.Err() == nil {
				addr, client, supported = sender.ProbeLiveLAN(probe, auth, phone)
			}
			done()
			if ctx.Err() != nil || !result.Valid(current()) {
				if client != nil {
					client.CloseIdleConnections()
				}
				return Result{}, errChanged
			}
			if !time.Now().Before(until) && client != nil {
				client.CloseIdleConnections()
				client, supported = nil, nil
			}
			if supported != nil && !*supported {
				client.CloseIdleConnections()
				return Result{}, ErrUnsupported
			}
		} else {
			addr, client = sender.ProbePinnedLAN(ctx, auth, phone)
		}
		if client != nil {
			defer client.CloseIdleConnections()
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr+"/api/v1/lan/clipboard", nil)
		}
	}
	// Only an unavailable LAN probe permits selecting another channel. Once
	// a clipboard read has started, denial or lost replies are terminal.
	if client == nil {
		if !android || phone.LANOnly || opt != nil && !phone.Online || auth.Allowed(id)&config.Relay == 0 {
			return Result{}, ErrUnreachable
		}
		result.Via = config.Relay
		body, _ := json.Marshal(map[string]string{"from_device_id": auth.DeviceID, "to_device_id": id})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(auth.ServerURL, "/")+"/api/v1/clipboard/pull", bytes.NewReader(body))
		client = &http.Client{Transport: directhttp.Client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if err != nil {
		return Result{}, errors.New("拉取地址无效")
	}
	if !result.Valid(current()) {
		return Result{}, errChanged
	}
	if result.Via == config.Relay {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+auth.Token)
	req.Header.Set(protocol.HeaderFromID, auth.DeviceID)
	req.Header.Set(protocol.HeaderToID, id)
	req.Header.Set("Cache-Control", "no-store")
	if opt != nil {
		req.Header.Set("Accept-Encoding", "identity")
		if opt.BeforeRead != nil {
			if err := opt.BeforeRead(); err != nil {
				return Result{}, err
			}
		}
		if result.Via == config.Local {
			ms := time.Until(deadline).Milliseconds()
			if ms <= 0 {
				return Result{}, context.DeadlineExceeded
			}
			req.Header.Set("X-AirClip-Pull-Timeout-Ms", strconv.FormatInt(ms, 10))
			if opt.Stage != nil {
				req.Header.Set("X-AirClip-Accept-File", "1")
				if desktop {
					req.Header.Set("X-AirClip-Accept-Files", "1")
				}
			}
		}
	}
	var ticket *lan.PullTicket
	var stop chan struct{}
	if opt != nil && opt.Stage != nil && result.Via == config.Local {
		ticket = lan.NewPullTicket(id, auth.DeviceID, req.URL.Host, func(cfg config.Config) error {
			// The listener receives Store.Get, while the outbound selection uses
			// Store.Network, which hides the saved server while disconnected.
			if cfg.Disconnect {
				cfg.ServerURL = ""
			}
			if cfg.Disconnect != auth.Disconnect || !result.Valid(cfg) || ctx.Err() != nil || !time.Now().Before(deadline) {
				return errChanged
			}
			if opt.BeforeRead != nil {
				return opt.BeforeRead()
			}
			return nil
		})
		req.Header.Set(lan.PullIDHeader, ticket.ID)
		if opt.Waiting != nil {
			stop = make(chan struct{})
			go func() {
				ticker := time.NewTicker(100 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stop:
						return
					case <-ctx.Done():
						return
					case <-ticker.C:
						ticket.CancelWaiting(opt.Waiting, cancel)
					}
				}
			}()
		}
	}
	resp, err := client.Do(req)
	if stop != nil {
		close(stop)
	}
	if ticket != nil {
		ticket.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, context.Cause(ctx)
		}
		return Result{}, errors.New("未收到拉取响应，请先检查收件和传输记录")
	}
	defer resp.Body.Close()
	if !start.Stop() || !time.Now().Before(deadline) {
		return Result{}, context.DeadlineExceeded
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		if result.Via == config.Local {
			return Result{}, ErrUnsupported
		}
		return Result{}, errors.New("公网拉取不可用，请检查服务端版本")
	case http.StatusConflict:
		return Result{}, errors.New("来源设备或内容暂不可用，请检查后再试")
	case http.StatusGatewayTimeout:
		return Result{}, context.DeadlineExceeded
	default:
		return Result{}, errors.New("拉取请求被拒绝，请检查配对和通道设置")
	}
	if ids := resp.Header.Values(protocol.HeaderFromID); len(ids) != 1 || ids[0] != id {
		return Result{}, errChanged
	}
	if dest := resp.Header.Values(protocol.HeaderToID); len(dest) > 1 || len(dest) == 1 && dest[0] != auth.DeviceID {
		return Result{}, errChanged
	}
	if !result.Valid(current()) {
		return Result{}, errChanged
	}
	idle := time.AfterFunc(45*time.Second, func() { cancel(context.DeadlineExceeded) })
	defer idle.Stop()
	body := &liveReader{resp.Body, idle}
	if opt != nil && result.Via == config.Local {
		result.ClipboardSnapshot, err = decodeLive(resp, body, opt, desktop)
	} else {
		result.ClipboardSnapshot, err = decode(resp.Header, io.LimitReader(body, maxBytes+1))
	}
	if err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if !result.Valid(current()) {
		return Result{}, errChanged
	}
	return result, nil
}
