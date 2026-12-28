package lan

import (
	"context"
	"os"
)

// Hash each contiguous prefix during PUT, keeping the final receipt independent
// of upload chunk size. The normal sequential path uses the network buffer.
// Only data already received out of order needs a read from staging. fileMu
// protects the file through hashing and excludes completion and cancellation.
func (s *lanMultipartSession) hashReady(ctx context.Context, index int, data []byte) error {
	s.hashMu.Lock()
	defer s.hashMu.Unlock()
	var staged *os.File
	var buf []byte
	for s.hashed < s.chunkCount {
		s.mu.Lock()
		ready := s.received[s.hashed]
		s.mu.Unlock()
		if !ready {
			break
		}
		if err := s.task.Wait(ctx); err != nil {
			return err
		}
		if s.hashed == index {
			s.digest.Write(data)
		} else {
			if staged == nil {
				f, err := os.Open(s.filePath)
				if err != nil {
					return err
				}
				staged = f
				defer staged.Close()
				buf = make([]byte, s.chunkSize)
			}
			off := int64(s.hashed) * s.chunkSize
			chunk := buf[:min(s.chunkSize, s.totalSize-off)]
			if _, err := staged.ReadAt(chunk, off); err != nil {
				return err
			}
			s.digest.Write(chunk)
		}
		s.hashed++
		s.touch()
	}
	return s.task.Wait(ctx)
}

// An open handle can outlive a deleted or replaced staging path on macOS.
// Publication uses the path, so checking the handle alone is not sufficient.
func (s *lanMultipartSession) stagingIntact() bool {
	info, err := s.file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != s.totalSize {
		return false
	}
	path, err := os.Lstat(s.filePath)
	return err == nil && os.SameFile(info, path)
}
