package sender

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func openLANSource(item uploadItem) (*os.File, error) {
	// Hold a read-only sharing lease across all workers, including backoff.
	// Keep using the original openRange for picker/clipboard approval checks.
	name, err := windows.UTF16PtrFromString(item.sourcePath)
	if err != nil {
		return nil, errSourceChanged
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, errors.New("源文件不可用或正在写入，请稍后重新选择")
	}
	return os.NewFile(uintptr(h), item.sourcePath), nil
}

func verifiedLANRanges(file *os.File, it uploadItem, digest string, wait func() error) (func(int64, int64) (io.ReadCloser, error), error) {
	h := sha256.New()
	reader := io.NewSectionReader(file, 0, it.size)
	for left := it.size; left > 0; {
		if err := wait(); err != nil {
			return nil, err
		}
		n, err := io.CopyN(h, reader, min(left, 4<<20))
		if err != nil {
			return nil, errSourceChanged
		}
		left -= n
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return nil, errSourceChanged
	}
	return func(offset, length int64) (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(file, offset, length)), nil
	}, nil
}
