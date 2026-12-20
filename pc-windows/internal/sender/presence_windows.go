package sender

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
)

var (
	ErrPresenceMissing  = errors.New("设备状态名单缺少目标")
	ErrPresenceInvalid  = errors.New("无法核实设备状态")
	ErrPresenceConflict = errors.New("目标设备身份冲突")
	ErrPresenceServer   = errors.New("无法连接设备状态服务")
	ErrPresenceDenied   = errors.New("服务器拒绝查询设备状态")
)

// Reuse one connection for roster and quota without following redirects.
func NewPresenceClient(c config.Config) *Sender {
	s := New(func() config.Config { return c })
	s.relayClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return s
}

func (s *Sender) CloseIdleConnections() { s.relayClient.CloseIdleConnections() }

// CheckPresence is used immediately before offering a public channel. The
// display roster's bool cannot distinguish a missing field from false.
func (s *Sender) CheckPresence(ctx context.Context, id string) (bool, error) {
	return s.CheckPinnedPresence(ctx, id, "")
}

// The selected LAN identity may be newer than the saved route. Neither
// fingerprint can be silently replaced by a later server roster.
func (s *Sender) CheckPinnedPresence(ctx context.Context, id, pin string) (bool, error) {
	p, err := s.ResolvePresence(ctx, id, pin)
	return p.Online, err
}

type Presence struct {
	Online      bool
	Fingerprint string
}

// ResolvePresence returns the verified peer identity as well as its state so
// a later lookup can reject a changed certificate even without a push row.
func (s *Sender) ResolvePresence(ctx context.Context, id, pin string) (Presence, error) {
	cfg := s.getConfig()
	if id == "" || cfg.Disconnect || cfg.ServerURL == "" || cfg.Token == "" || cfg.Hidden(id) || cfg.WindowsRemoved(id) {
		return Presence{}, ErrPresenceInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/devices", nil)
	if err != nil {
		return Presence{}, ErrPresenceInvalid
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Cache-Control", "no-cache")
	client := *s.relayClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	directhttp.Observe(ctx, resp, err)
	if err != nil {
		if ctx.Err() != nil {
			return Presence{}, ctx.Err()
		}
		return Presence{}, ErrPresenceServer
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return Presence{}, ErrPresenceDenied
	}
	if resp.StatusCode != http.StatusOK {
		return Presence{}, ErrPresenceServer
	}
	var data struct {
		OK      bool              `json:"ok"`
		Devices []json.RawMessage `json:"devices"`
	}
	const limit = 2 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &data) != nil || !data.OK || !uniqueReceiptFields(body) {
		return Presence{}, ErrPresenceInvalid
	}
	var found *bool
	var fp string
	seen := false
	for _, row := range data.Devices {
		var d struct {
			ID     string `json:"device_id"`
			Online *bool  `json:"online"`
			FP     string `json:"lan_cert_fp"`
		}
		if !uniqueReceiptFields(row) {
			return Presence{}, ErrPresenceConflict
		}
		err := json.Unmarshal(row, &d)
		if d.ID != id {
			continue
		}
		if seen || d.FP != "" && ((pin != "" && !strings.EqualFold(pin, d.FP)) ||
			(cfg.Routes[id].Fingerprint != "" && !strings.EqualFold(cfg.Routes[id].Fingerprint, d.FP))) {
			return Presence{}, ErrPresenceConflict
		}
		if err != nil {
			return Presence{}, ErrPresenceInvalid
		}
		seen, found, fp = true, d.Online, d.FP
	}
	if ctx.Err() != nil {
		return Presence{}, ctx.Err()
	}
	if !seen {
		return Presence{}, ErrPresenceMissing
	}
	if found == nil {
		return Presence{}, ErrPresenceInvalid
	}
	return Presence{Online: *found, Fingerprint: fp}, nil
}
