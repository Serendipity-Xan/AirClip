package protocol

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	HeaderFromID     = "X-AirClip-From-Id"
	HeaderFromName   = "X-AirClip-From-Name"
	HeaderToID       = "X-AirClip-To-Id"
	HeaderBatchID    = "X-AirClip-Batch-Id"
	HeaderBatchIndex = "X-AirClip-Batch-Index"
	HeaderBatchTotal = "X-AirClip-Batch-Total"
	HeaderKind       = "X-AirClip-Kind"
	HeaderFilename   = "X-AirClip-Filename"
	HeaderMime       = "X-AirClip-Mime"
	HeaderSize       = "X-AirClip-Size"
	HeaderSyncSource = "X-AirClip-Sync-Source"
	HeaderChunkSize  = "X-AirClip-Chunk-Size"
	HeaderChunkCount = "X-AirClip-Chunk-Count"
	HeaderMessage    = "X-AirClip-Message"

	SyncSourceShare     = "share"
	SyncSourceClipboard = "clipboard"

	KindImage = "image"
	KindVideo = "video"
	KindFile  = "file"
	KindText  = "text"

	ModeLAN     = "lan"
	ModeP2P     = "p2p"
	ModeStream  = "stream"
	ModeOffline = "offline"

	PlatformWindows = "windows"
	PlatformMacOS   = "macos"
)

// LocalPlatform returns the platform label used in AirClip messages.
func LocalPlatform() string {
	if runtime.GOOS == "darwin" {
		return PlatformMacOS
	}
	return PlatformWindows
}

// DeviceInfo matches PROTOCOL.md section 3.1.
type DeviceInfo struct {
	DeviceID     string        `json:"device_id"`
	Name         string        `json:"name"`
	Platform     string        `json:"platform"`
	Online       bool          `json:"online"`
	LANAddrs     []string      `json:"lan_addrs"`
	LANCertFP    string        `json:"lan_cert_fp"`
	LastSeen     int64         `json:"last_seen"`
	LANFound     bool          `json:"-"` // Local observation, not a transport grant.
	LANChecking  bool          `json:"-"` // Local UI only, never sent on the wire.
	LANDiscovery time.Duration `json:"-"` // Time to first signed UDP response.
	PublicKnown  bool          `json:"-"` // Explicit online field in the current server roster.
	LANOnly      bool          `json:"-"` // Never use P2P, relay or offline storage for this send.
}

func (d DeviceInfo) Hint() string { return IDHint(d.DeviceID) }

func (d DeviceInfo) DisplayName() string {
	if d.Name == "" || d.Name == d.DeviceID {
		return "设备"
	}
	return d.Name
}

func (d DeviceInfo) Presence() string {
	switch {
	case d.LANChecking && d.Online:
		return "局域网正在确认 · 公网在线"
	case d.LANChecking:
		return "局域网正在确认"
	case d.LANFound && d.Online:
		return "局域网已发现 · 公网在线"
	case d.LANFound:
		return "局域网已发现"
	case d.Online:
		return "公网在线"
	case d.LastSeen > 0:
		return "离线 · " + time.Unix(d.LastSeen, 0).Format("01-02 15:04")
	default:
		return "离线"
	}
}

// IDHint is for display only. Always route by the complete DeviceID.
func IDHint(id string) string {
	if id == "" {
		return "自动选择"
	}
	r := []rune(id)
	return "…" + string(r[max(1, len(r)-6):])
}

// TransferMeta matches PROTOCOL.md section 3.2.
type TransferMeta struct {
	TransferID      string  `json:"transfer_id"`
	BatchID         string  `json:"batch_id"`
	BatchIndex      int     `json:"batch_index"`
	BatchTotal      int     `json:"batch_total"`
	FromDeviceID    string  `json:"from_device_id"`
	FromDeviceName  string  `json:"from_device_name"`
	ToDeviceID      string  `json:"to_device_id"`
	Kind            string  `json:"kind"`
	Filename        string  `json:"filename"`
	MimeType        string  `json:"mime_type"`
	Size            int64   `json:"size"`
	Mode            string  `json:"mode"`
	SyncSource      string  `json:"sync_source,omitempty"`
	CreatedAt       int64   `json:"created_at"`
	RelayV          int     `json:"relay_v,omitempty"`
	ChunkSize       int     `json:"chunk_size,omitempty"`
	GroupGeneration *uint64 `json:"-"` // Local receive generation, never supplied by peers.
}

// WSHello is sent as the first WebSocket frame after connecting.
type WSHello struct {
	Type      string   `json:"type"`
	DeviceID  string   `json:"device_id"`
	Name      string   `json:"name"`
	Platform  string   `json:"platform"`
	LANAddrs  []string `json:"lan_addrs"`
	LANCertFP string   `json:"lan_cert_fp"`
}

