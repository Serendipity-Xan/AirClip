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
	"os"
	"path/filepath"
	"runtime"
	"sync"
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

func expectedPlatform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return "windows"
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
	if reply.Platform != expectedPlatform() || reply.DeviceID != cfg.DeviceID || reply.Name != cfg.DeviceName || reply.LANPort != 18443 || reply.LANCertFP != certFP || reply.Nonce != nonce {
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

	// Per-device manual pull carries the requesting ID, without exposing file paths.
	srv.SetClipboardProvider(func(id string, local bool) protocol.ClipboardSnapshot {
		if id != "phone-a" || !local {
			t.Errorf("unexpected recipient: %q, local=%v", id, local)
		}
		return protocol.ClipboardSnapshot{Kind: "queued", Message: "已请求传输 2 个文件"}
	})
	pull, _ := http.NewRequest("GET", baseURL+"/api/v1/lan/clipboard", nil)
	pull.Header.Set("Authorization", "Bearer "+cfg.Token)
	pull.Header.Set(protocol.HeaderFromID, "phone-a")
	reply, e := pinnedClient.Do(pull)
	if e != nil {
		t.Fatal(e)
	}
	reply.Body.Close()
	if reply.StatusCode != 200 || reply.Header.Get(protocol.HeaderKind) != "queued" || reply.ContentLength != 0 {
		t.Fatal(reply.StatusCode, reply.Header)
	}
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
	if resp.StatusCode != http.StatusOK || !pingRes.OK || pingRes.DeviceID != cfg.DeviceID || pingRes.Platform != expectedPlatform() {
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

type fakeCachedIngestor struct {
	dir          string
	mu           sync.Mutex
	createdPaths []string
	cachedMeta   protocol.TransferMeta
	cachedPath   string
	cachedSize   int64
	cachedCalls  int
	streamCalls  int
}

func (f *fakeCachedIngestor) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.streamCalls++
	f.mu.Unlock()
	return int64(len(b)), err
}

func (f *fakeCachedIngestor) CreateCacheFile(batchID, filename string) (*os.File, string, error) {
	f.mu.Lock()
	idx := len(f.createdPaths)
	p := filepath.Join(f.dir, fmt.Sprintf("%s_%d_%s", batchID, idx, filename))
	f.createdPaths = append(f.createdPaths, p)
	f.mu.Unlock()
	file, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	return file, p, err
}

func (f *fakeCachedIngestor) IngestCachedFile(meta protocol.TransferMeta, absPath string, size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cachedMeta = meta
	f.cachedPath = absPath
	f.cachedSize = size
	f.cachedCalls++
	return nil
}

func newTestPinnedClient(cert *CertBundle) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2: false,
			TLSNextProto:      make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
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
}

