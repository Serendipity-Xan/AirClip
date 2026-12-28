package sender

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	DefaultLANProbeTimeout = 300 * time.Millisecond
	StreamBufferSize       = 64 * 1024       // 64 KiB relay streaming buffer
	LANStreamBufferSize    = 512 * 1024      // 512 KiB LAN streaming/transport buffer
	LANTCPSocketBufferSize = 2 * 1024 * 1024 // 2 MiB TCP SO_SNDBUF / SO_RCVBUF for LAN
	MaxAutoSyncTextBytes   = 64 * 1024
	MaxAutoSyncImageBytes  = 10 * 1024 * 1024

	// Tier 1 LAN parallel multipart tuning: zero extra RTT on <= 8 MiB files, 4~6 independent HTTP/1.1 TCP workers on large files.
	LANMultipartThreshold   = 8 * 1024 * 1024  // files > 8 MiB use parallel LAN multipart
	LANMultipartLargeTier   = 64 * 1024 * 1024 // > 64 MiB scales from 4 to 6 workers
	LANMultipartChunkSize   = 4 * 1024 * 1024  // 4 MiB chunks
	LANMultipartBaseWorkers = 4
	LANMultipartMaxWorkers  = 6
	LANBatchFileConcurrency = 4

	// Tier 3 adaptive parallel relay tuning: avoid multipart init/complete RTT overhead on small/medium files.
	MultipartThreshold    = 2 * 1024 * 1024  // files > 2 MiB use adaptive parallel multipart upload
	MultipartMediumTier   = 5 * 1024 * 1024  // 2..5 MiB -> cap at 4 workers
	MultipartLargeTier    = 15 * 1024 * 1024 // 5..15 MiB -> cap at 6 workers; >15 MiB -> up to configured max
	MultipartChunkSize    = 512 * 1024       // 512 KiB chunks (12 * 512 KiB = 6 MiB < server 8 MiB window)
	MultipartMinWorkers   = config.MinRelayMaxThreads
	MultipartWorkers      = config.DefaultRelayMaxThreads // default 6 parallel TCP workers
	MultipartMaxWorkers   = config.MaxRelayMaxThreads     // configurable up to 12
	BatchMultipartWorkers = 3                             // baseline per-file chunk workers in multi-file batches
	BatchFileConcurrency  = 4                             // up to 4 concurrent files in multi-file batches
	multipartChunkRetries = 2
)

// EffectiveLANMultipartWorkers computes the adaptive concurrency level for a Tier-1 LAN upload:
//   - text, unknown size, or <= 8 MiB -> 1 (single-stream /api/v1/lan/push)
//   - 8..64 MiB                       -> min(4, chunkCount)
//   - > 64 MiB                        -> min(6, chunkCount)
func EffectiveLANMultipartWorkers(fileSize int64, kind string) int {
	if kind == protocol.KindText || fileSize <= LANMultipartThreshold {
		return 1
	}
	workers := LANMultipartBaseWorkers
	if fileSize > LANMultipartLargeTier {
		workers = LANMultipartMaxWorkers
	}
	chunkCount := int((fileSize + int64(LANMultipartChunkSize) - 1) / int64(LANMultipartChunkSize))
	if chunkCount < workers {
		workers = chunkCount
	}
	if workers < 1 {
		return 1
	}
	return workers
}

// NormalizeRelayMaxThreads clamps configured thread count into [1..12], defaulting to 6.
func NormalizeRelayMaxThreads(n int) int {
	if n <= 0 {
		return MultipartWorkers
	}
	if n < MultipartMinWorkers {
		return MultipartMinWorkers
	}
	if n > MultipartMaxWorkers {
		return MultipartMaxWorkers
	}
	return n
}

// EffectiveMultipartWorkers computes the adaptive concurrency level for a single Tier-3 upload:
//   - text, unknown size, <= 2 MiB, or maxThreads <= 1 -> 1 (single-stream push, no multipart RTT overhead)
//   - 2..5 MiB                                         -> min(maxThreads, 4)
//   - 5..15 MiB                                        -> min(maxThreads, 6)
//   - > 15 MiB                                         -> maxThreads (up to 12)
func EffectiveMultipartWorkers(fileSize int64, maxThreads int, kind string) int {
	if kind == protocol.KindText || fileSize <= MultipartThreshold {
		return 1
	}
	configured := NormalizeRelayMaxThreads(maxThreads)
	if configured <= 1 {
		return 1
	}
	tierCap := configured
	switch {
	case fileSize <= MultipartMediumTier:
		tierCap = 4
	case fileSize <= MultipartLargeTier:
		tierCap = 6
	}
	if tierCap < configured {
		configured = tierCap
	}
	chunkCount := int((fileSize + int64(MultipartChunkSize) - 1) / int64(MultipartChunkSize))
	if chunkCount < configured {
		configured = chunkCount
	}
	if configured < 1 {
		return 1
	}
	return configured
}

// PushResult summarizes a completed single or batch outbound transfer.
type PushResult struct {
	peerConfirmed bool   // Per-item LAN commit, explicit V1 delivery or V2 final ACK.
	Mode          string // "lan" | "p2p" | "stream" | "offline"
	TransferID    string
	BatchID       string
	Bytes         int64
	Count         int
	TargetName    string
}

// APIError represents a structured HTTP error returned by the server or LAN peer.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		if e.Code != "" {
			return fmt.Sprintf("HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
		}
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d (%s)", e.StatusCode, e.Code)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

// FriendlyError converts sender errors (including HTTP 409 TARGET_OFFLINE_TOO_LARGE) into user-facing Chinese messages.
func FriendlyError(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, ErrDeliveryUnconfirmed):
		return ErrDeliveryUnconfirmed.Error()
	case errors.Is(err, ErrNoAllowedRoute):
		return ErrNoAllowedRoute.Error()
	case errors.Is(err, ErrStorageDenied):
		return ErrStorageDenied.Error()
	case errors.Is(err, ErrStorageUnavailable):
		return ErrStorageUnavailable.Error()
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "TARGET_OFFLINE_TOO_LARGE":
			if apiErr.Message != "" {
				return apiErr.Message
			}
			return "目标设备离线，超过 50MB 的文件不暂存服务器"
		case "TARGET_NOT_FOUND":
			return "目标设备不存在或尚未注册"
		case "OFFLINE_QUOTA_FULL":
			return "服务器离线暂存空间已满，请先让目标设备上线收取"
		case "RECEIVER_TIMEOUT":
			return "目标设备在线但 20 秒内未接收，传输已超时"
		case "UNAUTHORIZED":
			return "共享密钥无效，请检查服务器与密钥配置"
		}
		if apiErr.Message != "" {
			return apiErr.Message
		}
	}
	return err.Error()
}

// RouteLabel returns a Chinese label for a transfer route mode.
func RouteLabel(mode string) string {
	switch mode {
	case protocol.ModeLAN:
		return "局域网直连"
	case protocol.ModeP2P:
		return "P2P 国内直连"
	case protocol.ModeOffline:
		return "离线暂存"
	case protocol.ModeStream:
		return "公网加速中转"
	default:
		return "公网加速中转"
	}
}

