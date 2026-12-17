package p2p

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

func TestClipboardPullFileStart(t *testing.T) {
	for _, tc := range []struct {
		kind, source string
		request, tag bool
	}{
		{"text", "clipboard", true, true},
		{"text", "clipboard", false, false},
		{"text", "share", true, false},
		{"file", "clipboard", true, false},
	} {
		ctx := t.Context()
		if tc.request {
			ctx = WithClipboardPull(ctx)
		}
		raw, err := (SendBatchOptions{}).fileStart(ctx, FileStartMeta{Kind: tc.kind, SyncSource: tc.source, BatchTotal: 1})
		var got map[string]any
		if err != nil || json.Unmarshal(raw, &got) != nil || got["sync_source"] != tc.source {
			t.Fatal("bad FILE_START", err)
		}
		if v, present := got["explicit_pull"]; present != tc.tag || present && v != true {
			t.Fatalf("unexpected explicit_pull for %+v", tc)
		}
	}
}

func TestWireKeyAndPunchVectors(t *testing.T) {
	const token = "test-cluster-token-0123456789abcdef"
	const sessionID = "p2p_0123456789abcdef"

	// 1. DeriveSessionKey known vector per P2P_PROTOCOL.md section 3.1.
	gotKey := DeriveSessionKey(token, sessionID)
	wantKey := sha256.Sum256([]byte("airclip-p2p-key-v1:" + token + ":" + sessionID))
	if gotKey != wantKey {
		t.Fatalf("DeriveSessionKey mismatch:\ngot  %x\nwant %x", gotKey, wantKey)
	}

	// 2. BuildPunchPacket exact 22-byte layout per P2P_PROTOCOL.md section 3.2.
	for _, tc := range []struct {
		pktType byte
		role    byte
	}{
		{TypePunch, RoleInitiator},
		{TypePunchAck, RoleInitiator},
		{TypePunch, RoleResponder},
		{TypePunchAck, RoleResponder},
	} {
		pkt := BuildPunchPacket(gotKey[:], sessionID, tc.pktType, tc.role)
		if len(pkt) != 22 {
			t.Fatalf("punch packet len = %d, want 22", len(pkt))
		}
		if string(pkt[0:4]) != "ACP1" {
			t.Fatalf("magic = %q, want ACP1", string(pkt[0:4]))
		}
		if pkt[4] != tc.pktType || pkt[5] != tc.role {
			t.Fatalf("type/role = (0x%02x, 0x%02x), want (0x%02x, 0x%02x)", pkt[4], pkt[5], tc.pktType, tc.role)
		}

		mac := hmac.New(sha256.New, gotKey[:])
		mac.Write([]byte("punch:"))
		mac.Write([]byte{tc.role})
		mac.Write([]byte(":" + sessionID))
		wantTag := mac.Sum(nil)[:16]
		if !bytes.Equal(pkt[6:22], wantTag) {
			t.Fatalf("punch HMAC tag mismatch:\ngot  %x\nwant %x", pkt[6:22], wantTag)
		}

		pType, role, ok := VerifyPunchPacket(gotKey[:], sessionID, pkt)
		if !ok || pType != tc.pktType || role != tc.role {
			t.Fatalf("VerifyPunchPacket failed: ok=%v type=0x%02x role=0x%02x", ok, pType, role)
		}

		// Tampering role byte must fail MAC verification.
		tampered := append([]byte(nil), pkt...)
		if tc.role == RoleInitiator {
			tampered[5] = RoleResponder
		} else {
			tampered[5] = RoleInitiator
		}
		if _, _, ok := VerifyPunchPacket(gotKey[:], sessionID, tampered); ok {
			t.Fatalf("expected VerifyPunchPacket to reject role tamper")
		}

		// Tampering last MAC byte must fail.
		tamperedMAC := append([]byte(nil), pkt...)
		tamperedMAC[21] ^= 0x01
		if _, _, ok := VerifyPunchPacket(gotKey[:], sessionID, tamperedMAC); ok {
			t.Fatalf("expected VerifyPunchPacket to reject MAC tamper")
		}

		// Wrong sessionID must fail.
		if _, _, ok := VerifyPunchPacket(gotKey[:], "p2p_wrong", pkt); ok {
			t.Fatalf("expected VerifyPunchPacket to reject wrong sessionID")
		}
	}
}

