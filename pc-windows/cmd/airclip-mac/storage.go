package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/receiver"
)

func newStaging(home, receiveDir string) (*receiver.Staging, error) {
	root := filepath.Join(home, "staging")
	cache, err := receiver.NewStaging(root)
	if err != nil {
		return nil, err
	}
	// A disconnected external volume must not prevent startup. Only probe
	// writability when the user explicitly saves a new destination.
	if err := outsideStaging(root, receiveDir); err != nil {
		cache.Close()
		return nil, err
	}
	return cache, nil
}

func outsideStaging(root, dir string) error {
	base, err := os.Stat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !filepath.IsAbs(dir) {
		return errors.New("无法确认接收目录位置")
	}
	// Compare directory identities, including aliases on case-insensitive APFS.
	// If a leaf is missing, still check its nearest existing ancestor.
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if info, err := os.Stat(dir); err == nil && os.SameFile(base, info) {
			return errors.New("接收目录不能位于 AirClip 私有数据目录中")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func checkReceiveDir(configPath, dir string) error {
	if err := outsideStaging(filepath.Dir(configPath), dir); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".airclip-write-*")
	if err != nil {
		return errors.New("接收目录不可写，请重新选择")
	}
	if errors.Join(probe.Close(), os.Remove(probe.Name())) != nil {
		return errors.New("无法清理目录测试文件，请检查接收目录权限")
	}
	return nil
}

func (a *engine) storage(req command, cache *receiver.Staging) {
	if req.Op == "clean" {
		stats, err := cache.PruneStaging(0, 0, time.Now())
		if err != nil {
			a.notice("error", "临时缓存未能全部清理，请检查目录权限")
			return
		}
		a.notice("status", fmt.Sprintf("清理了 %d 个旧会话，释放 %.2f MiB。保留运行中及最近一小时的缓存", stats.RemovedDirs, float64(stats.FreedBytes)/(1<<20)))
		return
	}
	reject := func(msg string) {
		if req.ID != "" {
			a.networkError(req, errors.New(msg))
		} else {
			a.notice("error", msg)
		}
	}
	switch {
	case req.GroupEpoch != a.groupEpoch || req.Session != a.netState.session:
		reject("连接已更新，请重新编辑")
		return
	case req.Op != "limits":
		a.notice("error", "未知存储设置")
		return
	case req.LANPort < 1 || req.LANPort > 65535:
		reject("局域网端口范围为 1–65535")
		return
	case req.CacheDays < 1 || req.CacheDays > 365:
		reject("缓存保留时间范围为 1–365 天")
		return
	case req.CacheMB < 64 || req.CacheMB > 102400:
		reject("缓存容量范围为 64–102400 MiB")
		return
	}
	before := a.store.Get()
	if _, err := a.store.Update(func(c *config.Config) {
		c.LANPort, c.CacheRetentionDays, c.CacheMaxMB = req.LANPort, req.CacheDays, req.CacheMB
	}); err != nil {
		reject("无法保存端口与缓存设置")
		return
	}
	if req.ID != "" {
		a.peerMu.Lock()
		a.emitNetworkLocked(req)
		a.peerMu.Unlock()
	}
	if _, err := cache.PruneStaging(req.CacheDays, req.CacheMB, time.Now()); err != nil {
		a.notice("error", "设置已保存，临时缓存未能全部清理")
		return
	}
	msg := "端口与缓存设置已保存"
	if before.LANPort != req.LANPort {
		msg += "，端口更改将在重启 AirClip 后生效"
	}
	a.notice("status", msg)
}
