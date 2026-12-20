package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

func samePullPeer(a, b protocol.DeviceInfo) bool {
	return a.DeviceID == b.DeviceID && strings.EqualFold(a.Platform, b.Platform) && strings.EqualFold(a.LANCertFP, b.LANCertFP)
}

// Only keep a negative capability for this authenticated endpoint, briefly.
// Re-pairing, changing the pin or upgrading must allow another probe.
type pullCapability struct {
	group, version                 uint64
	fingerprint, platform, address string
	until                          time.Time
}

func pullKey(c config.Config, d protocol.DeviceInfo) pullCapability {
	r := c.Routes[d.DeviceID]
	pin := d.LANCertFP
	if r.Address != "" || pin == "" {
		pin = r.Fingerprint
	}
	return pullCapability{group: c.GroupGeneration, version: c.WindowsPeerVersion(d.DeviceID), fingerprint: pin, address: r.Address, platform: d.Platform}
}
func (p *desktopPhonePull) markUnsupported(c config.Config, d protocol.DeviceInfo) {
	if p.unsupported == nil {
		p.unsupported = make(map[string]pullCapability)
	}
	k := pullKey(c, d)
	k.until = time.Now().Add(time.Minute)
	p.unsupported[d.DeviceID] = k
}
func (p *desktopPhonePull) annotate(c config.Config, peers []protocol.DeviceInfo, rows []objectMap) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.unsupported) == 0 {
		return
	}
	for i, d := range desktopPeers(c, peers) {
		k, ok := p.unsupported[d.DeviceID]
		if !ok {
			continue
		}
		expires := k.until
		k.until = time.Time{}
		if time.Now().Before(expires) && k == pullKey(c, d) {
			rows[i]["pullUnsupported"] = true
		} else {
			delete(p.unsupported, d.DeviceID)
		}
	}
}

type pullPart struct{ tmp, name string }
type pullFiles struct {
	root, cache, dir, resolved string
	parts                      []pullPart
}

func (b *pullFiles) cleanup() {
	for _, part := range b.parts {
		if part.tmp != "" {
			_ = os.Remove(part.tmp)
		}
	}
}
func (b *pullFiles) stage(name string, size int64, body io.Reader) error {
	failed := errors.New("拉取文件未完整保存，请检查可用空间和连接")
	if receiver.SanitizeFilename(name) != name {
		return errors.New("文件名不可用，请在来源设备重命名后再试")
	}
	if b.resolved == "" {
		dir, err := resolveReceiveDir(b.cache, b.dir)
		if err != nil {
			return failed
		}
		b.resolved = dir
	}
	f, err := os.CreateTemp(b.resolved, ".airclip-pull-*.part")
	if err != nil {
		return failed
	}
	b.parts = append(b.parts, pullPart{f.Name(), name})
	n, err := io.Copy(f, body)
	closed := f.Close()
	if err != nil || closed != nil || n != size {
		return failed
	}
	return nil
}
func (b *pullFiles) publish(p *desktopPhonePull, c config.Config, peer protocol.DeviceInfo) string {
	outcome := "not_saved"
	defer func() { p.trace.Step("file_write", outcome, time.Time{}, outcome != "ok") }()
	if b == nil || len(b.parts) == 0 || receiveDir(b.root, c) != b.dir {
		return "收件目录或文件已变化，未保存"
	}
	dir, err := resolveReceiveDir(b.cache, b.dir)
	if err != nil || dir != b.resolved {
		return "收件目录不可用或已变化，未保存"
	}
	batch := "pull_" + filepath.Base(b.parts[0].tmp)
	paths := make([]string, 0, len(b.parts))
	for i, part := range b.parts {
		path, err := receiver.PublishPullFile(part.tmp, part.name)
		if err != nil {
			break
		}
		b.parts[i].tmp = ""
		paths = append(paths, path)
	}
	if len(paths) > 0 && p.history != nil {
		p.history.received(receiver.DeliveryEvent{BatchID: batch, FromDeviceID: peer.DeviceID, FromDeviceName: peer.DisplayName(), Mode: protocol.ModeLAN, Paths: paths, Kind: protocol.KindFile, Count: len(paths)})
	}
	if len(paths) != len(b.parts) {
		return fmt.Sprintf("仅保存 %d/%d 个文件，未写入剪贴板", len(paths), len(b.parts))
	}
	outcome = "saved_only"
	saved := fmt.Sprintf("已保存 %d 个文件，", len(paths))
	if p.writer.Sequence() != p.revision {
		return saved + clipboard.ErrClipboardChanged.Error()
	}
	w, ok := p.writer.(interface{ WriteFilesIfCurrent([]string, uint32) error })
	if !ok {
		return saved + "复制失败"
	}
	p.guard.Suppress(clipboard.HashFiles(paths))
	err = w.WriteFilesIfCurrent(paths, p.revision)
	if errors.Is(err, clipboard.ErrClipboardChanged) {
		return saved + clipboard.ErrClipboardChanged.Error()
	}
	if err != nil {
		return saved + "复制失败"
	}
	outcome = "ok"
	return saved + "已复制到剪贴板"
}