func TestWireSealOpenAndAADTampers(t *testing.T) {
	key := DeriveSessionKey("secret-token", "p2p_aabbccddeeff0011")
	aead, err := NewSessionAEAD(key)
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte("hello encrypted P2P-UDP v1 payload!")
	raw := SealFrame(aead, FrameData, RoleInitiator, 3, 42, 99, payload)
	if len(raw) != FrameHeaderSize+len(payload)+GCMTagSize {
		t.Fatalf("sealed length = %d, want %d", len(raw), FrameHeaderSize+len(payload)+GCMTagSize)
	}

	// Verify exact 16-byte header layout.
	if string(raw[0:4]) != "ACP1" {
		t.Fatalf("magic = %q", string(raw[0:4]))
	}
	if raw[4] != FrameData || raw[5] != RoleInitiator {
		t.Fatalf("type/role mismatch: 0x%02x / 0x%02x", raw[4], raw[5])
	}
	if got := binary.BigEndian.Uint16(raw[6:8]); got != 3 {
		t.Fatalf("fileIdx = %d, want 3", got)
	}
	if got := binary.BigEndian.Uint32(raw[8:12]); got != 42 {
		t.Fatalf("seq = %d, want 42", got)
	}
	if got := binary.BigEndian.Uint32(raw[12:16]); got != 99 {
		t.Fatalf("nonceCounter = %d, want 99", got)
	}

	// Independently verify exact AES-256-GCM nonce and AAD against stdlib directly.
	block, _ := aes.NewCipher(key[:])
	stdGCM, _ := cipher.NewGCM(block)
	var wantNonce [12]byte
	wantNonce[0] = RoleInitiator
	binary.BigEndian.PutUint32(wantNonce[4:8], 42)
	binary.BigEndian.PutUint32(wantNonce[8:12], 99)
	plainDirect, err := stdGCM.Open(nil, wantNonce[:], raw[16:], raw[:16])
	if err != nil || !bytes.Equal(plainDirect, payload) {
		t.Fatalf("independent AES-256-GCM verify failed: err=%v plain=%q", err, string(plainDirect))
	}

	// OpenFrame happy path.
	f, err := OpenFrame(aead, raw)
	if err != nil {
		t.Fatalf("OpenFrame failed: %v", err)
	}
	if f.Type != FrameData || f.Role != RoleInitiator || f.FileIdx != 3 || f.Seq != 42 || f.NonceCounter != 99 || !bytes.Equal(f.Payload, payload) {
		t.Fatalf("decoded frame mismatch: %+v", f)
	}

	// Flipping EVERY single byte in the 16-byte AAD header, ciphertext, or tag must be rejected!
	for i := 0; i < len(raw); i++ {
		bad := append([]byte(nil), raw...)
		bad[i] ^= 0x01
		if _, err := OpenFrame(aead, bad); err == nil {
			t.Fatalf("expected OpenFrame to reject tampered byte at offset %d", i)
		}
	}

	// Empty payload control frame (e.g. FILE_START_ACK) must be exactly 32 bytes.
	empty := SealFrame(aead, FrameFileStartAck, RoleResponder, 1, 0, 1, nil)
	if len(empty) != MinFrameSize {
		t.Fatalf("empty frame len = %d, want %d", len(empty), MinFrameSize)
	}
	fEmpty, err := OpenFrame(aead, empty)
	if err != nil || fEmpty.Type != FrameFileStartAck || len(fEmpty.Payload) != 0 {
		t.Fatalf("empty frame decode mismatch: %+v err=%v", fEmpty, err)
	}
}

