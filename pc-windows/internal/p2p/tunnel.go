package p2p

import (
	"bufio"
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	socketBufferBytes        = 4 * 1024 * 1024 // 4 MiB OS UDP buffers for high-speed 256-pkt bursts
	defaultPunchInterval     = 80 * time.Millisecond
	defaultPunchTimeout      = 2 * time.Second
	defaultInactivityTimeout = 15 * time.Second
	defaultOfferHTTPTimeout  = 3 * time.Second
	fileStartRetryInterval   = 150 * time.Millisecond
	fileStartTimeout         = 2500 * time.Millisecond
	fileEndRetryInterval     = 150 * time.Millisecond
	fileEndTimeout           = 10 * time.Second
	sackMaxInterval          = 15 * time.Millisecond
	sackPacketThreshold      = 8
	initialCWND              = 64
	minCWND                  = 32
	minRTO                   = 60 * time.Millisecond
	maxRTO                   = 500 * time.Millisecond
	initialRTO               = 150 * time.Millisecond
	recvWriteBufSize         = 256 * 1024
	maxTextReceiveBytes      = 16 * 1024 * 1024
)

// TransferIngestor matches relay.TransferIngestor for delivering completed items.
type TransferIngestor interface {
	Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error)
}

// CachedFileIngestor is an optional fast-path interface implemented by *receiver.Aggregator
// so P2P streams directly into CacheManager without double-copying large files.
type CachedFileIngestor interface {
	CreateCacheFile(batchID, filename string) (*os.File, string, error)
	IngestCachedFile(meta protocol.TransferMeta, absPath string, size int64) error
}

// SendItem describes one file or text item to transmit over a P2P tunnel.
type SendItem struct {
	Task       *transfer.Task
	BatchID    string
	BatchIndex int
	BatchTotal int
	Kind       string
	Filename   string
	MimeType   string
	Size       int64
	SyncSource string
	OpenBody   func() (io.ReadCloser, error)
}

// SendBatchOptions configures an initiator P2P batch transfer.
type SendBatchOptions struct {
	GroupGeneration   *uint64
	Check             func() error // Optional caller-specific permission check at each transfer boundary.
	Store             *config.Store
	ServerURL         string
	Token             string
	FromDeviceID      string
	FromDeviceName    string
	ToDeviceID        string
	Items             []SendItem
	SetupDeadline     time.Time // Optional absolute cutoff through authenticated UDP punch only.
	trace             *sessionTrace
	HTTPClient        *http.Client
	STUNServers       []string // nil uses DefaultSTUNServers; empty non-nil skips STUN
	STUNTimeout       time.Duration
	IncludeLoopback   bool
	ExtraCandidates   []string
	PunchTimeout      time.Duration
	InactivityTimeout time.Duration
	OfferHTTPTimeout  time.Duration
	Logf              func(format string, args ...any)
}

// BatchResult summarizes a completed initiator P2P batch transfer.
type BatchResult struct {
	SessionID string
	Mode      string
	Bytes     int64
	Count     int
}

// OfferOptions configures a responder P2P session triggered by a WS p2p_offer.
type OfferOptions struct {
	GroupGeneration   *uint64 // Local generation of the authenticated signalling connection.
	Store             *config.Store
	GetConfig         func() config.Config
	ControlURL        string
	SessionID         string
	Token             string
	FromDeviceID      string
	RemoteCandidates  []string
	SendAnswer        func(sessionID string, candidates []string) error
	Ingestor          TransferIngestor
	STUNServers       []string // nil uses DefaultSTUNServers; empty non-nil skips STUN
	STUNTimeout       time.Duration
	IncludeLoopback   bool
	ExtraCandidates   []string
	PunchTimeout      time.Duration
	InactivityTimeout time.Duration
	Logf              func(format string, args ...any)
}

type udpPacket struct {
	data []byte
	addr *net.UDPAddr
}

func bindTunedUDP() (*net.UDPConn, error) {
	// Use a wildcard listener for both families on dual-stack Windows.
	conn, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSocket, err)
	}
	_ = conn.SetReadBuffer(socketBufferBytes)
	_ = conn.SetWriteBuffer(socketBufferBytes)
	return conn, nil
}

func startUDPReader(conn *net.UDPConn) (<-chan udpPacket, func()) {
	ch := make(chan udpPacket, 1024)
	var once sync.Once
	done := make(chan struct{})
	stop := func() {
		once.Do(func() {
			close(done)
			_ = conn.Close()
		})
	}
	go func() {
		defer close(ch)
		buf := make([]byte, 2048)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n <= 0 || addr == nil {
				continue
			}
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case ch <- udpPacket{data: cp, addr: addr}:
			case <-done:
				return
			}
		}
	}()
	return ch, stop
}

func resolveCandidateAddrs(candidates []string) []*net.UDPAddr {
	seen := make(map[string]struct{}, len(candidates))
	out := make([]*net.UDPAddr, 0, len(candidates))
	for _, raw := range candidates {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		// Candidates are IP literals. Never stall the handshake resolving peer input.
		ap, err := netip.ParseAddrPort(c)
		if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
			continue
		}
		ip := ap.Addr().Unmap()
		if !ip.IsGlobalUnicast() && !ip.IsLoopback() {
			continue
		}
		addr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, ap.Port()))
		key := addr.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, addr)
	}
	return out
}

