package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"airclip/pc-windows/internal/receiver"
)

const maxPullFile = 25 << 20

var (
	errPullLimit = errors.New("仅支持拉取 25 MiB 以内的单个文件，多文件或超限请在来源设备主动发送。")
	errPullSave  = errors.New("未能完整保存文件，请检查接收文件夹、可用空间和连接。")
)

func pullFailure(err error) string {
	// PullLive rejects oversized single-file headers before calling Stage,
	// and sanitizes unknown provider refusals (including Android file limits).
	// Add guidance without forwarding untrusted response headers or paths.
	switch err.Error() {
	case "来源文件格式无效或传输不完整，未保存", "来源设备无法共享此内容，请确认来源已解锁且 AirClip 在前台，文件无权读取时请使用系统分享":
		return err.Error() + "。" + errPullLimit.Error()
	}
	return err.Error()
}

// Stage into an exclusive, private file on the destination volume. Keep a
// directory handle so a renamed or retargeted directory cannot redirect cleanup.
type pullFile struct {
	dir, private string
	root         *os.Root
	tmp, name    string
	// tmpInfo is captured at creation and is the only ownership proof used by
	// cleanup. A name alone is not safe after an interrupted process or a
	// replaced staging entry.
	tmpInfo, info os.FileInfo
}

func (f *pullFile) cleanup() {
	if f.root == nil {
		return
	}
	if f.tmp != "" && f.tmpInfo != nil {
		// Never remove a path merely because it has our prefix. A crash, test,
		// or another process may have replaced it; in that case leave it alone
		// and let the user inspect the private staging directory.
		if part, err := f.root.Lstat(f.tmp); err == nil && part.Mode().IsRegular() && os.SameFile(f.tmpInfo, part) {
			_ = f.root.Remove(f.tmp)
		}
	}
	_ = f.root.Close()
	f.root = nil
	f.tmp = ""
	f.tmpInfo = nil
}

func (f *pullFile) stage(name string, size int64, body io.Reader) error {
	if f.root != nil || size < 0 || size > maxPullFile {
		return errPullLimit
	}
	if receiver.SanitizeFilename(name) != name || strings.HasPrefix(name, ".") {
		return errors.New("文件名不可用，请在来源设备重命名后重试。")
	}
	if !filepath.IsAbs(f.dir) || outsideStaging(f.private, f.dir) != nil || os.MkdirAll(f.dir, 0700) != nil {
		return errPullSave
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return errPullSave
	}
	f.root = root
	tmp := ".airclip-pull-" + rand.Text() + ".part"
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errPullSave
	}
	f.tmp, f.name = tmp, name
	tmpInfo, createStatErr := out.Stat()
	if createStatErr != nil || !tmpInfo.Mode().IsRegular() {
		_ = out.Close()
		return errPullSave
	}
	f.tmpInfo = tmpInfo
	n, err := io.CopyN(out, body, size)
	info, statErr := out.Stat()
	if closeErr := out.Close(); closeErr != nil || err != nil || n != size || statErr != nil || info.Size() != size {
		return errPullSave
	}
	f.info = info
	return nil
}

// Caller holds peerMu and the group read lock after validating the entire
// response. Link atomically reserves the final name, including against symlinks
// and concurrent receives. Never fall back to an overwriting rename.
func (f *pullFile) publish(ctx context.Context, dir string) (string, error) {
	if f.root == nil {
		return "", errPullSave
	}
	return f.publishWithLink(ctx, dir, f.root.Link)
}

func (f *pullFile) publishWithLink(ctx context.Context, dir string, link func(string, string) error) (string, error) {
	if f.info == nil || f.root == nil || dir != f.dir || outsideStaging(f.private, dir) != nil {
		return "", errPullSave
	}
	base, err := f.root.Stat(".")
	current, dirErr := os.Stat(dir)
	part, partErr := f.root.Lstat(f.tmp)
	if err != nil || dirErr != nil || !os.SameFile(base, current) || partErr != nil || !os.SameFile(f.info, part) ||
		part.Size() != f.info.Size() || !part.ModTime().Equal(f.info.ModTime()) {
		return "", errPullSave
	}
	ext := filepath.Ext(f.name)
	for i := 0; i < 1000 && ctx.Err() == nil; i++ {
		name := f.name
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(f.name, ext), i, ext)
		}
		err := link(f.tmp, name)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			break
		}
		return filepath.Join(dir, name), nil
	}
	return "", errPullSave
}