func TestWireSACKAndFileEndEncoding(t *testing.T) {
	// Test 256-bit SACK boundary bits: 0, 7, 8, 63, 127, 255.
	bits := []int{0, 7, 8, 63, 127, 255}
	var bitmap [32]byte
	for _, b := range bits {
		bitmap[b/8] |= 1 << (uint(b) % 8)
	}

	encoded := EncodeSACK(1000, bitmap, 250)
	if len(encoded) != 40 {
		t.Fatalf("EncodeSACK len = %d, want 40", len(encoded))
	}
	// Check exact wire offsets per P2P_PROTOCOL.md section 3.3.
	if got := binary.BigEndian.Uint32(encoded[0:4]); got != 1000 {
		t.Fatalf("ackBase wire = %d, want 1000", got)
	}
	if encoded[4+0] != (1<<0)|(1<<7) {
		t.Fatalf("bitmap[0] = 0x%02x, want 0x81", encoded[4])
	}
	if encoded[4+1] != (1 << 0) {
		t.Fatalf("bitmap[1] = 0x%02x, want 0x01", encoded[5])
	}
	if encoded[4+7] != (1 << 7) {
		t.Fatalf("bitmap[7] (bit 63) = 0x%02x, want 0x80", encoded[4+7])
	}
	if encoded[4+15] != (1 << 7) {
		t.Fatalf("bitmap[15] (bit 127) = 0x%02x, want 0x80", encoded[4+15])
	}
	if encoded[4+31] != (1 << 7) {
		t.Fatalf("bitmap[31] (bit 255) = 0x%02x, want 0x80", encoded[4+31])
	}
	if got := binary.BigEndian.Uint32(encoded[36:40]); got != 250 {
		t.Fatalf("rwnd wire = %d, want 250", got)
	}

	ackBase, decodedBM, rwnd, err := DecodeSACK(encoded)
	if err != nil {
		t.Fatalf("DecodeSACK failed: %v", err)
	}
	if ackBase != 1000 || decodedBM != bitmap || rwnd != 250 {
		t.Fatalf("DecodeSACK mismatch: base=%d rwnd=%d bm=%x", ackBase, rwnd, decodedBM)
	}
	for _, b := range bits {
		if decodedBM[b/8]&(1<<(uint(b)%8)) == 0 {
			t.Fatalf("expected bit %d to be set", b)
		}
	}

	// FileEnd 40-byte encoding.
	sum := sha256.Sum256([]byte("payload"))
	endWire := EncodeFileEnd(9876543210, sum)
	if len(endWire) != 40 {
		t.Fatalf("EncodeFileEnd len = %d, want 40", len(endWire))
	}
	gotSize, gotSum, err := DecodeFileEnd(endWire)
	if err != nil {
		t.Fatalf("DecodeFileEnd failed: %v", err)
	}
	if gotSize != 9876543210 || gotSum != sum {
		t.Fatalf("DecodeFileEnd mismatch: size=%d sum=%x", gotSize, gotSum)
	}
}

func TestSTUNDiscoverCandidatesOnBoundSocket(t *testing.T) {
	// Spin up a local mock RFC 5389 STUN server returning XOR-MAPPED-ADDRESS.
	stunConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer stunConn.Close()

	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := stunConn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < 20 || binary.BigEndian.Uint16(buf[0:2]) != 0x0001 || binary.BigEndian.Uint32(buf[4:8]) != stunMagicCookie {
				continue
			}
			// Build 32-byte STUN Binding Success Response with XOR-MAPPED-ADDRESS (203.0.113.10:<from.Port>).
			resp := make([]byte, 32)
			binary.BigEndian.PutUint16(resp[0:2], 0x0101)
			binary.BigEndian.PutUint16(resp[2:4], 12)
			binary.BigEndian.PutUint32(resp[4:8], stunMagicCookie)
			copy(resp[8:20], buf[8:20])
			binary.BigEndian.PutUint16(resp[20:22], stunAttrXORMappedAddr)
			binary.BigEndian.PutUint16(resp[22:24], 8)
			resp[24] = 0x00
			resp[25] = 0x01 // IPv4
			binary.BigEndian.PutUint16(resp[26:28], uint16(from.Port)^uint16(stunMagicCookie>>16))
			resp[28] = 203 ^ 0x21
			resp[29] = 0 ^ 0x12
			resp[30] = 113 ^ 0xA4
			resp[31] = 10 ^ 0x42
			_, _ = stunConn.WriteToUDP(resp, from)
		}
	}()

	clientConn, err := bindTunedUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	localPort := clientConn.LocalAddr().(*net.UDPAddr).Port

	cands := DiscoverCandidates(context.Background(), clientConn, []string{stunConn.LocalAddr().String()}, 600*time.Millisecond, true)
	wantPublic := fmt.Sprintf("203.0.113.10:%d", localPort)
	if len(cands) == 0 || cands[0] != wantPublic {
		t.Fatalf("expected first candidate %q (matching bound port %d), got %v", wantPublic, localPort, cands)
	}
}

// lossyReorderProxy relays UDP packets between two endpoints while injecting random packet loss
// and packet reordering to stress-test AirClip P2P-UDP v1 SACK + fast-retransmit + RTO recovery.
type lossyReorderProxy struct {
	aConn    *net.UDPConn
	bConn    *net.UDPConn
	dropRate float64
	stopCh   chan struct{}
	dropped  atomic.Int64
	reord    atomic.Int64
	relayed  atomic.Int64
}

