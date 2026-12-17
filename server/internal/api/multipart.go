package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/server/internal/protocol"
	"airclip/server/internal/relay"
	"airclip/server/internal/store"
)

const (
	DefaultMultipartChunkSize     = int64(512 * 1024)      // 512 KiB
	MinMultipartChunkSize         = int64(64 * 1024)       // 64 KiB
	MaxMultipartChunkSize         = int64(2 * 1024 * 1024) // 2 MiB
	MaxMultipartChunkCount        = 100000
	MaxMultipartPendingBytes      = int64(8 * 1024 * 1024) // 8 MiB per online session
	DefaultMultipartIdleTTL       = 2 * time.Minute
	DefaultMultipartCleanInterval = 15 * time.Second
	defaultMultipartDrainTimeout  = 2 * time.Minute
)

var errMultipartExpired = errors.New("multipart session expired due to inactivity")

type multipartSession struct {
	meta            protocol.TransferMeta
	mode            string
	chunkSize       int64
	chunkCount      int
	maxPendingBytes int64

	mu           sync.Mutex
	cond         *sync.Cond
	lastActivity time.Time
	closed       bool
	completing   bool
	abortedErr   error

	received    []bool
	chunkLens   []int64
	receivedCnt int
	totalBytes  int64

	// Online streaming reassembler state.
	stream         *relay.StreamSession
	nextExpected   int
	pending        map[int][]byte
	pendingBytes   int64
	flusherDone    chan struct{}
	claimWatchStop chan struct{}
	claimStopOnce  sync.Once

	// Offline disk spool state.
	tmpPath string
	tmpFile *os.File
}

func (ms *multipartSession) stopClaimWatch() {
	if ms.claimWatchStop == nil {
		return
	}
	ms.claimStopOnce.Do(func() {
		close(ms.claimWatchStop)
	})
}

func (ms *multipartSession) abort(err error) {
	ms.stopClaimWatch()

	ms.mu.Lock()
	if ms.abortedErr == nil && err != nil {
		ms.abortedErr = err
	}
	ms.closed = true
	ms.pending = nil
	ms.pendingBytes = 0
	tmpFile := ms.tmpFile
	ms.tmpFile = nil
	tmpPath := ms.tmpPath
	ms.tmpPath = ""
	if ms.cond != nil {
		ms.cond.Broadcast()
	}
	stream := ms.stream
	ms.mu.Unlock()

	if stream != nil {
		stream.CloseWriter(err)
	}
	if tmpFile != nil {
		_ = tmpFile.Close()
	}
	if tmpPath != "" {
		_ = os.Remove(tmpPath)
	}
}

func (ms *multipartSession) runFlusher() {
	defer close(ms.flusherDone)

	for {
		ms.mu.Lock()
		for {
			if ms.closed || ms.abortedErr != nil {
				err := ms.abortedErr
				if err == nil {
					err = io.ErrClosedPipe
				}
				ms.pending = nil
				ms.pendingBytes = 0
				ms.cond.Broadcast()
				ms.mu.Unlock()
				ms.stream.CloseWriter(err)
				return
			}
			if ms.nextExpected >= ms.chunkCount {
				ms.pending = nil
				ms.pendingBytes = 0
				ms.cond.Broadcast()
				ms.mu.Unlock()
				ms.stream.CloseWriter(nil)
				return
			}
			if _, ok := ms.pending[ms.nextExpected]; ok {
				break
			}
			ms.cond.Wait()
		}

		idx := ms.nextExpected
		chunk := ms.pending[idx]
		delete(ms.pending, idx)
		ms.pendingBytes -= int64(len(chunk))
		ms.nextExpected++
		ms.lastActivity = time.Now()
		ms.cond.Broadcast()
		ms.mu.Unlock()

		if len(chunk) > 0 {
			if _, err := ms.stream.Writer().Write(chunk); err != nil {
				ms.mu.Lock()
				if ms.abortedErr == nil {
					ms.abortedErr = err
				}
				ms.closed = true
				ms.pending = nil
				ms.pendingBytes = 0
				ms.cond.Broadcast()
				ms.mu.Unlock()
				ms.stream.CloseWriter(err)
				return
			}
			ms.mu.Lock()
			ms.lastActivity = time.Now()
			ms.mu.Unlock()
		}
	}
}

