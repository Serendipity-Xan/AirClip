package receiver

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	DefaultInactivityTimeout = 15 * time.Second
	maxTextPayloadBytes      = 16 * 1024 * 1024 // 16 MiB text guard
)

// DeliveryEvent describes a completed clipboard write for notifications/logging.
type DeliveryEvent struct {
	BatchID        string
	TransferIDs    []string
	FromDeviceID   string
	FromDeviceName string
	Mode           string // "lan" | "p2p" | "stream" | "offline"
	SyncSource     string // "share" | "clipboard"
	Count          int
	Kind           string // "text" | "image" | "video" | "file" | "mixed"
	WrittenAs      string // "text" | "bitmap" | "files"
	Partial        bool
	Paths          []string
	TextPreview    string
	HistoryText    string `json:"-"` // Manual transfer only. Never include this in a notification.
	Err            error
}

type receivedItem struct {
	meta       protocol.TransferMeta
	path       string
	text       string
	bytes      int64
	check      func() error
	digest     [sha256.Size]byte
	lanReceipt bool
}

// Aggregator buffers incoming transfers, manages atomic vs immediate batch delivery,
// writes to the clipboard, and triggers asynchronous cache cleanup.
type Aggregator struct {
	cache                *CacheManager
	clip                 clipboard.Writer
	echoGuard            *clipboard.EchoGuard
	getConfig            func() config.Config
	inactivityTimeout    time.Duration
	lanBatchGap          time.Duration
	onDelivered          func(DeliveryEvent)
	onPublished          func(protocol.TransferMeta, string, string)
	onDuplicate          func(protocol.TransferMeta)
	batchActive          func(peer, batch string) bool
	groupLock            sync.Locker
	clipboardForDelivery func(DeliveryEvent) clipboard.Writer

	mu         sync.Mutex
	closed     bool
	generation uint64
	batches    map[batchKey]*pendingBatch
	active     map[batchKey]int
	cleanupCh  chan struct{}
	stopCh     chan struct{}
	wg         sync.WaitGroup
}

// AggregatorOptions configures an Aggregator.
type AggregatorOptions struct {
	Cache             *CacheManager
	Clipboard         clipboard.Writer
	EchoGuard         *clipboard.EchoGuard
	GetConfig         func() config.Config
	InactivityTimeout time.Duration
	// LANBatchGap optionally extends the atomic clipboard wait between
	// receipt-verified LAN files. Zero preserves the regular inactivity timer.
	LANBatchGap time.Duration
	OnDelivered func(DeliveryEvent)
	// OnPublished reports the actual, collision-free path before batch clipboard delivery.
	OnPublished func(protocol.TransferMeta, string, string)
	// OnDuplicate suppresses a redundant history entry for an acknowledged retry.
	OnDuplicate func(protocol.TransferMeta)
	BatchActive func(peer, batch string) bool
	// Use the store's read lock to serialize the final generation check and
	// clipboard commit with group changes. Callbacks must not mutate the store.
	GroupLock            sync.Locker
	ClipboardForDelivery func(DeliveryEvent) clipboard.Writer
}

// NewAggregator creates and starts a new Aggregator.
func NewAggregator(opts AggregatorOptions) *Aggregator {
	timeout := opts.InactivityTimeout
	if timeout <= 0 {
		timeout = DefaultInactivityTimeout
	}
	a := &Aggregator{
		cache:                opts.Cache,
		clip:                 opts.Clipboard,
		echoGuard:            opts.EchoGuard,
		getConfig:            opts.GetConfig,
		inactivityTimeout:    timeout,
		lanBatchGap:          opts.LANBatchGap,
		onDelivered:          opts.OnDelivered,
		onPublished:          opts.OnPublished,
		onDuplicate:          opts.OnDuplicate,
		batchActive:          opts.BatchActive,
		groupLock:            opts.GroupLock,
		clipboardForDelivery: opts.ClipboardForDelivery,
		batches:              make(map[batchKey]*pendingBatch),
		active:               make(map[batchKey]int),
		cleanupCh:            make(chan struct{}, 1),
		stopCh:               make(chan struct{}),
	}

	a.wg.Add(1)
	go a.cleanupLoop()
	// Trigger startup cleanup asynchronously.
	a.TriggerCleanup()
	return a
}

