package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/tray"
	"golang.org/x/sys/windows"
)

func openWindowsStaging(home string, getConfig func() config.Config) (*receiver.Staging, error) {
	cache, err := receiver.NewStaging(filepath.Join(home, "staging"))
	if err != nil {
		return nil, err
	}
	cache.BeforePrune = func() error {
		return outsideWindowsStaging(cache.Root(), receiveDir(home, getConfig()))
	}
	cache.PrepareReceiveDir = func(dir string) (string, error) {
		return resolveReceiveDir(cache.Root(), dir)
	}
	if err := cache.BeforePrune(); err != nil {
		cache.Close()
		return nil, err
	}
	return cache, nil
}

func outsideWindowsStaging(run, dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("请选择完整保存路径")
	}
	root := filepath.Dir(run)
	invalid := errors.New("收件目录不能设为临时目录")
	if rel, err := filepath.Rel(root, dir); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return invalid
	}
	base, err := finalWindowsPath(root)
	if err != nil {
		return err
	}
	// EvalSymlinks may leave Windows junctions intact. Resolve the nearest
	// existing parent by handle before creating a missing destination.
	for {
		resolved, err := finalWindowsPath(dir)
		if err == nil {
			if rel, err := filepath.Rel(base, resolved); err == nil && filepath.IsLocal(rel) {
				return invalid
			}
			return nil
		}
		if !os.IsNotExist(err) {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil // Unmounted removable drive at startup.
		}
		dir = parent
	}
}

func finalWindowsPath(dir string) (string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
}

func resolveReceiveDir(run, dir string) (string, error) {
	if err := outsideWindowsStaging(run, dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	// Use the resolved target for publication so changing the original
	// junction after validation cannot redirect the final move.
	resolved, err := finalWindowsPath(dir)
	if err != nil {
		return "", err
	}
	// Keep ordinary paths usable by Explorer and clipboard consumers.
	if len(resolved) < windows.MAX_PATH && !strings.HasPrefix(dir, `\\?\`) {
		if unc, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
			resolved = `\\` + unc
		} else if local, ok := strings.CutPrefix(resolved, `\\?\`); ok && filepath.IsAbs(local) {
			resolved = local
		}
	}
	if err := outsideWindowsStaging(run, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func prepareReceiveDir(run, dir string, probe bool) error {
	dir, err := resolveReceiveDir(run, dir)
	if err != nil || !probe {
		return err
	}
	f, err := os.CreateTemp(dir, ".airclip-write-*")
	if err != nil {
		return errors.New("接收目录不可写，请重新选择")
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

func openReceiveDir(run, dir string) error {
	if err := prepareReceiveDir(run, dir, false); err != nil {
		return err
	}
	return tray.OpenShell(dir)
}
