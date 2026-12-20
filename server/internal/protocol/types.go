package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const Version = "1.8.0"

// HTTP headers defined by PROTOCOL.md.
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
	HeaderTransferID = "X-AirClip-Transfer-Id"
	HeaderMode       = "X-AirClip-Mode"
	HeaderSyncSource = "X-AirClip-Sync-Source"
	HeaderChunkSize  = "X-AirClip-Chunk-Size"
	HeaderChunkCount = "X-AirClip-Chunk-Count"
	HeaderMessage    = "X-AirClip-Message"
	HeaderStorage    = "X-AirClip-Storage"
	HeaderPermit     = "X-AirClip-Permit"
	HeaderReceipt    = "X-AirClip-Receipt"
	ReceiptCommitV1  = "commit-v1"
)

// Error codes defined by PROTOCOL.md, P2P_PROTOCOL.md and server conventions.
const (
	ErrCodeUnauthorized           = "UNAUTHORIZED"
	ErrCodeBadRequest             = "BAD_REQUEST"
	ErrCodeTargetNotFound         = "TARGET_NOT_FOUND"
	ErrCodeTargetOffline          = "TARGET_OFFLINE"
	ErrCodeTargetOfflineTooLarge  = "TARGET_OFFLINE_TOO_LARGE"
	ErrCodeOfflineQuotaFull       = "OFFLINE_QUOTA_FULL"
	ErrCodeStorageConsentRequired = "STORAGE_CONSENT_REQUIRED"
	ErrCodeDeliveryUnconfirmed    = "DELIVERY_UNCONFIRMED"
	ErrCodeStoragePermitLimit     = "STORAGE_PERMIT_LIMIT"
	ErrCodeReceiverTimeout        = "RECEIVER_TIMEOUT"
	ErrCodeP2PTimeout             = "P2P_TIMEOUT"
	ErrCodeClipboardTimeout       = "CLIPBOARD_TIMEOUT"
	ErrCodeTransferNotFound       = "TRANSFER_NOT_FOUND"
	ErrCodeTransferInProgress     = "TRANSFER_IN_PROGRESS"
	ErrCodeStreamAborted          = "STREAM_ABORTED"
	ErrCodeInternal               = "INTERNAL_ERROR"
)

// Transfer modes.
const (
	ModeLAN     = "lan"
	ModeP2P     = "p2p"
	ModeStream  = "stream"
	ModeOffline = "offline"
)

// Transfer kinds.
const (
	KindImage = "image"
	KindVideo = "video"
	KindFile  = "file"
	KindText  = "text"
)

// Transfer sync sources (v1.1).
const (
	SyncSourceShare     = "share"
	SyncSourceClipboard = "clipboard"
)

// DeviceInfo represents a peer device node in the AirClip cluster.
type DeviceInfo struct {
	DeviceID  string   `json:"device_id"`
	Name      string   `json:"name"`
	Platform  string   `json:"platform"`
	Online    bool     `json:"online"`
	LanAddrs  []string `json:"lan_addrs"`
	LanCertFP string   `json:"lan_cert_fp"`
	LastSeen  int64    `json:"last_seen"`
}

// TransferMeta describes a single item in a transfer batch.
type TransferMeta struct {
	TransferID     string `json:"transfer_id"`
	BatchID        string `json:"batch_id"`
	BatchIndex     int    `json:"batch_index"`
	BatchTotal     int    `json:"batch_total"`
	FromDeviceID   string `json:"from_device_id"`
	FromDeviceName string `json:"from_device_name"`
	ToDeviceID     string `json:"to_device_id"`
	Kind           string `json:"kind"`
	Filename       string `json:"filename"`
	MimeType       string `json:"mime_type"`
	Size           int64  `json:"size"`
	Mode           string `json:"mode"`
	SyncSource     string `json:"sync_source,omitempty"`
	CreatedAt      int64  `json:"created_at"`
}

// HealthResponse is returned by GET /api/v1/health.
type HealthResponse struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
}

// RegisterDeviceRequest is the payload for POST /api/v1/devices/register.
type RegisterDeviceRequest struct {
	DeviceID  string   `json:"device_id"`
	Name      string   `json:"name"`
	Platform  string   `json:"platform"`
	LanAddrs  []string `json:"lan_addrs"`
	LanCertFP string   `json:"lan_cert_fp"`
}