// TriggerCleanup schedules an asynchronous cache retention cleanup.
func (a *Aggregator) TriggerCleanup() {
	select {
	case a.cleanupCh <- struct{}{}:
	default:
	}
}

func (a *Aggregator) cleanupLoop() {
	defer a.wg.Done()
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-a.stopCh:
			return
		case <-a.cleanupCh:
		case now := <-ticker.C:
			a.expireReceipts(now)
		}
		cfg := a.getConfig()
		if a.cache == nil {
			continue
		}
		if a.cache.sessions != nil {
			// Zero limits mean a manual sweep, never an automatic one.
			if cfg.CacheRetentionDays > 0 && cfg.CacheMaxMB > 0 {
				_, _ = a.cache.PruneStaging(cfg.CacheRetentionDays, cfg.CacheMaxMB, time.Now())
			}
		} else if cfg.ReceiveDir == "" {
			_, _ = a.cache.Cleanup(cfg.CacheRetentionDays, cfg.CacheMaxMB, time.Now())
		}
	}
}

// Close stops background workers and cancels pending batch timers.
func (a *Aggregator) Close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	for id, b := range a.batches {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(a.batches, id)
	}
	a.mu.Unlock()

	close(a.stopCh)
	a.wg.Wait()
}

// Ingest reads one incoming transfer stream (from LAN or VPS Relay), saves files to cache,
// and routes it through atomic or immediate clipboard delivery.
func (a *Aggregator) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	return a.IngestChecked(meta, r, nil)
}

// IngestChecked revalidates an admitted session at the final commit, under
// the same group lock as verified file publication. check must not do I/O.
func (a *Aggregator) IngestChecked(meta protocol.TransferMeta, r io.Reader, check func() error) (int64, error) {
	meta, err := a.admit(meta)
	if err != nil {
		return 0, err
	}
	defer a.BeginReceive(meta)()
	item := receivedItem{meta: meta, check: check}
	// Previously accepted streams need only be hashed. Concurrent first
	// arrivals can both stage, but still serialize at the final receipt check.
	if a.hasReceipt(meta) {
		h := sha256.New()
		if meta.Kind == protocol.KindText {
			r = io.LimitReader(r, maxTextPayloadBytes+1)
		}
		item.bytes, err = io.Copy(h, r)
		if err != nil {
			return item.bytes, err
		}
		h.Sum(item.digest[:0])
		return item.bytes, a.commit(item)
	}

	if meta.Kind == protocol.KindText {
		limited := io.LimitReader(r, maxTextPayloadBytes+1)
		raw, err := io.ReadAll(limited)
		if err != nil {
			return int64(len(raw)), fmt.Errorf("read text payload: %w", err)
		}
		if len(raw) > maxTextPayloadBytes {
			return int64(len(raw)), fmt.Errorf("text payload exceeds %d bytes", maxTextPayloadBytes)
		}
		item.digest = sha256.Sum256(raw)
		item.text = string(raw)
		item.bytes = int64(len(raw))
		// Preserve text as a file for multi-item batches and when automatic copy is off.
		if meta.BatchTotal > 1 || a.getConfig().DisableClipboardWrite {
			fname := meta.Filename
			if fname == "" {
				fname = "clipboard.txt"
			}
			if meta.BatchTotal == 1 {
				fname = time.Now().Format("AirClip-20060102-150405.txt")
			}
			item.meta.Filename = fname
			item.path, _, err = a.stage(strings.NewReader(item.text))
			if err != nil {
				return item.bytes, err
			}
		}
	} else {
		h := sha256.New()
		p, n, err := a.stage(io.TeeReader(r, h))
		h.Sum(item.digest[:0])
		if err != nil {
			return n, err
		}
		item.path = p
		item.bytes = n
	}

	if err := a.commit(item); err != nil {
		if item.path != "" {
			_ = os.Remove(item.path)
		}
		return item.bytes, err
	}
	return item.bytes, nil
}

// CreateRelayTemp keeps partial downloads outside the published batch folders.
func (a *Aggregator) CreateRelayTemp() (*os.File, error) {
	return os.CreateTemp(a.cache.Root(), "relay-*.part")
}

// IngestRelayFile moves a verified, closed temporary file exactly once, even
// when the user's destination is the normal batch cache.
func (a *Aggregator) IngestRelayFile(meta protocol.TransferMeta, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != meta.Size {
		return fmt.Errorf("中转文件大小不符，预期 %d 字节", meta.Size)
	}
	return a.IngestCachedFile(meta, path, meta.Size)
}

