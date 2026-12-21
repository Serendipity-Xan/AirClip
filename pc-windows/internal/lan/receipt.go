//go:build windows || darwin

package lan

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	receiptHeader = "X-AirClip-Receipt"
	digestHeader  = "X-AirClip-SHA256"
)

var (
	receiptBatch  = regexp.MustCompile(`^b_[0-9a-f]{32}$`)
	receiptDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// StartReceiptServer installs receipt admission before opening a socket. A
// missing ledger must never expose an unprotected legacy startup window.
func StartReceiptServer(preferredPort int, cert *CertBundle, getConfig func() config.Config, ingestor TransferIngestor, dir string, stores ...*config.Store) (*Server, error) {
	s := new(Server)
	if err := s.EnableLANReceipts(dir); err != nil {
		return nil, errors.New("LAN receipt storage unavailable")
	}
	return s.start(preferredPort, cert, getConfig, ingestor, stores...)
}

// EnableLANReceipts opts this desktop receiver into v1. dir must outlive the
// receive cache. No filenames, credentials, device IDs or contents are stored.
func (s *Server) EnableLANReceipts(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("missing LAN receipt directory")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	book := &receiptBook{
		s: s, dir: root, gaps: make(map[string]*receiptGap), active: make(map[string]activeFiles),
		cancelFailed: make(map[string]struct{}),
	}
	rand.Read(book.restartKey[:])
	book.loadReceiveIndex()
	if !s.receipts.CompareAndSwap(nil, &receiptHooks{source: book, begin: book.begin, lookup: book.lookup, gap: book.controlGap, shutdown: book.shutdownGaps}) {
		return errors.New("LAN receipts already enabled")
	}
	return nil
}

type receiptBook struct {
	views        []*receiveBatch // guarded by gapMu
	restartKey   [32]byte
	closed       bool
	gapMu        sync.Mutex
	gaps         map[string]*receiptGap
	active       map[string]activeFiles // admitted same-batch bodies and multipart sessions
	cancelMu     sync.Mutex
	cancelFailed map[string]struct{}
	// An open reader on Windows may prevent MoveFileEx replacing the claim.
	mu  sync.RWMutex
	s   *Server
	dir string
}
type lanReceipt struct {
	*receiptBook
	view                       *receiveBatch
	nextGap                    string
	exclusive                  bool
	task                       *transfer.Task
	cancelRequested            atomic.Bool
	lastPublished              *protocol.TransferMeta
	cancelPath                 string
	admission                  *fileAdmission
	path, fingerprint, digest  string
	group                      [32]byte
	epoch, generation, version uint64
	from, to                   string
}

func (b *receiptBook) item(c config.Config, m protocol.TransferMeta, digest string) *lanReceipt {
	group := sha256.Sum256([]byte(c.Token))
	key := sha256.Sum256([]byte(fmt.Sprintf("lan1:%x:%d:%q:%q:%q:%d", group, c.ReceiptEpoch, m.FromDeviceID, m.ToDeviceID, m.BatchID, m.BatchIndex)))
	// Keep the claim path stable across identity changes (no replay), but
	// never report an old Mac peer's claim as this incarnation's receipt.
	// Existing Windows receipts use the original fingerprint unchanged.
	identity := sha256.Sum256([]byte(fmt.Sprintf("%x:%d:%d:%s", key, m.BatchTotal, m.Size, digest)))
	if runtime.GOOS == "darwin" {
		identity = sha256.Sum256([]byte(fmt.Sprintf("%x:%d", identity, c.LANPeerVersion(m.FromDeviceID))))
	}
	return &lanReceipt{
		receiptBook: b, path: filepath.Join(b.dir, hex.EncodeToString(key[:])),
		fingerprint: hex.EncodeToString(identity[:]), digest: digest, cancelPath: b.cancelPath(c, m),
		group: group, epoch: c.ReceiptEpoch, generation: c.GroupGeneration,
		from: m.FromDeviceID, to: m.ToDeviceID, version: c.LANPeerVersion(m.FromDeviceID),
	}
}

// Never consult Accept's remembered multi-file grant for a new v1 decision.
func (e *lanReceipt) check() error {
	if e.s.exiting.Load() {
		return errReceiptRoute
	}
	return e.checkRoute()
}

func (e *lanReceipt) checkRoute() error {
	c := e.s.getConfig()
	if c.GroupGeneration != e.generation || c.ReceiptEpoch != e.epoch || sha256.Sum256([]byte(c.Token)) != e.group || c.DeviceID != e.to || c.LANPeerVersion(e.from) != e.version || c.Hidden(e.from) || c.Routes[e.from].Conflict != 0 || c.Allowed(e.from)&config.Local == 0 {
		return errReceiptRoute
	}
	return nil
}

var requiredReceiptHeaders = []string{receiptHeader, digestHeader, protocol.HeaderFromID, protocol.HeaderToID, protocol.HeaderBatchID, protocol.HeaderBatchIndex, protocol.HeaderBatchTotal, protocol.HeaderSize}

func validReceipt(h http.Header, c config.Config, m protocol.TransferMeta) bool {
	if len(h.Values("Authorization")) != 1 {
		return false
	}
	for _, k := range requiredReceiptHeaders {
		if len(h.Values(k)) != 1 || h.Get(k) == "" || strings.TrimSpace(h.Get(k)) != h.Get(k) {
			return false
		}
	}
	return h.Get(receiptHeader) == "1" && receiptDigest.MatchString(h.Get(digestHeader)) && receiptBatch.MatchString(m.BatchID) && m.Kind != protocol.KindText &&
		m.FromDeviceID != c.DeviceID && m.ToDeviceID == c.DeviceID && len(m.FromDeviceID) <= 160 && len(m.ToDeviceID) <= 160 && utf8.ValidString(m.FromDeviceID) && utf8.ValidString(m.ToDeviceID) && !strings.ContainsRune(m.FromDeviceID, 0) &&
		m.Size >= 0 && strconv.FormatInt(m.Size, 10) == h.Get(protocol.HeaderSize) && strconv.Itoa(m.BatchTotal) == h.Get(protocol.HeaderBatchTotal) && strconv.Itoa(m.BatchIndex) == h.Get(protocol.HeaderBatchIndex)
}

func (b *receiptBook) begin(w http.ResponseWriter, r *http.Request, c config.Config, m protocol.TransferMeta) (receiptEntry, func(), bool) {
	h := r.Header
	legacy := len(h.Values(receiptHeader))+len(h.Values(digestHeader)) == 0
	if !legacy && (!validReceipt(h, c, m) || (r.URL.Path == "/api/v1/lan/push" && r.ContentLength >= 0 && r.ContentLength != m.Size)) {
		writeJSON(w, 400, protocol.ErrorResponse{Code: "INVALID_HEADERS"})
		return nil, nil, false
	}
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	if b.closed || b.s.exiting.Load() {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return nil, nil, false
	}
	if legacy {
		// Legacy accepts a missing/advisory To header; the effective
		// destination is always this listener, not the supplied hint.
		m.ToDeviceID = c.DeviceID
	}
	path := b.cancelPath(c, m)
	if b.rejectCancelled(w, path) {
		return nil, nil, false
	}
	marked := 0
	if path != "" {
		var err error
		marked, err = readBatchRecord(batchRecord(path), batchPrefix)
		if err != nil {
			writeJSON(w, 500, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
			return nil, nil, false
		}
	}
	restart := len(h.Values(restartHeader)) != 0
	if b.active[path].exclusive || (restart && (legacy || marked == 0)) ||
		(marked != 0 && (legacy || marked != m.BatchTotal || m.BatchIndex == 0 || (!restart && h.Get(previousHeader) == ""))) {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "GAP_CONFLICT"})
		return nil, nil, false
	}
	if legacy {
		if !b.legacyAllowed(c, m, h) {
			writeJSON(w, 409, protocol.ErrorResponse{Code: "GAP_CONFLICT"})
			return nil, nil, false
		}
		// Dropping both headers must not replay an already reserved v1 item.
		if receiptBatch.MatchString(m.BatchID) {
			if _, err := os.Stat(b.item(c, m, "").path); !errors.Is(err, os.ErrNotExist) {
				writeJSON(w, 409, protocol.ErrorResponse{Code: "RECEIPT_CONFLICT"})
				return nil, nil, false
			}
		}
		if path == "" {
			return nil, nil, true
		}
		return nil, b.trackFile(path, false).release, true
	}
	e := b.item(c, m, h.Get(digestHeader))
	if e.check() != nil {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return nil, nil, false
	}
	if !e.admitGap(c, m, h) {
		// Local cancel may have won the transfer registry lock after our probe.
		if !b.rejectCancelled(w, path) {
			writeJSON(w, 409, protocol.ErrorResponse{Code: "GAP_CONFLICT"})
		}
		return nil, nil, false
	}
	negotiated := restart || h.Get(gapHeader) != "" || h.Get(previousHeader) != ""
	if negotiated && marked == 0 && b.active[path].count == 0 {
		// Persist the fence before accepting any body, even on a crash in
		// the middle of the first claim. Never adopt an old first receipt.
		if m.BatchIndex != 0 || !noClaim(e.path) {
			writeJSON(w, 409, protocol.ErrorResponse{Code: "RECEIPT_CONFLICT"})
			return nil, nil, false
		}
		if err := writeBatchRecord(batchRecord(path), batchPrefix, m.BatchTotal); err != nil {
			writeJSON(w, 500, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
			return nil, nil, false
		}
	}
	// An exclusive claim survives interrupted writes and a crash between file
	// publication and confirmation. Never reclaim it merely because it is old.
	f, err := os.OpenFile(e.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "RECEIPT_CONFLICT"})
		return nil, nil, false
	}
	if err != nil || syncRecord(f, "pending:"+e.fingerprint) != nil {
		writeJSON(w, 500, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
		return nil, nil, false
	}
	if path == "" {
		return e, nil, true
	}
	e.indexClaim(c, m)
	e.admission = b.trackFile(path, negotiated)
	e.exclusive = b.active[path].exclusive
	return e, e.releaseFile, true
}

