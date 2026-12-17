package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
)

type captureIngestor struct {
	mu    sync.Mutex
	items []struct {
		meta protocol.TransferMeta
		body []byte
	}
}

func (c *captureIngestor) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return int64(len(b)), err
	}
	c.mu.Lock()
	c.items = append(c.items, struct {
		meta protocol.TransferMeta
		body []byte
	}{meta: meta, body: b})
	c.mu.Unlock()
	return int64(len(b)), nil
}

func TestResolveTargetSelectionOrder(t *testing.T) {
	devices := []protocol.DeviceInfo{
		{DeviceID: "win-self", Name: "My-PC", Platform: "windows", Online: true, LastSeen: 999},
		{DeviceID: "and-old", Name: "Pixel", Platform: "android", Online: false, LastSeen: 100},
		{DeviceID: "and-online", Name: "Xiaomi 14", Platform: "android", Online: true, LastSeen: 200},
	}

	// Default target overrides online preference.
	got, ok := ResolveTarget(devices, "win-self", "and-old")
	if !ok || got.DeviceID != "and-old" {
		t.Fatalf("expected default target and-old, got %+v ok=%v", got, ok)
	}

	// Without default target, picks online remote peer (never self).
	got, ok = ResolveTarget(devices, "win-self", "")
	if !ok || got.DeviceID != "and-online" {
		t.Fatalf("expected online peer and-online, got %+v ok=%v", got, ok)
	}

	// Only self -> no target.
	if _, ok := ResolveTarget(devices[:1], "win-self", ""); ok {
		t.Fatal("expected no target when only self exists")
	}
}

func TestProbeLANReturnsFirstValidReply(t *testing.T) {
	started := make(chan struct{})
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer slow.Close()
	fast := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Both requests must be in flight before the valid response is sent.
		select {
		case <-started:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: "phone"})
	}))
	defer fast.Close()

	s := New(func() config.Config { return config.Config{Token: "test"} })
	s.lanProbeTimeout = 3 * time.Second
	want := fast.Listener.Addr().String()
	target := protocol.DeviceInfo{
		DeviceID:  "phone",
		LANAddrs:  []string{slow.Listener.Addr().String(), want},
		LANCertFP: lan.CertFingerprintDER(fast.Certificate().Raw),
	}
	if got := s.probeLAN(context.Background(), target); got != want {
		t.Fatalf("probeLAN returned %q, want %q", got, want)
	}
}

func TestSenderLANFirstAndSyncSourceHeader(t *testing.T) {
	const token = "sender-test-token-0123456789abcdef"

	// Start a real embedded LAN HTTPS receiver (symmetric peer).
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peerCfg := config.DefaultConfig()
	peerCfg.DeviceID = "and-peer-1"
	peerCfg.DeviceName = "Xiaomi 14"
	peerCfg.Token = token

	ing := &captureIngestor{}
	lanSrv, err := lan.StartServer(0, cert, func() config.Config { return peerCfg }, ing)
	if err != nil {
		t.Fatal(err)
	}
	defer lanSrv.Close(context.Background())

	var relayHits atomic.Int32
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayHits.Add(1)
		_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Mode: protocol.ModeStream, Bytes: r.ContentLength})
	}))
	defer relaySrv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "Work PC"
	myCfg.ServerURL = relaySrv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	target := protocol.DeviceInfo{
		DeviceID:  peerCfg.DeviceID,
		Name:      peerCfg.DeviceName,
		Platform:  "android",
		Online:    true,
		LANAddrs:  []string{fmt.Sprintf("127.0.0.1:%d", lanSrv.Port())},
		LANCertFP: cert.Fingerprint,
	}

	res, err := s.SendText(context.Background(), target, "hello over LAN!", protocol.SyncSourceClipboard)
	if err != nil {
		t.Fatalf("SendText over LAN failed: %v", err)
	}
	if res.Mode != protocol.ModeLAN {
		t.Fatalf("expected Mode=%q, got %q", protocol.ModeLAN, res.Mode)
	}
	if relayHits.Load() != 0 {
		t.Fatalf("expected 0 relay hits when LAN succeeded, got %d", relayHits.Load())
	}
	if len(ing.items) != 1 {
		t.Fatalf("expected 1 LAN ingested item, got %d", len(ing.items))
	}
	if got := ing.items[0].meta.SyncSource; got != protocol.SyncSourceClipboard {
		t.Fatalf("X-AirClip-Sync-Source mismatch: got %q, want %q", got, protocol.SyncSourceClipboard)
	}
	if string(ing.items[0].body) != "hello over LAN!" {
		t.Fatalf("body mismatch: got %q", string(ing.items[0].body))
	}
}