// RemoteDevices filters out selfID and sorts remote devices (online first, then most recently seen).
func RemoteDevices(devices []protocol.DeviceInfo, selfID string) []protocol.DeviceInfo {
	out := make([]protocol.DeviceInfo, 0, len(devices))
	for _, d := range devices {
		if d.DeviceID == "" || d.DeviceID == selfID {
			continue
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].LANFound != out[j].LANFound {
			return out[i].LANFound
		}
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		if strings.EqualFold(out[i].Name, out[j].Name) {
			return out[i].DeviceID < out[j].DeviceID
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// ResolveTarget respects pinned IDs. Automatic sends must not guess between offline records.
func ResolveTarget(devices []protocol.DeviceInfo, selfID, defaultTargetID string) (protocol.DeviceInfo, bool) {
	remotes := RemoteDevices(devices, selfID)
	if len(remotes) == 0 {
		return protocol.DeviceInfo{}, false
	}
	if defaultTargetID != "" {
		for _, d := range remotes {
			if d.DeviceID == defaultTargetID {
				return d, true
			}
		}
		return protocol.DeviceInfo{}, false
	}
	if len(remotes) > 1 && !remotes[0].LANFound && !remotes[0].Online {
		return protocol.DeviceInfo{}, false
	}
	return remotes[0], true
}

// Sender implements AirClip's 3-tier outbound transfer engine:
// Tier 1: LAN HTTPS (300ms pinned probe)
// Tier 2: P2P UDP domestic direct tunnel (STUN + UDP hole punch + AES-256-GCM SACK)
// Tier 3: VPS multi-stream parallel relay (4 concurrent files; 6 parallel TCP multipart workers for >512 KiB).
type Sender struct {
	// OnDirectUnavailable may ask the user once after a failed P2P handshake.
	// Return a fresh, explicitly authorized storage sender or nil to decline.
	OnDirectUnavailable func(context.Context) *Sender
	// P2PLogf receives only redacted session diagnostics.
	P2PLogf func(string, ...any)
	// OnTask runs before routing. sourcePath is empty for in-memory clipboard data.
	OnTask             func(task *transfer.Task, kind, sourcePath string)
	getConfig          func() config.Config
	store              *config.Store
	storage            *storageGrant
	direct             *directPeer
	relayClient        *http.Client
	legacyRelay        legacyRelayCache
	p2pOfferClient     *http.Client
	lanProbeTimeout    time.Duration
	lanRecovery        func(config.Config, protocol.DeviceInfo, uploadItem) (lanRecoverySession, error)
	lanRediscovery     func(context.Context) []protocol.DeviceInfo // Windows tracked LAN only.
	disableP2P         bool
	p2pSTUNServers     []string
	p2pIncludeLoopback bool
	p2pPunchTimeout    time.Duration
	p2pOfferTimeout    time.Duration
}

// New creates a new outbound Sender backed by getConfig.
func New(getConfig func() config.Config, stores ...*config.Store) *Sender {
	var store *config.Store
	if len(stores) > 0 {
		store = stores[0]
	}
	// Disable HTTP/2 multiplexing (TLSNextProto empty non-nil map + ForceAttemptHTTP2=false)
	// so Tier 3 parallel workers open genuinely independent TCP sockets across high-RTT WAN links.
	relayTransport := &http.Transport{
		Proxy: nil, // Ignore proxy environment variables.
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		WriteBufferSize:       StreamBufferSize,
		ReadBufferSize:        StreamBufferSize,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       24,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
	}
	offerTransport := &http.Transport{
		Proxy: nil, // Ignore proxy environment variables.
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 4 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Sender{
		getConfig:       getConfig,
		store:           store,
		relayClient:     &http.Client{Transport: relayTransport},
		p2pOfferClient:  &http.Client{Transport: offerTransport},
		lanProbeTimeout: DefaultLANProbeTimeout,
	}
}

// FetchDevices queries GET <server_url>/api/v1/devices using the configured Bearer token.
func (s *Sender) FetchDevices(ctx context.Context) ([]protocol.DeviceInfo, error) {
	cfg := s.getConfig()
	if strings.TrimSpace(cfg.ServerURL) == "" || strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("未配置服务器地址或共享密钥")
	}

	reqURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/devices"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build devices request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)

	resp, err := s.relayClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch devices: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, parseAPIError(resp)
	}

	var parsed protocol.DevicesResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode devices response: %w", err)
	}
	return parsed.Devices, nil
}

// GetServerConfig fetches GET <server_url>/api/v1/server/config (VPS offline buffer configuration).
func (s *Sender) GetServerConfig(ctx context.Context) (protocol.ServerConfigResponse, error) {
	cfg := s.getConfig()
	if strings.TrimSpace(cfg.ServerURL) == "" || strings.TrimSpace(cfg.Token) == "" {
		return protocol.ServerConfigResponse{}, errors.New("未配置服务器地址或共享密钥")
	}
	reqURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/server/config"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := s.relayClient.Do(req)
	if err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return protocol.ServerConfigResponse{}, parseAPIError(resp)
	}
	var out protocol.ServerConfigResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	return out, nil
}

// UpdateServerConfig updates PUT <server_url>/api/v1/server/config (min 50 MB, no upper cap).
func (s *Sender) UpdateServerConfig(ctx context.Context, maxOfflineMB, ttlSeconds int64) (protocol.ServerConfigResponse, error) {
	cfg := s.getConfig()
	if strings.TrimSpace(cfg.ServerURL) == "" || strings.TrimSpace(cfg.Token) == "" {
		return protocol.ServerConfigResponse{}, errors.New("未配置服务器地址或共享密钥")
	}
	bodyBytes, _ := json.Marshal(protocol.ServerConfigUpdateRequest{MaxOfflineMB: maxOfflineMB, OfflineTTLSeconds: ttlSeconds})
	reqURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/server/config"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.relayClient.Do(req)
	if err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return protocol.ServerConfigResponse{}, parseAPIError(resp)
	}
	var out protocol.ServerConfigResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return protocol.ServerConfigResponse{}, err
	}
	return out, nil
}

// SendText sends UTF-8 text to target using 3-tier routing (LAN -> P2P -> Relay).
func (s *Sender) SendText(ctx context.Context, target protocol.DeviceInfo, text string, syncSource string) (PushResult, error) {
	if text == "" {
		return PushResult{}, errors.New("文本内容为空")
	}
	payload := []byte(text)
	batchID, err := s.newBatchID(ctx, target)
	if err != nil {
		return PushResult{}, err
	}
	item := uploadItem{
		batchID:    batchID,
		batchIndex: 0,
		batchTotal: 1,
		kind:       protocol.KindText,
		filename:   "clipboard.txt",
		mimeType:   "text/plain; charset=utf-8",
		size:       int64(len(payload)),
		syncSource: protocol.NormalizeSyncSource(syncSource),
		openBody: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payload)), nil
		},
		openRange: func(offset, length int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payload[offset : offset+length])), nil
		},
	}

	if syncSource == protocol.SyncSourceShare && !protocol.ContainsPairingMaterial(text, s.getConfig().Token) {
		item.historyText = text
	}
	return s.sendBatch(ctx, target, batchID, []uploadItem{item})
}

// SendImageBytes sends PNG image bytes to target using 3-tier routing (LAN -> P2P -> Parallel Relay).
func (s *Sender) SendImageBytes(ctx context.Context, target protocol.DeviceInfo, filename string, pngBytes []byte, syncSource string) (PushResult, error) {
	if len(pngBytes) == 0 {
		return PushResult{}, errors.New("图片内容为空")
	}
	if strings.TrimSpace(filename) == "" {
		filename = fmt.Sprintf("clipboard_%s.png", time.Now().Format("20060102_150405"))
	}
	batchID, err := s.newBatchID(ctx, target)
	if err != nil {
		return PushResult{}, err
	}
	item := uploadItem{
		batchID:    batchID,
		batchIndex: 0,
		batchTotal: 1,
		kind:       protocol.KindImage,
		filename:   filename,
		mimeType:   "image/png",
		size:       int64(len(pngBytes)),
		syncSource: protocol.NormalizeSyncSource(syncSource),
		openBody: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(pngBytes)), nil
		},
		openRange: func(offset, length int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(pngBytes[offset : offset+length])), nil
		},
	}

	return s.sendBatch(ctx, target, batchID, []uploadItem{item})
}