func syncRecord(f *os.File, data string) error {
	_, err := f.WriteString(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (e *lanReceipt) confirm() error {
	f, err := os.CreateTemp(filepath.Dir(e.path), ".confirm-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	prefix := "delivered:"
	if e.exclusive {
		prefix = sequencedDelivery
	}
	if err = syncRecord(f, prefix+e.fingerprint); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	err = moveReceipt(f.Name(), e.path, true)
	if err == nil && e.view != nil {
		e.view.saved.Add(1)
	}
	return err
}

func (b *receiptBook) lookup(w http.ResponseWriter, r *http.Request, oldID string) {
	w.Header().Set("Cache-Control", "no-store")
	method := http.MethodGet
	if oldID != "" {
		method = http.MethodPost
	}
	if r.Method != method {
		writeJSON(w, 405, protocol.ErrorResponse{Code: "METHOD_NOT_ALLOWED"})
		return
	}
	c, ok := b.s.authenticate(r)
	if !ok {
		writeJSON(w, 401, protocol.ErrorResponse{Code: "UNAUTHORIZED"})
		return
	}
	m, err := protocol.ParseTransferMetaFromHeaders(r.Header, protocol.ModeLAN)
	fields := 0
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-airclip-") {
			fields++
		}
	}
	if err != nil || !validReceipt(r.Header, c, m) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" || fields != len(requiredReceiptHeaders) {
		writeJSON(w, 400, protocol.ErrorResponse{Code: "INVALID_HEADERS"})
		return
	}
	e := b.item(c, m, r.Header.Get(digestHeader))
	if e.checkRoute() != nil {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return
	}
	b.mu.RLock()
	data, err := os.ReadFile(e.path)
	b.mu.RUnlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(w, 500, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
		return
	}
	if e.checkRoute() != nil {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "ROUTE_DISABLED"})
		return
	}
	result := map[string]any{"ok": true, "from_id": e.from, "to_id": e.to, "batch_id": m.BatchID, "batch_index": m.BatchIndex, "batch_total": m.BatchTotal, "bytes": m.Size, "sha256": e.digest}
	if string(data) == "pending:"+e.fingerprint {
		// Only an exact existing claim can attest to cancellation. It says
		// nothing about publication, and must never authorize a resume.
		if stopped, _ := b.describeCancellation(e, m.BatchTotal, result); stopped {
			if oldID == "" {
				result["state"] = "unknown"
				writeJSON(w, 200, result)
				return
			}
		} else if e.partial(r.Context(), oldID, result) {
			writeJSON(w, 200, result)
			return
		}
	}
	if oldID != "" {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "DELIVERY_UNCONFIRMED"})
		return
	}
	switch string(data) {
	case "delivered:" + e.fingerprint, sequencedDelivery + e.fingerprint:
		result["state"] = "delivered"
		b.describeGap(c, e, m, strings.HasPrefix(string(data), sequencedDelivery), result)
		writeJSON(w, 200, result)
	case "", "pending:" + e.fingerprint:
		writeJSON(w, 200, map[string]any{"ok": true, "state": "unknown"})
	default:
		writeJSON(w, 409, protocol.ErrorResponse{Code: "RECEIPT_CONFLICT"})
	}
}