func mergeCandidates(primary, extra []string) []string {
	seen := make(map[string]struct{}, len(primary)+len(extra))
	out := make([]string, 0, len(primary)+len(extra))
	for _, list := range [][]string{primary, extra} {
		for _, c := range list {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			if _, dup := seen[c]; dup {
				continue
			}
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func generateSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("p2p_%x", time.Now().UnixNano())
	}
	return "p2p_" + hex.EncodeToString(b[:])
}

func sendPunchBurst(conn *net.UDPConn, targets []*net.UDPAddr, pkt []byte) {
	for _, addr := range targets {
		_, _ = conn.WriteToUDP(pkt, addr)
	}
}

func sendTriple(conn *net.UDPConn, addr *net.UDPAddr, pkt []byte) {
	for i := 0; i < 3; i++ {
		_, _ = conn.WriteToUDP(pkt, addr)
	}
}

// SendBatch runs the initiator P2P-UDP v1 lifecycle:
// 1) Bind tuned UDP socket + STUN/local candidate discovery
// 2) POST /api/v1/p2p/offer to obtain target candidates (3s timeout)
// 3) UDP hole punch (80ms interval, up to 2.0s)
// 4) Sequential AES-256-GCM SACK reliable transfer of all items in the batch
// 5) Graceful SESSION_CLOSE.
func SendBatch(ctx context.Context, opts SendBatchOptions) (result BatchResult, retErr error) {
	if len(opts.Items) == 0 {
		return BatchResult{}, errors.New("p2p: empty batch")
	}
	if strings.TrimSpace(opts.ServerURL) == "" || strings.TrimSpace(opts.Token) == "" {
		return BatchResult{}, errors.New("p2p: missing server_url or token")
	}

	sessionID := generateSessionID()
	trace := newSessionTrace(opts.Logf, "send", sessionID, opts.Items[0].BatchID)
	opts.trace = trace
	defer func() { trace.finish(retErr) }()
	if opts.Store != nil && opts.GroupGeneration == nil {
		generation := opts.Store.Get().GroupGeneration
		opts.GroupGeneration = &generation
	}
	setup := ctx
	if !opts.SetupDeadline.IsZero() {
		var cancel context.CancelFunc
		setup, cancel = context.WithDeadline(ctx, opts.SetupDeadline)
		defer cancel()
	}
	if err := opts.check(setup); err != nil {
		return BatchResult{}, err
	}
	peer := peerKey{opts.ServerURL, opts.FromDeviceID, opts.ToDeviceID}
	// A retry may be on a different network. Keep the previous failure only
	// for diagnostics, never shorten discovery, signalling or punching.
	retry := recentFailures.recent(peer, time.Now())
	stunTimeout := opts.STUNTimeout
	if stunTimeout <= 0 {
		stunTimeout = DefaultSTUNTimeout
	}
	punchTimeout := opts.PunchTimeout
	if punchTimeout <= 0 {
		punchTimeout = defaultPunchTimeout
	}
	inactivityTimeout := opts.InactivityTimeout
	if inactivityTimeout <= 0 {
		inactivityTimeout = defaultInactivityTimeout
	}
	offerTimeout := opts.OfferHTTPTimeout
	if offerTimeout <= 0 {
		offerTimeout = defaultOfferHTTPTimeout
	}
	trace.event("budgets", "retry=%t stun_ms=%d offer_ms=%d punch_ms=%d", retry, stunTimeout.Milliseconds(), offerTimeout.Milliseconds(), punchTimeout.Milliseconds())

	conn, err := bindTunedUDP()
	if err != nil {
		return BatchResult{}, err
	}
	closed := false
	closeConn := func() {
		if !closed {
			closed = true
			_ = conn.Close()
		}
	}
	defer closeConn()

	note := func(message string) {
		for _, item := range opts.Items {
			if item.Task != nil {
				item.Task.Note(message)
			}
		}
	}
	note("正在获取 P2P 候选地址")
	trace.event("gather", "")
	myCandidates := DiscoverCandidates(setup, conn, opts.STUNServers, stunTimeout, opts.IncludeLoopback)
	if err := setupErr(setup); err != nil {
		return BatchResult{}, err
	}
	myCandidates = mergeCandidates(myCandidates, opts.ExtraCandidates)
	trace.candidates("local", myCandidates)
	if len(myCandidates) == 0 {
		return BatchResult{}, ErrNoCandidates
	}

	note("等待对方响应 P2P 连接")
	trace.event("offer", "")
	peerCandidates, err := postP2POffer(setup, opts, sessionID, myCandidates, offerTimeout)
	if err := setupErr(setup); err != nil {
		return BatchResult{}, err
	}
	if err != nil {
		err = offerFailure(err)
		recentFailures.record(peer, time.Now(), err)
		return BatchResult{}, err
	}
	trace.candidates("peer", peerCandidates)
	peerAddrs := resolveCandidateAddrs(peerCandidates)
	if len(peerAddrs) == 0 {
		return BatchResult{}, ErrNoPeerCandidates
	}

	key := DeriveSessionKey(opts.Token, sessionID)
	aead, err := NewSessionAEAD(key)
	if err != nil {
		return BatchResult{}, fmt.Errorf("p2p: init cipher: %w", err)
	}

	recvCh, stopReader := startUDPReader(conn)
	defer stopReader()
	closed = true // owned by stopReader

	// Phase 1: UDP hole punching (every 80ms up to punchTimeout).
	punchPkt := BuildPunchPacket(key[:], sessionID, TypePunch, RoleInitiator)
	punchAckPkt := BuildPunchPacket(key[:], sessionID, TypePunchAck, RoleInitiator)

	note("正在建立 P2P 直连")
	trace.event("punch", "")
	remoteAddr, err := initiatorPunch(setup, conn, recvCh, key[:], sessionID, peerAddrs, punchPkt, punchAckPkt, punchTimeout)
	recentFailures.record(peer, time.Now(), err)
	if err != nil {
		if errors.Is(err, ErrPunchTimeout) && !errors.Is(err, ErrNoPunchAck) && publicFamilies(myCandidates)&publicFamilies(peerCandidates) == 0 {
			err = errors.Join(ErrNoPublicPath, err)
		}
		return BatchResult{}, err
	}
	trace.connected(remoteAddr)

	// Phase 2: Sequential file transmission on the established tunnel.
	var nonceCounter uint32
	nextNonce := func() uint32 {
		nonceCounter++
		return nonceCounter
	}

	var totalSent int64
	for idx, item := range opts.Items {
		if item.Task != nil && item.Task.State() == transfer.Cancelled {
			continue
		}
		if err := opts.check(ctx); err != nil {
			return BatchResult{Bytes: totalSent, Count: idx}, err
		}
		fileIdx := uint16(idx)
		var stop func()
		if item.Task != nil && opts.HTTPClient != nil {
			item.Task.Route(protocol.ModeP2P)
			stop = item.Task.Sync(ctx, opts.HTTPClient, strings.TrimRight(opts.ServerURL, "/")+"/api/v1/relay/control", opts.Token)
		}
		trace.event("file_start", "item=%d", idx)
		n, err := sendSingleFile(ctx, conn, recvCh, aead, key[:], sessionID, remoteAddr, opts, fileIdx, item, nextNonce, inactivityTimeout)
		if stop != nil {
			stop()
		}
		if err != nil {
			return BatchResult{Bytes: totalSent, Count: idx}, fmt.Errorf("%w (file %d): %w", ErrTransfer, idx, err)
		}
		trace.confirmed++
		trace.event("receipt", "item=%d", idx)
		item.Task.FinishUpload(transfer.Receipt{Mode: protocol.ModeP2P, TransferID: sessionID, PeerConfirmed: true})
		totalSent += n
	}

	// Phase 3: Graceful session close (3x SESSION_CLOSE).
	for i := 0; i < 3; i++ {
		closeFrame := SealFrame(aead, FrameSessionClose, RoleInitiator, 0, 0, nextNonce(), nil)
		_, _ = conn.WriteToUDP(closeFrame, remoteAddr)
	}

	return BatchResult{
		SessionID: sessionID,
		Mode:      protocol.ModeP2P,
		Bytes:     totalSent,
		Count:     len(opts.Items),
	}, nil
}

func postP2POffer(ctx context.Context, opts SendBatchOptions, sessionID string, candidates []string, timeout time.Duration) ([]string, error) {
	offerCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	reqBody, err := json.Marshal(protocol.P2POfferRequest{
		SessionID:    sessionID,
		FromDeviceID: opts.FromDeviceID,
		ToDeviceID:   opts.ToDeviceID,
		Candidates:   candidates,
	})
	if err != nil {
		return nil, err
	}

	endpoint := strings.TrimRight(opts.ServerURL, "/") + "/api/v1/p2p/offer"
	req, err := http.NewRequestWithContext(offerCtx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+opts.Token)
	req.Header.Set("Content-Type", "application/json")

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Transport: directhttp.Client.Transport, Timeout: timeout}
	}
	// Signalling must stay on the configured endpoint. Never forward an
	// offer body to a redirect destination, even for a legacy sender.
	signalling := *client
	signalling.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := signalling.Do(req)
	if err != nil {
		return nil, fmt.Errorf("p2p offer request: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		var rejected protocol.ErrorResponse
		if json.Unmarshal(raw, &rejected) == nil {
			switch {
			case resp.StatusCode == http.StatusConflict && rejected.Code == "ROUTE_DISABLED":
				return nil, ErrRouteDisabled
			case resp.StatusCode == http.StatusConflict && rejected.Code == "TARGET_OFFLINE":
				return nil, ErrTargetOffline
			case resp.StatusCode == http.StatusGatewayTimeout && rejected.Code == "P2P_TIMEOUT":
				return nil, ErrOfferTimeout
			}
		}
		return nil, fmt.Errorf("p2p offer HTTP %d", resp.StatusCode)
	}

	var parsed protocol.P2POfferResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode p2p offer response: %w", err)
	}
	if !parsed.OK || parsed.SessionID != sessionID {
		return nil, ErrOffer
	}
	return parsed.Candidates, nil
}