func startLossyReorderProxy(t *testing.T, dropRate float64) *lossyReorderProxy {
	t.Helper()
	aConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	bConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_ = aConn.Close()
		t.Fatal(err)
	}
	_ = aConn.SetReadBuffer(4 * 1024 * 1024)
	_ = aConn.SetWriteBuffer(4 * 1024 * 1024)
	_ = bConn.SetReadBuffer(4 * 1024 * 1024)
	_ = bConn.SetWriteBuffer(4 * 1024 * 1024)

	p := &lossyReorderProxy{
		aConn:    aConn,
		bConn:    bConn,
		dropRate: dropRate,
		stopCh:   make(chan struct{}),
	}

	var addrMu sync.RWMutex
	var peerA, peerB *net.UDPAddr

	forward := func(inConn, outConn *net.UDPConn, isFromA bool, seed int64) {
		rng := rand.New(rand.NewSource(seed))
		buf := make([]byte, 2048)
		var held []byte
		for {
			n, from, err := inConn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			addrMu.Lock()
			if isFromA {
				peerA = from
			} else {
				peerB = from
			}
			var dst *net.UDPAddr
			if isFromA {
				dst = peerB
			} else {
				dst = peerA
			}
			addrMu.Unlock()

			if dst == nil {
				continue
			}

			// Drop ~dropRate of packets randomly.
			if rng.Float64() < p.dropRate {
				p.dropped.Add(1)
				continue
			}

			pkt := make([]byte, n)
			copy(pkt, buf[:n])

			// Reorder ~10% of packets by swapping with the next packet.
			if held != nil {
				_, _ = outConn.WriteToUDP(pkt, dst)
				_, _ = outConn.WriteToUDP(held, dst)
				p.relayed.Add(2)
				p.reord.Add(1)
				held = nil
				continue
			}
			if rng.Float64() < 0.10 {
				held = pkt
				continue
			}
			_, _ = outConn.WriteToUDP(pkt, dst)
			p.relayed.Add(1)
		}
	}

	go forward(aConn, bConn, true, 12345)
	go forward(bConn, aConn, false, 67890)
	return p
}

func (p *lossyReorderProxy) Close() {
	close(p.stopCh)
	_ = p.aConn.Close()
	_ = p.bConn.Close()
}

type noopClipboard struct {
	mu    sync.Mutex
	files [][]string
	texts []string
}

func (n *noopClipboard) WriteText(text string) error {
	n.mu.Lock()
	n.texts = append(n.texts, text)
	n.mu.Unlock()
	return nil
}

func (n *noopClipboard) WriteImageDIB(imgBytes []byte) error { return nil }

func (n *noopClipboard) WriteFiles(paths []string) error {
	n.mu.Lock()
	n.files = append(n.files, append([]string(nil), paths...))
	n.mu.Unlock()
	return nil
}