func (s *Server) getMultipart(transferID string) (*multipartSession, bool) {
	s.multipartMu.Lock()
	ms, ok := s.multipart[transferID]
	s.multipartMu.Unlock()
	return ms, ok
}

func (s *Server) removeMultipart(transferID string, expected *multipartSession) bool {
	s.multipartMu.Lock()
	defer s.multipartMu.Unlock()
	cur, ok := s.multipart[transferID]
	if !ok {
		return false
	}
	if expected != nil && cur != expected {
		return false
	}
	delete(s.multipart, transferID)
	return true
}

func (s *Server) startMultipartJanitor() {
	go func() {
		ticker := time.NewTicker(DefaultMultipartCleanInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.shutdownCh:
				return
			case <-ticker.C:
				s.relayV2.cleanExpired()
				if removed := s.CleanExpiredMultipart(); removed > 0 {
					s.logger.Info("cleaned abandoned multipart sessions", "removed", removed)
				}
			}
		}
	}()
}

// CleanExpiredMultipart aborts and removes any multipart upload sessions that have
// been idle longer than the configured idle TTL (default 2 minutes).
func (s *Server) CleanExpiredMultipart() int {
	s.multipartMu.Lock()
	ttl := s.multipartIdleTTL
	if ttl <= 0 {
		ttl = DefaultMultipartIdleTTL
	}
	now := time.Now()
	var expired []*multipartSession
	for id, ms := range s.multipart {
		ms.mu.Lock()
		idle := now.Sub(ms.lastActivity)
		completing := ms.completing
		ms.mu.Unlock()
		if !completing && idle > ttl {
			delete(s.multipart, id)
			expired = append(expired, ms)
		}
	}
	s.multipartMu.Unlock()

	for _, ms := range expired {
		if ms.mode == protocol.ModeStream && ms.stream != nil {
			if s.hub.CancelStream(ms.meta.TransferID, errMultipartExpired) {
				ms.stream.Finish(errMultipartExpired)
			}
		}
		ms.abort(errMultipartExpired)
	}
	return len(expired)
}

func (s *Server) abortAllMultipart() {
	s.multipartMu.Lock()
	sessions := make([]*multipartSession, 0, len(s.multipart))
	for id, ms := range s.multipart {
		sessions = append(sessions, ms)
		delete(s.multipart, id)
	}
	s.multipartMu.Unlock()

	for _, ms := range sessions {
		if ms.mode == protocol.ModeStream && ms.stream != nil {
			if s.hub.CancelStream(ms.meta.TransferID, io.ErrClosedPipe) {
				ms.stream.Finish(io.ErrClosedPipe)
			}
		}
		ms.abort(io.ErrClosedPipe)
	}
}

func (s *Server) startMultipartClaimWatchdog(ms *multipartSession) {
	timeout := s.receiverTimeout
	go func() {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-ms.stream.Claimed():
			return
		case <-ms.claimWatchStop:
			return
		case <-s.shutdownCh:
			return
		case <-timer.C:
			if s.hub.CancelStream(ms.meta.TransferID, errReceiverTimeout) {
				ms.stream.Finish(errReceiverTimeout)
				s.removeMultipart(ms.meta.TransferID, ms)
				ms.abort(errReceiverTimeout)
			}
		}
	}()
}

func parseMultipartHeaders(r *http.Request) (protocol.TransferMeta, int64, int, error) {
	meta, err := parsePushHeaders(r)
	if err != nil {
		return protocol.TransferMeta{}, 0, 0, err
	}
	// Init has an empty body so r.ContentLength is 0; treat omitted X-AirClip-Size as unknown (-1).
	if strings.TrimSpace(r.Header.Get(protocol.HeaderSize)) == "" {
		meta.Size = -1
	}

	chunkSize := DefaultMultipartChunkSize
	if v := strings.TrimSpace(r.Header.Get(protocol.HeaderChunkSize)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < MinMultipartChunkSize || n > MaxMultipartChunkSize {
			return protocol.TransferMeta{}, 0, 0, fmt.Errorf(
				"X-AirClip-Chunk-Size must be between %d and %d",
				MinMultipartChunkSize, MaxMultipartChunkSize,
			)
		}
		chunkSize = n
	}

	rawCount := strings.TrimSpace(r.Header.Get(protocol.HeaderChunkCount))
	if rawCount == "" {
		return protocol.TransferMeta{}, 0, 0, errors.New("X-AirClip-Chunk-Count header is required")
	}
	chunkCount, err := strconv.Atoi(rawCount)
	if err != nil || chunkCount < 1 || chunkCount > MaxMultipartChunkCount {
		return protocol.TransferMeta{}, 0, 0, fmt.Errorf(
			"X-AirClip-Chunk-Count must be between 1 and %d",
			MaxMultipartChunkCount,
		)
	}

	return meta, chunkSize, chunkCount, nil
}