// SendFiles expands regular files (including top-level files inside passed directories), assigns a shared batch_id,
// detects kind & MIME by extension, and routes through Tier 1 (LAN) -> Tier 2 (P2P UDP) -> Tier 3 (Parallel Relay)
// with zero full-file RAM buffering.
func (s *Sender) SendFiles(ctx context.Context, target protocol.DeviceInfo, paths []string, syncSource string) (PushResult, error) {
	resolved, err := ExpandFilePaths(paths)
	if err != nil {
		return PushResult{}, err
	}

	return s.SendRegularFiles(ctx, target, resolved, syncSource)
}

// SendRegularFiles accepts an explicit file selection. Preserve path whitespace
// and case on case-sensitive volumes and never expand a folder on retry.
func (s *Sender) SendRegularFiles(ctx context.Context, target protocol.DeviceInfo, resolved []string, syncSource string) (PushResult, error) {
	return s.sendFilesWithIdentity(ctx, target, resolved, syncSource, nil)
}

// SendSelectedFiles pins the exact regular files approved by a native picker
// or clipboard request. A later retry or range read must see the same file.
func (s *Sender) SendSelectedFiles(ctx context.Context, target protocol.DeviceInfo, resolved []string, syncSource string, expected []os.FileInfo) (PushResult, error) {
	if len(expected) != len(resolved) {
		return PushResult{}, errors.New("文件选择已改变")
	}
	return s.sendFilesWithIdentity(ctx, target, resolved, syncSource, expected)
}

func openSelectedFile(path string, expected os.FileInfo) (*os.File, error) {
	if expected == nil {
		return os.Open(path)
	}
	entry, err := os.Lstat(path)
	if err != nil || !entry.Mode().IsRegular() {
		return nil, errors.New("源文件不可用")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, expected) || !os.SameFile(info, entry) || info.Size() != expected.Size() || !info.ModTime().Equal(expected.ModTime()) {
		file.Close()
		return nil, errors.New("源文件已改变，请重新选择")
	}
	return file, nil
}

func (s *Sender) sendFilesWithIdentity(ctx context.Context, target protocol.DeviceInfo, resolved []string, syncSource string, expected []os.FileInfo) (PushResult, error) {
	if s.storage != nil && expected == nil {
		return PushResult{}, ErrStorageDenied
	}
	if s.direct != nil && expected == nil {
		return PushResult{}, ErrDirectDenied
	}
	if len(resolved) == 0 {
		return PushResult{}, errors.New("未选择文件")
	}
	batchID, err := s.newBatchID(ctx, target)
	if err != nil {
		return PushResult{}, err
	}
	normSource := protocol.NormalizeSyncSource(syncSource)

	items := make([]uploadItem, 0, len(resolved))
	for i, filePath := range resolved {
		var approved os.FileInfo
		if expected != nil {
			approved = expected[i]
			if approved == nil || !approved.Mode().IsRegular() {
				return PushResult{}, errors.New("无效的文件选择")
			}
		}
		info, err := relaySourceInfo(filePath)
		if err != nil {
			return PushResult{}, fmt.Errorf("无法读取文件 %s: %w", filepath.Base(filePath), err)
		}
		if approved != nil && !os.SameFile(info, approved) {
			return PushResult{}, errors.New("源文件已改变，请重新选择")
		}
		if !info.Mode().IsRegular() {
			return PushResult{}, errors.New("请选择普通文件")
		}
		filename := filepath.Base(filePath)
		kind, mimeType := DetectKindAndMime(filename)
		p := filePath

		items = append(items, uploadItem{
			batchID:    batchID,
			batchIndex: i,
			batchTotal: len(resolved),
			kind:       kind,
			filename:   filename,
			mimeType:   mimeType,
			size:       info.Size(),
			source:     info,
			sourcePath: filePath,
			syncSource: normSource,
			openBody: func() (io.ReadCloser, error) {
				f, err := openSelectedFile(p, approved)
				if err != nil {
					return nil, err
				}
				return &bufferedFileCloser{
					Reader: bufio.NewReaderSize(f, LANStreamBufferSize),
					file:   f,
				}, nil
			},
			openRange: func(offset, length int64) (io.ReadCloser, error) {
				f, err := openSelectedFile(p, approved)
				if err != nil {
					return nil, err
				}
				return &sectionFileCloser{
					Reader: io.NewSectionReader(f, offset, length),
					file:   f,
				}, nil
			},
		})
	}

	return s.sendBatch(ctx, target, batchID, items)
}

type bufferedFileCloser struct {
	io.Reader
	file *os.File
}

func (b *bufferedFileCloser) Close() error {
	return b.file.Close()
}

type sectionFileCloser struct {
	io.Reader
	file *os.File
}

func (s *sectionFileCloser) Close() error {
	return s.file.Close()
}

type uploadItem struct {
	historyText string // Manual text only. Never attached to a task snapshot or request metadata.
	permit      string // Single V1 push or multipart init only.
	permitErr   error  // A preflight denial is final for this item.
	onlineOnly  bool   // May narrow from storage after a fresh, item-specific permit.
	task        *transfer.Task
	source      os.FileInfo
	sourcePath  string
	batchID     string
	batchIndex  int
	batchTotal  int
	kind        string
	filename    string
	mimeType    string
	size        int64
	syncSource  string
	openBody    func() (io.ReadCloser, error)
	openRange   func(offset, length int64) (io.ReadCloser, error)
}

var ErrNoAllowedRoute = errors.New("已断开服务器，所选通道不可用")
var ErrLANProbe = errors.New("局域网安全连接失败，未上传公网。请检查手机是否在前台、两端是否允许互访")

func (s *Sender) sendBatch(ctx context.Context, target protocol.DeviceInfo, batchID string, items []uploadItem) (PushResult, error) {
	cfg := s.getConfig()
	if s.storage != nil && !s.storage.valid(cfg, target, batchID) {
		return PushResult{}, ErrStorageDenied
	}
	if s.direct != nil {
		if !s.direct.allowed(cfg) || target.LANOnly || target.DeviceID != s.direct.target {
			return PushResult{}, ErrDirectDenied
		}
		if !target.Online {
			return PushResult{}, p2p.ErrTargetOffline
		}
	}
	localID := cfg.DeviceID
	if target.DeviceID == localID {
		return PushResult{}, errors.New("不能发送给本机")
	}
	// With storage consent and LAN enabled, the first empty permit request
	// is the last chance to switch the whole batch before creating tasks.
	// Preserve even a denial so a worker can never repeat that request.
	if g := s.storage; g != nil && g.beforeBatch != nil && len(items) > 0 {
		first := &items[0]
		first.permit, first.permitErr = s.authorizeStorage(ctx, cfg, target, *first, g.onlineOnly)
		if first.permitErr == nil {
			if err := g.beforeBatch(ctx); err != nil {
				s.relayClient.CloseIdleConnections()
				return PushResult{}, err
			}
		}
	}
	for i := range items {
		it := &items[i]
		it.task = transfer.BeginForPeer(batchID, it.batchIndex, it.batchTotal, it.filename, target.DisplayName(), it.size, true, target.DeviceID, localID)
		if s.OnTask != nil {
			s.OnTask(it.task, it.kind, it.sourcePath)
		}
	}
	var res PushResult
	var err error
	switch {
	case s.direct != nil:
		res, err = s.sendDirect(ctx, cfg, target, batchID, items)
		s.p2pOfferClient.CloseIdleConnections()
	case s.storage != nil:
		res, err = s.sendBatchRelay(ctx, cfg, target, batchID, items)
		s.relayClient.CloseIdleConnections()
	default:
		res, err = s.routeBatch(ctx, target, batchID, items)
		// A P2P policy update may apply to the next send. It cannot grant
		// permission to move this direct batch onto a different route.
		if s.store != nil && ctx.Err() == nil && routeRejected(err) && !errors.Is(err, p2p.ErrRouteDisabled) {
			res, err = s.retryRoute(ctx, target, batchID, items)
		}
	}
	cancelled := 0
	for _, it := range items {
		switch it.task.State() {
		case transfer.Cancelled:
			cancelled++
		case transfer.Done, transfer.Failed:
			// A relay session may already have its own resume callback.
			continue
		default:
			if err == nil {
				it.task.FinishUpload(transfer.Receipt{HistoryText: it.historyText})
				continue
			}
			if s.storage != nil || s.direct != nil {
				it.task.Fail(FriendlyError(err), nil)
				continue
			}
			s.failRetryable(target, batchID, it, err)
		}
	}
	if cancelled == len(items) {
		return PushResult{}, transfer.ErrCancelled
	}
	if err == nil {
		res.Count = max(0, res.Count-cancelled)
	}
	return res, err
}