func TestLoopbackMultiFileBatchWith5PercentLossAndReordering(t *testing.T) {
	const token = "p2p-e2e-lossy-token-0123456789abcdef"

	// Prepare 2 MiB binary file + UTF-8 text item.
	binarySize := 2 * 1024 * 1024
	binaryPayload := make([]byte, binarySize)
	rng := rand.New(rand.NewSource(20261214))
	for i := range binaryPayload {
		binaryPayload[i] = byte(rng.Intn(256))
	}
	wantBinSHA := sha256.Sum256(binaryPayload)
	textPayload := "你好 AirClip P2P 国内直连！🚀 丢包重排测试 1234567890"

	// Real receiver CacheManager + Aggregator (exercises CachedFileIngestor zero-copy streaming).
	cacheDir := filepath.Join(t.TempDir(), "cache")
	cacheMgr, err := receiver.NewCacheManager(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	clip := &noopClipboard{}
	cfg := config.DefaultConfig()
	cfg.BatchMode = config.BatchModeAtomic

	deliveredCh := make(chan receiver.DeliveryEvent, 4)
	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		Cache:     cacheMgr,
		Clipboard: clip,
		GetConfig: func() config.Config { return cfg },
		OnDelivered: func(ev receiver.DeliveryEvent) {
			deliveredCh <- ev
		},
	})
	defer agg.Close()

	// Start 5% random packet loss + 10% reordering UDP proxy.
	proxy := startLossyReorderProxy(t, 0.05)
	defer proxy.Close()

	// Mock signaling HTTP server that rewrites candidates to go through the lossy proxy:
	// - Responder punches proxy.bConn (which relays to initiator via aConn)
	// - Initiator punches proxy.aConn (which relays to responder via bConn)
	responderErrCh := make(chan error, 1)
	sigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/p2p/offer" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req protocol.P2POfferRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		answerCh := make(chan []string, 1)
		go func() {
			err := HandleOffer(context.Background(), OfferOptions{
				SessionID:        req.SessionID,
				Token:            token,
				FromDeviceID:     req.FromDeviceID,
				RemoteCandidates: []string{proxy.bConn.LocalAddr().String()},
				SendAnswer: func(sid string, candidates []string) error {
					answerCh <- candidates
					return nil
				},
				Ingestor:        agg,
				STUNServers:     []string{},
				IncludeLoopback: true,
				PunchTimeout:    2 * time.Second,
			})
			responderErrCh <- err
		}()

		select {
		case <-answerCh:
			_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{
				OK:         true,
				SessionID:  req.SessionID,
				Candidates: []string{proxy.aConn.LocalAddr().String()},
			})
		case <-time.After(2 * time.Second):
			http.Error(w, "answer timeout", http.StatusGatewayTimeout)
		}
	}))
	defer sigSrv.Close()

	batchID := "b_p2p_lossy_test"
	items := []SendItem{
		{
			BatchID:    batchID,
			BatchIndex: 0,
			BatchTotal: 2,
			Kind:       protocol.KindFile,
			Filename:   "sample_2mb.bin",
			MimeType:   "application/octet-stream",
			Size:       int64(len(binaryPayload)),
			SyncSource: protocol.SyncSourceShare,
			OpenBody: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(binaryPayload)), nil
			},
		},
		{
			BatchID:    batchID,
			BatchIndex: 1,
			BatchTotal: 2,
			Kind:       protocol.KindText,
			Filename:   "note.txt",
			MimeType:   "text/plain; charset=utf-8",
			Size:       int64(len(textPayload)),
			SyncSource: protocol.SyncSourceShare,
			OpenBody: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(textPayload)), nil
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	res, err := SendBatch(ctx, SendBatchOptions{
		ServerURL:       sigSrv.URL,
		Token:           token,
		FromDeviceID:    "and-test-sender",
		FromDeviceName:  "Xiaomi 14",
		ToDeviceID:      "win-test-recv",
		Items:           items,
		STUNServers:     []string{},
		IncludeLoopback: true,
		PunchTimeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatalf("SendBatch over 5%% lossy proxy failed: %v", err)
	}
	if res.Mode != protocol.ModeP2P || res.Count != 2 || res.Bytes != int64(len(binaryPayload)+len(textPayload)) {
		t.Fatalf("unexpected BatchResult: %+v", res)
	}

	// Wait for responder goroutine to exit cleanly on SESSION_CLOSE.
	select {
	case rerr := <-responderErrCh:
		if rerr != nil {
			t.Fatalf("responder returned error: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for responder to exit")
	}

	// Verify Aggregator delivered the atomic 2-item batch with mode="p2p" and exact SHA-256!
	select {
	case ev := <-deliveredCh:
		if ev.Mode != protocol.ModeP2P {
			t.Fatalf("expected DeliveryEvent.Mode=%q, got %q", protocol.ModeP2P, ev.Mode)
		}
		if ev.Count != 2 || len(ev.Paths) != 2 {
			t.Fatalf("expected 2 delivered paths, got count=%d paths=%v", ev.Count, ev.Paths)
		}
		_, body := receiver.FormatNotification(ev)
		if !strings.Contains(body, "P2P 国内直连") {
			t.Fatalf("expected notification to contain 'P2P 国内直连', got %q", body)
		}

		// Verify 2 MiB binary file SHA-256 byte-for-byte.
		gotBin, err := os.ReadFile(ev.Paths[0])
		if err != nil {
			t.Fatalf("read received binary file: %v", err)
		}
		if sha256.Sum256(gotBin) != wantBinSHA {
			t.Fatalf("received 2 MiB binary SHA-256 mismatch (got len=%d, want %d)", len(gotBin), len(binaryPayload))
		}

		// Verify UTF-8 text file content byte-for-byte.
		gotTxt, err := os.ReadFile(ev.Paths[1])
		if err != nil {
			t.Fatalf("read received text file: %v", err)
		}
		if string(gotTxt) != textPayload {
			t.Fatalf("received text mismatch: got %q, want %q", string(gotTxt), textPayload)
		}

		t.Logf("2MB+text P2P transfer succeeded under lossy proxy: relayed=%d dropped=%d reordered=%d",
			proxy.relayed.Load(), proxy.dropped.Load(), proxy.reord.Load())
		if proxy.dropped.Load() == 0 {
			t.Fatalf("expected lossy proxy to drop packets during 2MB transfer, got 0")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Aggregator delivery event")
	}
}
