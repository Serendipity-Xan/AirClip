package receiver

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Keep every unverified upload outside published folders, including when
// the cache itself is the destination. Never expose a replay under a new name.
func (a *Aggregator) stage(r io.Reader) (string, int64, error) {
	f, path, err := a.CreateCacheFile("", "")
	if err != nil {
		return "", 0, err
	}
	bw := bufio.NewWriterSize(f, streamCopyBufSize)
	n, err := io.CopyBuffer(bw, r, make([]byte, streamCopyBufSize))
	if err == nil {
		err = bw.Flush()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", n, err
	}
	return path, n, nil
}

func publishInDir(item *receivedItem, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := SanitizeFilename(item.meta.Filename)
	path, err := moveUnique(item.path, dir, name)
	if errors.Is(err, syscall.EXDEV) {
		path, err = checkedCopyAcrossVolumes(item.path, dir, name, item.check)
	}
	if err != nil {
		return err
	}
	item.path = path
	return nil
}

// The filesystem reserves each name as part of publication, even when several
// transfers or other applications are writing to the same directory.
func moveUnique(src, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 10000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		path := filepath.Join(dir, n)
		err := moveNoReplace(src, path)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return path, err
	}
	return "", fmt.Errorf("同名文件太多: %s", name)
}

// Copy once to a private temporary file on the destination volume. Only a
// complete, closed file can become visible under the requested name.
func copyAcrossVolumes(src, dir, name string) (string, error) {
	return checkedCopyAcrossVolumes(src, dir, name, nil)
}

type checkedReader struct {
	io.Reader
	check func() error
}

func (r checkedReader) Read(buf []byte) (int, error) {
	if err := r.check(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

func checkedCopyAcrossVolumes(src, dir, name string, check func() error) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	out, err := os.CreateTemp(dir, ".airclip-*.part")
	if err != nil {
		_ = in.Close()
		return "", err
	}
	var source io.Reader = in
	if check != nil {
		source = checkedReader{in, check}
	}
	_, err = io.Copy(out, source)
	_ = in.Close()
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	var path string
	if err == nil && check != nil {
		err = check()
	}
	if err == nil {
		path, err = moveUnique(out.Name(), dir, name)
	}
	if err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	// A cleanup failure must not cause the completed transfer to be retried.
	_ = os.Remove(src)
	return path, nil
}
