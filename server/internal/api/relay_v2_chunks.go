package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"airclip/server/internal/protocol"
)

const relayIOTimeout = 90 * time.Second

func (x *relaySession) checkIndex(index int64) int {
	if index < 0 || index >= x.count {
		return http.StatusBadRequest
	}
	if index >= x.next+relayWindow {
		return http.StatusTooEarly
	}
	return 0
}

// Reserve before reading the body. Even when several sessions have filled
// their windows out of order, each must be able to upload its missing head.
func (rs *relayStore) reserve(id string, index, contentLength int64) (int, int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	x, code := rs.lookup(id)
	if code != 0 {
		return 0, code
	}
	if code = x.checkIndex(index); code != 0 {
		return 0, code
	}
	size := min(int64(relayChunkSize), x.meta.Size-index*relayChunkSize)
	if contentLength >= 0 && contentLength != size {
		return 0, http.StatusBadRequest
	}
	limit := relayMaxBytes
	if index != x.next || x.chunks[index] != nil {
		limit -= relayMaxActive * relayChunkSize
	}
	if rs.bytes+int(size) > limit {
		return 0, http.StatusTooManyRequests
	}
	rs.bytes += int(size)
	return int(size), 0
}

func readRelayChunk(w http.ResponseWriter, r *http.Request, data []byte, hash string) int {
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(relayIOTimeout))
	defer controller.SetReadDeadline(time.Time{})
	_, err := io.ReadFull(r.Body, data)
	if err == nil && r.ContentLength < 0 {
		var extra [1]byte
		if _, err = io.ReadFull(r.Body, extra[:]); err == io.EOF {
			err = nil
		} else if err == nil {
			return http.StatusBadRequest
		}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return http.StatusRequestTimeout
	}
	if err != nil {
		return http.StatusBadRequest
	}
	sum := sha256.Sum256(data)
	if hash != hex.EncodeToString(sum[:]) {
		return http.StatusBadRequest
	}
	return 0
}

func (s *Server) putRelayChunk(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	index, err := strconv.ParseInt(r.PathValue("index"), 10, 64)
	hash := r.Header.Get(relayHashHeader)
	if err != nil || len(hash) != sha256.Size*2 {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid chunk index or missing SHA-256")
		return
	}
	rs := s.relayV2
	size, code := rs.reserve(id, index, r.ContentLength)
	if code != 0 {
		relayReply(w, code, nil)
		return
	}
	data := make([]byte, size)
	code = readRelayChunk(w, r, data, hash)
	rs.mu.Lock()
	rs.bytes -= size
	var result relayStatus
	if code == 0 {
		var x *relaySession
		x, code = rs.lookup(id)
		if code == 0 {
			result = x.status()
			// A parallel PUT or ACK may have completed during the read.
			if c := x.chunks[index]; c != nil {
				if c.hash != hash {
					code = http.StatusConflict
				}
			} else if index >= x.next {
				x.chunks[index] = &relayChunk{data: data, hash: hash, refs: 1}
				rs.bytes += size
				x.progress = time.Now()
				x.signal()
			}
		}
	}
	rs.mu.Unlock()
	relayReply(w, code, result)
}

// A one-chunk file can be published before next advances from zero. Keep
// the same receiver across HTTP retries even if the socket reconnects.
// Legacy peers omit the header. Never switch owners after the first GET.
func (x *relaySession) checkPull(h http.Header, bind bool) int {
	const header = "X-AirClip-Pull-Id"
	id := h.Get(header)
	if values := h.Values(header); len(values) != 0 {
		if len(values) != 1 || len(id) != 32 {
			return http.StatusBadRequest
		}
		if _, err := hex.DecodeString(id); err != nil {
			return http.StatusBadRequest
		}
	}
	if x.pullID != "" || x.legacyPull {
		if x.pullID != id {
			return http.StatusConflict
		}
	} else if bind {
		x.pullID, x.legacyPull = id, id == ""
	} else if id != "" {
		return http.StatusConflict
	}
	return 0
}