// CreateCacheFile creates a streaming file in the underlying CacheManager for direct chunked writers (such as P2P).
func (a *Aggregator) CreateCacheFile(batchID, filename string) (*os.File, string, error) {
	f, err := os.CreateTemp(a.cache.Root(), "incoming-*.part")
	if err != nil {
		return nil, "", err
	}
	return f, f.Name(), nil
}

// IngestVerifiedFile reuses the transport's local digest. It is never taken
// from peer-supplied metadata or headers.
func (a *Aggregator) IngestVerifiedFile(meta protocol.TransferMeta, path string, size int64, digest [32]byte, check func() error) error {
	return a.ingestVerifiedFile(meta, path, size, digest, check, false)
}

func (a *Aggregator) ingestVerifiedFile(meta protocol.TransferMeta, path string, size int64, digest [32]byte, check func() error, lanReceipt bool) error {
	meta, err := a.admit(meta)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return fmt.Errorf("接收文件大小不符，预期 %d 字节", size)
	}
	return a.commit(receivedItem{meta: meta, path: path, bytes: size, digest: digest, check: check, lanReceipt: lanReceipt})
}

// IngestCachedFile delivers an already-verified file saved in CacheManager through the exact same
// atomic/immediate batch aggregation and clipboard delivery pipeline as Ingest without copying it twice.
func (a *Aggregator) IngestCachedFile(meta protocol.TransferMeta, absPath string, size int64) error {
	meta, err := a.admit(meta)
	if err != nil {
		return err
	}
	defer a.BeginReceive(meta)()
	item := receivedItem{meta: meta, path: absPath, bytes: size}
	f, err := os.Open(absPath)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("接收文件大小不符，预期 %d 字节", size)
	}
	h.Sum(item.digest[:0])
	return a.commit(item)
}

func (a *Aggregator) deliverItems(batchID string, items []receivedItem, partial bool) {
	if len(items) == 0 {
		return
	}

	sort.SliceStable(items, func(i, j int) bool {
		return items[i].meta.BatchIndex < items[j].meta.BatchIndex
	})

	cfg := a.getConfig()
	first := items[0]
	event := DeliveryEvent{
		BatchID:        batchID,
		FromDeviceID:   first.meta.FromDeviceID,
		FromDeviceName: first.meta.FromDeviceName,
		Mode:           first.meta.Mode,
		SyncSource:     first.meta.SyncSource,
		Count:          len(items),
		Kind:           summarizeKinds(items),
		Partial:        partial,
	}
	for _, item := range items {
		event.TransferIDs = append(event.TransferIDs, item.meta.TransferID)
	}
	clip := a.clip
	if a.clipboardForDelivery != nil {
		clip = a.clipboardForDelivery(event)
	}

	// Platforms with a custom clipboard provider handle their own pull and copy policy.
	saveOnly := cfg.DisableClipboardWrite && a.clipboardForDelivery == nil
	if len(items) == 1 && first.meta.Kind == protocol.KindText {
		event.WrittenAs = "text"
		if !protocol.ContainsPairingMaterial(first.text, cfg.Token) {
			event.TextPreview = previewText(first.text, 60)
			if event.SyncSource == protocol.SyncSourceShare {
				event.HistoryText = first.text
			}
		}
		if saveOnly {
			event.WrittenAs = "saved"
			if first.path != "" {
				event.Paths = []string{first.path}
			}
		} else if first.path != "" && cfg.DisableClipboardWrite {
			event.WrittenAs = "files"
			event.Paths = []string{first.path}
		} else {
			a.echoGuard.Suppress(clipboard.HashText(first.text))
			event.Err = clip.WriteText(first.text)
		}
	} else if saveOnly {
		event.WrittenAs = "saved"
		for _, item := range items {
			if item.path != "" {
				event.Paths = append(event.Paths, item.path)
			}
		}
	} else if len(items) == 1 && first.meta.Kind == protocol.KindImage && cfg.SingleImageMode == config.SingleImageBitmap {
		event.Paths = []string{first.path}
		if err := a.writeImage(clip, first.path); err == nil {
			event.WrittenAs = "bitmap"
		} else {
			// Keep the original file available even if the native decoder rejects it.
			event.WrittenAs = "files"
			a.echoGuard.Suppress(clipboard.HashFiles(event.Paths))
			event.Err = clip.WriteFiles(event.Paths)
		}
	} else {
		paths := make([]string, 0, len(items))
		for _, it := range items {
			p := it.path
			if p == "" && it.meta.Kind == protocol.KindText {
				saved, err := a.cache.SaveBytes(batchID, it.meta.Filename, []byte(it.text))
				if err == nil {
					p = saved
				}
			}
			if p != "" {
				paths = append(paths, p)
			}
		}
		event.Paths = paths
		event.WrittenAs = "files"
		a.echoGuard.Suppress(clipboard.HashFiles(paths))
		event.Err = clip.WriteFiles(paths)
	}

	if a.onDelivered != nil {
		a.onDelivered(event)
	}
	// Deliveries never add bytes to old staging sessions. The startup and
	// hourly sweeps cover them without rescanning on every clipboard write.
	if a.cache != nil && a.cache.sessions == nil {
		a.TriggerCleanup()
	}
}