// A ready packet can win select against Done, or arrive before the deadline
// timer runs. Check the clock before accepting the authenticated peer.
func setupErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func initiatorPunch(
	ctx context.Context,
	conn *net.UDPConn,
	recvCh <-chan udpPacket,
	key []byte,
	sessionID string,
	targets []*net.UDPAddr,
	punchPkt, punchAckPkt []byte,
	timeout time.Duration,
) (*net.UDPAddr, error) {
	if err := setupErr(ctx); err != nil {
		return nil, err
	}
	sendPunchBurst(conn, targets, punchPkt)

	// A valid unsolicited PUNCH proves only inbound connectivity. Probe its
	// observed address too (it may differ from the STUN mapping), and wait
	// for a responder ACK before selecting a path for encrypted data.
	learned := make(map[netip.AddrPort]bool)
	for _, target := range targets {
		learned[target.AddrPort()] = true
	}
	maxTargets := len(targets) + 8
	var sawPunch bool
	timedOut := func() error {
		if sawPunch {
			return errors.Join(ErrNoPunchAck, ErrPunchTimeout)
		}
		return ErrPunchTimeout
	}
	deadline := time.Now().Add(timeout)
	punchTicker := time.NewTicker(defaultPunchInterval)
	defer punchTicker.Stop()
	deadlineTimer := time.NewTimer(timeout)
	defer deadlineTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadlineTimer.C:
			return nil, timedOut()
		case <-punchTicker.C:
			sendPunchBurst(conn, targets, punchPkt)
		case pkt, ok := <-recvCh:
			if !ok {
				return nil, ErrSocket
			}
			pktType, role, valid := VerifyPunchPacket(key, sessionID, pkt.data)
			if !valid || role != RoleResponder {
				continue
			}
			if err := setupErr(ctx); err != nil {
				return nil, err
			}
			if !time.Now().Before(deadline) {
				return nil, timedOut()
			}
			if pktType == TypePunchAck {
				return pkt.addr, nil
			}
			if pktType == TypePunch {
				sawPunch = true
				sendTriple(conn, pkt.addr, punchAckPkt)
				ap := pkt.addr.AddrPort()
				ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
				if !learned[ap] && len(targets) < maxTargets {
					learned[ap] = true
					targets = append(targets, pkt.addr)
					_, _ = conn.WriteToUDP(punchPkt, pkt.addr)
				}
			}
		}
	}
}

type inflightChunk struct {
	seq       uint32
	data      []byte
	firstSent time.Time
	lastSent  time.Time
	acked     bool
	retrans   int
}