func (s *Server) handleMultipartInit(w http.ResponseWriter, r *http.Request) {
	meta, chunkSize, chunkCount, err := parseMultipartHeaders(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, err.Error())
		return
	}

	permission, ok := s.admitRelay(w, r, meta)
	if !ok {
		return
	}

	// Online path: 4 MiB RingPipe + bounded 8 MiB out-of-order reassembler.
	if s.hub.IsOnline(meta.ToDeviceID) {
		meta.Mode = protocol.ModeStream
		sess := s.hub.CreateStream(meta)

		ms := &multipartSession{
			meta:            meta,
			mode:            protocol.ModeStream,
			chunkSize:       chunkSize,
			chunkCount:      chunkCount,
			maxPendingBytes: MaxMultipartPendingBytes,
			lastActivity:    time.Now(),
			received:        make([]bool, chunkCount),
			chunkLens:       make([]int64, chunkCount),
			stream:          sess,
			pending:         make(map[int][]byte),
			flusherDone:     make(chan struct{}),
			claimWatchStop:  make(chan struct{}),
		}
		ms.cond = sync.NewCond(&ms.mu)

		s.multipartMu.Lock()
		s.multipart[meta.TransferID] = ms
		s.multipartMu.Unlock()

		pushed := s.hub.SendJSON(meta.ToDeviceID, protocol.WSIncomingTransferMessage{
			Type:     "incoming_transfer",
			Transfer: meta,
		})
		if pushed {
			go ms.runFlusher()
			s.startMultipartClaimWatchdog(ms)

			writeJSON(w, http.StatusOK, protocol.MultipartInitResponse{
				OK:         true,
				TransferID: meta.TransferID,
				Mode:       protocol.ModeStream,
				ChunkSize:  chunkSize,
				ChunkCount: chunkCount,
			})
			return
		}

		// Target dropped right as we attempted to signal it; clean up and fall back to offline spool.
		s.removeMultipart(meta.TransferID, ms)
		s.hub.CancelStream(meta.TransferID, errors.New("target disconnected before signal"))
	}

	// Only an authorized init can create a disk-backed multipart session.
	if !permission.canStore(w) {
		return
	}
	meta.Mode = protocol.ModeOffline
	if err := s.offline.CheckQuota(meta.Size); err != nil {
		s.writeOfflineStoreError(w, err)
		return
	}
	// Non-final chunks are full chunkSize bytes; reject impossible chunk counts early.
	if chunkCount > 1 && int64(chunkCount-1)*chunkSize > s.offline.MaxFileBytes() {
		s.writeOfflineStoreError(w, store.ErrOfflineTooLarge)
		return
	}

	tmpPath, tmpFile, err := s.offline.CreateTempFile(meta.TransferID)
	if err != nil {
		s.logger.Error("failed to create multipart offline temp file", "transfer_id", meta.TransferID, "err", err)
		writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to prepare offline transfer")
		return
	}

	ms := &multipartSession{
		meta:         meta,
		mode:         protocol.ModeOffline,
		chunkSize:    chunkSize,
		chunkCount:   chunkCount,
		lastActivity: time.Now(),
		received:     make([]bool, chunkCount),
		chunkLens:    make([]int64, chunkCount),
		tmpPath:      tmpPath,
		tmpFile:      tmpFile,
	}

	s.multipartMu.Lock()
	s.multipart[meta.TransferID] = ms
	s.multipartMu.Unlock()

	writeJSON(w, http.StatusOK, protocol.MultipartInitResponse{
		OK:         true,
		TransferID: meta.TransferID,
		Mode:       protocol.ModeOffline,
		ChunkSize:  chunkSize,
		ChunkCount: chunkCount,
	})
}

