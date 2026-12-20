package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
)

type relayReply struct {
	OK         bool   `json:"ok"`
	TransferID string `json:"transfer_id"`
	Mode       string `json:"mode"`
	ChunkSize  int    `json:"chunk_size"`
	Next       *int64 `json:"next"`
	Done       *bool  `json:"done"`
}

var (
	errRelayTransient = errors.New("公网中转暂时不可用")
	errRelayChanged   = errors.New("设备、密钥或公网通道已更改，请重新发送")
	errRelayInvalid   = errors.New("中转服务器返回了无效的续传状态")
	errSourceChanged  = errors.New("源文件已更改，请重新选择文件发送")
)

func (u *relayUpload) allowed() bool {
	c := u.sender.getConfig()
	if g := u.sender.storage; g != nil {
		return g.valid(c, u.target, u.item.batchID)
	}
	return c.Token == u.cfg.Token && c.DeviceID == u.cfg.DeviceID && c.ServerURL == u.cfg.ServerURL &&
		!c.Hidden(u.target.DeviceID) && c.Allowed(u.target.DeviceID)&config.Relay != 0
}

func (u *relayUpload) endpoint() string {
	return strings.TrimRight(u.cfg.ServerURL, "/") + "/api/v2/relay/" + url.PathEscape(u.id)
}

// The first init alone can authorize v1. In particular, a missing status
// endpoint after a dropped PUT is never permission to start a second upload.
func (u *relayUpload) request(ctx context.Context, method, suffix string, payload []byte) (_ relayReply, resultErr error) {
	var reply relayReply
	if !u.allowed() {
		return reply, errRelayChanged
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.endpoint()+suffix, bytes.NewReader(payload))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Authorization", "Bearer "+u.cfg.Token)
	switch method {
	case http.MethodPost:
		applyAirClipHeaders(req.Header, u.cfg, u.target, u.item)
		if u.sender.storage != nil {
			req.Header.Set(permitHeader, u.item.permit)
		}
	case http.MethodPut:
		sum := sha256.Sum256(payload)
		req.Header.Set("X-AirClip-SHA256", hex.EncodeToString(sum[:]))
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	var resp *http.Response
	if g := u.sender.storage; g != nil && g.trace != nil && method == http.MethodPost && suffix == "init" {
		start := time.Now()
		defer func() { g.trace("handshake", directhttp.Outcome(resp, err), start, resultErr) }()
	}
	resp, err = u.sender.relayClient.Do(req)
	if err != nil {
		return reply, fmt.Errorf("%w: %w", errRelayTransient, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if u.sender.storage != nil && method == http.MethodPost && !u.attempted && resp.StatusCode == http.StatusNotFound {
			// Only an empty or standard Go route miss permits downgrade. Inspect
			// the raw body so a truncated or structured API error cannot opt in.
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64))
			if readErr == nil && len(raw) < 64 && !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") &&
				(len(raw) == 0 || strings.TrimSpace(string(raw)) == "404 page not found") {
				return relayReply{OK: true, Mode: "legacy"}, nil
			}
			return reply, &APIError{StatusCode: resp.StatusCode}
		}
		api := parseAPIError(resp).(*APIError)
		switch resp.StatusCode {
		case http.StatusMethodNotAllowed, http.StatusNotFound:
			if u.sender.storage == nil && method == http.MethodPost && !u.attempted && api.Code == "" &&
				!strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") && !strings.HasPrefix(api.Message, "{") {
				u.sender.legacyRelay.remember(u.cfg.ServerURL)
				return relayReply{OK: true, Mode: "legacy"}, nil
			}
		}
		if u.sender.storage != nil && api.Code == "DELIVERY_UNCONFIRMED" {
			return reply, ErrDeliveryUnconfirmed
		}
		if resp.StatusCode >= 500 || resp.StatusCode == 408 || resp.StatusCode == 425 || resp.StatusCode == 429 {
			return reply, fmt.Errorf("%w: %w", errRelayTransient, api)
		}
		return reply, api
	}
	if method == http.MethodDelete {
		return reply, nil
	}
	const maxReply = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return reply, fmt.Errorf("%w: %w", errRelayTransient, err)
	}
	if len(body) > maxReply || json.Unmarshal(body, &reply) != nil || !reply.OK {
		return reply, errRelayInvalid
	}
	if method == http.MethodPost && !u.attempted && reply.Mode == "legacy" && reply.TransferID == "" {
		if u.sender.storage != nil && storageDecision(body, "mode", false) != "legacy" {
			return reply, errRelayInvalid
		}
		return reply, nil
	}
	if method != http.MethodPut && (reply.Mode != protocol.ModeStream || reply.ChunkSize != MultipartChunkSize ||
		strings.TrimSpace(reply.TransferID) == "" || reply.TransferID == "." || reply.TransferID == "..") {
		return reply, errRelayInvalid
	}
	if (reply.TransferID != "" && u.id != "" && reply.TransferID != u.id) || reply.Next == nil || reply.Done == nil ||
		*reply.Next < 0 || *reply.Next > u.count || *reply.Done != (*reply.Next == u.count) {
		return reply, errRelayInvalid
	}
	return reply, nil
}

func (u *relayUpload) discard() {
	if u.id != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = u.request(ctx, http.MethodDelete, "", nil)
	}
}

func (u *relayUpload) put(ctx context.Context, index int64) (relayReply, error) {
	var empty relayReply
	if err := u.item.task.Wait(ctx); err != nil {
		return empty, err
	}
	offset := index * MultipartChunkSize
	length := min(int64(MultipartChunkSize), u.item.size-offset)
	src, err := u.item.openRange(offset, length)
	if err != nil {
		return empty, fmt.Errorf("无法打开源文件: %w", err)
	}
	// Check the opened handle, not just the path, so replacing the file
	// between two chunks cannot silently splice different versions together.
	check := func() bool {
		f, ok := src.(*sectionFileCloser)
		if !ok || u.item.source == nil {
			return true
		}
		info, e := f.file.Stat()
		return e == nil && info.Size() == u.item.size && info.ModTime().Equal(u.item.source.ModTime()) && os.SameFile(info, u.item.source)
	}
	if !check() {
		src.Close()
		return empty, errSourceChanged
	}
	chunk := make([]byte, length)
	_, err = io.ReadFull(src, chunk)
	unchanged := check()
	src.Close()
	if !unchanged {
		return empty, errSourceChanged
	}
	if err != nil {
		return empty, fmt.Errorf("读取源文件失败: %w", err)
	}
	if err := u.item.task.Wait(ctx); err != nil {
		return empty, err
	}
	if u.submitted != nil && u.count-index <= relayWindow {
		bit := uint32(1) << (u.count - index - 1)
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				u.submitted.Or(bit)
			}
		}})
	}
	return u.request(ctx, http.MethodPut, "/chunk/"+strconv.FormatInt(index, 10), chunk)
}