func TestSenderRelayFallbackOnFingerprintMismatchAnd409(t *testing.T) {
	const token = "sender-fallback-token-0123456789abcdef"

	// Start a LAN server whose real fingerprint will NOT match target.LANCertFP.
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peerCfg := config.DefaultConfig()
	peerCfg.DeviceID = "and-peer-2"
	peerCfg.Token = token
	lanSrv, err := lan.StartServer(0, cert, func() config.Config { return peerCfg }, &captureIngestor{})
	if err != nil {
		t.Fatal(err)
	}
	defer lanSrv.Close(context.Background())

	var gotSource string
	var gotToID string
	var gotBody string
	return409 := false

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/devices" {
			_ = json.NewEncoder(w).Encode(protocol.DevicesResponse{
				OK: true,
				Devices: []protocol.DeviceInfo{
					{DeviceID: "and-peer-2", Name: "Phone", Platform: "android", Online: false},
				},
			})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if return409 {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{
				OK:    false,
				Code:  "TARGET_OFFLINE_TOO_LARGE",
				Error: "目标设备离线，超过 50MB 的文件不暂存服务器",
			})
			return
		}
		gotSource = r.Header.Get(protocol.HeaderSyncSource)
		gotToID = r.Header.Get(protocol.HeaderToID)
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{
			OK:         true,
			TransferID: "tr_off_99",
			Mode:       protocol.ModeOffline,
			Bytes:      int64(len(b)),
		})
	}))
	defer relaySrv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "Desktop"
	myCfg.ServerURL = relaySrv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	s.lanProbeTimeout = 200 * time.Millisecond

	// FetchDevices test
	devs, err := s.FetchDevices(context.Background())
	if err != nil || len(devs) != 1 || devs[0].DeviceID != "and-peer-2" {
		t.Fatalf("FetchDevices got %+v err=%v", devs, err)
	}

	// Wrong 64-char hex fingerprint -> LAN TLS pinning rejects -> falls back to relay!
	wrongFP := strings.Repeat("0", 64)
	target := protocol.DeviceInfo{
		DeviceID:  "and-peer-2",
		Name:      "Phone",
		Platform:  "android",
		LANAddrs:  []string{fmt.Sprintf("127.0.0.1:%d", lanSrv.Port())},
		LANCertFP: wrongFP,
	}

	res, err := s.SendText(context.Background(), target, "relay fallback text", protocol.SyncSourceClipboard)
	if err != nil {
		t.Fatalf("expected relay fallback success, got error: %v", err)
	}
	if res.Mode != protocol.ModeOffline || res.TransferID != "tr_off_99" {
		t.Fatalf("unexpected relay push result: %+v", res)
	}
	if gotSource != protocol.SyncSourceClipboard || gotToID != "and-peer-2" || gotBody != "relay fallback text" {
		t.Fatalf("unexpected relay headers/body: source=%q to=%q body=%q", gotSource, gotToID, gotBody)
	}

	// 409 TARGET_OFFLINE_TOO_LARGE handling
	return409 = true
	_, err = s.SendImageBytes(context.Background(), target, "big.png", []byte("fake-png"), protocol.SyncSourceShare)
	if err == nil {
		t.Fatal("expected 409 error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || apiErr.Code != "TARGET_OFFLINE_TOO_LARGE" {
		t.Fatalf("expected 409 APIError TARGET_OFFLINE_TOO_LARGE, got %T %v", err, err)
	}
	if friendly := FriendlyError(err); !strings.Contains(friendly, "50MB") {
		t.Fatalf("unexpected FriendlyError: %q", friendly)
	}
}