// DevicesResponse is returned by POST /api/v1/devices/register and GET /api/v1/devices.
type DevicesResponse struct {
	OK      bool         `json:"ok"`
	Devices []DeviceInfo `json:"devices"`
}

// RelayAuthorizeResponse grants one relay attempt, optionally restricted to streaming.
type RelayAuthorizeResponse struct {
	OK         bool   `json:"ok"`
	Permit     string `json:"permit"`
	OnlineOnly bool   `json:"online_only,omitempty"`
}

// RelayPushResponse is returned by POST /api/v1/relay/push on 200 or 202.
type RelayPushResponse struct {
	OK         bool   `json:"ok"`
	TransferID string `json:"transfer_id"`
	Mode       string `json:"mode"`
	Bytes      int64  `json:"bytes"`
	Delivered  bool   `json:"delivered,omitempty"`
}

// RelayPendingResponse is returned by GET /api/v1/relay/pending.
type RelayPendingResponse struct {
	OK    bool           `json:"ok"`
	Items []TransferMeta `json:"items"`
}

// AckResponse is returned by DELETE /api/v1/relay/ack/{transfer_id}.
type AckResponse struct {
	OK bool `json:"ok"`
}

// P2POfferRequest is the payload for POST /api/v1/p2p/offer.
type P2POfferRequest struct {
	SessionID    string   `json:"session_id"`
	FromDeviceID string   `json:"from_device_id"`
	ToDeviceID   string   `json:"to_device_id"`
	Candidates   []string `json:"candidates"`
}

// P2POfferResponse is returned by POST /api/v1/p2p/offer on 200 OK.
type P2POfferResponse struct {
	OK         bool     `json:"ok"`
	SessionID  string   `json:"session_id"`
	Candidates []string `json:"candidates"`
}

// MultipartInitResponse is returned by POST /api/v1/relay/multipart/init.
type MultipartInitResponse struct {
	OK         bool   `json:"ok"`
	TransferID string `json:"transfer_id"`
	Mode       string `json:"mode"`
	ChunkSize  int64  `json:"chunk_size"`
	ChunkCount int    `json:"chunk_count"`
}

// MultipartChunkResponse is returned by PUT /api/v1/relay/multipart/{transfer_id}/{chunk_index}.
type MultipartChunkResponse struct {
	OK         bool  `json:"ok"`
	ChunkIndex int   `json:"chunk_index"`
	Bytes      int64 `json:"bytes"`
}

// ErrorResponse is the standard error JSON envelope.
type ErrorResponse struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// ServerConfigResponse is returned by GET/PUT /api/v1/server/config.
type ServerConfigResponse struct {
	OK                   bool  `json:"ok"`
	MaxOfflineMB         int64 `json:"max_offline_mb"`
	MinOfflineMB         int64 `json:"min_offline_mb"`
	MaxOfflineFileBytes  int64 `json:"max_offline_file_bytes"`
	MaxOfflineTotalBytes int64 `json:"max_offline_total_bytes"`
	OfflineTTLSeconds    int64 `json:"offline_ttl_seconds"`
}

// ServerConfigUpdateRequest is the payload for PUT /api/v1/server/config.
type ServerConfigUpdateRequest struct {
	OfflineTTLSeconds int64 `json:"offline_ttl_seconds,omitempty"`
	MaxOfflineMB      int64 `json:"max_offline_mb"`
	MaxOfflineTotalMB int64 `json:"max_offline_total_mb,omitempty"`
}

// ClipboardPullRequest is the payload for POST /api/v1/clipboard/pull.
type ClipboardPullRequest struct {
	FromDeviceID string `json:"from_device_id"`
	ToDeviceID   string `json:"to_device_id"`
}

// WSClipboardPullRequestMessage asks an online peer to read its current clipboard and post it back.
type WSClipboardPullRequestMessage struct {
	ConsentMS    int    `json:"consent_ms,omitempty"`
	Type         string `json:"type"`
	RequestID    string `json:"request_id"`
	FromDeviceID string `json:"from_device_id"`
	ToDeviceID   string `json:"to_device_id"`
}