func (a *Aggregator) writeImage(clip clipboard.Writer, path string) error {
	if native, ok := clip.(clipboard.ImageFileWriter); ok {
		return native.WriteImageFile(path)
	}
	imgBytes, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	a.echoGuard.Suppress(clipboard.HashImageBytes(imgBytes))
	return clip.WriteImageDIB(imgBytes)
}

func summarizeKinds(items []receivedItem) string {
	if len(items) == 0 {
		return protocol.KindFile
	}
	kind := items[0].meta.Kind
	for _, it := range items[1:] {
		if it.meta.Kind != kind {
			return "mixed"
		}
	}
	return kind
}

func previewText(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

// FormatNotification formats a user-friendly Chinese tray notification for a DeliveryEvent.
func FormatNotification(ev DeliveryEvent) (title, body string) {
	from := ev.FromDeviceName
	if from == "" {
		from = "其他设备"
	}
	route := "公网加速中转"
	switch ev.Mode {
	case protocol.ModeLAN:
		route = "局域网直连"
	case protocol.ModeP2P:
		route = "P2P 国内直连"
	case protocol.ModeOffline:
		route = "离线暂存"
	case protocol.ModeStream:
		route = "公网加速中转"
	}

	if ev.Err != nil {
		return "AirClip 剪贴板写入失败", fmt.Sprintf("收到来自 %s 的内容（%s），但写入剪贴板失败：%v", from, route, ev.Err)
	}

	if ev.WrittenAs == "saved" {
		if !ev.Partial {
			if len(ev.Paths) != ev.Count {
				return "AirClip 已收到内容", "未写入剪贴板，请核对本机记录"
			}
			return "AirClip 已保存收件", fmt.Sprintf("来自 %s 的 %d 项已保存（%s），未写入剪贴板", from, ev.Count, route)
		}
		return "AirClip 已保存部分文件", fmt.Sprintf("来自 %s 的 %d 项已保存（%s），未写入剪贴板", from, ev.Count, route)
	}
	if ev.WrittenAs == "text" {
		if ev.TextPreview != "" {
			return "AirClip 已写入文本", fmt.Sprintf("收到来自 %s 的文本（%s）：%s", from, route, ev.TextPreview)
		}
		return "AirClip 已写入文本", fmt.Sprintf("收到来自 %s 的文本（%s），已写入剪贴板", from, route)
	}

	if ev.Count == 1 && ev.Kind == protocol.KindImage {
		if ev.WrittenAs == "bitmap" {
			return "AirClip 已写入图片", fmt.Sprintf("收到来自 %s 的 1 张图片（%s），已写入位图可直接 Ctrl+V", from, route)
		}
		return "AirClip 已写入图片文件", fmt.Sprintf("收到来自 %s 的 1 张图片（%s），已按文件写入剪贴板", from, route)
	}

	unit := "个文件"
	switch ev.Kind {
	case protocol.KindImage:
		unit = "张图片"
	case protocol.KindVideo:
		unit = "个视频"
	}
	partialSuffix := ""
	if ev.Partial {
		partialSuffix = "（部分超时代收）"
	}
	return "AirClip 已写入剪贴板", fmt.Sprintf("收到来自 %s 的 %d %s（%s）%s，已写入剪贴板", from, ev.Count, unit, route, partialSuffix)
}