func TestSenderSendFilesBatchStreamingAndDirExpansion(t *testing.T) {
	const token = "sender-files-token-0123456789abcdef"

	dir := t.TempDir()
	f1 := filepath.Join(dir, "photo.png")
	f2 := filepath.Join(dir, "clip.mp4")
	subDir := filepath.Join(dir, "folder")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f3 := filepath.Join(subDir, "notes.pdf")
	if err := os.WriteFile(f1, []byte("png-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("mp4-data-123"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f3, []byte("pdf-data-4567"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var metas []protocol.TransferMeta
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeStream)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		metas = append(metas, meta)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{
			OK:         true,
			TransferID: fmt.Sprintf("tr_%d", meta.BatchIndex),
			Mode:       protocol.ModeStream,
			Bytes:      int64(len(b)),
		})
	}))
	defer relaySrv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "PC"
	myCfg.ServerURL = relaySrv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	target := protocol.DeviceInfo{DeviceID: "and-1", Name: "Xiaomi 14", Platform: "android"}

	res, err := s.SendFiles(context.Background(), target, []string{f1, f2, subDir}, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("SendFiles failed: %v", err)
	}
	if res.Count != 3 {
		t.Fatalf("expected 3 sent files, got %d", res.Count)
	}
	if len(metas) != 3 {
		t.Fatalf("expected 3 received requests, got %d", len(metas))
	}
	batchID := metas[0].BatchID
	sort.Slice(metas, func(i, j int) bool {
		return metas[i].BatchIndex < metas[j].BatchIndex
	})
	wantKinds := []string{protocol.KindImage, protocol.KindVideo, protocol.KindFile}
	for i, m := range metas {
		if m.BatchID != batchID || m.BatchIndex != i || m.BatchTotal != 3 {
			t.Fatalf("item %d batch metadata mismatch: %+v", i, m)
		}
		if m.Kind != wantKinds[i] {
			t.Fatalf("item %d kind = %q, want %q", i, m.Kind, wantKinds[i])
		}
		if m.SyncSource != protocol.SyncSourceShare {
			t.Fatalf("item %d sync_source = %q, want share", i, m.SyncSource)
		}
	}
}

