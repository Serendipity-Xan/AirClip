package relay

import (
	"io"
	"sync"
)

// DefaultRingPipeSize is the default 4 MiB ring buffer size used to decouple
// high-RTT upload and download WAN legs on live streaming relays.
const DefaultRingPipeSize = 4 * 1024 * 1024

// RingPipe is a thread-safe bounded circular byte buffer implementing
// io.ReadWriteCloser plus CloseWithError and CloseRead.
//
// Unlike io.Pipe, writes succeed immediately while buffer space is available,
// preventing lockstep stalls across independent WAN TCP connections.
type RingPipe struct {
	mu       sync.Mutex
	notEmpty *sync.Cond
	notFull  *sync.Cond

	buf     []byte
	r       int
	w       int
	size    int
	wClosed bool
	wErr    error
	rClosed bool
	rErr    error
}

// NewRingPipe constructs a RingPipe with the specified capacity in bytes.
// If capacity <= 0, DefaultRingPipeSize (4 MiB) is used.
func NewRingPipe(capacity int) *RingPipe {
	if capacity <= 0 {
		capacity = DefaultRingPipeSize
	}
	rp := &RingPipe{
		buf: make([]byte, capacity),
	}
	rp.notEmpty = sync.NewCond(&rp.mu)
	rp.notFull = sync.NewCond(&rp.mu)
	return rp
}

// Cap returns the fixed capacity of the circular buffer in bytes.
func (p *RingPipe) Cap() int {
	return len(p.buf)
}

// Len returns the number of unread bytes currently buffered in the pipe.
func (p *RingPipe) Len() int {
	p.mu.Lock()
	n := p.size
	p.mu.Unlock()
	return n
}

// Write copies all bytes from data into the ring buffer, blocking when full
// until a reader frees space or either end is closed.
func (p *RingPipe) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(data) == 0 {
		if p.rClosed {
			return 0, p.readClosedErrLocked()
		}
		if p.wClosed {
			return 0, p.writeClosedErrLocked()
		}
		return 0, nil
	}

	written := 0
	for len(data) > 0 {
		for p.size == len(p.buf) && !p.wClosed && !p.rClosed {
			p.notFull.Wait()
		}
		if p.rClosed {
			return written, p.readClosedErrLocked()
		}
		if p.wClosed {
			return written, p.writeClosedErrLocked()
		}

		avail := len(p.buf) - p.size
		n := len(data)
		if n > avail {
			n = avail
		}

		first := len(p.buf) - p.w
		if first > n {
			first = n
		}
		copy(p.buf[p.w:p.w+first], data[:first])
		if first < n {
			copy(p.buf[:n-first], data[first:n])
		}

		p.w = (p.w + n) % len(p.buf)
		p.size += n
		written += n
		data = data[n:]

		p.notEmpty.Broadcast()
	}

	return written, nil
}

// Read reads up to len(dst) bytes from the ring buffer, blocking when empty
// until a writer provides data or either end is closed.
//
// On a clean writer close (Close or CloseWithError(nil)), all buffered bytes
// are drained before returning io.EOF. On an error writer close, the error is
// returned immediately so aborted streams stop transferring promptly.
func (p *RingPipe) Read(dst []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(dst) == 0 {
		if p.rClosed {
			return 0, io.ErrClosedPipe
		}
		if p.wClosed && p.wErr != nil {
			return 0, p.wErr
		}
		if p.size == 0 && p.wClosed {
			return 0, io.EOF
		}
		return 0, nil
	}

	for p.size == 0 && !p.wClosed && !p.rClosed {
		p.notEmpty.Wait()
	}

	if p.rClosed {
		return 0, io.ErrClosedPipe
	}
	if p.wClosed && p.wErr != nil {
		return 0, p.wErr
	}
	if p.size == 0 {
		return 0, io.EOF
	}

	n := len(dst)
	if n > p.size {
		n = p.size
	}

	first := len(p.buf) - p.r
	if first > n {
		first = n
	}
	copy(dst[:first], p.buf[p.r:p.r+first])
	if first < n {
		copy(dst[first:n], p.buf[:n-first])
	}

	p.r = (p.r + n) % len(p.buf)
	p.size -= n

	p.notFull.Broadcast()
	return n, nil
}

// Close cleanly closes the write side of the pipe (equivalent to CloseWithError(nil)).
// Remaining buffered data can still be drained by the reader before receiving io.EOF.
func (p *RingPipe) Close() error {
	return p.CloseWithError(nil)
}

// CloseWithError closes the write side of the pipe. If err is nil, readers drain
// remaining buffered bytes and then observe io.EOF. If err is non-nil, readers
// observe err immediately and blocked writers unblock with err.
func (p *RingPipe) CloseWithError(err error) error {
	p.mu.Lock()
	if !p.wClosed {
		p.wClosed = true
		p.wErr = err
		p.notEmpty.Broadcast()
		p.notFull.Broadcast()
	}
	p.mu.Unlock()
	return nil
}

// CloseRead closes the read side of the pipe. Any blocked or future Write
// immediately fails with err (or io.ErrClosedPipe if err is nil).
func (p *RingPipe) CloseRead(err error) error {
	p.mu.Lock()
	if !p.rClosed {
		p.rClosed = true
		p.rErr = err
		p.notEmpty.Broadcast()
		p.notFull.Broadcast()
	}
	p.mu.Unlock()
	return nil
}

func (p *RingPipe) readClosedErrLocked() error {
	if p.rErr != nil {
		return p.rErr
	}
	return io.ErrClosedPipe
}

func (p *RingPipe) writeClosedErrLocked() error {
	if p.wErr != nil {
		return p.wErr
	}
	return io.ErrClosedPipe
}
