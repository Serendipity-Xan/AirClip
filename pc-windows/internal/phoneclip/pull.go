// Package phoneclip requests a live Android clipboard for an explicit desktop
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
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

var errChanged = errors.New("配对、设备或通道已更改，请重新拉取")

type Result struct {
	protocol.ClipboardSnapshot
	Via                  int
	peer, device, server string
	generation           uint64
	group                [32]byte
	route                config.Route
	allowed              int
}

// Valid must be checked again immediately before handing the bytes to the OS.
func (r Result) Valid(c config.Config) bool {
	route := c.Routes[r.peer]
	return r.peer != "" && (r.Via == config.Local || r.Via == config.Relay) &&
		c.DeviceID == r.device && c.GroupGeneration == r.generation && c.ServerURL == r.server &&
		sha256.Sum256([]byte(c.Token)) == r.group && !c.Hidden(r.peer) && route.Conflict == 0 &&
		route.Address == r.route.Address && route.Fingerprint == r.route.Fingerprint &&
		c.Allowed(r.peer)&r.allowed&r.Via != 0
}

func Pull(ctx context.Context, current func() config.Config, auth config.Config, phone protocol.DeviceInfo) (Result, error) {
	id := phone.DeviceID
	if !strings.EqualFold(phone.Platform, "android") || id == "" || strings.TrimSpace(id) != id || id == auth.DeviceID || auth.DeviceID == "" || auth.Token == "" || auth.Hidden(id) || auth.Routes[id].Conflict != 0 {
		return Result{}, errors.New("请选择当前组内可用的 Android 手机")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	result := Result{
		peer: id, device: auth.DeviceID, server: auth.ServerURL, Via: config.Local,
		generation: auth.GroupGeneration, group: sha256.Sum256([]byte(auth.Token)),
		route: auth.Routes[id], allowed: auth.Allowed(id),
	}
	var client *http.Client
	var req *http.Request
	var err error
	if auth.Allowed(id)&config.Local != 0 {
		if !result.Valid(current()) {
			return Result{}, errChanged
		}
		var addr string
		addr, client = sender.ProbePinnedLAN(ctx, auth, phone)
		if client != nil {
			defer client.CloseIdleConnections()
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr+"/api/v1/lan/clipboard", nil)
		}
	}
	// Only an unavailable LAN probe permits selecting another channel. Once
	// a clipboard read has started, denial or lost replies are terminal.
	if client == nil {
		if phone.LANOnly || auth.Allowed(id)&config.Relay == 0 {
			return Result{}, errors.New("局域网不可达，请让手机打开 AirClip 并检查局域网或在线中转设置")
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
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, errors.New("无法拉取剪贴板，请检查连接并保持手机 AirClip 在前台")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return Result{}, errors.New("当前版本不支持拉取，请更新手机端和服务端")
	case http.StatusConflict, http.StatusGatewayTimeout:
		return Result{}, errors.New("手机离线或响应超时，请将手机 AirClip 切到前台")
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
	result.ClipboardSnapshot, err = decode(resp.Header, io.LimitReader(resp.Body, maxBytes+1))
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