func sendSingleFile(
	ctx context.Context,
	conn *net.UDPConn,
	recvCh <-chan udpPacket,
	aead cipher.AEAD,
	key []byte,
	sessionID string,
	remoteAddr *net.UDPAddr,
	opts SendBatchOptions,
	fileIdx uint16,
	item SendItem,
	nextNonce func() uint32,
	inactivityTimeout time.Duration,
) (int64, error) {
	// Step 1: FILE_START handshake until FILE_START_ACK.
	metaPayload, err := opts.fileStart(ctx, FileStartMeta{
		BatchID:        item.BatchID,
		BatchIndex:     item.BatchIndex,
		BatchTotal:     item.BatchTotal,
		FromDeviceID:   opts.FromDeviceID,
		FromDeviceName: opts.FromDeviceName,
		ToDeviceID:     opts.ToDeviceID,
		Kind:           item.Kind,
		Filename:       item.Filename,
		MimeType:       item.MimeType,
		Size:           item.Size,
		SyncSource:     protocol.NormalizeSyncSource(item.SyncSource),
	})
	if err != nil {
		return 0, err
	}

	punchAckPkt := BuildPunchPacket(key, sessionID, TypePunchAck, RoleInitiator)
	sendFileStart := func() {
		f := SealFrame(aead, FrameFileStart, RoleInitiator, fileIdx, 0, nextNonce(), metaPayload)
		_, _ = conn.WriteToUDP(f, remoteAddr)
	}
	if err := opts.check(ctx); err != nil {
		return 0, err
	}
	sendFileStart()

	startRetry := time.NewTicker(fileStartRetryInterval)
	startDeadline := time.NewTimer(fileStartTimeout)
	ackedStart := false
	for !ackedStart {
		select {
		case <-ctx.Done():
			startRetry.Stop()
			startDeadline.Stop()
			return 0, ctx.Err()
		case <-startDeadline.C:
			startRetry.Stop()
			startDeadline.Stop()
			return 0, ErrStartAck
		case <-startRetry.C:
			if err := opts.check(ctx); err != nil {
				startRetry.Stop()
				startDeadline.Stop()
				return 0, err
			}
			sendFileStart()
		case pkt, ok := <-recvCh:
			if !ok {
				startRetry.Stop()
				startDeadline.Stop()
				return 0, errors.New("socket closed waiting for FILE_START_ACK")
			}
			if pktType, role, valid := VerifyPunchPacket(key, sessionID, pkt.data); valid && role == RoleResponder && pktType == TypePunch {
				sendTriple(conn, pkt.addr, punchAckPkt)
				continue
			}
			frame, err := OpenFrame(aead, pkt.data)
			if err != nil || frame.Role != RoleResponder {
				continue
			}
			if frame.FileIdx == fileIdx && (frame.Type == FrameFileStartAck || frame.Type == FrameSessionClose) {
				if err := opts.handleRouteReply(ctx, frame); err != nil {
					startRetry.Stop()
					startDeadline.Stop()
					return 0, err
				}
				ackedStart = frame.Type == FrameFileStartAck
			}
		}
	}
	startRetry.Stop()
	startDeadline.Stop()

	// Step 2: Stream 1200-byte chunks through 256-packet sliding window with SACK + adaptive RTO.
	opts.trace.event("start_ack", "item=%d", fileIdx)
	body, err := item.OpenBody()
	if err != nil {
		return 0, fmt.Errorf("open body: %w", err)
	}
	defer body.Close()

	hasher := sha256.New()
	inFlight := make(map[uint32]*inflightChunk, MaxWindow)
	var (
		baseSeq     uint32
		nextSeq     uint32
		eof         bool
		totalBytes  uint64
		cwnd        = initialCWND
		rwnd        = MaxWindow
		srtt        time.Duration
		lastBackoff time.Time
	)
	lastProgress := time.Now()

	currentRTO := func() time.Duration {
		if srtt <= 0 {
			return initialRTO
		}
		r := time.Duration(float64(srtt) * 2.5)
		if r < minRTO {
			r = minRTO
		}
		if r > maxRTO {
			r = maxRTO
		}
		return r
	}

	updateRTT := func(sample time.Duration) {
		if sample <= 0 {
			return
		}
		if srtt == 0 {
			srtt = sample
		} else {
			srtt = (7*srtt + sample) / 8
		}
	}

	fillWindow := func() error {
		effWin := cwnd
		if rwnd < effWin {
			effWin = rwnd
		}
		if effWin < 1 {
			effWin = 1
		}
		if effWin > MaxWindow {
			effWin = MaxWindow
		}

		for !eof && int(nextSeq-baseSeq) < effWin {
			buf := make([]byte, ChunkSize)
			n, rerr := io.ReadFull(body, buf)
			if n > 0 {
				chunk := buf[:n]
				_, _ = hasher.Write(chunk)
				totalBytes += uint64(n)
				now := time.Now()
				inFlight[nextSeq] = &inflightChunk{
					seq:       nextSeq,
					data:      chunk,
					firstSent: now,
					lastSent:  now,
				}
				wire := SealFrame(aead, FrameData, RoleInitiator, fileIdx, nextSeq, nextNonce(), chunk)
				_, _ = conn.WriteToUDP(wire, remoteAddr)
				nextSeq++
			}
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				eof = true
				break
			}
			if rerr != nil {
				return fmt.Errorf("read file chunk: %w", rerr)
			}
		}
		return nil
	}

	processPacket := func(pkt udpPacket) {
		if pktType, role, valid := VerifyPunchPacket(key, sessionID, pkt.data); valid && role == RoleResponder && pktType == TypePunch {
			sendTriple(conn, pkt.addr, punchAckPkt)
			return
		}
		frame, err := OpenFrame(aead, pkt.data)
		if err != nil || frame.Role != RoleResponder || frame.FileIdx != fileIdx {
			return
		}
		if frame.Type != FrameSACK {
			return
		}
		ackBase, bitmap, peerRwnd, err := DecodeSACK(frame.Payload)
		if err != nil {
			return
		}
		if ackBase > nextSeq {
			return
		}
		if peerRwnd > 0 {
			rwnd = int(peerRwnd)
		} else {
			rwnd = 1
		}

		now := time.Now()
		if ackBase > baseSeq {
			if baseSeq == 0 {
				opts.trace.event("first_data_ack", "item=%d", fileIdx)
			}
			advanced := int(ackBase - baseSeq)
			for s := baseSeq; s < ackBase; s++ {
				if c, ok := inFlight[s]; ok {
					if c.retrans == 0 && !c.acked {
						updateRTT(now.Sub(c.firstSent))
					}
					delete(inFlight, s)
				}
			}
			baseSeq = ackBase
			lastProgress = now
			// Linear/fast ramp up to MaxWindow on advancing SACK.
			inc := advanced
			if inc > 8 {
				inc = 8
			}
			cwnd += inc
			if cwnd > MaxWindow {
				cwnd = MaxWindow
			}
		}

		// Mark SACKed packets in the 256-bit bitmap (bit i = ackBase + 1 + i).
		for i := uint32(0); i < 256; i++ {
			if bitmap[i/8]&(1<<(i%8)) == 0 {
				continue
			}
			s := ackBase + 1 + i
			if s >= nextSeq {
				break
			}
			if c, ok := inFlight[s]; ok && !c.acked {
				c.acked = true
				lastProgress = now
				if c.retrans == 0 {
					updateRTT(now.Sub(c.firstSent))
				}
			}
		}

		// Fast retransmit: any unacked packet with >= 3 higher seqs acknowledged.
		if nextSeq > baseSeq {
			minFastInterval := srtt
			if minFastInterval < 25*time.Millisecond {
				minFastInterval = 25 * time.Millisecond
			}
			ackedAbove := 0
			for s := nextSeq - 1; ; s-- {
				c := inFlight[s]
				if c != nil {
					if c.acked {
						ackedAbove++
					} else if ackedAbove >= 3 {
						if c.retrans == 0 || now.Sub(c.lastSent) >= minFastInterval {
							if opts.Check != nil && opts.Check() != nil {
								return
							}
							wire := SealFrame(aead, FrameData, RoleInitiator, fileIdx, c.seq, nextNonce(), c.data)
							_, _ = conn.WriteToUDP(wire, remoteAddr)
							c.lastSent = now
							c.retrans++
						}
					}
				}
				if s == baseSeq {
					break
				}
			}
		}
	}

	if err := fillWindow(); err != nil {
		return 0, err
	}

	rtoTick := time.NewTicker(10 * time.Millisecond)
	defer rtoTick.Stop()

	for !(eof && baseSeq == nextSeq) {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case pkt, ok := <-recvCh:
			if !ok {
				return 0, errors.New("p2p socket closed during transfer")
			}
			processPacket(pkt)
			// Drain any additional queued SACKs before refilling window.
			for drain := true; drain; {
				select {
				case more, ok := <-recvCh:
					if !ok {
						return 0, errors.New("p2p socket closed during transfer")
					}
					processPacket(more)
				default:
					drain = false
				}
			}
			if err := fillWindow(); err != nil {
				return 0, err
			}
		case now := <-rtoTick.C:
			if opts.Check != nil {
				if err := opts.Check(); err != nil {
					return 0, err
				}
			}
			if item.Task != nil && item.Task.Held() {
				lastProgress = now
				continue
			}
			if now.Sub(lastProgress) > inactivityTimeout {
				if baseSeq == 0 {
					return 0, ErrFirstAck
				}
				return 0, errors.New("p2p transfer stalled (inactivity timeout)")
			}
			rto := currentRTO()
			retransmitted := false
			for s := baseSeq; s < nextSeq; s++ {
				c := inFlight[s]
				if c == nil || c.acked {
					continue
				}
				if now.Sub(c.lastSent) >= rto {
					wire := SealFrame(aead, FrameData, RoleInitiator, fileIdx, c.seq, nextNonce(), c.data)
					_, _ = conn.WriteToUDP(wire, remoteAddr)
					c.lastSent = now
					c.retrans++
					retransmitted = true
				}
			}
			if retransmitted && now.Sub(lastBackoff) >= rto {
				cwnd = cwnd * 3 / 4
				if cwnd < minCWND {
					cwnd = minCWND
				}
				lastBackoff = now
			}
			if err := fillWindow(); err != nil {
				return 0, err
			}
		}
	}

	// Step 3: FILE_END(totalBytes, sha256) until FILE_END_ACK.
	var sum [32]byte
	copy(sum[:], hasher.Sum(nil))
	endPayload := EncodeFileEnd(totalBytes, sum)

	if err := item.Task.Wait(ctx); err != nil {
		return 0, err
	}
	if err := opts.check(ctx); err != nil {
		return 0, err
	}
	// Data and SACKs alone cannot commit the file. Once any FILE_END
	// datagram is sent, the peer may commit even if all its replies are lost.
	var submitted bool
	sendFileEnd := func() {
		f := SealFrame(aead, FrameFileEnd, RoleInitiator, fileIdx, nextSeq, nextNonce(), endPayload)
		if n, err := conn.WriteToUDP(f, remoteAddr); err == nil && n == len(f) {
			submitted = true
		}
	}
	endFailure := func(err error) error {
		if submitted {
			return fmt.Errorf("%w: %w", ErrDeliveryUnconfirmed, err)
		}
		return err
	}
	opts.trace.event("wait_receipt", "item=%d empty=%t", fileIdx, totalBytes == 0)
	sendFileEnd()

	endRetry := time.NewTicker(fileEndRetryInterval)
	defer endRetry.Stop()
	endDeadline := time.NewTimer(fileEndTimeout)
	defer endDeadline.Stop()

	for {
		select {
		case <-ctx.Done():
			return 0, endFailure(ctx.Err())
		case <-endDeadline.C:
			return 0, endFailure(errors.New("FILE_END_ACK timeout"))
		case <-endRetry.C:
			if item.Task != nil && item.Task.State() == transfer.Cancelled {
				return 0, endFailure(transfer.ErrCancelled)
			}
			if err := opts.check(ctx); err != nil {
				return 0, endFailure(err)
			}
			sendFileEnd()
		case pkt, ok := <-recvCh:
			if !ok {
				return 0, endFailure(errors.New("socket closed waiting for FILE_END_ACK"))
			}
			frame, err := OpenFrame(aead, pkt.data)
			if err != nil || frame.Role != RoleResponder || frame.FileIdx != fileIdx {
				continue
			}
			if frame.Type == FrameFileEndAck && len(frame.Payload) == FileEndAckPayloadSize {
				switch frame.Payload[0] {
				case FileEndOK:
					if submitted {
						return int64(totalBytes), nil
					}
				case FileEndErr:
					return 0, ErrRejected
				}
			}
		}
	}
}

