package lan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestLoadOrCreateCertAndFingerprint(t *testing.T) {
	dir := t.TempDir()
	b1, err := LoadOrCreateCert(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateCert failed: %v", err)
	}
	if len(b1.Fingerprint) != 64 {
		t.Fatalf("expected 64-char hex fingerprint, got %q", b1.Fingerprint)
	}

	leaf, err := x509.ParseCertificate(b1.TLSCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(leaf.Raw)
	wantFP := hex.EncodeToString(sum[:])
	if b1.Fingerprint != wantFP {
		t.Fatalf("fingerprint mismatch: got %q, want %q", b1.Fingerprint, wantFP)
	}

	// Second call must reload identical cert & fingerprint.
	b2, err := LoadOrCreateCert(dir)
	if err != nil {
		t.Fatalf("reload LoadOrCreateCert failed: %v", err)
	}
	if b2.Fingerprint != b1.Fingerprint {
		t.Fatalf("reloaded fingerprint mismatch: %q vs %q", b2.Fingerprint, b1.Fingerprint)
	}
}

func TestUDPDiscoveryHMACAndResponder(t *testing.T) {
	token := "test-cluster-token-0123456789abcdef012345"
	nonce := "aabbccddeeff0011"
	validPacket := fmt.Sprintf("%s:%s:%s", DiscoverPrefix, nonce, ComputeDiscoverHMAC(token, nonce))

	if gotNonce, ok := VerifyDiscoverPacket([]byte(validPacket), token); !ok || gotNonce != nonce {
		t.Fatalf("expected valid packet accepted, got ok=%v nonce=%q", ok, gotNonce)
	}
	if _, ok := VerifyDiscoverPacket([]byte(validPacket), "wrong-token"); ok {
		t.Fatal("expected wrong token rejected")
	}
	if _, ok := VerifyDiscoverPacket([]byte("BAD_PREFIX:123:456"), token); ok {
		t.Fatal("expected bad prefix rejected")
	}

	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-deadbeef"
	cfg.DeviceName = "Lab-PC"
	cfg.Token = token
	certFP := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	resp, err := StartDiscoveryResponder("127.0.0.1:0", func() config.Config { return cfg }, func() int { return 18443 }, certFP)
	if err != nil {
		t.Fatalf("StartDiscoveryResponder failed: %v", err)
	}
	defer resp.Close()

	clientConn, err := net.Dial("udp4", resp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	_ = clientConn.SetDeadline(time.Now().Add(2 * time.Second))

	if _, err := clientConn.Write([]byte(validPacket)); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 2048)
	n, err := clientConn.Read(buf)
	if err != nil {
		t.Fatalf("read discovery reply failed: %v", err)
	}

	var reply protocol.DiscoveryReply
	if err := json.Unmarshal(buf[:n], &reply); err != nil {
		t.Fatalf("unmarshal discovery reply: %v", err)
	}
	if reply.DeviceID != cfg.DeviceID || reply.Name != cfg.DeviceName || reply.LANPort != 18443 || reply.LANCertFP != certFP || reply.Nonce != nonce {
		t.Fatalf("unexpected discovery reply: %+v", reply)
	}
	wantSig := ComputeReplySig(token, nonce, cfg.DeviceID, certFP)
	if reply.Sig != wantSig {
		t.Fatalf("reply sig mismatch: got %q, want %q", reply.Sig, wantSig)
	}
}

type fakeIngestor struct {
	lastMeta protocol.TransferMeta
	lastBody []byte
}

func (f *fakeIngestor) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return int64(len(data)), err
	}
	f.lastMeta = meta
	f.lastBody = data
	return int64(len(data)), nil
}

