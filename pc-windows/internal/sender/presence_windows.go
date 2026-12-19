package sender

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// CheckPresence is used immediately before offering a public channel. The
// display roster's bool cannot distinguish a missing field from false.
func (s *Sender) CheckPresence(ctx context.Context, id string) (bool, error) {
	cfg := s.getConfig()
	unknown := errors.New("无法核实设备状态")
	if id == "" || cfg.Disconnect || cfg.ServerURL == "" || cfg.Token == "" || cfg.Hidden(id) || cfg.WindowsRemoved(id) {
		return false, unknown
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/devices", nil)
	if err != nil {
		return false, unknown
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	client := *s.relayClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return false, unknown
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, unknown
	}
	var data struct {
		OK      bool `json:"ok"`
		Devices []struct {
			ID     string `json:"device_id"`
			Online *bool  `json:"online"`
			FP     string `json:"lan_cert_fp"`
		} `json:"devices"`
	}
	const limit = 2 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &data) != nil || !data.OK {
		return false, unknown
	}
	var found *bool
	for _, d := range data.Devices {
		if d.ID != id {
			continue
		}
		if found != nil || d.Online == nil {
			return false, unknown
		}
		if pin := cfg.Routes[id].Fingerprint; pin != "" && d.FP != "" && !strings.EqualFold(pin, d.FP) {
			return false, unknown
		}
		found = d.Online
	}
	if found == nil {
		return false, unknown
	}
	return *found, nil
}