// Stage streams even for simple sinks: no unverified bytes reach Ingest.
func (e *lanReceipt) push(m protocol.TransferMeta, r io.Reader, cancelled func() error) error {
	if tracker, ok := e.s.ingestor.(protocol.ReceiveTracker); ok {
		defer tracker.BeginReceive(m)()
	}
	var f *os.File
	var path string
	var err error
	if cache, ok := e.s.ingestor.(CachedFileIngestor); ok {
		f, path, err = cache.CreateCacheFile(m.BatchID, m.Filename)
	} else {
		f, err = os.CreateTemp("", "airclip-lan-*")
		if err == nil {
			path = f.Name()
		}
	}
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(f, h), r, make([]byte, 256*1024))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n != m.Size {
		_ = os.Remove(path)
		if err != nil {
			return err
		}
		return errReceiptMismatch
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return e.publish(m, path, sum, cancelled)
}

func (e *lanReceipt) publish(m protocol.TransferMeta, path string, sum [32]byte, cancelled func() error) error {
	defer os.Remove(path)
	if hex.EncodeToString(sum[:]) != e.digest {
		return errReceiptMismatch
	}
	check := func() error {
		if err := cancelled(); err != nil {
			return err
		}
		return e.check()
	}
	if err := check(); err != nil {
		return err
	}
	// Only negotiated, digest-verified LAN files extend the batch clipboard
	// window. Old multipart and other transports keep their normal timeout.
	if sink, ok := e.s.ingestor.(interface {
		IngestLANReceiptFile(protocol.TransferMeta, string, int64, [32]byte, func() error) error
	}); ok {
		if err := sink.IngestLANReceiptFile(m, path, m.Size, sum, check); err != nil {
			return err
		}
	} else if sink, ok := e.s.ingestor.(protocol.VerifiedFileIngestor); ok {
		if err := sink.IngestVerifiedFile(m, path, m.Size, sum, check); err != nil {
			return err
		}
	} else {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		n, err := e.s.ingestor.Ingest(m, f)
		_ = f.Close()
		if err != nil {
			return err
		}
		if n != m.Size {
			return errReceiptMismatch
		}
	}
	if !e.exclusive {
		return e.confirm()
	}
	e.lastPublished = &m
	// Keep a delivered lookup and the next admission behind the same handoff.
	e.gapMu.Lock()
	defer e.gapMu.Unlock()
	if err := e.confirm(); err != nil {
		return err
	}
	if e.task != nil {
		// Finish and whole-cancel serialize in the task registry. A cancel
		// that won during publication still blocks all later files.
		e.task.Finish(true)
		if e.cancelRequested.Load() {
			return nil
		}
	}
	if e.nextGap != "" {
		e.openGap(m)
	}
	return nil
}
