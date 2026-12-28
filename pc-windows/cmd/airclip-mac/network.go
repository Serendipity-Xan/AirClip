package main

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

// A persisted marker distinguishes pre-2B Mac settings from a saved false
// send_lan_only (omitted by the shared JSON encoder). Windows never sets it.
func initializeNetwork(c *config.Config) {
	if !c.MacNetworkInitialized || !validServerURL(c.ServerURL) {
		c.ServerURL, c.SendLANOnly, c.Disconnect = "", true, false
		c.MacNetworkInitialized = true
	}
}

func validServerURL(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.IndexFunc(raw, unicode.IsSpace) >= 0 || u.User != nil || u.Scheme != "http" && u.Scheme != "https" || strings.ContainsAny(raw, "?#\\") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return true
}

// Ordinary sends and clipboard responses have no automatic server fallback.
// A per-device override can otherwise re-enable WAN even on a LAN-only peer.
func (a *engine) lanConfig() config.Config {
	c := a.store.Get()
	c.ServerURL = ""
	return c
}

type networkState struct {
	lists                         relayLists
	client                        *relay.Client
	invitations                   map[string]*relayInvitation
	inviteTimer                   *time.Timer
	closed                        <-chan struct{} // most recent control client, including across disconnects
	ctx                           context.Context
	cancel                        context.CancelFunc
	session                       uint64
	sync                          chan struct{}
	devices                       map[string]protocol.DeviceInfo
	connected, failed, syncFailed bool
	limitsRead, limitsBusy        bool
}

func (a *engine) networkError(req command, err error) {
	_ = a.emit(event{"event": "error", "id": req.ID, "op": req.Op, "message": err.Error(), "session": req.Session, "groupEpoch": req.GroupEpoch})
}

func (a *engine) emitNetworkLocked(req command) {
	c, n := a.store.Get(), &a.netState
	status := "正在连接服务器"
	switch {
	case c.ServerURL == "":
		status = "仅局域网"
	case c.Disconnect:
		status = "服务器已断开"
	case n.connected && n.syncFailed:
		status = "已连接，通道同步失败，将自动重试"
	case n.connected:
		status = "服务器已连接"
	case n.failed:
		status = "连接失败，正在重试，请检查服务器地址和密钥"
	}
	_ = a.emit(event{"event": "network", "op": req.Op, "id": req.ID, "groupEpoch": a.groupEpoch, "session": n.session,
		"deviceID": c.DeviceID, "serverURL": c.ServerURL, "hasToken": c.Token != "", "sendLANOnly": c.SendLANOnly, "disconnected": c.Disconnect,
		"connected": n.connected, "status": status, "relayMaxThreads": c.RelayMaxThreads})
}