func (s *Server) handleMultipartChunk(w http.ResponseWriter, r *http.Request) {
	transferID := strings.TrimSpace(r.PathValue("transfer_id"))
	if !protocol.IsSafeID(transferID) {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "multipart transfer not found")
		return
	}

	idxStr := strings.TrimSpace(r.PathValue("chunk_index"))
	chunkIndex, err := strconv.Atoi(idxStr)
	if err != nil || chunkIndex < 0 {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid chunk_index")
		return
	}

	ms, ok := s.getMultipart(transferID)
	if !ok {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "multipart transfer not found")
		return
	}

	if chunkIndex >= ms.chunkCount {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "chunk_index out of range")
		return
	}

	// Read bounded chunk payload before locking session mutex so TCP reads run fully in parallel.
	data, err := io.ReadAll(io.LimitReader(r.Body, ms.chunkSize+1))
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "failed to read chunk body")
		return
	}
	if int64(len(data)) > ms.chunkSize {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "chunk exceeds declared X-AirClip-Chunk-Size")
		return
	}

	if ms.mode == protocol.ModeStream {
		s.handleMultipartChunkOnline(w, r, ms, chunkIndex, data)
		return
	}
	s.handleMultipartChunkOffline(w, r, ms, chunkIndex, data)
}

func (s *Server) handleMultipartChunkOnline(w http.ResponseWriter, r *http.Request, ms *multipartSession, chunkIndex int, data []byte) {
	ms.mu.Lock()
	ms.lastActivity = time.Now()

	if ms.abortedErr != nil || ms.closed {
		abortedErr := ms.abortedErr
		ms.mu.Unlock()
		if errors.Is(abortedErr, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer in time")
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "multipart stream aborted")
		return
	}
	if ms.completing {
		ms.mu.Unlock()
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "multipart upload already completing")
		return
	}

	// Idempotent duplicate chunk handling.
	if ms.received[chunkIndex] {
		prevLen := ms.chunkLens[chunkIndex]
		ms.mu.Unlock()
		if prevLen != int64(len(data)) {
			writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "conflicting duplicate chunk size")
			return
		}
		writeJSON(w, http.StatusOK, protocol.MultipartChunkResponse{
			OK:         true,
			ChunkIndex: chunkIndex,
			Bytes:      int64(len(data)),
		})
		return
	}

	// Bounded 8 MiB out-of-order window backpressure: never block chunkIndex == nextExpected
	// so the head-of-line chunk can always make progress and drain the window.
	if chunkIndex != ms.nextExpected && ms.pendingBytes+int64(len(data)) > ms.maxPendingBytes {
		stop := context.AfterFunc(r.Context(), func() {
			ms.mu.Lock()
			ms.cond.Broadcast()
			ms.mu.Unlock()
		})

		for !ms.closed && ms.abortedErr == nil && !ms.completing &&
			chunkIndex != ms.nextExpected &&
			ms.pendingBytes+int64(len(data)) > ms.maxPendingBytes {
			if r.Context().Err() != nil {
				ms.mu.Unlock()
				stop()
				return
			}
			ms.cond.Wait()
		}
		stop()
	}

	if ms.abortedErr != nil || ms.closed {
		abortedErr := ms.abortedErr
		ms.mu.Unlock()
		if errors.Is(abortedErr, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer in time")
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "multipart stream aborted")
		return
	}
	if ms.completing {
		ms.mu.Unlock()
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "multipart upload already completing")
		return
	}
	if ms.received[chunkIndex] {
		prevLen := ms.chunkLens[chunkIndex]
		ms.mu.Unlock()
		if prevLen != int64(len(data)) {
			writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "conflicting duplicate chunk size")
			return
		}
		writeJSON(w, http.StatusOK, protocol.MultipartChunkResponse{
			OK:         true,
			ChunkIndex: chunkIndex,
			Bytes:      int64(len(data)),
		})
		return
	}

	ms.received[chunkIndex] = true
	ms.chunkLens[chunkIndex] = int64(len(data))
	ms.receivedCnt++
	ms.totalBytes += int64(len(data))
	ms.pending[chunkIndex] = data
	ms.pendingBytes += int64(len(data))
	ms.lastActivity = time.Now()
	ms.cond.Broadcast()
	ms.mu.Unlock()

	writeJSON(w, http.StatusOK, protocol.MultipartChunkResponse{
		OK:         true,
		ChunkIndex: chunkIndex,
		Bytes:      int64(len(data)),
	})
}