func (s *Sender) failRetryable(target protocol.DeviceInfo, batchID string, it uploadItem, err error) {
	it.task.Fail(FriendlyError(err), func() {
		_, _ = s.sendBatch(context.Background(), target, batchID, []uploadItem{it})
	})
}

func (s *Sender) routeBatch(ctx context.Context, target protocol.DeviceInfo, batchID string, items []uploadItem) (PushResult, error) {
	cfg := s.getConfig()
	if strings.TrimSpace(cfg.Token) == "" {
		return PushResult{}, errors.New("未配置共享密钥")
	}

	if cfg.Hidden(target.DeviceID) {
		return PushResult{}, errors.New("目标已在本机隐藏，请重新选择设备")
	}
	for _, it := range items {
		it.task.Note("正在检查局域网连接和通道设置")
	}
	lanAddr := s.prepareRoute(ctx, cfg, &target)
	if ctx.Err() != nil {
		return PushResult{}, ctx.Err()
	}
	current := s.getConfig()
	if cfg.Token != current.Token || cfg.DeviceID != current.DeviceID || current.Hidden(target.DeviceID) {
		return PushResult{}, errors.New("设备或配对信息已更改，请重新选择设备")
	}
	cfg = current
	policy := cfg.Routes[target.DeviceID]
	allowed := cfg.Allowed(target.DeviceID)
	if allowed == 0 {
		return PushResult{}, ErrNoAllowedRoute
	}
	target.LANOnly = allowed == config.Local || (policy.Effective() == 0 && target.LANOnly)
	if allowed&config.Local == 0 {
		lanAddr = ""
	}
	if target.LANOnly && lanAddr == "" {
		return PushResult{}, fmt.Errorf("目标 %s %w", target.Hint(), ErrLANProbe)
	}
	remaining := items
	var completed int64
	if lanAddr != "" {
		res, written, pending, err := s.sendBatchLAN(ctx, cfg, target, batchID, lanAddr, items)
		if err == nil {
			return res, nil
		}
		var apiErr *APIError
		var pathErr *os.PathError
		if errors.Is(err, ErrDeliveryUnconfirmed) || errors.Is(err, transfer.ErrCancelled) || errors.As(err, &apiErr) || errors.As(err, &pathErr) || ctx.Err() != nil {
			return res, err
		}
		if target.LANOnly {
			return PushResult{}, errors.New("局域网直连已中断，未转公网，请恢复连接后重试")
		}
		remaining = pending
		completed = written
	}
	res, err := s.routeWAN(ctx, cfg, target, batchID, remaining)
	if err == nil {
		res.Bytes += completed
		res.Count = len(items)
	}
	return res, err
}
func (s *Sender) routeWAN(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, batchID string, items []uploadItem) (PushResult, error) {
	allowed := cfg.Allowed(target.DeviceID)
	// Keep route preferences frozen for the batch. An explicit disconnect or
	// replacement of the server/account still forbids a new WAN connection.
	unchanged := func() bool {
		now := s.getConfig()
		return !now.Disconnect && !now.Hidden(target.DeviceID) && now.ServerURL == cfg.ServerURL && now.Token == cfg.Token &&
			now.DeviceID == cfg.DeviceID && now.GroupGeneration == cfg.GroupGeneration
	}
	if ctx.Err() != nil {
		return PushResult{}, ctx.Err()
	}
	if target.LANOnly || !unchanged() {
		return PushResult{}, errors.New("通道已更改，请重发")
	}
	var reason string
	// Tier 2: P2P UDP domestic direct tunnel when target is online and LAN failed.
	switch {
	case allowed&config.Direct == 0:
		reason = "当前通道设置未启用 P2P 直连"
	case !target.Online:
		reason = "对方公网离线，无法建立 P2P 直连"
	case s.disableP2P:
		reason = "本机已停用 P2P 直连"
	default:
		for _, it := range items {
			if it.task.State() != transfer.Cancelled {
				it.task.Route(protocol.ModeP2P)
			}
		}
		p2pRes, err := s.sendP2P(ctx, cfg, target, items)
		if err == nil {
			return PushResult{
				Mode:       protocol.ModeP2P,
				TransferID: p2pRes.SessionID,
				BatchID:    batchID,
				Bytes:      p2pRes.Bytes,
				Count:      p2pRes.Count,
				TargetName: displayTargetName(target),
			}, nil
		}
		if errors.Is(err, p2p.ErrDeliveryUnconfirmed) {
			// Count is the index of the file whose FILE_END was not confirmed.
			// Disable retry only for that item, leaving unsent siblings retryable.
			if p2pRes.Count < len(items) {
				items[p2pRes.Count].task.Fail(FriendlyError(ErrDeliveryUnconfirmed), nil)
			}
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		if ctx.Err() != nil {
			return PushResult{}, ctx.Err()
		}
		if errors.Is(err, transfer.ErrCancelled) {
			return PushResult{}, transfer.ErrCancelled
		}
		// Even an empty item can have entered FILE_END. Only a known
		// pre-transfer failure may start a new route automatically.
		if routeRejected(err) || p2pRes != (p2p.BatchResult{}) || errors.Is(err, p2p.ErrTransfer) || errors.Is(err, context.Canceled) ||
			!(errors.Is(err, p2p.ErrNoCandidates) || errors.Is(err, p2p.ErrNoPeerCandidates) ||
				errors.Is(err, p2p.ErrOfferTimeout) || errors.Is(err, p2p.ErrPunchTimeout) ||
				errors.Is(err, p2p.ErrTargetOffline) || errors.Is(err, p2p.ErrSocket)) {
			return PushResult{}, directFailure{err}
		}
		reason = p2p.FailureReason(err)
	}
	if allowed&config.Relay == 0 || !unchanged() || s.getConfig().Allowed(target.DeviceID)&config.Relay == 0 {
		return PushResult{}, fmt.Errorf("%s，未转公网中转", reason)
	}
	for _, it := range items {
		it.task.Fallback(reason)
		it.task.Note("正在连接公网中转")
	}
	return s.sendBatchRelay(ctx, cfg, target, batchID, items)
}

func (s *Sender) sendBatchLAN(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, batchID, lanAddr string, items []uploadItem) (PushResult, int64, []uploadItem, error) {
	lanClient := newPinnedLANClient(target.LANCertFP, 0)
	defer lanClient.CloseIdleConnections()

	if len(items) == 1 {
		res, err := s.pushLANItem(ctx, cfg, target, lanAddr, lanClient, items[0])
		if err != nil {
			return PushResult{}, 0, items, err
		}
		res.Mode = protocol.ModeLAN
		res.BatchID = batchID
		res.Count = 1
		res.TargetName = displayTargetName(target)
		return res, res.Bytes, nil, nil
	}

	var smallIdxs []int
	var largeIdxs []int
	for i, it := range items {
		if EffectiveLANMultipartWorkers(it.size, it.kind) > 1 && it.openRange != nil {
			largeIdxs = append(largeIdxs, i)
		} else {
			smallIdxs = append(smallIdxs, i)
		}
	}

	// A lost receipt belongs to this item. Don't abort parallel uploads (or
	// skip queued ones) when one user stops waiting. Still block any route
	// change for the batch, even if another worker fails independently.
	type lanResult struct {
		res      PushResult
		err      error
		finished bool
	}
	results := make([]lanResult, len(items))
	var firstErr error
	var once sync.Once
	push := func(ctx context.Context, idx int) bool {
		res, err := s.pushLANItem(ctx, cfg, target, lanAddr, lanClient, items[idx])
		results[idx] = lanResult{res, err, true}
		if err == nil || errors.Is(err, ErrDeliveryUnconfirmed) {
			return true
		}
		once.Do(func() { firstErr = err })
		return false
	}

	// 1. Small/medium items: upload concurrently (up to 4) on shared HTTP/1.1 Keep-Alive TLS pool.
	if len(smallIdxs) > 0 {
		concurrency := LANBatchFileConcurrency
		if len(smallIdxs) < concurrency {
			concurrency = len(smallIdxs)
		}
		batchCtx, cancelBatch := context.WithCancel(ctx)
		jobs := make(chan int, len(smallIdxs))
		for _, idx := range smallIdxs {
			jobs <- idx
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < concurrency; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					if batchCtx.Err() != nil {
						return
					}
					if !push(batchCtx, idx) {
						cancelBatch()
						return
					}
				}
			}()
		}
		wg.Wait()
		cancelBatch()
	}

	// 2. Large items (> 8 MiB): 1 file at a time with 4~6 parallel chunk workers.
	if firstErr == nil {
		for _, idx := range largeIdxs {
			if ctx.Err() != nil {
				firstErr = ctx.Err()
				break
			}
			if !push(ctx, idx) {
				break
			}
		}
	}

	res := PushResult{Mode: protocol.ModeLAN, BatchID: batchID, TargetName: displayTargetName(target)}
	var remaining []uploadItem
	var uncertain bool
	for i, it := range items {
		r := results[i]
		switch {
		case errors.Is(r.err, ErrDeliveryUnconfirmed):
			uncertain = true
		case !r.finished || r.err != nil:
			remaining = append(remaining, it)
		default:
			if r.res.Mode == protocol.ModeLAN {
				res.Count++ // only confirmed items in a partial result
			}
			res.Bytes += r.res.Bytes
			if r.res.TransferID != "" {
				res.TransferID = r.res.TransferID
			}
		}
	}
	if firstErr == nil && len(remaining) > 0 {
		// The caller may cancel before a worker takes its first job.
		firstErr = ctx.Err()
	}
	if uncertain {
		// Don't copy the aggregate uncertainty onto known unsuccessful or
		// never-started siblings. They can be retried individually.
		for _, it := range remaining {
			s.failRetryable(target, batchID, it, firstErr)
		}
		return res, res.Bytes, nil, ErrDeliveryUnconfirmed
	}
	if firstErr != nil {
		return PushResult{}, res.Bytes, remaining, firstErr
	}
	res.Count = len(items) // sendBatch subtracts cancelled slots on success
	return res, res.Bytes, nil, nil
}

