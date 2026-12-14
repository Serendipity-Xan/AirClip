package relay_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"airclip/server/internal/relay"
)

func TestRingPipeConcurrentReadWriteWrapAround(t *testing.T) {
	const (
		pipeCap   = 64 * 1024        // small cap forces many ring wrap-arounds
		totalSize = 4 * 1024 * 1024  // 4 MiB total
	)
	payload := make([]byte, totalSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantHash := sha256.Sum256(payload)

	rp := relay.NewRingPipe(pipeCap)
	if rp.Cap() != pipeCap {
		t.Fatalf("Cap() = %d, want %d", rp.Cap(), pipeCap)
	}

	writeErrCh := make(chan error, 1)
	go func() {
		// Write using prime-sized chunks to stress wrap-around boundaries.
		const step = 7919
		for off := 0; off < len(payload); {
			end := off + step
			if end > len(payload) {
				end = len(payload)
			}
			n, err := rp.Write(payload[off:end])
			if err != nil {
				writeErrCh <- err
				return
			}
			if n != end-off {
				writeErrCh <- io.ErrShortWrite
				return
			}
			off = end
		}
		writeErrCh <- rp.Close()
	}()

	h := sha256.New()
	readBuf := make([]byte, 13337) // prime-sized read buffer
	var readTotal int64
	for {
		n, err := rp.Read(readBuf)
		if n > 0 {
			_, _ = h.Write(readBuf[:n])
			readTotal += int64(n)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
	}

	if err := <-writeErrCh; err != nil {
		t.Fatalf("writer error: %v", err)
	}
	if readTotal != totalSize {
		t.Fatalf("readTotal = %d, want %d", readTotal, totalSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("SHA-256 mismatch: got %s want %s", got, hex.EncodeToString(wantHash[:]))
	}
}

func TestRingPipeBackpressureAndAsyncBuffering(t *testing.T) {
	rp := relay.NewRingPipe(4096)

	// Writing up to full capacity must not block even with no reader yet.
	first := bytes.Repeat([]byte("A"), 4096)
	n, err := rp.Write(first)
	if err != nil || n != 4096 {
		t.Fatalf("initial fill Write: n=%d err=%v", n, err)
	}
	if rp.Len() != 4096 {
		t.Fatalf("Len() = %d, want 4096", rp.Len())
	}

	// Next write must block until reader drains space.
	second := bytes.Repeat([]byte("B"), 1024)
	writeDone := make(chan error, 1)
	go func() {
		_, err := rp.Write(second)
		writeDone <- err
	}()

	select {
	case err := <-writeDone:
		t.Fatalf("expected Write to block on full RingPipe, returned early with err=%v", err)
	case <-time.After(40 * time.Millisecond):
	}

	// Drain 2048 bytes -> blocked writer should now unblock and finish.
	buf := make([]byte, 2048)
	rn, err := io.ReadFull(rp, buf)
	if err != nil || rn != 2048 {
		t.Fatalf("ReadFull: n=%d err=%v", rn, err)
	}
	if !bytes.Equal(buf, bytes.Repeat([]byte("A"), 2048)) {
		t.Fatalf("unexpected first 2048 bytes")
	}

	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("second Write failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("blocked Write did not unblock after reader drained space")
	}

	// Clean close drains all remaining bytes before io.EOF.
	if err := rp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rest, err := io.ReadAll(rp)
	if err != nil {
		t.Fatalf("ReadAll after Close: %v", err)
	}
	wantRest := append(bytes.Repeat([]byte("A"), 2048), second...)
	if !bytes.Equal(rest, wantRest) {
		t.Fatalf("remaining bytes mismatch: len=%d want=%d", len(rest), len(wantRest))
	}
}

func TestRingPipeErrorPropagationAndCloseRead(t *testing.T) {
	boom := errors.New("boom")

	// Case 1: CloseWithError unblocks blocked reader and propagates exact error.
	rp1 := relay.NewRingPipe(1024)
	readErrCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		_, err := rp1.Read(buf)
		readErrCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	_ = rp1.CloseWithError(boom)

	select {
	case err := <-readErrCh:
		if !errors.Is(err, boom) {
			t.Fatalf("reader err = %v, want %v", err, boom)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("reader did not unblock on CloseWithError")
	}

	// Case 2: CloseRead unblocks blocked writer on full pipe and propagates error.
	rp2 := relay.NewRingPipe(1024)
	if _, err := rp2.Write(bytes.Repeat([]byte("X"), 1024)); err != nil {
		t.Fatalf("fill rp2: %v", err)
	}
	writeErrCh := make(chan error, 1)
	go func() {
		_, err := rp2.Write([]byte("more"))
		writeErrCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	readAbort := errors.New("receiver disconnected")
	_ = rp2.CloseRead(readAbort)

	select {
	case err := <-writeErrCh:
		if !errors.Is(err, readAbort) {
			t.Fatalf("writer err = %v, want %v", err, readAbort)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("writer did not unblock on CloseRead")
	}

	// Case 3: Default size constructor creates 4 MiB pipe.
	rpDefault := relay.NewRingPipe(0)
	if rpDefault.Cap() != relay.DefaultRingPipeSize || rpDefault.Cap() != 4*1024*1024 {
		t.Fatalf("default Cap() = %d, want 4 MiB", rpDefault.Cap())
	}
}