func TestSenderThreeTierRoutingP2PAndFallback(t *testing.T) {
	const token = "sender-3tier-token-0123456789abcdef"

	var p2pShouldFail atomic.Bool
	var relayHits atomic.Int32
	ing := &captureIngestor{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/p2p/offer":
			if p2pShouldFail.Load() {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{
					OK:    false,
					Code:  "TARGET_OFFLINE",
					Error: "target device offline",
				})
				return
			}
			var req protocol.P2POfferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			ansCh := make(chan []string, 1)
			go func() {
				_ = p2p.HandleOffer(context.Background(), p2p.OfferOptions{
					SessionID:        req.SessionID,
					Token:            token,
					FromDeviceID:     req.FromDeviceID,
					RemoteCandidates: req.Candidates,
					SendAnswer: func(sid string, cands []string) error {
						ansCh <- cands
						return nil
					},
					Ingestor:        ing,
					STUNServers:     []string{},
					IncludeLoopback: true,
					PunchTimeout:    2 * time.Second,
				})
			}()
			select {
			case cands := <-ansCh:
				_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{
					OK:         true,
					SessionID:  req.SessionID,
					Candidates: cands,
				})
			case <-time.After(2 * time.Second):
				http.Error(w, "timeout", http.StatusGatewayTimeout)
			}

		case "/api/v1/relay/push":
			relayHits.Add(1)
			b, _ := io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{
				OK:         true,
				TransferID: "tr_tier3_1",
				Mode:       protocol.ModeStream,
				Bytes:      int64(len(b)),
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "PC"
	myCfg.ServerURL = srv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	s.lanProbeTimeout = 100 * time.Millisecond
	s.p2pSTUNServers = []string{}
	s.p2pIncludeLoopback = true
	s.p2pPunchTimeout = 2 * time.Second

	// Target is online, LAN unavailable -> Tier 2 P2P succeeds!
	target := protocol.DeviceInfo{
		DeviceID: "and-online-1",
		Name:     "Xiaomi 14",
		Platform: "android",
		Online:   true,
	}

	res, err := s.SendText(context.Background(), target, "hello via Tier 2 P2P!", protocol.SyncSourceClipboard)
	if err != nil {
		t.Fatalf("Tier 2 P2P SendText failed: %v", err)
	}
	if res.Mode != protocol.ModeP2P {
		t.Fatalf("expected Mode=%q, got %q", protocol.ModeP2P, res.Mode)
	}
	if RouteLabel(res.Mode) != "P2P 国内直连" {
		t.Fatalf("RouteLabel(p2p) = %q, want 'P2P 国内直连'", RouteLabel(res.Mode))
	}
	if relayHits.Load() != 0 {
		t.Fatalf("expected 0 Tier 3 hits when P2P succeeded, got %d", relayHits.Load())
	}
	ing.mu.Lock()
	if len(ing.items) != 1 || string(ing.items[0].body) != "hello via Tier 2 P2P!" || ing.items[0].meta.Mode != protocol.ModeP2P {
		t.Fatalf("unexpected P2P ingested item: %+v", ing.items)
	}
	ing.mu.Unlock()

	// Now make P2P offer fail (409) -> must seamlessly fall back to Tier 3 relay!
	p2pShouldFail.Store(true)
	res2, err := s.SendText(context.Background(), target, "fallback to Tier 3", protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("Tier 3 fallback failed: %v", err)
	}
	if res2.Mode != protocol.ModeStream || relayHits.Load() != 1 {
		t.Fatalf("expected Tier 3 stream mode & 1 relay hit, got mode=%q hits=%d", res2.Mode, relayHits.Load())
	}
	if RouteLabel(res2.Mode) != "公网加速中转" {
		t.Fatalf("RouteLabel(stream) = %q, want '公网加速中转'", RouteLabel(res2.Mode))
	}
}

