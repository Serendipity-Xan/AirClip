package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// prepareFiles keeps a one-to-one mapping to the original selection for history
// and retry. The sender can reopen a ZIP for ranges and retries until cleanup.
func prepareFiles(ctx context.Context, paths []string) ([]string, func() error, error) {
	return prepareFilesIn(ctx, paths, "")
}

func publicSelection(session string, paths []string) bool {
	if session == "" {
		return true
	}
	home := filepath.Dir(filepath.Dir(session))
	// Check each parent only once for large multi-file selections.
	checked := make(map[string]bool)
	for _, src := range paths {
		parent := filepath.Dir(src)
		if !checked[parent] {
			if outsideStaging(home, parent) != nil {
				return false
			}
			checked[parent] = true
		}
	}
	return true
}

// Capture only the selected roots. Folder contents are read at send time.
func (req *command) captureSelection(ctx context.Context) {
	var seen map[string]bool
	if req.isDrop() {
		seen = make(map[string]bool, len(req.Paths))
	}
	paths := make([]string, 0, len(req.Paths))
	infos := make([]fs.FileInfo, 0, len(req.Paths))
	for _, path := range req.Paths {
		if ctx.Err() != nil {
			return
		}
		if seen != nil {
			key := filepath.Clean(path)
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		entry, err := sourceEntry(path, req.isDrop())
		if err != nil {
			return
		}
		paths = append(paths, path)
		infos = append(infos, entry)
	}
	req.Paths, req.approved = paths, infos
}

func sourceEntry(src string, checkReadable bool) (fs.FileInfo, error) {
	if !filepath.IsAbs(src) || strings.Contains(filepath.ToSlash(src)+"/", "/../") {
		return nil, errors.New("无效的源路径")
	}
	info, err := os.Lstat(filepath.Clean(src))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() && !(info.IsDir() && safeArchiveName(info.Name())) {
		return nil, errors.New("请选择普通文件或文件夹，不支持符号链接")
	}
	// Finder drops must be readable before waiting or merging. Bind the
	// check to the same root as Lstat; the sender reopens after the wait.
	// Windows also needs the open handle for its otherwise lazy file ID.
	if checkReadable || runtime.GOOS == "windows" {
		f, err := os.Open(filepath.Clean(src))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return nil, errSelectionChanged
		}
		return opened, nil
	}
	return info, nil
}

func prepareFilesIn(ctx context.Context, paths []string, session string) ([]string, func() error, error) {
	return prepareSelection(ctx, paths, session, nil)
}

var errSelectionChanged = errors.New("源文件或文件夹已改变，请重新选择")

// On success, approved identifies the actual upload files, including fresh ZIPs.
func prepareSelection(ctx context.Context, paths []string, session string, approved []fs.FileInfo) (files []string, cleanup func() error, err error) {
	var stage string
	cleanup = func() error {
		if stage != "" {
			if err := os.RemoveAll(stage); err != nil {
				return err
			}
			stage = ""
		}
		return nil
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, cleanup())
		}
	}()
	if approved != nil && len(approved) != len(paths) {
		return nil, cleanup, errSelectionChanged
	}
	if !publicSelection(session, paths) {
		return nil, cleanup, errors.New("不允许发送 AirClip 私有数据")
	}
	if len(paths) == 0 {
		return nil, cleanup, errors.New("未选择文件")
	}

	// Reserve all regular filenames first, including files selected after a
	// folder with the same prospective ZIP name.
	used := make(map[string]bool)
	dirs := make([]fs.FileInfo, len(paths))
	files = make([]string, len(paths))
	for i, src := range paths {
		if err := ctx.Err(); err != nil {
			return nil, cleanup, err
		}
		info, err := sourceEntry(src, false)
		if approved != nil {
			orig := approved[i]
			if err != nil || orig == nil || !os.SameFile(info, orig) || info.IsDir() != orig.IsDir() ||
				(!orig.IsDir() && (info.Size() != orig.Size() || !info.ModTime().Equal(orig.ModTime()))) {
				return nil, cleanup, errSelectionChanged
			}
			info = orig
		} else if err != nil {
			return nil, cleanup, err
		}
		if info.IsDir() {
			dirs[i] = info
		} else {
			files[i] = src
			used[strings.ToLower(filepath.Base(src))] = true
		}
	}

	var stageInfo fs.FileInfo
	for i, dir := range dirs {
		if dir == nil {
			continue
		}
		if stage == "" {
			stage, err = os.MkdirTemp(session, "airclip-folders-*")
			if err != nil {
				return nil, cleanup, err
			}
			// Never include AirClip's private data (settings, other sessions or
			// partially received files) when an ancestor folder is selected.
			exclude := stage
			if session != "" {
				exclude = filepath.Dir(filepath.Dir(session))
			}
			stageInfo, err = os.Stat(exclude)
			if err != nil {
				return nil, cleanup, err
			}
		}
		name := dir.Name() + ".zip"
		for n := 2; used[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s (%d).zip", dir.Name(), n)
		}
		used[strings.ToLower(name)] = true
		files[i] = filepath.Join(stage, name)
		if err := archiveFolder(ctx, paths[i], files[i], dir, stageInfo); err != nil {
			return nil, cleanup, err
		}
		if approved != nil {
			approved[i], err = sourceEntry(files[i], false)
			if err != nil {
				return nil, cleanup, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, cleanup, err
	}
	return files, cleanup, nil
}

// ZIP entries use slash-separated relative paths. Backslashes and colons can
// acquire path or volume semantics on a Windows recipient.
func safeArchiveName(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, `\:`)
}

func archiveFolder(ctx context.Context, src, dst string, dir, stage fs.FileInfo) error {
	root, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer root.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	buf := make([]byte, 128<<10)
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() && os.SameFile(info, stage) {
			if rel == "." {
				return errors.New("不能打包 AirClip 私有目录")
			}
			// TMPDIR can be located inside the selection. Never read our output.
			return fs.SkipDir
		}
		name := dir.Name()
		if rel == "." {
			if !os.SameFile(info, dir) {
				return errors.New("源文件夹已被替换")
			}
		} else {
			name += "/" + rel
		}
		if !safeArchiveName(name) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errors.New("文件夹包含不支持的路径、符号链接或特殊文件")
		}
		h, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		h.Name = name
		if info.IsDir() {
			h.Name += "/"
			_, err = zw.CreateHeader(h)
			return err
		}
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		h.Method = zip.Deflate
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		n, err := io.CopyBuffer(w, folderReader{ctx, f}, buf)
		if err != nil {
			return err
		}
		after, err := f.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(info, after) || n != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			return errors.New("打包期间源文件发生变化")
		}
		return nil
	})
	return errors.Join(err, zw.Close(), out.Close())
}

// Check cancellation between chunks, even for one very large file.
type folderReader struct {
	ctx context.Context
	r   io.Reader
}

func (r folderReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