func (it uploadItem) controlled(ctx context.Context, client *http.Client, endpoint, token, route string, run func(context.Context) (PushResult, error)) (PushResult, error) {
	if it.task == nil {
		return run(ctx)
	}
	t := it.task
	if t.State() == transfer.Cancelled {
		if it.batchTotal > 1 {
			return PushResult{}, nil
		}
		return PushResult{}, transfer.ErrCancelled
	}
	t.Route(route)
	ctx, cancel := t.Bind(ctx)
	defer cancel()
	if endpoint != "" {
		stop := t.Sync(ctx, client, endpoint, token)
		defer stop()
	}
	pending := t.BeginDelivery()
	var res PushResult
	err := t.Wait(ctx)
	if err == nil {
		res, err = run(ctx)
	}
	receipt := transfer.Receipt{Mode: res.Mode, TransferID: res.TransferID, HistoryText: it.historyText,
		PeerConfirmed: res.Mode == protocol.ModeLAN || res.peerConfirmed}
	if pending {
		err = t.SettleDelivery(receipt, err, ErrDeliveryUnconfirmed)
		if errors.Is(err, ErrDeliveryUnconfirmed) {
			return PushResult{}, ErrDeliveryUnconfirmed
		}
	}
	if t.State() == transfer.Cancelled {
		if it.batchTotal > 1 {
			return PushResult{}, nil
		}
		return PushResult{}, transfer.ErrCancelled
	}
	if !pending {
		if err == nil {
			t.FinishUpload(receipt)
		} else if errors.Is(err, ErrDeliveryUnconfirmed) {
			t.Fail(FriendlyError(err), nil)
		}
	}
	return res, err
}
func (s *Sender) pushLANItem(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, lanAddr string, client *http.Client, item uploadItem) (PushResult, error) {
	return item.controlled(ctx, client, "https://"+lanAddr+"/api/v1/lan/control", cfg.Token, protocol.ModeLAN, func(ctx context.Context) (PushResult, error) {
		ctx = context.WithValue(ctx, lanTaskKey{}, item.task)
		workers := EffectiveLANMultipartWorkers(item.size, item.kind)
		if workers > 1 && item.openRange != nil {
			return s.pushLANMultipart(ctx, cfg, target, lanAddr, client, item, workers)
		}
		return s.doPush(ctx, cfg, target, "https://"+lanAddr+"/api/v1/lan/push", client, item, true)
	})
}

// Only dedicated LAN senders opt in. The session owns neither POST.
type lanRecoverySession interface {
	check() error
	put(context.Context, *http.Client, string, int, int64, int64) error
	close()
}