func TestSenderMultipartSixParallelWorkers(t *testing.T) {
	const token = "sender-multipart-token-0123456789abcdef"

	// Create a 3.5 MiB binary file (> 512 KiB -> 7 chunks of 512 KiB).
	fileSize := 3*1024*1024 + 512*1024
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantSHA := sha256.Sum256(payload)

	filePath := filepath.Join(t.TempDir(), "movie_clip.mp4")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		chunks         = make(map[int][]byte)
		initChunkSize  int
		initChunkCount int
		completed      bool
		inFlight       atomic.Int32
		maxInFlight    atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/relay/multipart/init":
			cs, _ := strconv.Atoi(r.Header.Get(protocol.HeaderChunkSize))
			cc, _ := strconv.Atoi(r.Header.Get(protocol.HeaderChunkCount))
			mu.Lock()
			initChunkSize = cs
			initChunkCount = cc
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.MultipartInitResponse{
				OK:         true,
				TransferID: "tr_mp_1",
				Mode:       protocol.ModeStream,
				ChunkSize:  cs,
				ChunkCount: cc,
			})

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/relay/multipart/tr_mp_1/"):
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			// Brief delay so all 6 parallel workers overlap observably.
			time.Sleep(40 * time.Millisecond)
			data, err := io.ReadAll(r.Body)
			inFlight.Add(-1)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			idxStr := strings.TrimPrefix(r.URL.Path, "/api/v1/relay/multipart/tr_mp_1/")
			idx, err := strconv.Atoi(idxStr)
			if err != nil {
				http.Error(w, "bad idx", http.StatusBadRequest)
				return
			}
			mu.Lock()
			chunks[idx] = data
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.MultipartChunkResponse{
				OK:         true,
				ChunkIndex: idx,
				Bytes:      int64(len(data)),
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/relay/multipart/tr_mp_1/complete":
			mu.Lock()
			completed = true
			gotCount := len(chunks)
			var total int64
			for _, b := range chunks {
				total += int64(len(b))
			}
			mu.Unlock()
			if gotCount != initChunkCount {
				http.Error(w, "missing chunks", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{
				OK:         true,
				TransferID: "tr_mp_1",
				Mode:       protocol.ModeStream,
				Bytes:      total,
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "PC"
	myCfg.ServerURL = srv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	s.disableP2P = true // exercise Tier 3 directly
	target := protocol.DeviceInfo{DeviceID: "and-1", Name: "Phone", Platform: "android", Online: true}

	res, err := s.SendFiles(context.Background(), target, []string{filePath}, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("SendFiles multipart failed: %v", err)
	}
	if res.Mode != protocol.ModeStream || res.TransferID != "tr_mp_1" || res.Bytes != int64(fileSize) {
		t.Fatalf("unexpected multipart PushResult: %+v", res)
	}
	if initChunkSize != MultipartChunkSize || initChunkCount != 7 || !completed {
		t.Fatalf("unexpected multipart init/complete: size=%d count=%d completed=%v", initChunkSize, initChunkCount, completed)
	}
	if peak := maxInFlight.Load(); peak < 4 {
		t.Fatalf("expected 6-parallel workers to achieve >=4 concurrent PUTs, got peak=%d", peak)
	}

	// Reassemble chunks in order and check exact SHA-256.
	var reassembled bytes.Buffer
	for i := 0; i < initChunkCount; i++ {
		reassembled.Write(chunks[i])
	}
	if sha256.Sum256(reassembled.Bytes()) != wantSHA {
		t.Fatalf("reassembled multipart SHA-256 mismatch (len=%d want=%d)", reassembled.Len(), len(payload))
	}
}

func TestSenderMultiFileConcurrentBatch(t *testing.T) {
	const token = "sender-batch4-token-0123456789abcdef"

	dir := t.TempDir()
	var paths []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, fmt.Sprintf("f_%d.txt", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("small-file-%d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		b, _ := io.ReadAll(r.Body)
		inFlight.Add(-1)
		_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{
			OK:    true,
			Mode:  protocol.ModeStream,
			Bytes: int64(len(b)),
		})
	}))
	defer srv.Close()

	myCfg := config.DefaultConfig()
	myCfg.SendLANOnly = false
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "PC"
	myCfg.ServerURL = srv.URL
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	s.disableP2P = true
	target := protocol.DeviceInfo{DeviceID: "and-1", Name: "Phone", Platform: "android"}

	res, err := s.SendFiles(context.Background(), target, paths, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("SendFiles batch failed: %v", err)
	}
	if res.Count != 6 {
		t.Fatalf("expected Count=6, got %d", res.Count)
	}
	peak := maxInFlight.Load()
	if peak < 2 || peak > BatchFileConcurrency {
		t.Fatalf("expected concurrent file uploads in [2..%d], got peak=%d", BatchFileConcurrency, peak)
	}
}

func TestEffectiveMultipartWorkersAdaptiveLadder(t *testing.T) {
	const mb = int64(1024 * 1024)
	cases := []struct {
		name       string
		size       int64
		maxThreads int
		kind       string
		want       int
	}{
		{"small_photo_single", 1 * mb, 12, protocol.KindImage, 1},
		{"boundary_2mb_single", 2 * mb, 12, protocol.KindFile, 1},
		{"text_always_single", 20 * mb, 12, protocol.KindText, 1},
		{"single_thread_override", 50 * mb, 1, protocol.KindVideo, 1},
		{"medium_3mb_cap4", 3 * mb, 12, protocol.KindFile, 4},
		{"medium_3mb_respects_user3", 3 * mb, 3, protocol.KindFile, 3},
		{"large_10mb_cap6", 10 * mb, 12, protocol.KindVideo, 6},
		{"huge_30mb_default6", 30 * mb, 6, protocol.KindVideo, 6},
		{"huge_30mb_max12", 30 * mb, 12, protocol.KindVideo, 12},
		{"huge_30mb_clamped12", 30 * mb, 50, protocol.KindVideo, 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveMultipartWorkers(tc.size, tc.maxThreads, tc.kind); got != tc.want {
				t.Fatalf("EffectiveMultipartWorkers(%d, %d, %q) = %d, want %d", tc.size, tc.maxThreads, tc.kind, got, tc.want)
			}
		})
	}
}