func (s *Server) handleMultipartChunkOffline(w http.ResponseWriter, r *http.Request, ms *multipartSession, chunkIndex int, data []byte) {
	// For offset-based WriteAt assembly, all non-final chunks must be exactly chunkSize bytes.
	if chunkIndex < ms.chunkCount-1 && int64(len(data)) != ms.chunkSize {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "non-final chunk size must equal X-AirClip-Chunk-Size")
		return
	}

	offset := int64(chunkIndex) * ms.chunkSize
	endPos := offset + int64(len(data))
	if ms.meta.Size >= 0 && (endPos > ms.meta.Size || (chunkIndex == ms.chunkCount-1 && endPos != ms.meta.Size)) {
		s.writeOfflineStoreError(w, store.ErrOfflineSizeMismatch)
		return
	}

	ms.mu.Lock()
	if ms.closed || ms.completing || ms.tmpFile == nil {
		ms.mu.Unlock()
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "multipart transfer no longer active")
		return
	}

	alreadyReceived := ms.received[chunkIndex]
	if alreadyReceived && ms.chunkLens[chunkIndex] != int64(len(data)) {
		ms.mu.Unlock()
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "conflicting duplicate chunk size")
		return
	}

	newTotal := ms.totalBytes
	if !alreadyReceived {
		newTotal += int64(len(data))
	}
	maxOfflineBytes := s.offline.MaxFileBytes()
	if endPos > maxOfflineBytes || newTotal > maxOfflineBytes {
		ms.mu.Unlock()
		s.removeMultipart(ms.meta.TransferID, ms)
		ms.abort(store.ErrOfflineTooLarge)
		s.writeOfflineStoreError(w, store.ErrOfflineTooLarge)
		return
	}

	if len(data) > 0 {
		nw, err := ms.tmpFile.WriteAt(data, offset)
		if err != nil || nw != len(data) {
			ms.mu.Unlock()
			s.logger.Error("failed to write multipart offline chunk", "transfer_id", ms.meta.TransferID, "chunk", chunkIndex, "err", err)
			writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to write offline chunk")
			return
		}
	}

	if !alreadyReceived {
		ms.received[chunkIndex] = true
		ms.chunkLens[chunkIndex] = int64(len(data))
		ms.receivedCnt++
		ms.totalBytes = newTotal
	}
	ms.lastActivity = time.Now()
	ms.mu.Unlock()

	writeJSON(w, http.StatusOK, protocol.MultipartChunkResponse{
		OK:         true,
		ChunkIndex: chunkIndex,
		Bytes:      int64(len(data)),
	})
}