// A single deadline covers every wake-up, including unrelated window changes.
func (s *Server) getRelayChunk(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	index, err := strconv.ParseInt(r.PathValue("index"), 10, 64)
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		relayReply(w, http.StatusBadRequest, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	rs := s.relayV2
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		rs.mu.Lock()
		x, code := rs.lookup(id)
		if code == 0 {
			code = x.checkIndex(index)
			if index >= 0 && index < x.next {
				code = http.StatusConflict
			}
		}
		if code == 0 {
			code = x.checkPull(r.Header, true)
		}
		if code != 0 {
			rs.mu.Unlock()
			relayReply(w, code, nil)
			return
		}
		if c := x.chunks[index]; c != nil {
			c.refs++
			rs.mu.Unlock()
			rs.sendChunk(w, x, c)
			return
		}
		changed := x.changed
		rs.mu.Unlock()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
}

func (rs *relayStore) sendChunk(w http.ResponseWriter, x *relaySession, c *relayChunk) {
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(relayIOTimeout))
	defer controller.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(c.data)))
	w.Header().Set(relayHashHeader, c.hash)
	n, err := w.Write(c.data)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.release(c)
	if err == nil && n == len(c.data) && !c.fetched && x.active() {
		c.fetched = true
		x.progress = time.Now()
	}
}

func (s *Server) ackRelay(w http.ResponseWriter, r *http.Request) {
	next, err := strconv.ParseInt(r.URL.Query().Get("next"), 10, 64)
	if err != nil || next < 0 || r.ContentLength != 0 {
		relayReply(w, http.StatusBadRequest, nil)
		return
	}
	rs := s.relayV2
	rs.mu.Lock()
	x, code := rs.lookup(r.PathValue("id"))
	var result relayStatus
	if code == 0 {
		code = x.checkPull(r.Header, false)
	}
	if code == 0 {
		code = rs.advance(x, next)
		result = x.status()
	}
	rs.mu.Unlock()
	relayReply(w, code, result)
}

func (rs *relayStore) advance(x *relaySession, next int64) int {
	if next <= x.next {
		return 0
	}
	if next > x.count || next > x.next+relayWindow {
		return http.StatusConflict
	}
	for i := x.next; i < next; i++ {
		c := x.chunks[i]
		if c == nil || !c.fetched {
			if c != nil && c.refs > 1 {
				// An ACK may race the final return from ResponseWriter.Write.
				return http.StatusTooEarly
			}
			return http.StatusConflict
		}
	}
	for i := x.next; i < next; i++ {
		rs.release(x.chunks[i])
		delete(x.chunks, i)
	}
	x.next = next
	x.progress = time.Now()
	if next == x.count {
		x.chunks = nil
		rs.active--
	}
	x.signal()
	return 0
}

func (s *Server) statusRelay(w http.ResponseWriter, r *http.Request) {
	after := int64(-1)
	if q := r.URL.Query(); q.Has("after") {
		var err error
		after, err = strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || after < 0 {
			relayReply(w, http.StatusBadRequest, nil)
			return
		}
	}
	rs := s.relayV2
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		rs.mu.Lock()
		x, code := rs.lookup(r.PathValue("id"))
		if code != 0 {
			rs.mu.Unlock()
			relayReply(w, code, nil)
			return
		}
		result, changed := x.status(), x.changed
		rs.mu.Unlock()
		if result.Done || result.Next > after {
			relayReply(w, 0, result)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-timer.C:
			after = -1
		}
	}
}

func (s *Server) deleteRelay(w http.ResponseWriter, r *http.Request) {
	rs := s.relayV2
	rs.mu.Lock()
	x, code := rs.lookup(r.PathValue("id"))
	var result relayStatus
	if code == 0 {
		rs.cancel(x)
		result = x.status()
	}
	rs.mu.Unlock()
	relayReply(w, code, result)
}