func TestEffectiveLANMultipartWorkers(t *testing.T) {
	const mb = int64(1024 * 1024)
	cases := []struct {
		name string
		size int64
		kind string
		want int
	}{
		{"small_4mb", 4 * mb, protocol.KindImage, 1},
		{"boundary_8mb", 8 * mb, protocol.KindFile, 1},
		{"text_always_single", 50 * mb, protocol.KindText, 1},
		{"medium_10mb_capped_by_3_chunks", 10 * mb, protocol.KindVideo, 3},
		{"medium_20mb_4_workers", 20 * mb, protocol.KindVideo, 4},
		{"large_100mb_6_workers", 100 * mb, protocol.KindVideo, 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveLANMultipartWorkers(tc.size, tc.kind); got != tc.want {
				t.Fatalf("EffectiveLANMultipartWorkers(%d, %q) = %d, want %d", tc.size, tc.kind, got, tc.want)
			}
		})
	}
}

func TestSenderLANMultipartLargeFileAnd404Fallback(t *testing.T) {
	const token = "sender-lan-mp-token-0123456789abcdef"

	// Create a 13 MiB binary file (> 8 MiB -> 4 chunks of 4 MiB).
	fileSize := 13*1024*1024 + 777
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = byte((i*53 + 19) & 0xff)
	}
	wantSHA := sha256.Sum256(payload)
	filePath := filepath.Join(t.TempDir(), "big_lan_video.mp4")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	// Part A: Real LAN server with multipart support -> succeeds over /api/v1/lan/multipart/*
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peerCfg := config.DefaultConfig()
	peerCfg.DeviceID = "and-mp-peer"
	peerCfg.DeviceName = "Xiaomi 14"
	peerCfg.Token = token

	ing := &captureIngestor{}
	lanSrv, err := lan.StartServer(0, cert, func() config.Config { return peerCfg }, ing)
	if err != nil {
		t.Fatal(err)
	}
	defer lanSrv.Close(context.Background())

	myCfg := config.DefaultConfig()
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "Work-PC"
	myCfg.Token = token

	s := New(func() config.Config { return myCfg })
	target := protocol.DeviceInfo{
		DeviceID:  peerCfg.DeviceID,
		Name:      peerCfg.DeviceName,
		Platform:  "android",
		Online:    true,
		LANAddrs:  []string{fmt.Sprintf("127.0.0.1:%d", lanSrv.Port())},
		LANCertFP: cert.Fingerprint,
	}

	res, err := s.SendFiles(context.Background(), target, []string{filePath}, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("LAN multipart SendFiles failed: %v", err)
	}
	if res.Mode != protocol.ModeLAN || !strings.HasPrefix(res.TransferID, "lanmp_") || res.Bytes != int64(fileSize) {
		t.Fatalf("unexpected LAN multipart PushResult: %+v", res)
	}
	ing.mu.Lock()
	if len(ing.items) != 1 || sha256.Sum256(ing.items[0].body) != wantSHA {
		t.Fatalf("LAN multipart delivered payload SHA-256 mismatch (count=%d)", len(ing.items))
	}
	ing.mu.Unlock()

	// Part B: Legacy LAN peer that returns 404 on /api/v1/lan/multipart/init -> seamless fallback to /api/v1/lan/push
	legacyCert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var fallbackPushHits atomic.Int32
	var fallbackBody []byte
	var fallbackMu sync.Mutex

	legacyLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	legacyTLS := tls.NewListener(legacyLn, &tls.Config{
		Certificates: []tls.Certificate{legacyCert.TLSCert},
		MinVersion:   tls.VersionTLS12,
	})
	legacySrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/api/v1/lan/ping":
				_ = json.NewEncoder(w).Encode(protocol.LANPingResponse{
					OK:       true,
					DeviceID: "and-legacy",
					Name:     "Legacy Phone",
					Platform: "android",
				})
			case "/api/v1/lan/push":
				b, _ := io.ReadAll(r.Body)
				fallbackPushHits.Add(1)
				fallbackMu.Lock()
				fallbackBody = b
				fallbackMu.Unlock()
				_ = json.NewEncoder(w).Encode(protocol.LANPushResponse{
					OK:    true,
					Mode:  protocol.ModeLAN,
					Bytes: int64(len(b)),
				})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	go func() { _ = legacySrv.Serve(legacyTLS) }()
	defer legacySrv.Close()

	legacyTarget := protocol.DeviceInfo{
		DeviceID:  "and-legacy",
		Name:      "Legacy Phone",
		Platform:  "android",
		Online:    true,
		LANAddrs:  []string{legacyLn.Addr().String()},
		LANCertFP: legacyCert.Fingerprint,
	}

	res2, err := s.SendFiles(context.Background(), legacyTarget, []string{filePath}, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("LAN 404 fallback SendFiles failed: %v", err)
	}
	if res2.Mode != protocol.ModeLAN || fallbackPushHits.Load() != 1 {
		t.Fatalf("expected 1 fallback /api/v1/lan/push hit, got mode=%q hits=%d", res2.Mode, fallbackPushHits.Load())
	}
	fallbackMu.Lock()
	if sha256.Sum256(fallbackBody) != wantSHA {
		t.Fatalf("fallback payload SHA-256 mismatch (len=%d want=%d)", len(fallbackBody), len(payload))
	}
	fallbackMu.Unlock()
}

