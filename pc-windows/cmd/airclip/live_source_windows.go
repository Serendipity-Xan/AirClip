package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"golang.org/x/sys/windows"
)

func liveReadPending(ctx context.Context) bool {
	d, ok := ctx.Deadline()
	return ctx.Err() == nil && (!ok || time.Now().Before(d))
}

// Text can be offered alongside an inaccessible file selection. Never turn
// local paths into a fallback text transfer or attempt to open text as a file.
var livePathPattern = regexp.MustCompile(`(?i)(?:^|[\s"'(<,;=])(?:[a-z]:[\\/]|\\\\|file:[\\/]|content://|(?:~|\.{1,2})[\\/])`)

func livePathText(text string) bool {
	if livePathPattern.MatchString(text) {
		return true
	}
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line = strings.TrimLeft(strings.TrimSpace(line), "\ufeff\"'")
		if strings.HasPrefix(line, `\`) || strings.HasPrefix(line, "/") || filepath.IsAbs(line) {
			return true
		}
	}
	return false
}

func liveReparse(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || info.Mode()&os.ModeSymlink != 0 || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func shareablePullPath(cfg, path string) bool {
	path = filepath.FromSlash(path)
	if len(path) < 4 || !utf8.ValidString(path) || !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || filepath.Clean(path) != path ||
		!filepath.IsLocal(path[3:]) || strings.EqualFold(path, config.PortableConfigPath()) {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".lnk", ".url", ".website":
		return false
	}
	// Check each parent before following the next component, even on a
	// mapped drive. This also excludes junctions and the private config tree.
	parent := path[:3]
	drive, err := windows.UTF16PtrFromString(parent)
	if err != nil || windows.GetDriveType(drive) == windows.DRIVE_REMOTE {
		return false
	}
	root := filepath.Dir(cfg)
	private, err := os.Stat(root)
	if err != nil || strings.EqualFold(parent, root) {
		return false
	}
	for _, component := range strings.Split(path[3:], `\`) {
		if strings.TrimRight(component, " .") != component || strings.ContainsRune(component, ':') {
			return false
		}
		parent = filepath.Join(parent, component)
		info, err := os.Lstat(parent)
		if err != nil || liveReparse(info) || strings.EqualFold(parent, root) || os.SameFile(private, info) {
			return false
		}
		if parent == path {
			return info.Mode().IsRegular()
		}
		if !info.IsDir() {
			return false
		}
	}
	return false
}

var errLivePrivate = errors.New("无法共享私有文件、文件夹或链接，整批未发送")

func approveLiveFiles(ctx context.Context, cfg string, paths []string) ([]os.FileInfo, error) {
	approved := make([]os.FileInfo, 0, len(paths))
	for _, path := range paths {
		if !liveReadPending(ctx) || !shareablePullPath(cfg, path) {
			return nil, errLivePrivate
		}
		items, err := clipboard.ApproveFiles([]string{path})
		if err != nil {
			return nil, err
		}
		f, err := openLiveFile(path, items[0])
		if err != nil {
			return nil, err
		}
		f.Close()
		approved = append(approved, items[0])
	}
	return approved, nil
}

// Deny concurrent writes/deletes while the handle is used. A hard link may
// refer to a private file even when the selected path is outside that tree.
func openLiveFile(path string, approved os.FileInfo) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(filepath.FromSlash(path))
	if err != nil {
		return nil, errLivePrivate
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, errors.New("文件不可读或正在修改，请稍后重试")
	}
	f := os.NewFile(uintptr(handle), path)
	var st windows.ByHandleFileInformation
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(approved, info) || approved.Size() != info.Size() || !approved.ModTime().Equal(info.ModTime()) ||
		windows.GetFileInformationByHandle(handle, &st) != nil || st.NumberOfLinks != 1 || st.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		f.Close()
		return nil, errLivePrivate
	}
	return f, nil
}

func liveSourceFiles(cfg string, paths []string, approved []os.FileInfo) []lan.LiveClipboardFile {
	files := make([]lan.LiveClipboardFile, len(paths))
	for i, path := range paths {
		files[i] = lan.LiveClipboardFile{Name: filepath.Base(path), Info: approved[i], Open: func() (*os.File, error) {
			if !shareablePullPath(cfg, path) {
				return nil, errLivePrivate
			}
			return openLiveFile(path, approved[i])
		}}
	}
	return files
}

// Refresh a missing or unreachable hint once. Never discard a previously
// observed pin, retry an ambiguous identity, or move a manual endpoint.
func probeLiveRequester(ctx context.Context, cfg config.Config, id, remoteAddr string, snapshot func() []protocol.DeviceInfo, discover func(context.Context, config.Config) []protocol.DeviceInfo) (string, *http.Client) {
	remote, err := netip.ParseAddrPort(remoteAddr)
	if err != nil || !liveReadPending(ctx) {
		return "", nil
	}
	sameIP := func(raw string) bool {
		a, err := netip.ParseAddrPort(raw)
		return err == nil && a.Addr().Unmap() == remote.Addr().Unmap()
	}
	route := cfg.Routes[id]
	if route.Address != "" {
		if !sameIP(route.Address) {
			return "", nil
		}
		addr, client, _ := sender.ProbeLiveLAN(ctx, cfg, protocol.DeviceInfo{DeviceID: id})
		return addr, client
	}
	pin := route.Fingerprint
	for attempt := 0; attempt < 2 && liveReadPending(ctx); attempt++ {
		var peers []protocol.DeviceInfo
		if attempt == 0 {
			if snapshot != nil {
				peers = snapshot()
			}
		} else if discover != nil {
			peers = discover(ctx, cfg)
		} else {
			break
		}
		var peer protocol.DeviceInfo
		for _, d := range peers {
			if d.DeviceID != id {
				continue
			}
			if peer.DeviceID != "" || d.LANCertFP == "" || pin != "" && !strings.EqualFold(pin, d.LANCertFP) {
				return "", nil
			}
			pin = d.LANCertFP
			peer.DeviceID, peer.LANCertFP = id, pin
			for _, addr := range d.LANAddrs {
				if sameIP(addr) {
					peer.LANAddrs = append(peer.LANAddrs, addr)
				}
			}
		}
		if len(peer.LANAddrs) != 0 && liveReadPending(ctx) {
			if addr, client, _ := sender.ProbeLiveLAN(ctx, cfg, peer); client != nil {
				return addr, client
			}
		}
	}
	return "", nil
}

// ProbeLiveLAN supplies a fresh pinned client with redirects disabled. This
// single-use check must stay outside discovery and address retries.
func confirmLiveRequester(ctx context.Context, client *http.Client, addr string, cfg config.Config, id, pullID string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+addr+"/api/v1/lan/clipboard/confirm", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set(protocol.HeaderFromID, cfg.DeviceID)
	req.Header.Set(protocol.HeaderToID, id)
	req.Header.Set(lan.PullIDHeader, pullID)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

func (p *windowsPull) verifiedLAN(snapshot func() []protocol.DeviceInfo, discover func(context.Context, config.Config) []protocol.DeviceInfo) lan.LiveClipboardProvider {
	return func(ctx context.Context, id string, cfg config.Config, opt lan.LivePullOptions) lan.LiveClipboardResult {
		if opt.AcceptFile || opt.PullID != "" {
			refused := lan.LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "error", Message: "无法确认请求设备，请检查局域网连接和配对"}}
			allowed := func() bool {
				return lan.LivePullAllowed(p.store.Network(), cfg, id) && liveReadPending(ctx)
			}
			if !opt.AcceptFile || opt.PullID != "" && !lan.ValidPullID(opt.PullID) || !allowed() {
				return refused
			}
			addr, client := probeLiveRequester(ctx, cfg, id, opt.RemoteAddr, snapshot, discover)
			if client == nil {
				return refused
			}
			defer client.CloseIdleConnections()
			if !allowed() {
				return refused
			}
			if opt.PullID != "" && !confirmLiveRequester(ctx, client, addr, cfg, id, opt.PullID) {
				return lan.LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "error", Message: "本次拉取未获确认，请重新发起"}}
			}
		}
		return p.liveSnapshot(ctx, id, cfg, opt)
	}
}