// WSClientMessage covers inbound WebSocket signaling frames (hello, update_lan, p2p_answer).
type WSClientMessage struct {
	Type       string   `json:"type"`
	DeviceID   string   `json:"device_id,omitempty"`
	Name       string   `json:"name,omitempty"`
	Platform   string   `json:"platform,omitempty"`
	LanAddrs   []string `json:"lan_addrs,omitempty"`
	LanCertFP  string   `json:"lan_cert_fp,omitempty"`
	SessionID  string   `json:"session_id,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
}

// WSWelcomeMessage is sent after receiving a valid hello frame.
type WSWelcomeMessage struct {
	Type         string         `json:"type"`
	Devices      []DeviceInfo   `json:"devices"`
	PendingItems []TransferMeta `json:"pending_items"`
}

// WSDevicesUpdatedMessage is broadcast whenever the device list changes.
type WSDevicesUpdatedMessage struct {
	Type    string       `json:"type"`
	Devices []DeviceInfo `json:"devices"`
}

// WSIncomingTransferMessage notifies an online target of a live stream transfer.
type WSIncomingTransferMessage struct {
	Type     string       `json:"type"`
	Transfer TransferMeta `json:"transfer"`
}

// WSP2POfferMessage notifies an online target of an incoming P2P hole-punching offer.
type WSP2POfferMessage struct {
	Type         string   `json:"type"`
	SessionID    string   `json:"session_id"`
	FromDeviceID string   `json:"from_device_id"`
	Candidates   []string `json:"candidates"`
}

// IsValidKind checks whether kind is one of the protocol-defined transfer kinds.
func IsValidKind(kind string) bool {
	switch kind {
	case KindImage, KindVideo, KindFile, KindText:
		return true
	default:
		return false
	}
}

// IsValidSyncSource checks whether source is one of the protocol-defined sync sources.
func IsValidSyncSource(source string) bool {
	switch source {
	case SyncSourceShare, SyncSourceClipboard:
		return true
	default:
		return false
	}
}

// IsSafeID ensures IDs used in paths and filenames contain only safe characters.
func IsSafeID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// NewID generates a random ID with the given prefix (e.g. "tr_", "b_").
func NewID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "fallback"
	}
	return prefix + hex.EncodeToString(b[:])
}

// DecodeFilename preserves literal '+' from legacy desktop PathEscape senders.
// Android and newer desktop senders encode '+' as %2B and spaces as %20.
func DecodeFilename(raw string) string {
	if v, err := url.PathUnescape(raw); err == nil {
		return v
	}
	return raw
}

// DecodeHeaderValue decodes UTF-8 URL-encoded header values produced by either
// QueryEscape (spaces as '+') or PathEscape (spaces as '%20').
func DecodeHeaderValue(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "%20") {
		if v, err := url.PathUnescape(raw); err == nil {
			return v
		}
		if v, err := url.QueryUnescape(raw); err == nil {
			return v
		}
		return raw
	}
	if v, err := url.QueryUnescape(raw); err == nil {
		return v
	}
	if v, err := url.PathUnescape(raw); err == nil {
		return v
	}
	return raw
}

// EncodeHeaderValue percent-encodes a UTF-8 string so both QueryUnescape and
// PathUnescape decode it identically (spaces as %20, literal '+' as %2B).
func EncodeHeaderValue(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// WriteTransferHeaders populates response headers for GET /api/v1/relay/pull/{transfer_id}.
func WriteTransferHeaders(h http.Header, meta TransferMeta) {
	mimeType := meta.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	h.Set("Content-Type", mimeType)
	h.Set("Cache-Control", "no-store")
	h.Set(HeaderTransferID, meta.TransferID)
	h.Set(HeaderFromID, meta.FromDeviceID)
	h.Set(HeaderFromName, EncodeHeaderValue(meta.FromDeviceName))
	h.Set(HeaderToID, meta.ToDeviceID)
	h.Set(HeaderBatchID, meta.BatchID)
	h.Set(HeaderBatchIndex, strconv.Itoa(meta.BatchIndex))
	h.Set(HeaderBatchTotal, strconv.Itoa(meta.BatchTotal))
	h.Set(HeaderKind, meta.Kind)
	h.Set(HeaderFilename, EncodeHeaderValue(meta.Filename))
	h.Set(HeaderMime, mimeType)
	h.Set(HeaderSize, strconv.FormatInt(meta.Size, 10))
	h.Set(HeaderMode, meta.Mode)
	syncSource := meta.SyncSource
	if syncSource == "" {
		syncSource = SyncSourceShare
	}
	h.Set(HeaderSyncSource, syncSource)
	if meta.Size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	}
}
