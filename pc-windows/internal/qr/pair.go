package qr

import (
	"fmt"
	"net/url"
	"strings"

	qrcode "github.com/skip2/go-qrcode"

	"airclip/pc-windows/internal/config"
)

// BuildPairURI constructs the pairing URI strictly following PROTOCOL.md section 6:
// airclip://pair?url=<url_encoded_server_url>&token=<token>&target_id=<device_id>&target_name=<url_encoded_name>&lan=<url_encoded_ip:port>&fp=<lan_cert_fp>
func BuildPairURI(cfg config.Config, primaryLANAddr string, certFP string) string {
	var parts []string
	add := func(k, v string) {
		parts = append(parts, k+"="+url.QueryEscape(v))
	}

	add("url", strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/"))
	add("token", strings.TrimSpace(cfg.Token))
	if strings.TrimSpace(cfg.DeviceID) != "" {
		add("target_id", strings.TrimSpace(cfg.DeviceID))
	}
	if strings.TrimSpace(cfg.DeviceName) != "" {
		add("target_name", strings.TrimSpace(cfg.DeviceName))
	}
	if strings.TrimSpace(primaryLANAddr) != "" {
		add("lan", strings.TrimSpace(primaryLANAddr))
	}
	if strings.TrimSpace(certFP) != "" {
		add("fp", strings.TrimSpace(certFP))
	}

	return "airclip://pair?" + strings.Join(parts, "&")
}

// EncodePNG renders a QR code PNG image for the given URI.
func EncodePNG(uri string, size int) ([]byte, error) {
	if size <= 0 {
		size = 320
	}
	pngBytes, err := qrcode.Encode(uri, qrcode.Medium, size)
	if err != nil {
		return nil, fmt.Errorf("encode qr png: %w", err)
	}
	return pngBytes, nil
}
