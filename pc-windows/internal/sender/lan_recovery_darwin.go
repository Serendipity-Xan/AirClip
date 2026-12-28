package sender

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"syscall"
)

func openLANSource(item uploadItem) (*os.File, error) {
	f, err := os.OpenFile(item.sourcePath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errSourceChanged
	}
	return f, nil
}

// An open Darwin descriptor pins the inode, not its contents. During the
// whole-file check, bind each local block to that same read. Verify the
// actual buffers again before handing them to HTTP, even for unaligned peer
// chunks and after a pause. Never rely on cooperative locking or timestamps.
func verifiedLANRanges(file *os.File, it uploadItem, digest string, wait func() error) (func(int64, int64) (io.ReadCloser, error), error) {
	const block = 1 << 20
	h := sha256.New()
	var sums [][sha256.Size]byte
	buf := make([]byte, block)
	for pos := int64(0); pos < it.size; pos += block {
		if err := wait(); err != nil {
			return nil, err
		}
		b := buf[:min(block, it.size-pos)]
		if _, err := file.ReadAt(b, pos); err != nil {
			return nil, errSourceChanged
		}
		h.Write(b)
		sums = append(sums, sha256.Sum256(b))
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return nil, errSourceChanged
	}
	return func(off, n int64) (io.ReadCloser, error) {
		if off < 0 || n < 0 || n > 16<<20 || off > it.size-n {
			return nil, errSourceChanged
		}
		start := off / block * block
		end := min(it.size, (off+n+block-1)/block*block)
		data := make([]byte, end-start)
		if _, err := file.ReadAt(data, start); err != nil {
			return nil, errSourceChanged
		}
		for pos := start; pos < end; pos += block {
			if sha256.Sum256(data[pos-start:min(pos+block, end)-start]) != sums[pos/block] {
				return nil, errSourceChanged
			}
		}
		return io.NopCloser(bytes.NewReader(data[off-start : off-start+n])), nil
	}, nil
}