func TestLANServerPingAndPushAuthAndStreaming(t *testing.T) {
	cert, err := LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-11223344"
	cfg.DeviceName = "Desk-PC"
	cfg.Token = "super-secret-token-for-lan-testing-123456"

	ing := &fakeIngestor{}
	srv, err := StartServer(0, cert, func() config.Config { return cfg }, ing)
	if err != nil {
		t.Fatalf("StartServer failed: %v", err)
	}
	defer srv.Close(context.Background())

	// TLS client pinning certificate SHA-256 fingerprint (matching PROTOCOL.md section 1).
	pinnedClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) == 0 {
						return fmt.Errorf("no peer cert")
					}
					if got := CertFingerprintDER(rawCerts[0]); got != cert.Fingerprint {
						return fmt.Errorf("cert fp mismatch: %s != %s", got, cert.Fingerprint)
					}
					return nil
				},
			},
		},
	}

	baseURL := fmt.Sprintf("https://127.0.0.1:%d", srv.Port())

	// 1. Unauthorized ping -> 401
	resp, err := pinnedClient.Get(baseURL + "/api/v1/lan/ping")
	if err != nil {
		t.Fatalf("ping failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Authorized ping -> 200 with DeviceInfo fields
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/lan/ping", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err = pinnedClient.Do(req)
	if err != nil {
		t.Fatalf("authorized ping failed: %v", err)
	}
	var pingRes protocol.LANPingResponse
	if err := json.NewDecoder(resp.Body).Decode(&pingRes); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !pingRes.OK || pingRes.DeviceID != cfg.DeviceID || pingRes.Platform != "windows" {
		t.Fatalf("unexpected ping response (status=%d): %+v", resp.StatusCode, pingRes)
	}

	// 3. Authorized push with URL-encoded Chinese filename & sender name
	payload := bytes.Repeat([]byte("hello-airclip-stream-"), 1024)
	pushReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/lan/push", bytes.NewReader(payload))
	pushReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	pushReq.Header.Set(protocol.HeaderFromID, "and-99887766")
	pushReq.Header.Set(protocol.HeaderFromName, url.QueryEscape("小米 14"))
	pushReq.Header.Set(protocol.HeaderToID, cfg.DeviceID)
	pushReq.Header.Set(protocol.HeaderBatchID, "b_lan_01")
	pushReq.Header.Set(protocol.HeaderBatchIndex, "0")
	pushReq.Header.Set(protocol.HeaderBatchTotal, "1")
	pushReq.Header.Set(protocol.HeaderKind, protocol.KindImage)
	pushReq.Header.Set(protocol.HeaderFilename, url.PathEscape("截图 2026.png"))
	pushReq.Header.Set(protocol.HeaderMime, "image/png")
	pushReq.Header.Set(protocol.HeaderSize, fmt.Sprintf("%d", len(payload)))

	pushResp, err := pinnedClient.Do(pushReq)
	if err != nil {
		t.Fatalf("push failed: %v", err)
	}
	var pushOut protocol.LANPushResponse
	if err := json.NewDecoder(pushResp.Body).Decode(&pushOut); err != nil {
		t.Fatal(err)
	}
	pushResp.Body.Close()

	if pushResp.StatusCode != http.StatusOK || !pushOut.OK || pushOut.Mode != protocol.ModeLAN || pushOut.Bytes != int64(len(payload)) {
		t.Fatalf("unexpected push response (status=%d): %+v", pushResp.StatusCode, pushOut)
	}
	if ing.lastMeta.FromDeviceName != "小米 14" || ing.lastMeta.Filename != "截图 2026.png" || ing.lastMeta.Mode != protocol.ModeLAN {
		t.Fatalf("ingested meta mismatch: %+v", ing.lastMeta)
	}
	if !bytes.Equal(ing.lastBody, payload) {
		t.Fatalf("ingested body length mismatch: %d vs %d", len(ing.lastBody), len(payload))
	}
}

func TestVirtualAdapterAndIPFiltering(t *testing.T) {
	if !isVirtualAdapterName("vEthernet (WSL)") || !isVirtualAdapterName("DockerNAT") || !isVirtualAdapterName("VMware Network Adapter VMnet8") {
		t.Fatal("expected virtual adapters filtered")
	}
	if isVirtualAdapterName("Wi-Fi") || isVirtualAdapterName("以太网") || isVirtualAdapterName("Ethernet") {
		t.Fatal("expected physical adapters allowed")
	}
	if isUsableLANIPv4(net.ParseIP("127.0.0.1")) || isUsableLANIPv4(net.ParseIP("169.254.10.20")) || isUsableLANIPv4(net.ParseIP("198.18.0.1")) {
		t.Fatal("expected loopback/link-local/fakeip excluded")
	}
	if !isUsableLANIPv4(net.ParseIP("192.168.1.105")) || !isUsableLANIPv4(net.ParseIP("10.0.0.5")) {
		t.Fatal("expected RFC1918 LAN IPs allowed")
	}
}