func (s *Sender) pushLANMultipart(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, lanAddr string, client *http.Client, item uploadItem, workers int) (result PushResult, resultErr error) {
	var recovery lanRecoverySession
	if s.lanRecovery != nil {
		var err error
		recovery, err = s.lanRecovery(cfg, target, item)
		if err != nil {
			return PushResult{}, err
		}
		defer func() {
			recovery.close()
			// The generic retry callback would start a new transfer, not resume this one.
			if resultErr != nil && item.task != nil {
				item.task.Fail(FriendlyError(resultErr), nil)
			}
		}()
	}
	baseURL := "https://" + lanAddr
	chunkSize := int64(LANMultipartChunkSize)
	chunkCount := int((item.size + chunkSize - 1) / chunkSize)
	if chunkCount < 1 {
		chunkCount = 1
	}

	// Step 1: POST /api/v1/lan/multipart/init
	initReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/lan/multipart/init", nil)
	if err != nil {
		return PushResult{}, fmt.Errorf("build LAN multipart init request: %w", err)
	}
	applyAirClipHeaders(initReq.Header, cfg, target, item)
	initReq.Header.Set(protocol.HeaderChunkSize, strconv.FormatInt(chunkSize, 10))
	initReq.Header.Set(protocol.HeaderChunkCount, strconv.Itoa(chunkCount))

	initResp, err := client.Do(initReq)
	if err != nil {
		return PushResult{}, fmt.Errorf("LAN multipart init: %w", err)
	}
	defer initResp.Body.Close()

	if initResp.StatusCode != http.StatusOK {
		apiErr := parseAPIError(initResp)
		// Graceful backwards-compatibility fallback if peer lacks /api/v1/lan/multipart/*.
		var api *APIError
		if initResp.StatusCode == http.StatusNotFound && (recovery == nil || errors.As(apiErr, &api) && api.Code == "") {
			if recovery != nil {
				if err := recovery.check(); err != nil {
					return PushResult{}, err
				}
			}
			return s.doPush(ctx, cfg, target, baseURL+"/api/v1/lan/push", client, item, true)
		}
		return PushResult{}, apiErr
	}

	var initParsed protocol.MultipartInitResponse
	if err := json.NewDecoder(io.LimitReader(initResp.Body, 64*1024)).Decode(&initParsed); err != nil {
		return PushResult{}, fmt.Errorf("decode LAN multipart init response: %w", err)
	}
	if !initParsed.OK || strings.TrimSpace(initParsed.TransferID) == "" {
		return PushResult{}, &APIError{
			StatusCode: initResp.StatusCode,
			Code:       initParsed.Code,
			Message:    initParsed.Error,
		}
	}

	transferID := initParsed.TransferID
	if initParsed.ChunkSize > 0 {
		chunkSize = int64(initParsed.ChunkSize)
		chunkCount = int((item.size + chunkSize - 1) / chunkSize)
		if chunkCount < 1 {
			chunkCount = 1
		}
	}

	if recovery != nil && (chunkSize > 16<<20 || chunkCount > 65536 || initParsed.ChunkSize < 0 ||
		(initParsed.ChunkCount != 0 && initParsed.ChunkCount != chunkCount) || (initParsed.Mode != "" && initParsed.Mode != protocol.ModeLAN)) {
		return PushResult{}, errors.New("无效的局域网分片参数")
	}

	// Only opt-in tracked transports need the negotiated geometry
	// to verify a live session after an interrupted PUT.
	if tr, ok := client.Transport.(interface {
		trackLANSession(string, int64, int) error
	}); ok {
		if err := tr.trackLANSession(transferID, chunkSize, chunkCount); err != nil {
			return PushResult{}, err
		}
	}

	// Step 2: Parallel PUT /api/v1/lan/multipart/{transfer_id}/{chunk_index} across independent HTTP/1.1 TLS sockets.
	if workers <= 0 {
		workers = LANMultipartBaseWorkers
	}
	if chunkCount < workers {
		workers = chunkCount
	}

	mpCtx, cancelMP := context.WithCancel(ctx)
	defer cancelMP()

	jobs := make(chan int, chunkCount)
	for i := 0; i < chunkCount; i++ {
		jobs <- i
	}
	close(jobs)

	var firstErrMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	escapedID := url.PathEscape(transferID)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if mpCtx.Err() != nil {
					return
				}
				offset := int64(idx) * chunkSize
				length := chunkSize
				if offset+length > item.size {
					length = item.size - offset
				}
				chunkURL := fmt.Sprintf("%s/api/v1/lan/multipart/%s/%d", baseURL, escapedID, idx)
				var chunkErr error
				if recovery != nil {
					chunkErr = recovery.put(mpCtx, client, chunkURL, idx, offset, length)
				}
				for attempt := 0; recovery == nil && attempt <= multipartChunkRetries; attempt++ {
					if mpCtx.Err() != nil {
						return
					}
					chunkErr = s.uploadMultipartChunkWithClient(mpCtx, client, cfg.Token, chunkURL, item, offset, length)
					if chunkErr == nil {
						break
					}
					var apiErr *APIError
					if errors.As(chunkErr, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 {
						break
					}
				}
				if chunkErr != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = chunkErr
						cancelMP()
					}
					firstErrMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return PushResult{}, firstErr
	}

	// Step 3: POST /api/v1/lan/multipart/{transfer_id}/complete
	completeURL := fmt.Sprintf("%s/api/v1/lan/multipart/%s/complete", baseURL, escapedID)
	if err := item.task.Wait(ctx); err != nil {
		return PushResult{}, err
	}
	if recovery != nil {
		if err := recovery.check(); err != nil {
			return PushResult{}, err
		}
	}
	compReq, err := http.NewRequestWithContext(ctx, http.MethodPost, completeURL, nil)
	if err != nil {
		return PushResult{}, fmt.Errorf("build LAN multipart complete request: %w", err)
	}
	compReq.Header.Set("Authorization", "Bearer "+cfg.Token)

	return doDelivery(client, compReq, item.size, true, transferID)
}

func (s *Sender) sendBatchRelay(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, batchID string, items []uploadItem) (PushResult, error) {
	maxThreads := NormalizeRelayMaxThreads(cfg.RelayMaxThreads)
	if len(items) == 1 {
		res, err := s.pushRelayItem(ctx, cfg, target, items[0], maxThreads)
		if err != nil {
			return PushResult{}, err
		}
		res.BatchID = batchID
		res.Count = 1
		res.TargetName = displayTargetName(target)
		return res, nil
	}

	// Multi-file batch: upload up to min(4, maxThreads) files concurrently so 1-thread mode stays strictly single-stream.
	concurrency := BatchFileConcurrency
	if maxThreads < concurrency {
		concurrency = maxThreads
	}
	if len(items) < concurrency {
		concurrency = len(items)
	}
	if concurrency < 1 {
		concurrency = 1
	}
	// Divide the upload budget across active files. A failed upload must
	// not cancel unrelated transfers or strand queued tasks.
	perFileMax := maxThreads / concurrency

	type fileResult struct {
		res PushResult
		err error
	}
	results := make([]fileResult, len(items))
	jobs := make(chan int, len(items))
	for i := range items {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Go(func() {
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				res, err := s.pushRelayItem(ctx, cfg, target, items[idx], perFileMax)
				results[idx] = fileResult{res: res, err: err}
			}
		})
	}
	wg.Wait()
	for _, r := range results {
		if errors.Is(r.err, ErrDeliveryUnconfirmed) {
			return PushResult{}, r.err
		}
	}
	if err := ctx.Err(); err != nil {
		return PushResult{}, err
	}
	var rejected error
	for _, r := range results {
		if routeRejected(r.err) {
			rejected = r.err
		} else if r.err != nil {
			return PushResult{}, r.err
		}
	}
	if rejected != nil {
		return PushResult{}, rejected
	}

	var totalBytes int64
	mode := protocol.ModeStream
	var lastTID string
	for _, fr := range results {
		totalBytes += fr.res.Bytes
		if fr.res.TransferID != "" {
			lastTID = fr.res.TransferID
		}
		if fr.res.Mode == protocol.ModeOffline {
			mode = protocol.ModeOffline
		}
	}

	return PushResult{
		Mode:       mode,
		TransferID: lastTID,
		BatchID:    batchID,
		Bytes:      totalBytes,
		Count:      len(items),
		TargetName: displayTargetName(target),
	}, nil
}

func (s *Sender) pushRelayItem(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, item uploadItem, maxThreads int) (PushResult, error) {
	if s.storage != nil {
		return s.pushStorage(ctx, cfg, target, item, maxThreads)
	}
	if target.Online && item.kind != protocol.KindText && item.size > 0 && item.openRange != nil && !s.legacyRelay.contains(cfg.ServerURL) {
		u := relayUpload{sender: s, cfg: cfg, target: target, item: item, workers: NormalizeRelayMaxThreads(maxThreads), count: (item.size-1)/MultipartChunkSize + 1}
		return u.send(ctx)
	}
	return item.controlled(ctx, s.relayClient, strings.TrimRight(cfg.ServerURL, "/")+"/api/v1/relay/control", cfg.Token, protocol.ModeStream, func(ctx context.Context) (PushResult, error) {
		return s.pushRelayLegacy(ctx, cfg, target, item, maxThreads)
	})
}

func (s *Sender) pushRelayLegacy(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, item uploadItem, maxThreads int) (PushResult, error) {
	if workers := EffectiveMultipartWorkers(item.size, maxThreads, item.kind); workers > 1 && item.openRange != nil {
		return s.pushMultipart(ctx, cfg, target, item, workers)
	}
	relayURL := strings.TrimRight(cfg.ServerURL, "/") + "/api/v1/relay/push"
	return s.doPush(ctx, cfg, target, relayURL, s.relayClient, item, false)
}