func (a *engine) networkCommand(req command) error {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	n := &a.netState
	if req.GroupEpoch != a.groupEpoch || req.Session != n.session {
		return errors.New("设备组或连接已更改，请刷新后重试")
	}
	switch req.Op {
	case "showToken", "generateToken":
		token := a.store.Get().Token
		if req.Op == "generateToken" {
			token = config.GenerateToken()
		}
		return a.emit(event{"event": "secret", "id": req.ID, "op": req.Op, "generated": req.Op == "generateToken", "token": token, "session": n.session, "groupEpoch": a.groupEpoch})
	case "vpsGet", "vpsSet":
		return a.limitsLocked(req)
	case "server":
		req.ServerURL = strings.TrimSpace(req.ServerURL)
		if !validServerURL(req.ServerURL) {
			return errors.New("请填写有效的 HTTP 或 HTTPS 服务器地址，不含账号、查询或片段")
		}
		token := strings.TrimSpace(req.Token)
		if len(token) > 1024 || strings.IndexFunc(token, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 || containsPairLink(token) {
			return errors.New("共享密钥无效")
		}
		if token == "" {
			token = a.store.Get().Token
		}
		return a.saveConnectionLocked(req, token)
	case "disconnect", "reconnect":
		if a.store.Get().ServerURL == "" {
			return errors.New("请先配置服务器地址")
		}
		return a.saveConnectionLocked(req, a.store.Get().Token)
	case "route", "resolve", "address":
		if err := a.editRouteLocked(req); err != nil {
			return err
		}
	case "threads", "lanOnly":
		if req.Op == "threads" && (req.RelayMaxThreads < config.MinRelayMaxThreads || req.RelayMaxThreads > config.MaxRelayMaxThreads) {
			return errors.New("并发数须为 1 到 12 的整数")
		}
		if req.Op == "lanOnly" && req.SendLANOnly == nil {
			return errors.New("未指定默认发送通道")
		}
		_, err := a.store.Update(func(c *config.Config) {
			if req.Op == "threads" {
				c.RelayMaxThreads = req.RelayMaxThreads
			} else {
				c.SendLANOnly = *req.SendLANOnly
			}
		})
		if err != nil {
			return errors.New("无法保存传输设置")
		}
	default:
		return errors.New("未知连接设置")
	}
	a.emitNetworkLocked(req)
	a.publishDevices(a.store.Get())
	return nil
}

// Pairing and manually replacing a token must commit the same identity and
// target reset atomically. Keep the old session and wait intact on disk error.
func (a *engine) saveConnectionLocked(req command, token string) error {
	before := a.store.Get()
	changed := token != before.Token
	reset := req.Op == "pair" || changed
	if reset {
		a.report(false)
		a.taskMu.Lock()
		busy := len(a.active) > 0
		a.taskMu.Unlock()
		if a.sending || busy {
			return errors.New("请先完成或取消当前传输，再更换设备组")
		}
	}
	c, err := a.store.Update(func(c *config.Config) {
		if changed {
			clearGroupDevices(c)
		}
		if reset {
			c.DefaultTargetID = ""
			c.SetPullSource("", "")
			c.JoinedGroup = true
			c.Token = token
		}
		switch req.Op {
		case "pair":
			// Importing a group secret is not permission to forward it to a previous server.
			if changed {
				c.ServerURL, c.SendLANOnly, c.Disconnect = "", true, false
			} else if u, err := url.Parse(strings.TrimSpace(req.URI)); err == nil {
				// Reimporting a validated link only lifts the named removal.
				// It does not select a target or establish presence.
				if ids := u.Query()["target_id"]; len(ids) == 1 && otherDevice(c, ids[0]) {
					delete(c.MacRemovedDeviceIDs, ids[0])
				}
			}
		case "server":
			c.ServerURL = req.ServerURL
			if req.Disconnected != nil {
				c.Disconnect = *req.Disconnected
			}
			if c.ServerURL == "" {
				c.Disconnect = false
			}
			if req.SendLANOnly != nil {
				c.SendLANOnly = *req.SendLANOnly
			}
		case "disconnect", "reconnect":
			c.Disconnect = req.Op == "disconnect"
		}
	})
	if err != nil {
		return errors.New("无法保存设备组或服务器设置")
	}
	if reset || before.ServerURL != c.ServerURL {
		a.endStoredWaits()
	}
	if reset {
		a.cancelWaitLocked("")
		a.discoveryEpoch++
		a.recent, a.discovered, a.peers, a.refreshHints = nil, nil, nil, nil
		a.recovery = nil
		if changed {
			a.openObservations(c)
			a.observations.dirty = true
		}
		a.groupEpoch++
		_ = a.emit(event{"event": "paired", "groupEpoch": a.groupEpoch, "groupChanged": changed})
	}
	if a.netState.cancel != nil {
		if reset || before.ServerURL != c.ServerURL || before.Disconnect != c.Disconnect || req.Op == "reconnect" {
			a.restartNetworkLocked(req)
		} else {
			a.emitNetworkLocked(req)
		}
	}
	a.publishDevices(c)
	if reset {
		a.wake()
	}
	return nil
}

func (a *engine) limitsLocked(req command) error {
	n := &a.netState
	c := a.store.Network()
	if c.ServerURL == "" || n.ctx == nil {
		return errors.New("请先配置并启用服务器")
	}
	if n.limitsBusy {
		return errors.New("正在读写服务器设置，请稍候")
	}
	write := req.Op == "vpsSet"
	if write {
		if !n.limitsRead {
			return errors.New("请先读取当前服务器设置")
		}
		if req.MB < 50 || req.MB > math.MaxInt64/(1024*1024) || req.Hours < 1 || req.Hours > math.MaxInt64/int64(time.Hour) {
			return errors.New("单文件上限至少 50 MB，保留时间至少 1 小时，请填写有效整数")
		}
	}
	n.limitsRead, n.limitsBusy = false, true
	parent := n.ctx
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		ctx, cancel := context.WithTimeout(parent, 8*time.Second)
		defer cancel()
		s := sender.New(func() config.Config { return c })
		var limits protocol.ServerConfigResponse
		var err error
		matches := func() bool {
			return limits.OK && limits.MaxOfflineMB == req.MB && limits.OfflineTTLSeconds == req.Hours*3600
		}
		if write {
			limits, err = s.UpdateServerConfig(ctx, req.MB, req.Hours*3600)
		}
		if err == nil && (!write || matches()) {
			limits, err = s.GetServerConfig(ctx)
		}
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if parent.Err() != nil || req.Session != n.session || req.GroupEpoch != a.groupEpoch {
			return
		}
		n.limitsBusy = false
		if err != nil || !limits.OK || limits.MaxOfflineMB <= 0 || limits.OfflineTTLSeconds <= 0 || write && !matches() {
			a.networkError(req, errors.New("无法核实服务器限额，请检查连接、密钥和服务版本后重新读取"))
			return
		}
		n.limitsRead = true
		_ = a.emit(event{"event": "vps", "id": req.ID, "op": req.Op, "mb": limits.MaxOfflineMB, "hours": float64(limits.OfflineTTLSeconds) / 3600, "totalBytes": limits.MaxOfflineTotalBytes, "groupEpoch": req.GroupEpoch, "session": req.Session})
	}()
	return nil
}
