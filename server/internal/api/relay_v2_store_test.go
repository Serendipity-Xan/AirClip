package api

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

func relayFixture() (*Server, *relaySession) {
	s := &Server{relayV2: newRelayStore()}
	x := &relaySession{meta: protocol.TransferMeta{TransferID: "id", Size: relayChunkSize * 2}, count: 2,
		chunks: make(map[int64]*relayChunk), changed: make(chan struct{}), progress: time.Now()}
	s.relayV2.byID["id"] = x
	s.relayV2.byFile[fileKey(x.meta)] = x
	s.relayV2.active++
	return s, x
}

func TestRelayV2MemoryAndReceipts(t *testing.T) {
	s, x := relayFixture()
	rs := s.relayV2
	rs.bytes = relayMaxBytes - relayMaxActive*relayChunkSize
	if _, code := rs.reserve("id", 1, relayChunkSize); code != 429 {
		t.Fatalf("out-of-order reservation=%d", code)
	}
	for i := range relayMaxActive {
		if _, code := rs.reserve("id", 0, relayChunkSize); code != 0 {
			t.Fatalf("head reservation %d=%d", i, code)
		}
	}
	if _, code := rs.reserve("id", 0, relayChunkSize); code != 429 || rs.bytes != relayMaxBytes {
		t.Fatal("global limit exceeded")
	}
	// Model two pending chunks with one pinned response at cancellation.
	rs.bytes = 2 * relayChunkSize
	pinned := &relayChunk{data: make([]byte, relayChunkSize), refs: 2}
	x.chunks[0] = pinned
	x.chunks[1] = &relayChunk{data: make([]byte, relayChunkSize), refs: 1}
	rs.cancel(x)
	if rs.active != 0 || rs.bytes != relayChunkSize || len(x.chunks) != 0 {
		t.Fatal("cancel released pinned memory or leaked chunks")
	}
	rs.release(pinned)
	if _, code := rs.lookup("id"); code != 410 || rs.bytes != 0 {
		t.Fatal("cancel tombstone or byte count incorrect")
	}
	x.progress = time.Now().Add(-relayTTL)
	rs.cleanExpired()
	if len(rs.byID)+len(rs.byFile) != 0 {
		t.Fatal("cancel receipt retained past expiry")
	}
}

func TestRelayV2OnlyProgressExtendsLease(t *testing.T) {
	s, x := relayFixture()
	rs := s.relayV2
	data := bytes.Repeat([]byte{42}, relayChunkSize)
	put := func(body []byte, want int) {
		r := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(body))
		r.SetPathValue("id", "id")
		r.SetPathValue("index", "0")
		r.Header.Set(relayHashHeader, fmt.Sprintf("%x", sha256.Sum256(data)))
		r.ContentLength = -1
		w := httptest.NewRecorder()
		s.putRelayChunk(w, r)
		if w.Code != want {
			t.Fatalf("PUT = %d, want %d", w.Code, want)
		}
	}
	put(data[:10], 400)
	put(append(data, 0), 400)
	if rs.bytes != 0 {
		t.Fatal("failed PUT leaked memory")
	}
	put(data, 200)
	get := func(path string, handler http.HandlerFunc, want int) {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.SetPathValue("id", "id")
		r.SetPathValue("index", "0")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != want {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
	get("/chunk", s.getRelayChunk, 200)
	original := time.Now().Add(-9 * time.Minute)
	x.progress = original
	get("/status", s.statusRelay, 200)
	get("/chunk", s.getRelayChunk, 200)
	put(data, 200)
	rs.advance(x, 0)
	if x.progress != original || rs.bytes != relayChunkSize {
		t.Fatal("duplicate data or polling extended lease")
	}
	x.progress = time.Now().Add(-relayTTL)
	get("/status", s.statusRelay, 404)
	if rs.active != 0 || rs.bytes != 0 || len(rs.byFile) != 0 {
		t.Fatal("expired data not freed")
	}
}

func TestRelayV2ShutdownAndCompletionExpiry(t *testing.T) {
	for _, complete := range []bool{true, false} {
		s, x := relayFixture()
		rs := s.relayV2
		for i := range x.count {
			x.chunks[i] = &relayChunk{refs: 1, data: []byte{0}, fetched: true}
			rs.bytes++
		}
		changed := x.changed
		if complete {
			if code := rs.advance(x, x.count); code != 0 || !x.status().Done {
				t.Fatal("final ack failed")
			}
			rs.cleanExpired()
			if len(rs.byID) != 1 {
				t.Fatal("receipt not retained")
			}
			x.progress = time.Now().Add(-relayTTL)
			rs.cleanExpired()
		} else {
			rs.shutdown()
		}
		select {
		case <-changed:
		default:
			t.Fatal("waiters not woken")
		}
		if rs.active != 0 || rs.bytes != 0 || len(rs.byID)+len(rs.byFile) != 0 {
			t.Fatal("resources not freed")
		}
	}
}