func (s *Sender) pushMultipart(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, item uploadItem, workers int) (PushResult, error) {
	baseURL := strings.TrimRight(cfg.ServerURL, "/")
	chunkSize := int64(MultipartChunkSize)
	chunkCount := int((item.size + chunkSize - 1) / chunkSize)
	if chunkCount < 1 {
		chunkCount = 1
	}

	// Step 1: POST /api/v1/relay/multipart/init
	initReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/relay/multipart/init", nil)
	if err != nil {
		return PushResult{}, fmt.Errorf("build multipart init request: %w", err)
	}
	applyAirClipHeaders(initReq.Header, cfg, target, item)
	if s.storage != nil {
		initReq.Header.Set(permitHeader, item.permit)
	}
	initReq.Header.Set(protocol.HeaderChunkSize, strconv.FormatInt(chunkSize, 10))
	initReq.Header.Set(protocol.HeaderChunkCount, strconv.Itoa(chunkCount))

	initResp, err := s.relayClient.Do(initReq)
	if err != nil {
		return PushResult{}, fmt.Errorf("multipart init: %w", err)
	}
	defer initResp.Body.Close()

	if initResp.StatusCode != http.StatusOK {
		apiErr := parseAPIError(initResp)
		// Graceful backwards-compatibility fallback if an older v1.1 server lacks multipart endpoints.
		var parsedErr *APIError
		if s.storage == nil && errors.As(apiErr, &parsedErr) && parsedErr.StatusCode == http.StatusNotFound && parsedErr.Code == "" {
			return s.doPush(ctx, cfg, target, baseURL+"/api/v1/relay/push", s.relayClient, item, false)
		}
		return PushResult{}, apiErr
	}

	var initParsed protocol.MultipartInitResponse
	if err := json.NewDecoder(io.LimitReader(initResp.Body, 64*1024)).Decode(&initParsed); err != nil {
		return PushResult{}, fmt.Errorf("decode multipart init response: %w", err)
	}
	if !initParsed.OK || strings.TrimSpace(initParsed.TransferID) == "" {
		return PushResult{}, &APIError{
			StatusCode: initResp.StatusCode,
			Code:       initParsed.Code,
			Message:    initParsed.Error,
		}
	}

	if s.storage != nil && (s.storage.onlineOnly || item.onlineOnly) && initParsed.Mode != protocol.ModeStream {
		return PushResult{}, ErrStorageUnavailable
	}
	if err := s.checkNegotiatedRelay(ctx, item); err != nil {
		return PushResult{}, err
	}
	transferID := initParsed.TransferID
	if initParsed.ChunkSize > 0 {
		chunkSize = int64(initParsed.ChunkSize)
		chunkCount = int((item.size + chunkSize - 1) / chunkSize)
		if chunkCount < 1 {
			chunkCount = 1
		}
	}

	// Step 2: Parallel PUT /api/v1/relay/multipart/{transfer_id}/{chunk_index} across independent TCP workers.
	if workers <= 0 {
		workers = MultipartWorkers
	}
	if chunkCount < workers {
		workers = chunkCount
	}

	mpCtx, cancelMP := context.WithCancel(ctx)
	defer cancelMP()

	jobs := make(chan int, chunkCount)
	for i := 0; i < chunkCount; i++ {
		jobs <- i
	}
	close(jobs)

	var firstErrMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	escapedID := url.PathEscape(transferID)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if mpCtx.Err() != nil {
					return
				}
				offset := int64(idx) * chunkSize
				length := chunkSize
				if offset+length > item.size {
					length = item.size - offset
				}

				chunkURL := fmt.Sprintf("%s/api/v1/relay/multipart/%s/%d", baseURL, escapedID, idx)
				var chunkErr error
				for attempt := 0; attempt <= multipartChunkRetries; attempt++ {
					if mpCtx.Err() != nil {
						return
					}
					chunkErr = s.uploadMultipartChunk(mpCtx, cfg.Token, chunkURL, item, offset, length)
					if chunkErr == nil || s.storage != nil {
						break
					}
					var apiErr *APIError
					if errors.As(chunkErr, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 {
						break // Do not retry client/API rejections.
					}
				}
				if chunkErr != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = chunkErr
						cancelMP()
					}
					firstErrMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return PushResult{}, firstErr
	}

	// Step 3: POST /api/v1/relay/multipart/{transfer_id}/complete
	completeURL := fmt.Sprintf("%s/api/v1/relay/multipart/%s/complete", baseURL, escapedID)
	if err := item.task.Wait(ctx); err != nil {
		return PushResult{}, err
	}
	compReq, err := http.NewRequestWithContext(ctx, http.MethodPost, completeURL, nil)
	if err != nil {
		return PushResult{}, fmt.Errorf("build multipart complete request: %w", err)
	}
	compReq.Header.Set("Authorization", "Bearer "+cfg.Token)

	return doDelivery(s.relayClient, compReq, item.size, false, transferID)
}

func (s *Sender) uploadMultipartChunk(ctx context.Context, token, chunkURL string, item uploadItem, offset, length int64) error {
	return s.uploadMultipartChunkWithClient(ctx, s.relayClient, token, chunkURL, item, offset, length)
}

func (s *Sender) uploadMultipartChunkWithClient(ctx context.Context, client *http.Client, token, chunkURL string, item uploadItem, offset, length int64) error {
	if err := item.task.Wait(ctx); err != nil {
		return err
	}
	body, err := item.openRange(offset, length)
	if err != nil {
		return fmt.Errorf("open chunk range [%d:%d]: %w", offset, offset+length, err)
	}
	defer body.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, chunkURL, body)
	if err != nil {
		return fmt.Errorf("build chunk PUT request: %w", err)
	}
	req.ContentLength = length
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return parseAPIError(resp)
	}
	item.task.Add(length)
	// Drain small JSON response body so HTTP/1.1 TCP connection is kept alive for reuse.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func applyAirClipHeaders(h http.Header, cfg config.Config, target protocol.DeviceInfo, item uploadItem) {
	h.Set("Authorization", "Bearer "+cfg.Token)
	h.Set("Content-Type", item.mimeType)
	h.Set(protocol.HeaderFromID, cfg.DeviceID)
	h.Set(protocol.HeaderFromName, protocol.EncodeHeaderValue(cfg.DeviceName))
	h.Set(protocol.HeaderToID, target.DeviceID)
	h.Set(protocol.HeaderBatchID, item.batchID)
	h.Set(protocol.HeaderBatchIndex, strconv.Itoa(item.batchIndex))
	h.Set(protocol.HeaderBatchTotal, strconv.Itoa(item.batchTotal))
	h.Set(protocol.HeaderKind, item.kind)
	h.Set(protocol.HeaderFilename, protocol.EncodeHeaderValue(item.filename))
	h.Set(protocol.HeaderMime, item.mimeType)
	h.Set(protocol.HeaderSize, strconv.FormatInt(item.size, 10))
	h.Set(protocol.HeaderSyncSource, item.syncSource)
}

func (s *Sender) doPush(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, endpoint string, client *http.Client, item uploadItem, isLAN bool) (PushResult, error) {
	body, err := item.openBody()
	if err != nil {
		return PushResult{}, fmt.Errorf("open upload stream: %w", err)
	}
	defer body.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, item.task.Reader(ctx, body))
	if err != nil {
		return PushResult{}, fmt.Errorf("build push request: %w", err)
	}
	if item.size == 0 {
		req.Body = http.NoBody // send explicit Content-Length: 0 to LAN peers
	} else if item.size > 0 {
		req.ContentLength = item.size
	}
	applyAirClipHeaders(req.Header, cfg, target, item)
	if s.storage != nil {
		req.Header.Set(permitHeader, item.permit)
	}
	return doDelivery(client, req, item.size, isLAN, "")
}

// LANReachable checks the authenticated, certificate-pinned endpoint without uploading data.
func (s *Sender) LANReachable(ctx context.Context, target protocol.DeviceInfo) bool {
	return s.probeLAN(ctx, target) != ""
}

// RecheckLAN is stricter than the legacy live-peer ping: an expired hint
// must prove both its pinned certificate and the exact requested identity.
func (s *Sender) RecheckLAN(ctx context.Context, target protocol.DeviceInfo) string {
	if target.DeviceID == "" {
		return ""
	}
	return s.probeLANIdentity(ctx, target, true)
}