func (s *Server) handleMultipartComplete(w http.ResponseWriter, r *http.Request) {
	transferID := strings.TrimSpace(r.PathValue("transfer_id"))
	if !protocol.IsSafeID(transferID) {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "multipart transfer not found")
		return
	}

	ms, ok := s.getMultipart(transferID)
	if !ok {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "multipart transfer not found")
		return
	}

	ms.mu.Lock()
	if ms.abortedErr != nil || ms.closed {
		abortedErr := ms.abortedErr
		ms.mu.Unlock()
		s.removeMultipart(transferID, ms)
		if errors.Is(abortedErr, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer in time")
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "multipart transfer aborted")
		return
	}
	if ms.completing {
		ms.mu.Unlock()
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "multipart transfer already completing")
		return
	}
	if ms.receivedCnt != ms.chunkCount {
		got := ms.receivedCnt
		want := ms.chunkCount
		ms.mu.Unlock()
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, fmt.Sprintf("incomplete multipart upload: received %d of %d chunks", got, want))
		return
	}

	ms.completing = true
	totalBytes := ms.totalBytes
	meta := ms.meta

	if ms.mode == protocol.ModeOffline {
		ms.closed = true
		tmpFile := ms.tmpFile
		ms.tmpFile = nil
		tmpPath := ms.tmpPath
		ms.tmpPath = ""
		ms.mu.Unlock()

		s.removeMultipart(transferID, ms)

		if tmpFile != nil {
			if err := tmpFile.Close(); err != nil {
				_ = os.Remove(tmpPath)
				s.logger.Error("failed to close multipart offline temp file", "transfer_id", transferID, "err", err)
				writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to finalize offline transfer")
				return
			}
		}

		saved, err := s.offline.CommitTempFile(meta, tmpPath, totalBytes)
		if err != nil {
			s.writeOfflineStoreError(w, err)
			return
		}

		writeJSON(w, http.StatusAccepted, protocol.RelayPushResponse{
			OK:         true,
			TransferID: saved.TransferID,
			Mode:       protocol.ModeOffline,
			Bytes:      saved.Size,
		})
		return
	}

	// Online mode: wake flusher, take ownership out of active map, wait for flusher & receiver completion.
	ms.cond.Broadcast()
	ms.mu.Unlock()
	s.removeMultipart(transferID, ms)

	// 1. Wait for flusher to finish writing all chunks and close RingPipe writer.
	select {
	case <-ms.flusherDone:
	case <-r.Context().Done():
		if s.hub.CancelStream(transferID, r.Context().Err()) {
			ms.stream.Finish(r.Context().Err())
		}
		ms.abort(r.Context().Err())
		return
	}

	ms.mu.Lock()
	abortedErr := ms.abortedErr
	ms.mu.Unlock()
	if abortedErr != nil {
		ms.stopClaimWatch()
		if errors.Is(abortedErr, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer in time")
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "live stream aborted before completion")
		return
	}

	// 2. Wait for receiver to finish draining RingPipe (bounded by drain timeout / client ctx).
	drainTimer := time.NewTimer(defaultMultipartDrainTimeout)
	defer drainTimer.Stop()

	var recvErr error
	var committed <-chan bool
	select {
	case result := <-ms.stream.Done():
		recvErr, committed = result.Err, result.Committed
		ms.stopClaimWatch()
	case <-drainTimer.C:
		ms.stopClaimWatch()
		if s.hub.CancelStream(transferID, errReceiverTimeout) {
			recvErr = errReceiverTimeout
		} else {
			ms.stream.CloseWriter(errReceiverTimeout)
			recvErr = errReceiverTimeout
		}
	case <-r.Context().Done():
		ms.stopClaimWatch()
		if s.hub.CancelStream(transferID, r.Context().Err()) {
			ms.stream.Finish(r.Context().Err())
		}
		ms.abort(r.Context().Err())
		return
	}

	if recvErr != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(recvErr, errReceiverTimeout) {
			writeError(w, http.StatusGatewayTimeout, protocol.ErrCodeReceiverTimeout, "target device did not pull transfer in time")
			return
		}
		writeError(w, http.StatusBadGateway, protocol.ErrCodeStreamAborted, "live stream aborted before completion")
		return
	}

	s.finishLiveRelay(w, r, transferID, totalBytes, committed)
}

func (s *Server) writeOfflineStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrOfflineSizeMismatch):
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "payload size does not match X-AirClip-Size")
	case errors.Is(err, store.ErrOfflineTooLarge):
		writeError(
			w,
			http.StatusConflict,
			protocol.ErrCodeTargetOfflineTooLarge,
			fmt.Sprintf("目标设备离线，超过 %s 的文件不暂存服务器", s.offlineLimitLabel()),
		)
	case errors.Is(err, store.ErrOfflineQuotaFull):
		writeError(
			w,
			http.StatusInsufficientStorage,
			protocol.ErrCodeOfflineQuotaFull,
			"离线缓存池已满，请稍后再试或等待目标设备上线拉取",
		)
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return
	default:
		s.logger.Error("offline store operation failed", "err", err)
		writeError(w, http.StatusInternalServerError, protocol.ErrCodeInternal, "failed to store offline transfer")
	}
}
