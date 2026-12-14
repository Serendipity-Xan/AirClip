package lan

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	DefaultDiscoveryPort = 18444
	DiscoverPrefix       = "AIRCLIP_DISCOVER_V1"
)

// ComputeDiscoverHMAC computes hmac_sha256_hex(token, "discover:" + nonceHex).
func ComputeDiscoverHMAC(token, nonceHex string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("discover:" + nonceHex))
	return hex.EncodeToString(mac.Sum(nil))
}

// ComputeReplySig computes hmac_sha256_hex(token, "reply:" + nonceHex + ":" + deviceID + ":" + certFP).
func ComputeReplySig(token, nonceHex, deviceID, certFP string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("reply:" + nonceHex + ":" + deviceID + ":" + certFP))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyDiscoverPacket validates an incoming UDP discovery payload:
// AIRCLIP_DISCOVER_V1:<nonce_hex>:<hmac_sha256_hex(token, "discover:" + nonce_hex)>
func VerifyDiscoverPacket(payload []byte, token string) (string, bool) {
	if token == "" {
		return "", false
	}
	text := strings.TrimSpace(string(payload))
	parts := strings.Split(text, ":")
	if len(parts) != 3 {
		return "", false
	}
	if parts[0] != DiscoverPrefix {
		return "", false
	}
	nonceHex := strings.TrimSpace(parts[1])
	gotHex := strings.ToLower(strings.TrimSpace(parts[2]))
	if nonceHex == "" || len(gotHex) != 64 {
		return "", false
	}
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return "", false
	}
	expectedMAC, _ := hex.DecodeString(ComputeDiscoverHMAC(token, nonceHex))
	if !hmac.Equal(gotMAC, expectedMAC) {
		return "", false
	}
	return nonceHex, true
}

// BuildDiscoveryReply builds the signed JSON response per PROTOCOL.md section 5.2.
func BuildDiscoveryReply(cfg config.Config, lanPort int, certFP string, nonceHex string) protocol.DiscoveryReply {
	return protocol.DiscoveryReply{
		DeviceID:  cfg.DeviceID,
		Name:      cfg.DeviceName,
		Platform:  protocol.PlatformWindows,
		LANPort:   lanPort,
		LANCertFP: certFP,
		Nonce:     nonceHex,
		Sig:       ComputeReplySig(cfg.Token, nonceHex, cfg.DeviceID, certFP),
	}
}

// DiscoveryResponder listens on UDP 18444 and answers authenticated AirClip LAN discovery probes.
type DiscoveryResponder struct {
	conn      net.PacketConn
	getConfig func() config.Config
	getPort   func() int
	certFP    string

	closeOnce sync.Once
	wg        sync.WaitGroup
}

// StartDiscoveryResponder binds udp4 on listenAddr (e.g. ":18444") and begins serving.
func StartDiscoveryResponder(listenAddr string, getConfig func() config.Config, getPort func() int, certFP string) (*DiscoveryResponder, error) {
	conn, err := net.ListenPacket("udp4", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen UDP discovery on %s: %w", listenAddr, err)
	}
	d := &DiscoveryResponder{
		conn:      conn,
		getConfig: getConfig,
		getPort:   getPort,
		certFP:    certFP,
	}
	d.wg.Add(1)
	go d.serve()
	return d, nil
}

// Addr returns the local bound UDP address.
func (d *DiscoveryResponder) Addr() net.Addr {
	return d.conn.LocalAddr()
}

func (d *DiscoveryResponder) serve() {
	defer d.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, remoteAddr, err := d.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		cfg := d.getConfig()
		nonce, ok := VerifyDiscoverPacket(buf[:n], cfg.Token)
		if !ok {
			continue
		}
		reply := BuildDiscoveryReply(cfg, d.getPort(), d.certFP, nonce)
		raw, err := json.Marshal(reply)
		if err != nil {
			continue
		}
		_, _ = d.conn.WriteTo(raw, remoteAddr)
	}
}

// Close stops the UDP discovery responder.
func (d *DiscoveryResponder) Close() error {
	var err error
	d.closeOnce.Do(func() {
		err = d.conn.Close()
		d.wg.Wait()
	})
	return err
}