func (s *Sender) probeLAN(ctx context.Context, target protocol.DeviceInfo) string {
	return s.probeLANIdentity(ctx, target, false)
}

func (s *Sender) probeLANIdentity(ctx context.Context, target protocol.DeviceInfo, requireID bool) string {
	return s.probeLANDetails(ctx, target, requireID).addr
}

type lanProbeResult struct {
	addr       string
	pull       *bool
	identified bool
}

type lanObservationKey struct{}
type lanObserver func(config.Config, protocol.DeviceInfo) func(string)

// WithLANObservation lets an application renew its presence cache from the
// winning authenticated ping. Legacy replies without a device ID do not count.
func WithLANObservation(ctx context.Context, begin func(config.Config, protocol.DeviceInfo) func(string)) context.Context {
	return context.WithValue(ctx, lanObservationKey{}, lanObserver(begin))
}

func (s *Sender) probeLANDetails(ctx context.Context, target protocol.DeviceInfo, requireID bool) lanProbeResult {
	if len(target.LANAddrs) == 0 || !isValidCertFP(target.LANCertFP) {
		return lanProbeResult{}
	}
	cfg := s.getConfig()
	if strings.TrimSpace(cfg.Token) == "" {
		return lanProbeResult{}
	}

	timeout := s.lanProbeTimeout
	if target.LANOnly && timeout < time.Second {
		timeout = time.Second // Allow for a cold Android TLS handshake.
	}
	if timeout <= 0 {
		timeout = DefaultLANProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newPinnedLANClient(target.LANCertFP, timeout)
	defer client.CloseIdleConnections()
	var observed func(string)
	if begin, _ := ctx.Value(lanObservationKey{}).(lanObserver); begin != nil {
		observed = begin(cfg, target)
	}
	replies := make(chan lanProbeResult, len(target.LANAddrs))
	seen := make(map[string]bool)
	for _, rawAddr := range target.LANAddrs {
		addr := strings.TrimSpace(rawAddr)
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		go func(hostPort string) {
			var reply lanProbeResult
			defer func() { replies <- reply }()
			pingURL := "https://" + hostPort + "/api/v1/lan/ping"
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, pingURL, nil)
			if err != nil {
				return
			}
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var ping struct {
				protocol.LANPingResponse
				Pull any `json:"clipboard_pull_supported"`
			}
			if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&ping); err != nil {
				return
			}
			if !ping.OK || (requireID && ping.DeviceID == "") {
				return
			}
			if ping.DeviceID != "" && target.DeviceID != "" && ping.DeviceID != target.DeviceID {
				return
			}
			reply.addr = hostPort
			reply.identified = target.DeviceID != "" && ping.DeviceID == target.DeviceID
			if value, ok := ping.Pull.(bool); ok {
				reply.pull = &value
			}
		}(addr)
	}

	for range len(seen) {
		select {
		case addr := <-replies:
			if addr.addr != "" {
				if observed != nil && addr.identified && probeCtx.Err() == nil {
					observed(addr.addr)
				}
				return addr
			}
		case <-probeCtx.Done():
			return lanProbeResult{}
		}
	}
	return lanProbeResult{}
}

func newPinnedLANClient(expectedFP string, timeout time.Duration) *http.Client {
	want := strings.ToLower(strings.TrimSpace(expectedFP))
	dialer := &net.Dialer{
		Timeout:   2 * time.Second,
		KeepAlive: 15 * time.Second,
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
				_ = tc.SetWriteBuffer(LANTCPSocketBufferSize)
				_ = tc.SetReadBuffer(LANTCPSocketBufferSize)
				_ = tc.SetKeepAlive(true)
				_ = tc.SetKeepAlivePeriod(30 * time.Second)
			}
			return c, nil
		},
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		WriteBufferSize:       LANStreamBufferSize,
		ReadBufferSize:        LANStreamBufferSize,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   12,
		MaxConnsPerHost:       16,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // Verified cryptographically via pinned leaf SHA-256 fingerprint below.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("peer presented no TLS certificate")
				}
				got := lan.CertFingerprintDER(cs.PeerCertificates[0].Raw)
				if !strings.EqualFold(got, want) {
					return fmt.Errorf("LAN TLS cert fingerprint mismatch: got %s, want %s", got, want)
				}
				return nil
			},
		},
	}
	var rt http.RoundTripper = transport
	if timeout == 0 {
		// Data requests can pause. Probe and route requests keep their fixed budgets.
		rt = &lanUploadTransport{transport, transport.ResponseHeaderTimeout}
		transport.ResponseHeaderTimeout = 0
	}
	return &http.Client{
		Transport:     rt,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func isValidCertFP(fp string) bool {
	fp = strings.TrimSpace(fp)
	if len(fp) != 64 {
		return false
	}
	_, err := hex.DecodeString(fp)
	return err == nil
}

func parseAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var parsed protocol.ErrorResponse
	if err := json.Unmarshal(raw, &parsed); err == nil && (parsed.Code != "" || parsed.Error != "") {
		return &APIError{
			StatusCode: resp.StatusCode,
			Code:       parsed.Code,
			Message:    parsed.Error,
		}
	}
	return &APIError{
		StatusCode: resp.StatusCode,
		Message:    strings.TrimSpace(string(raw)),
	}
}

func generateBatchID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("b_%d", time.Now().UnixNano())
	}
	return "b_" + hex.EncodeToString(b[:])
}

func displayTargetName(target protocol.DeviceInfo) string {
	if strings.TrimSpace(target.Name) != "" {
		return target.Name
	}
	return target.DeviceID
}

// ExpandFilePaths resolves file paths and expands top-level regular files in any passed directory.
func ExpandFilePaths(paths []string) ([]string, error) {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))

	addFile := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = filepath.Clean(p)
		}
		key := strings.ToLower(abs)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, abs)
	}

	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.Mode().IsRegular() {
			addFile(p)
			continue
		}
		if info.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				childPath := filepath.Join(p, e.Name())
				childInfo, err := os.Stat(childPath)
				if err == nil && childInfo.Mode().IsRegular() {
					addFile(childPath)
				}
			}
		}
	}

	if len(out) == 0 {
		return nil, errors.New("未找到可发送的文件（空文件夹或路径不存在）")
	}
	return out, nil
}

// DetectKindAndMime infers protocol kind ("image"|"video"|"file") and MIME type from filename extension.
func DetectKindAndMime(filename string) (kind string, mimeType string) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".png":
		return protocol.KindImage, "image/png"
	case ".jpg", ".jpeg":
		return protocol.KindImage, "image/jpeg"
	case ".webp":
		return protocol.KindImage, "image/webp"
	case ".gif":
		return protocol.KindImage, "image/gif"
	case ".bmp":
		return protocol.KindImage, "image/bmp"
	case ".heic", ".heif":
		return protocol.KindImage, "image/heic"
	case ".avif":
		return protocol.KindImage, "image/avif"
	case ".svg":
		return protocol.KindImage, "image/svg+xml"
	case ".mp4", ".m4v":
		return protocol.KindVideo, "video/mp4"
	case ".mov":
		return protocol.KindVideo, "video/quicktime"
	case ".mkv":
		return protocol.KindVideo, "video/x-matroska"
	case ".webm":
		return protocol.KindVideo, "video/webm"
	case ".avi":
		return protocol.KindVideo, "video/x-msvideo"
	case ".flv":
		return protocol.KindVideo, "video/x-flv"
	}

	if ext != "" {
		if detected := mime.TypeByExtension(ext); detected != "" {
			if strings.HasPrefix(detected, "image/") {
				return protocol.KindImage, detected
			}
			if strings.HasPrefix(detected, "video/") {
				return protocol.KindVideo, detected
			}
			return protocol.KindFile, detected
		}
	}
	return protocol.KindFile, "application/octet-stream"
}