// ErrDeliveryUnconfirmed forbids replay over a new session or another route.
var ErrDeliveryUnconfirmed = errors.New("P2P file delivery unconfirmed")

type activeRecvFile struct {
	endReceive   func()
	startReply   []byte
	task         *transfer.Task
	stopSync     func()
	fileIdx      uint16
	meta         protocol.TransferMeta
	isText       bool
	textBuf      bytes.Buffer
	file         *os.File
	buffered     *bufio.Writer
	filePath     string
	tempFile     bool
	hasher       hash.Hash
	writtenBytes uint64
	expectedSeq  uint32
	outOfOrder   map[uint32][]byte
	dataSinceAck int
	lastAckTime  time.Time
	endReceived  bool
	endTotal     uint64
	endSHA256    [32]byte
}

func (a *activeRecvFile) writeBytes(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	_, _ = a.hasher.Write(p)
	if a.isText {
		if a.textBuf.Len()+len(p) > maxTextReceiveBytes {
			return fmt.Errorf("text payload exceeds %d bytes", maxTextReceiveBytes)
		}
		_, _ = a.textBuf.Write(p)
	} else {
		if _, err := a.buffered.Write(p); err != nil {
			return err
		}
	}
	a.writtenBytes += uint64(len(p))
	a.task.Add(int64(len(p)))
	return nil
}