func TestSenderLANMultiFileConcurrentBatch(t *testing.T) {
	const token = "sender-lan-batch-token-0123456789abcdef"

	dir := t.TempDir()
	var paths []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, fmt.Sprintf("img_%d.png", i))
		if err := os.WriteFile(p, bytes.Repeat([]byte{byte(i + 1)}, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		Certificates: []tls.Certificate{cert.TLSCert},
		MinVersion:   tls.VersionTLS12,
	})
	srv := &http.Server{
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/lan/ping":
				_ = json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: "and-batch", Name: "Phone", Platform: "android"})
			case "/api/v1/lan/push":
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
				b, _ := io.ReadAll(r.Body)
				inFlight.Add(-1)
				_ = json.NewEncoder(w).Encode(protocol.LANPushResponse{OK: true, Mode: protocol.ModeLAN, Bytes: int64(len(b))})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	go func() { _ = srv.Serve(tlsLn) }()
	defer srv.Close()

	myCfg := config.DefaultConfig()
	myCfg.DeviceID = "win-sender"
	myCfg.DeviceName = "PC"
	myCfg.Token = token
	s := New(func() config.Config { return myCfg })
	target := protocol.DeviceInfo{
		DeviceID:  "and-batch",
		Name:      "Phone",
		Platform:  "android",
		Online:    true,
		LANAddrs:  []string{ln.Addr().String()},
		LANCertFP: cert.Fingerprint,
	}

	res, err := s.SendFiles(context.Background(), target, paths, protocol.SyncSourceShare)
	if err != nil {
		t.Fatalf("LAN multi-file SendFiles failed: %v", err)
	}
	if res.Mode != protocol.ModeLAN || res.Count != 6 {
		t.Fatalf("unexpected result: %+v", res)
	}
	peak := maxInFlight.Load()
	if peak < 2 || peak > LANBatchFileConcurrency {
		t.Fatalf("expected concurrent LAN file uploads in [2..%d], got peak=%d", LANBatchFileConcurrency, peak)
	}
}