func TestLANMultipartZeroCopyOutOfOrderAndIdempotent(t *testing.T) {
	cert, err := LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-mp-1"
	cfg.DeviceName = "Desk-PC"
	cfg.Token = "lan-mp-secret-token-0123456789abcdef"

	ing := &fakeCachedIngestor{dir: t.TempDir()}
	srv, err := StartServer(0, cert, func() config.Config { return cfg }, ing)
	if err != nil {
		t.Fatalf("StartServer failed: %v", err)
	}
	defer srv.Close(context.Background())

	client := newTestPinnedClient(cert)
	baseURL := fmt.Sprintf("https://127.0.0.1:%d", srv.Port())

	// 10 MiB + 12345 bytes -> 3 chunks of 4 MiB (last chunk partial)
	totalSize := 10*1024*1024 + 12345
	payload := make([]byte, totalSize)
	for i := range payload {
		payload[i] = byte((i*37 + 13) & 0xff)
	}
	wantSHA := sha256.Sum256(payload)

	// 1. Init
	initReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/lan/multipart/init", nil)
	initReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	initReq.Header.Set(protocol.HeaderFromID, "and-1")
	initReq.Header.Set(protocol.HeaderFromName, url.PathEscape("Xiaomi 14"))
	initReq.Header.Set(protocol.HeaderToID, cfg.DeviceID)
	initReq.Header.Set(protocol.HeaderBatchID, "b_mp_zero")
	initReq.Header.Set(protocol.HeaderBatchIndex, "0")
	initReq.Header.Set(protocol.HeaderBatchTotal, "1")
	initReq.Header.Set(protocol.HeaderKind, protocol.KindVideo)
	initReq.Header.Set(protocol.HeaderFilename, url.PathEscape("测试视频 4K.mp4"))
	initReq.Header.Set(protocol.HeaderMime, "video/mp4")
	initReq.Header.Set(protocol.HeaderSize, fmt.Sprintf("%d", totalSize))
	initReq.Header.Set(protocol.HeaderChunkSize, fmt.Sprintf("%d", defaultLANMultipartChunkSize))
	initReq.Header.Set(protocol.HeaderChunkCount, "3")

	initResp, err := client.Do(initReq)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	var initOut protocol.MultipartInitResponse
	if err := json.NewDecoder(initResp.Body).Decode(&initOut); err != nil {
		t.Fatal(err)
	}
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || !initOut.OK || initOut.ChunkCount != 3 || initOut.TransferID == "" {
		t.Fatalf("unexpected init response (status=%d): %+v", initResp.StatusCode, initOut)
	}

	putChunk := func(idx int) {
		t.Helper()
		start := idx * initOut.ChunkSize
		end := start + initOut.ChunkSize
		if end > len(payload) {
			end = len(payload)
		}
		chunkReq, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/v1/lan/multipart/%s/%d", baseURL, initOut.TransferID, idx), bytes.NewReader(payload[start:end]))
		chunkReq.Header.Set("Authorization", "Bearer "+cfg.Token)
		chunkReq.ContentLength = int64(end - start)
		resp, err := client.Do(chunkReq)
		if err != nil {
			t.Fatalf("PUT chunk %d failed: %v", idx, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("PUT chunk %d status=%d body=%s", idx, resp.StatusCode, string(b))
		}
	}

	// 2. Upload chunks 2 and 0 out-of-order first; premature complete must return 400 INCOMPLETE_CHUNKS
	putChunk(2)
	putChunk(0)
	earlyCompReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/lan/multipart/%s/complete", baseURL, initOut.TransferID), nil)
	earlyCompReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	earlyCompResp, err := client.Do(earlyCompReq)
	if err != nil {
		t.Fatal(err)
	}
	earlyCompResp.Body.Close()
	if earlyCompResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on incomplete chunks, got %d", earlyCompResp.StatusCode)
	}

	// 3. Upload chunk 1 twice (idempotent retry)
	putChunk(1)
	putChunk(1)
	conflict := bytes.Clone(payload[initOut.ChunkSize : 2*initOut.ChunkSize])
	conflict[0] ^= 1
	bad, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/lan/multipart/"+initOut.TransferID+"/1", bytes.NewReader(conflict))
	bad.Header.Set("Authorization", "Bearer "+cfg.Token)
	res, err := client.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("conflicting chunk status=%d", res.StatusCode)
	}

	// 4. Complete
	compReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/lan/multipart/%s/complete", baseURL, initOut.TransferID), nil)
	compReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	compResp, err := client.Do(compReq)
	if err != nil {
		t.Fatal(err)
	}
	var compOut protocol.RelayPushResponse
	if err := json.NewDecoder(compResp.Body).Decode(&compOut); err != nil {
		t.Fatal(err)
	}
	compResp.Body.Close()
	if compResp.StatusCode != http.StatusOK || !compOut.OK || compOut.Mode != protocol.ModeLAN || compOut.Bytes != int64(totalSize) {
		t.Fatalf("unexpected complete response (status=%d): %+v", compResp.StatusCode, compOut)
	}

	// Verify zero-copy CachedFileIngestor was used and SHA-256 matches exact payload.
	if ing.cachedCalls != 1 || ing.streamCalls != 0 {
		t.Fatalf("expected 1 zero-copy IngestCachedFile call and 0 stream calls, got cached=%d stream=%d", ing.cachedCalls, ing.streamCalls)
	}
	if ing.cachedMeta.Filename != "测试视频 4K.mp4" || ing.cachedSize != int64(totalSize) {
		t.Fatalf("unexpected cached meta/size: %+v size=%d", ing.cachedMeta, ing.cachedSize)
	}
	diskData, err := os.ReadFile(ing.cachedPath)
	if err != nil {
		t.Fatalf("read delivered cache file: %v", err)
	}
	if sha256.Sum256(diskData) != wantSHA {
		t.Fatalf("delivered file SHA-256 mismatch (len=%d want=%d)", len(diskData), len(payload))
	}
	if srv.ActiveMultipartSessions() != 0 {
		t.Fatalf("expected 0 active sessions after complete, got %d", srv.ActiveMultipartSessions())
	}
}

func TestLANMultipartJanitorCleansIdleSessionAndFiles(t *testing.T) {
	cert, err := LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DeviceID = "win-janitor-1"
	cfg.DeviceName = "Desk-PC"
	cfg.Token = "lan-janitor-secret-token-0123456789"

	ing := &fakeCachedIngestor{dir: t.TempDir()}
	srv, err := StartServer(0, cert, func() config.Config { return cfg }, ing)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())

	srv.setMultipartIdleConfigForTest(80*time.Millisecond, 25*time.Millisecond)
	client := newTestPinnedClient(cert)
	baseURL := fmt.Sprintf("https://127.0.0.1:%d", srv.Port())

	// Start an abandoned 1 MiB session (2 x 512 KiB chunks) and never complete it.
	initReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/lan/multipart/init", nil)
	initReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	initReq.Header.Set(protocol.HeaderBatchID, "b_abandoned")
	initReq.Header.Set(protocol.HeaderKind, protocol.KindFile)
	initReq.Header.Set(protocol.HeaderFilename, "orphan.bin")
	initReq.Header.Set(protocol.HeaderSize, fmt.Sprintf("%d", 1024*1024))
	initReq.Header.Set(protocol.HeaderChunkSize, fmt.Sprintf("%d", 512*1024))
	initResp, err := client.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 init, got %d", initResp.StatusCode)
	}

	if srv.ActiveMultipartSessions() != 1 {
		t.Fatalf("expected 1 active session, got %d", srv.ActiveMultipartSessions())
	}
	ing.mu.Lock()
	createdPath := ing.createdPaths[0]
	ing.mu.Unlock()
	if _, err := os.Stat(createdPath); err != nil {
		t.Fatalf("expected preallocated file at %s: %v", createdPath, err)
	}

	// Wait for janitor to reap the idle session and remove its backing file.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.ActiveMultipartSessions() == 0 {
			if _, err := os.Stat(createdPath); os.IsNotExist(err) {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("janitor did not clean up abandoned session: active=%d fileExists=%v", srv.ActiveMultipartSessions(), func() bool {
		_, err := os.Stat(createdPath)
		return err == nil
	}())
}