func (a *activeRecvFile) abort() {
	if a == nil {
		return
	}
	if a.endReceive != nil {
		a.endReceive()
	}
	a.task.Finish(false)
	if a.stopSync != nil {
		a.stopSync()
		a.stopSync = nil
	}
	if a.file != nil {
		_ = a.file.Close()
		a.file = nil
	}
	if a.filePath != "" {
		_ = os.Remove(a.filePath)
		a.filePath = ""
	}
}

// HandleOffer runs the responder P2P-UDP v1 lifecycle triggered by a WS p2p_offer message:
// 1) Bind tuned UDP socket + STUN/local candidate discovery
// 2) Send p2p_answer over WS via opts.SendAnswer
// 3) Punch every 80ms including the answer grace period on the same socket
// 4) Receive 1+ files sequentially into CacheManager (constant tiny RAM) and deliver to Aggregator with mode="p2p".
func HandleOffer(ctx context.Context, opts OfferOptions) (retErr error) {
	trace := newSessionTrace(opts.Logf, "receive", opts.SessionID, "")
	defer func() { trace.finish(retErr) }()
	trace.candidates("peer", opts.RemoteCandidates)
	if strings.TrimSpace(opts.SessionID) == "" || strings.TrimSpace(opts.Token) == "" {
		return errors.New("p2p responder: missing session_id or token")
	}
	if opts.SendAnswer == nil {
		return errors.New("p2p responder: missing SendAnswer callback")
	}
	if opts.Ingestor == nil {
		return errors.New("p2p responder: missing Ingestor")
	}
	starter, tracked := opts.Ingestor.(incomingStarter)
	if opts.GetConfig == nil && opts.Store != nil {
		opts.GetConfig = opts.Store.Get
	}
	if tracked && (opts.GroupGeneration == nil || opts.GetConfig == nil) {
		return ErrRouteDisabled
	}
	if opts.GetConfig != nil {
		cfg := opts.GetConfig()
		if !sessionPeer(cfg, opts.Token, opts.FromDeviceID, opts.GroupGeneration) {
			return ErrRouteDisabled
		}
		opts.GroupGeneration = &cfg.GroupGeneration
	}

	punchTimeout := opts.PunchTimeout
	if punchTimeout <= 0 {
		punchTimeout = defaultPunchTimeout
	}
	inactivityTimeout := opts.InactivityTimeout
	if inactivityTimeout <= 0 {
		inactivityTimeout = defaultInactivityTimeout
	}

	conn, err := bindTunedUDP()
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = conn.Close()
		}
	}()

	trace.event("gather", "")
	myCandidates := DiscoverCandidates(ctx, conn, opts.STUNServers, opts.STUNTimeout, opts.IncludeLoopback)
	myCandidates = mergeCandidates(myCandidates, opts.ExtraCandidates)
	// Send an empty answer immediately so the initiator can distinguish missing
	// candidates from an unanswered offer.
	trace.candidates("local", myCandidates)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := opts.SendAnswer(opts.SessionID, myCandidates); err != nil {
		return fmt.Errorf("%w: %w", ErrAnswer, err)
	}
	trace.event("answer_sent", "")
	if len(myCandidates) == 0 {
		return ErrNoCandidates
	}

	key := DeriveSessionKey(opts.Token, opts.SessionID)
	aead, err := NewSessionAEAD(key)
	if err != nil {
		return fmt.Errorf("p2p responder init cipher: %w", err)
	}

	recvCh, stopReader := startUDPReader(conn)
	defer stopReader()
	closed = true

	trace.event("punch", "")
	peerAddrs := resolveCandidateAddrs(opts.RemoteCandidates)
	punchPkt := BuildPunchPacket(key[:], opts.SessionID, TypePunch, RoleResponder)
	punchAckPkt := BuildPunchPacket(key[:], opts.SessionID, TypePunchAck, RoleResponder)

	// Start punching immediately. Allow slightly longer wait window than punch duration
	// so WS answer + HTTP offer response RTT does not prematurely expire the responder.
	if len(peerAddrs) > 0 {
		sendPunchBurst(conn, peerAddrs, punchPkt)
	}

	handshakeDeadline := time.NewTimer(punchTimeout + 1500*time.Millisecond)
	defer handshakeDeadline.Stop()
	punchTicker := time.NewTicker(defaultPunchInterval)
	defer punchTicker.Stop()

	var remoteAddr *net.UDPAddr
	var pendingFirstFrame *Frame

	for remoteAddr == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-handshakeDeadline.C:
			if publicFamilies(myCandidates)&publicFamilies(opts.RemoteCandidates) == 0 {
				return errors.Join(ErrNoPublicPath, ErrPunchTimeout)
			}
			return ErrPunchTimeout
		case <-punchTicker.C:
			// Keep mappings alive through the WS/HTTP answer grace period.
			sendPunchBurst(conn, peerAddrs, punchPkt)
		case pkt, ok := <-recvCh:
			if !ok {
				return ErrSocket
			}
			if pktType, role, valid := VerifyPunchPacket(key[:], opts.SessionID, pkt.data); valid && role == RoleInitiator {
				remoteAddr = pkt.addr
				if pktType == TypePunch {
					sendTriple(conn, remoteAddr, punchAckPkt)
				}
				break
			}
			if frame, err := OpenFrame(aead, pkt.data); err == nil && frame.Role == RoleInitiator && frame.Type == FrameFileStart {
				remoteAddr = pkt.addr
				f := frame
				pendingFirstFrame = &f
				break
			}
		}
	}
	punchTicker.Stop()
	handshakeDeadline.Stop()

	trace.connected(remoteAddr)

	var nonceCounter uint32
	nextNonce := func() uint32 {
		nonceCounter++
		return nonceCounter
	}

	cachedIngestor, hasCachedIngestor := opts.Ingestor.(CachedFileIngestor)
	completedFiles := make(map[uint16]byte)
	var active *activeRecvFile
	defer func() {
		if active != nil {
			trace.failed = true
			active.abort()
		}
	}()

	sendSACK := func(a *activeRecvFile) {
		if a == nil {
			return
		}
		var bitmap [32]byte
		for seq := range a.outOfOrder {
			if seq > a.expectedSeq {
				diff := seq - a.expectedSeq - 1
				if diff < 256 {
					bitmap[diff/8] |= 1 << (diff % 8)
				}
			}
		}
		var rwnd uint32 = MaxWindow
		if len(a.outOfOrder) < MaxWindow {
			rwnd = uint32(MaxWindow - len(a.outOfOrder))
		} else {
			rwnd = 1
		}
		payload := EncodeSACK(a.expectedSeq, bitmap, rwnd)
		wire := SealFrame(aead, FrameSACK, RoleResponder, a.fileIdx, a.expectedSeq, nextNonce(), payload)
		_, _ = conn.WriteToUDP(wire, remoteAddr)
		a.dataSinceAck = 0
		a.lastAckTime = time.Now()
	}

	sendFileEndAck := func(fileIdx uint16, status byte) {
		if status == FileEndErr {
			trace.failed = true
		}
		for i := 0; i < 3; i++ {
			wire := SealFrame(aead, FrameFileEndAck, RoleResponder, fileIdx, 0, nextNonce(), []byte{status})
			_, _ = conn.WriteToUDP(wire, remoteAddr)
		}
	}

	tryFinalizeActive := func() {
		if active == nil || !active.endReceived {
			return
		}
		if active.writtenBytes < active.endTotal {
			// Still waiting for remaining DATA chunks.
			sendSACK(active)
			return
		}

		fileIdx := active.fileIdx
		var gotSum [32]byte
		copy(gotSum[:], active.hasher.Sum(nil))
		if active.writtenBytes != active.endTotal || gotSum != active.endSHA256 {
			trace.event("verify_failed", "item=%d", fileIdx)
			active.abort()
			active = nil
			completedFiles[fileIdx] = FileEndErr
			sendFileEndAck(fileIdx, FileEndErr)
			return
		}

		// Flush file writer before closing/delivering.
		if !active.isText {
			if err := active.buffered.Flush(); err != nil {
				active.abort()
				active = nil
				completedFiles[fileIdx] = FileEndErr
				sendFileEndAck(fileIdx, FileEndErr)
				return
			}
		}

		transferMeta := active.meta
		transferMeta.Size = int64(active.writtenBytes)
		check := func() error { return active.check(ctx, opts) }
		var deliverErr error
		if err := check(); err != nil {
			deliverErr = err
		} else if active.isText {
			_, deliverErr = opts.Ingestor.Ingest(transferMeta, bytes.NewReader(active.textBuf.Bytes()))
		} else if !active.tempFile && hasCachedIngestor {
			if cerr := active.file.Close(); cerr != nil {
				deliverErr = cerr
			} else {
				active.file = nil
				if dst, ok := cachedIngestor.(protocol.VerifiedFileIngestor); ok {
					deliverErr = dst.IngestVerifiedFile(transferMeta, active.filePath, transferMeta.Size, gotSum, check)
				} else {
					deliverErr = cachedIngestor.IngestCachedFile(transferMeta, active.filePath, int64(active.writtenBytes))
				}
			}
		} else {
			if _, serr := active.file.Seek(0, io.SeekStart); serr != nil {
				deliverErr = serr
			} else {
				_, deliverErr = opts.Ingestor.Ingest(transferMeta, active.file)
			}
			_ = active.file.Close()
			active.file = nil
			_ = os.Remove(active.filePath)
		}

		if deliverErr != nil {
			trace.event("delivery_failed", "item=%d", fileIdx)
			active.abort()
			active = nil
			completedFiles[fileIdx] = FileEndErr
			sendFileEndAck(fileIdx, FileEndErr)
			return
		}

		if active.endReceive != nil {
			active.endReceive()
		}
		active.task.Finish(true)
		if active.stopSync != nil {
			active.stopSync()
		}
		// File successfully delivered; detach so defer doesn't remove it.
		active.file = nil
		active.filePath = ""
		active = nil
		completedFiles[fileIdx] = FileEndOK
		sendFileEndAck(fileIdx, FileEndOK)
		trace.confirmed++
		trace.event("receipt_sent", "item=%d", fileIdx)
	}

	handleFrame := func(frame Frame) (done bool, err error) {
		switch frame.Type {
		case FrameSessionClose:
			return true, nil

		case FrameFileStart:
			if status, alreadyDone := completedFiles[frame.FileIdx]; alreadyDone {
				sendFileEndAck(frame.FileIdx, status)
				return false, nil
			}
			if active != nil && active.fileIdx == frame.FileIdx {
				if err := active.check(ctx, opts); err != nil {
					return true, err
				}
				// Duplicate FILE_START; re-ack without resetting state.
				ack := SealFrame(aead, FrameFileStartAck, RoleResponder, frame.FileIdx, 0, nextNonce(), active.startReply)
				_, _ = conn.WriteToUDP(ack, remoteAddr)
				return false, nil
			}
			if active != nil {
				active.abort()
				active = nil
			}

			var start FileStartMeta
			if err := json.Unmarshal(frame.Payload, &start); err != nil {
				return false, nil
			}
			trace.batch = DiagnosticID(start.BatchID)
			trace.event("file_start", "item=%d", frame.FileIdx)
			meta := opts.incomingMeta(start, frame.FileIdx)
			if ctx.Err() != nil || meta.BatchIndex < 0 || meta.BatchIndex >= meta.BatchTotal {
				return true, ErrRouteDisabled
			}
			reply, allowed := opts.admit(ctx, meta, frame.Payload)
			var task *transfer.Task
			if allowed && tracked {
				meta, task = starter.BeginIncoming(meta, opts.Token)
				if task == nil {
					allowed = false
					reply = nil
				}
			} else if allowed && opts.ControlURL != "" {
				task = transfer.Incoming(meta)
			}
			if !allowed {
				// A legacy initiator treats any FILE_START_ACK as permission to send.
				for i := 0; i < 3; i++ {
					wire := SealFrame(aead, FrameSessionClose, RoleResponder, frame.FileIdx, 0, nextNonce(), reply)
					_, _ = conn.WriteToUDP(wire, remoteAddr)
				}
				return true, ErrRouteDisabled
			}
			// Own the task before any fallible allocation so the deferred abort
			// also covers cache/temporary file creation and admission changes.
			active = &activeRecvFile{
				task:        task,
				startReply:  reply,
				fileIdx:     frame.FileIdx,
				meta:        meta,
				isText:      meta.Kind == protocol.KindText,
				hasher:      sha256.New(),
				outOfOrder:  make(map[uint32][]byte, 64),
				lastAckTime: time.Now(),
			}

			if err := active.check(ctx, opts); err != nil {
				return true, err
			}
			if !active.isText {
				if hasCachedIngestor {
					f, absPath, cerr := cachedIngestor.CreateCacheFile(meta.BatchID, meta.Filename)
					if cerr != nil {
						return false, fmt.Errorf("create cache file: %w", cerr)
					}
					active.file, active.filePath = f, absPath
				} else {
					f, cerr := os.CreateTemp("", "airclip-p2p-*")
					if cerr != nil {
						return false, fmt.Errorf("create temp file: %w", cerr)
					}
					active.file, active.filePath, active.tempFile = f, f.Name(), true
				}
				active.buffered = bufio.NewWriterSize(active.file, recvWriteBufSize)
			}

			if tracker, ok := opts.Ingestor.(protocol.ReceiveTracker); ok {
				active.endReceive = tracker.BeginReceive(meta)
			}
			if err := active.check(ctx, opts); err != nil {
				return true, err
			}
			if opts.ControlURL != "" {
				active.stopSync = task.Sync(ctx, directhttp.Client, opts.ControlURL, opts.Token)
			}
			ack := SealFrame(aead, FrameFileStartAck, RoleResponder, frame.FileIdx, 0, nextNonce(), active.startReply)
			_, _ = conn.WriteToUDP(ack, remoteAddr)
			return false, nil

		case FrameData:
			if active == nil || active.fileIdx != frame.FileIdx {
				return false, nil
			}
			if active.task != nil && active.task.Held() {
				// Leave these packets unacknowledged for retransmission on resume.
				return false, nil
			}
			if frame.Seq < active.expectedSeq {
				// Duplicate packet already written; count so SACK is refreshed.
				active.dataSinceAck++
				if active.dataSinceAck >= sackPacketThreshold {
					sendSACK(active)
				}
				return false, nil
			}
			if frame.Seq == active.expectedSeq {
				if err := active.writeBytes(frame.Payload); err != nil {
					active.abort()
					active = nil
					completedFiles[frame.FileIdx] = FileEndErr
					sendFileEndAck(frame.FileIdx, FileEndErr)
					return false, nil
				}
				if active.expectedSeq == 0 {
					trace.event("first_data", "item=%d", frame.FileIdx)
				}
				active.expectedSeq++
				for {
					nextChunk, ok := active.outOfOrder[active.expectedSeq]
					if !ok {
						break
					}
					delete(active.outOfOrder, active.expectedSeq)
					if err := active.writeBytes(nextChunk); err != nil {
						active.abort()
						active = nil
						completedFiles[frame.FileIdx] = FileEndErr
						sendFileEndAck(frame.FileIdx, FileEndErr)
						return false, nil
					}
					active.expectedSeq++
				}
				active.dataSinceAck++
				if active.endReceived && active.writtenBytes >= active.endTotal {
					tryFinalizeActive()
					return false, nil
				}
				if active.dataSinceAck >= sackPacketThreshold || len(active.outOfOrder) > 0 {
					sendSACK(active)
				}
				return false, nil
			}

			// Out-of-order packet (frame.Seq > active.expectedSeq): store if within 256-pkt window.
			if frame.Seq-active.expectedSeq <= MaxWindow {
				if _, exists := active.outOfOrder[frame.Seq]; !exists {
					cp := make([]byte, len(frame.Payload))
					copy(cp, frame.Payload)
					active.outOfOrder[frame.Seq] = cp
				}
			}
			// Gap detected -> emit SACK immediately per P2P_PROTOCOL.md section 3.5.
			sendSACK(active)
			return false, nil

		case FrameFileEnd:
			if status, alreadyDone := completedFiles[frame.FileIdx]; alreadyDone {
				sendFileEndAck(frame.FileIdx, status)
				return false, nil
			}
			if active == nil || active.fileIdx != frame.FileIdx {
				return false, nil
			}
			if active.task != nil && active.task.Held() {
				return false, nil
			}
			totalBytes, wantSHA, err := DecodeFileEnd(frame.Payload)
			if err != nil {
				return false, nil
			}
			active.endReceived = true
			active.endTotal = totalBytes
			active.endSHA256 = wantSHA
			tryFinalizeActive()
			return false, nil
		}
		return false, nil
	}

	lastActivity := time.Now()
	if pendingFirstFrame != nil {
		done, err := handleFrame(*pendingFirstFrame)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}

	sackTicker := time.NewTicker(sackMaxInterval)
	defer sackTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-sackTicker.C:
			if active != nil && active.task != nil {
				if active.task.State() == transfer.Cancelled {
					return transfer.ErrCancelled
				}
				if active.task.Held() {
					lastActivity = now
				}
			}
			if now.Sub(lastActivity) > inactivityTimeout {
				if len(completedFiles) > 0 && active == nil {
					return nil
				}
				return fmt.Errorf("%w: inactivity timeout", ErrTransfer)
			}
			if active != nil && (active.dataSinceAck > 0 || len(active.outOfOrder) > 0) && now.Sub(active.lastAckTime) >= sackMaxInterval {
				sendSACK(active)
			}
		case pkt, ok := <-recvCh:
			if !ok {
				return ErrSocket
			}
			if pktType, role, valid := VerifyPunchPacket(key[:], opts.SessionID, pkt.data); valid && role == RoleInitiator {
				// A late punch from another candidate must not redirect data ACKs.
				if pktType == TypePunch {
					sendTriple(conn, pkt.addr, punchAckPkt)
				}
				continue
			}
			frame, err := OpenFrame(aead, pkt.data)
			if err != nil || frame.Role != RoleInitiator {
				continue
			}
			lastActivity = time.Now()
			remoteAddr = pkt.addr
			done, herr := handleFrame(frame)
			if herr != nil {
				return herr
			}
			if done {
				return nil
			}
		}
	}
}