// WSUpdateLAN updates the server with new local LAN addresses.
type WSUpdateLAN struct {
	Type      string   `json:"type"`
	LANAddrs  []string `json:"lan_addrs"`
	LANCertFP string   `json:"lan_cert_fp"`
}

// WSServerMessage represents incoming server-to-client WebSocket messages.
type WSServerMessage struct {
	Type         string         `json:"type"`
	Devices      []DeviceInfo   `json:"devices,omitempty"`
	PendingItems []TransferMeta `json:"pending_items,omitempty"`
	Transfer     *TransferMeta  `json:"transfer,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	RequestID    string         `json:"request_id,omitempty"`
	FromDeviceID string         `json:"from_device_id,omitempty"`
	ToDeviceID   string         `json:"to_device_id,omitempty"`
	Candidates   []string       `json:"candidates,omitempty"`
}

// ClipboardSnapshot holds a live clipboard reading (text or PNG screenshot) for on-demand pull.
type ClipboardSnapshot struct {
	Kind     string // "text" | "image" | "files" | "empty" | "error"
	MimeType string
	Filename string
	Message  string
	Body     []byte
}

// ServerConfigResponse matches GET/PUT /api/v1/server/config.
type ServerConfigResponse struct {
	OK                   bool  `json:"ok"`
	MaxOfflineMB         int64 `json:"max_offline_mb"`
	MinOfflineMB         int64 `json:"min_offline_mb"`
	MaxOfflineFileBytes  int64 `json:"max_offline_file_bytes"`
	MaxOfflineTotalBytes int64 `json:"max_offline_total_bytes"`
	OfflineTTLSeconds    int64 `json:"offline_ttl_seconds"`
}

// ServerConfigUpdateRequest matches PUT /api/v1/server/config.
type ServerConfigUpdateRequest struct {
	OfflineTTLSeconds int64 `json:"offline_ttl_seconds,omitempty"`
	MaxOfflineMB      int64 `json:"max_offline_mb"`
	MaxOfflineTotalMB int64 `json:"max_offline_total_mb,omitempty"`
}

// WSP2PAnswer is sent over WebSocket in response to a p2p_offer frame.
type WSP2PAnswer struct {
	Type       string   `json:"type"`
	SessionID  string   `json:"session_id"`
	Candidates []string `json:"candidates"`
}

// P2POfferRequest matches P2P_PROTOCOL.md section 2.2 POST /api/v1/p2p/offer request.
type P2POfferRequest struct {
	SessionID    string   `json:"session_id"`
	FromDeviceID string   `json:"from_device_id"`
	ToDeviceID   string   `json:"to_device_id"`
	Candidates   []string `json:"candidates"`
}

// P2POfferResponse matches P2P_PROTOCOL.md section 2.2 POST /api/v1/p2p/offer response.
type P2POfferResponse struct {
	OK         bool     `json:"ok"`
	SessionID  string   `json:"session_id,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
	Code       string   `json:"code,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// MultipartInitResponse matches P2P_PROTOCOL.md section 4.2 POST /api/v1/relay/multipart/init response.
type MultipartInitResponse struct {
	OK         bool   `json:"ok"`
	TransferID string `json:"transfer_id,omitempty"`
	Mode       string `json:"mode,omitempty"`
	ChunkSize  int    `json:"chunk_size,omitempty"`
	ChunkCount int    `json:"chunk_count,omitempty"`
	Code       string `json:"code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// MultipartChunkResponse matches P2P_PROTOCOL.md section 4.3 PUT /api/v1/relay/multipart/{id}/{idx} response.
type MultipartChunkResponse struct {
	OK         bool   `json:"ok"`
	ChunkIndex int    `json:"chunk_index"`
	Bytes      int64  `json:"bytes,omitempty"`
	Code       string `json:"code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// LANPingResponse matches PROTOCOL.md section 5.1 GET /api/v1/lan/ping.
type LANPingResponse struct {
	OK       bool   `json:"ok"`
	DeviceID string `json:"device_id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
}

// LANPushResponse matches PROTOCOL.md section 5.1 POST /api/v1/lan/push.
type LANPushResponse struct {
	OK    bool   `json:"ok"`
	Mode  string `json:"mode"`
	Bytes int64  `json:"bytes"`
}

// DevicesResponse matches PROTOCOL.md section 4.3 GET /api/v1/devices.
type DevicesResponse struct {
	OK      bool         `json:"ok"`
	Devices []DeviceInfo `json:"devices"`
}

// RelayPushResponse matches PROTOCOL.md section 4.5 POST /api/v1/relay/push.
type RelayPushResponse struct {
	OK         bool   `json:"ok"`
	TransferID string `json:"transfer_id,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Bytes      int64  `json:"bytes"`
	Code       string `json:"code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ErrorResponse is a generic JSON error payload.
type ErrorResponse struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error"`
}

// DiscoveryReply matches PROTOCOL.md section 5.2 UDP discovery response.
type DiscoveryReply struct {
	DeviceID  string `json:"device_id"`
	Name      string `json:"name"`
	Platform  string `json:"platform"`
	LANPort   int    `json:"lan_port"`
	LANCertFP string `json:"lan_cert_fp"`
	Nonce     string `json:"nonce"`
	Sig       string `json:"sig"`
}

// BearerToken extracts the bearer token from an Authorization header.
func BearerToken(authHeader string) string {
	authHeader = strings.TrimSpace(authHeader)
	if len(authHeader) < 7 {
		return ""
	}
	if !strings.EqualFold(authHeader[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(authHeader[7:])
}

// ConstantTimeTokenEqual compares two tokens in constant time.
func ConstantTimeTokenEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// EncodeHeaderValue percent-encodes a UTF-8 string so spaces encode as %20.
func EncodeHeaderValue(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// DecodeHeaderValue decodes UTF-8 URL-encoded header values (supporting both QueryEscape and PathEscape).
func DecodeHeaderValue(v string) string {
	if v == "" {
		return ""
	}
	if strings.Contains(v, "%20") {
		if decoded, err := url.PathUnescape(v); err == nil {
			return decoded
		}
	}
	if decoded, err := url.QueryUnescape(v); err == nil {
		return decoded
	}
	if decoded, err := url.PathUnescape(v); err == nil {
		return decoded
	}
	return v
}

// NormalizeSyncSource validates and normalizes the AirClip sync_source value.
func NormalizeSyncSource(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SyncSourceClipboard:
		return SyncSourceClipboard
	default:
		return SyncSourceShare
	}
}

// NormalizeKind validates and normalizes the AirClip transfer kind.
func NormalizeKind(k string) (string, error) {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case KindImage, KindVideo, KindFile, KindText:
		return k, nil
	case "":
		return KindFile, nil
	default:
		return "", fmt.Errorf("invalid kind %q", k)
	}
}

// ParseTransferMetaFromHeaders extracts TransferMeta from X-AirClip-* HTTP headers.
func ParseTransferMetaFromHeaders(h http.Header, mode string) (TransferMeta, error) {
	kind, err := NormalizeKind(h.Get(HeaderKind))
	if err != nil {
		return TransferMeta{}, err
	}

	batchIndex := 0
	if raw := strings.TrimSpace(h.Get(HeaderBatchIndex)); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return TransferMeta{}, fmt.Errorf("invalid %s: %q", HeaderBatchIndex, raw)
		}
		batchIndex = n
	}

	batchTotal := 1
	if raw := strings.TrimSpace(h.Get(HeaderBatchTotal)); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return TransferMeta{}, fmt.Errorf("invalid %s: %q", HeaderBatchTotal, raw)
		}
		batchTotal = n
	}
	if batchIndex >= batchTotal {
		return TransferMeta{}, fmt.Errorf("%s (%d) must be < %s (%d)", HeaderBatchIndex, batchIndex, HeaderBatchTotal, batchTotal)
	}

	var size int64 = -1
	if raw := strings.TrimSpace(h.Get(HeaderSize)); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < -1 {
			return TransferMeta{}, fmt.Errorf("invalid %s: %q", HeaderSize, raw)
		}
		size = n
	}

	// Older desktop senders used PathEscape, which leaves a literal + intact.
	// Android and current desktop senders encode + as %2B and spaces as %20.
	rawFilename := strings.TrimSpace(h.Get(HeaderFilename))
	filename, err := url.PathUnescape(rawFilename)
	if err != nil {
		filename = rawFilename
	}
	if filename == "" {
		if kind == KindText {
			filename = "clipboard.txt"
		} else {
			filename = "file.bin"
		}
	}

	fromName := DecodeHeaderValue(strings.TrimSpace(h.Get(HeaderFromName)))
	fromID := strings.TrimSpace(h.Get(HeaderFromID))
	if fromName == "" {
		if fromID != "" {
			fromName = fromID
		} else {
			fromName = "未知设备"
		}
	}

	batchID := strings.TrimSpace(h.Get(HeaderBatchID))
	if batchID == "" {
		batchID = fmt.Sprintf("b_%d", time.Now().UnixNano())
	}

	return TransferMeta{
		BatchID:        batchID,
		BatchIndex:     batchIndex,
		BatchTotal:     batchTotal,
		FromDeviceID:   fromID,
		FromDeviceName: fromName,
		ToDeviceID:     strings.TrimSpace(h.Get(HeaderToID)),
		Kind:           kind,
		Filename:       filename,
		MimeType:       strings.TrimSpace(h.Get(HeaderMime)),
		Size:           size,
		Mode:           mode,
		SyncSource:     NormalizeSyncSource(h.Get(HeaderSyncSource)),
		CreatedAt:      time.Now().Unix(),
	}, nil
}
