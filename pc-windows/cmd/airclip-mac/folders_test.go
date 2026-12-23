package main

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func folderTemp(t *testing.T, path string) {
	t.Helper()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, path)
	}
}

func checkFolderZIP(t *testing.T, filename string, want map[string]string) {
	t.Helper()
	zr, err := zip.OpenReader(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	got := map[string]string{}
	for _, file := range zr.File {
		if _, dup := got[file.Name]; dup || file.FileInfo().IsDir() != strings.HasSuffix(file.Name, "/") {
			t.Fatalf("invalid ZIP entry %q", file.Name)
		}
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		got[file.Name] = string(data)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ZIP contents = %q, want %q", got, want)
	}
}

func TestPrepareFilesMixedSelection(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "资料")
	second := filepath.Join(base, "other", "资料")
	for _, dir := range []string{filepath.Join(first, "empty"), filepath.Join(first, "sub"), second} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(base, "资料.ZIP")
	for p, data := range map[string]string{file: "keep", filepath.Join(first, "a.txt"): "a", filepath.Join(first, "sub", "a.txt"): "b"} {
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	in := []string{first, file, second}
	got, cleanup, err := prepareFiles(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(got) != 3 || got[1] != file || filepath.Base(got[0]) != "资料 (2).zip" || filepath.Base(got[2]) != "资料 (3).zip" || in[0] != first || in[2] != second {
		t.Fatalf("invalid mapping: %q -> %q", in, got)
	}
	checkFolderZIP(t, got[0], map[string]string{"资料/": "", "资料/empty/": "", "资料/a.txt": "a", "资料/sub/": "", "资料/sub/a.txt": "b"})
	checkFolderZIP(t, got[2], map[string]string{"资料/": ""})
	stage := filepath.Dir(got[0])
	if runtime.GOOS != "windows" {
		for _, path := range []string{stage, got[0], got[2]} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0077 != 0 {
				t.Fatalf("temporary data is not private: %s (%v)", path, err)
			}
		}
	}
	cleanup()
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("temporary directory survived cleanup: %v", err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Fatal("original ZIP was changed")
	}
}

func TestPrepareFilesInsideSource(t *testing.T) {
	base := t.TempDir()
	folderTemp(t, base)
	got, cleanup, err := prepareFiles(t.Context(), []string{base})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	checkFolderZIP(t, got[0], map[string]string{filepath.Base(base) + "/": ""})
}

func TestPrepareFilesNoTemporaryStorage(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, " leading space")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	folderTemp(t, file)
	got, cleanup, err := prepareFiles(t.Context(), []string{file})
	if err != nil || len(got) != 1 || got[0] != file {
		t.Fatalf("regular files must pass through: %q %v", got, err)
	}
	cleanup()
	for _, paths := range [][]string{nil, {"relative"}, {file, base}, {filepath.Join(base, "missing")}, {base + "/../" + filepath.Base(base)}} {
		got, cleanup, err := prepareFiles(t.Context(), paths)
		if err == nil || got != nil {
			t.Fatalf("accepted invalid batch: %q", paths)
		}
		cleanup()
	}
}

func TestPrepareFilesSymlink(t *testing.T) {
	base, outside, stage := t.TempDir(), t.TempDir(), t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	folderTemp(t, stage)
	for _, paths := range [][]string{{link}, {outside, base}} {
		if got, _, err := prepareFiles(t.Context(), paths); err == nil || got != nil {
			t.Fatalf("accepted symlink: %q", paths)
		}
		if files, err := os.ReadDir(stage); err != nil || len(files) != 0 {
			t.Fatalf("incomplete ZIP leaked: %v %v", files, err)
		}
	}
}

func TestSafeArchiveName(t *testing.T) {
	for _, name := range []string{".", "..", "a/../b", "a//b", "/abs", `a/..\other`, `a/C:/x`, `a/file:stream`} {
		if safeArchiveName(name) {
			t.Errorf("accepted unsafe name %q", name)
		}
	}
}

// Cancel after the requested number of ZIPs have been opened.
// Synchronize with the walk without a timer or a large input file.
type cancelDuringArchive struct {
	context.Context
	cancel context.CancelFunc
	stage  string
	count  int
}

func (c cancelDuringArchive) Err() error {
	if matches, _ := filepath.Glob(filepath.Join(c.stage, "*", "*.zip")); len(matches) == c.count {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPrepareFilesRollback(t *testing.T) {
	first, second, stage := t.TempDir(), t.TempDir(), t.TempDir()
	folderTemp(t, stage)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got, _, err := prepareFiles(cancelDuringArchive{ctx, cancel, stage, 2}, []string{first, second})
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation while packing second folder: %q %v", got, err)
	}
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 0 {
		t.Fatalf("failed to remove complete and partial ZIPs: %v %v", entries, err)
	}
}

func TestPrepareFilesCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := folderReader{ctx, strings.NewReader("ab")}
	var buf [1]byte
	if n, err := r.Read(buf[:]); n != 1 || err != nil {
		t.Fatal("read failed before cancellation")
	}
	cancel()
	if n, err := r.Read(buf[:]); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("read continued after cancellation")
	}
	if got, _, err := prepareFiles(ctx, []string{t.TempDir()}); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled batch: %q %v", got, err)
	}
}
