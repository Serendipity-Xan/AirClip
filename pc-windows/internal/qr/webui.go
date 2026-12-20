package qr

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/assets"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// WebUI serves on-demand local-only (127.0.0.1) HTML pages for Pairing QR and Settings.
// The listener is started lazily on first use and protected by a per-process random secret token.
type WebUI struct {
	store           *config.Store
	getLANAddrs     func() []string
	getDevices      func() []protocol.DeviceInfo
	getServerCfg    func(context.Context) (protocol.ServerConfigResponse, error)
	updateServerCfg func(context.Context, int64, int64) (protocol.ServerConfigResponse, error)
	certFP          string

	mu      sync.Mutex
	server  *http.Server
	baseURL string
	secret  string
}

// NewWebUI creates a lazy local WebUI helper.
func NewWebUI(store *config.Store, getLANAddrs func() []string, certFP string) *WebUI {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return &WebUI{
		store:       store,
		getLANAddrs: getLANAddrs,
		certFP:      certFP,
		secret:      hex.EncodeToString(b[:]),
	}
}

// SetDevicesProvider registers an optional callback returning known cluster devices for the target selector.
func (u *WebUI) SetDevicesProvider(fn func() []protocol.DeviceInfo) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.getDevices = fn
}

// SetServerConfigClient registers callbacks to fetch and update VPS offline buffer size (min 50 MB, no upper cap).
func (u *WebUI) SetServerConfigClient(
	getFn func(context.Context) (protocol.ServerConfigResponse, error),
	updateFn func(context.Context, int64, int64) (protocol.ServerConfigResponse, error),
) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.getServerCfg = getFn
	u.updateServerCfg = updateFn
}

func (u *WebUI) ensureStarted() (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.baseURL != "" {
		return u.baseURL, nil
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen local webui: %w", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	u.baseURL = fmt.Sprintf("http://127.0.0.1:%d", addr.Port)

	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", u.handleFaviconICO)
	mux.HandleFunc("/favicon.png", u.handleFaviconPNG)
	mux.HandleFunc("/pair", u.requireSecret(u.handlePair))
	mux.HandleFunc("/config", u.requireSecret(u.handleConfig))

	u.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = u.server.Serve(ln)
	}()
	return u.baseURL, nil
}

// PairURL ensures the local WebUI server is running and returns the authenticated pairing URL.
func (u *WebUI) PairURL() (string, error) {
	base, err := u.ensureStarted()
	if err != nil {
		return "", err
	}
	return base + "/pair?k=" + u.secret, nil
}

// ConfigURL ensures the local WebUI server is running and returns the authenticated settings URL.
func (u *WebUI) ConfigURL() (string, error) {
	base, err := u.ensureStarted()
	if err != nil {
		return "", err
	}
	return base + "/config?k=" + u.secret, nil
}

// Close shuts down the local WebUI HTTP server if it was started.
func (u *WebUI) Close(ctx context.Context) error {
	u.mu.Lock()
	srv := u.server
	u.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (u *WebUI) handleFaviconICO(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(assets.IconICO)
}

func (u *WebUI) handleFaviconPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(assets.IconPNG256)
}

func (u *WebUI) requireSecret(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.URL.Query().Get("k")
		if got == "" {
			got = r.FormValue("k")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(u.secret)) != 1 {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

type pairPageData struct {
	DeviceName   string
	DeviceID     string
	ServerURL    string
	Configured   bool
	LANReady     bool
	HasServer    bool
	LANAddrs     []string
	PrimaryLAN   string
	CertFP       string
	PairURI      string
	QRDataURI    template.URL
	ConfigLink   string
	ConfigPath   string
	BatchMode    string
	SingleImgMod string
}

func (u *WebUI) handlePair(w http.ResponseWriter, r *http.Request) {
	cfg := u.store.Get()
	lanAddrs := u.getLANAddrs()
	primaryLAN := ""
	if len(lanAddrs) > 0 {
		primaryLAN = lanAddrs[0]
	}

	uri := BuildPairURI(cfg, primaryLAN, u.certFP)
	pngBytes, err := EncodePNG(uri, 300)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	hasToken := strings.TrimSpace(cfg.Token) != ""
	hasServer := strings.TrimSpace(cfg.ServerURL) != ""
	lanReady := hasToken && !hasServer && primaryLAN != ""
	configured := hasToken && (hasServer || primaryLAN != "")

	data := pairPageData{
		DeviceName:   cfg.DeviceName,
		DeviceID:     cfg.DeviceID,
		ServerURL:    cfg.ServerURL,
		Configured:   configured,
		LANReady:     lanReady,
		HasServer:    hasServer,
		LANAddrs:     lanAddrs,
		PrimaryLAN:   primaryLAN,
		CertFP:       u.certFP,
		PairURI:      uri,
		QRDataURI:    template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)),
		ConfigLink:   "/config?k=" + u.secret,
		ConfigPath:   u.store.Path(),
		BatchMode:    cfg.BatchMode,
		SingleImgMod: cfg.SingleImageMode,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = pairTmpl.Execute(w, data)
}

// ValidateKeys validates and normalizes the three shortcuts shared by the desktop and web settings.
func ValidateKeys(files, clip, drag string) (string, string, string, error) {
	for _, key := range []*string{&files, &clip, &drag} {
		if *key == "" {
			continue
		}
		spec, err := config.ParseHotkey(*key)
		if err != nil {
			return "", "", "", err
		}
		if (&drag == key && !spec.IsDragTrigger()) || (&drag != key && spec.IsMouse()) {
			return "", "", "", fmt.Errorf("请分别设置键盘快捷键和鼠标拖拽组合")
		}
		*key = spec.Canonical()
	}
	if files != "" && files == clip {
		return "", "", "", fmt.Errorf("文件与剪贴板不能用同一快捷键")
	}
	return files, clip, drag, nil
}

type configPageData struct {
	Config          config.Config
	RemoteDevices   []protocol.DeviceInfo
	HiddenDevices   []protocol.DeviceInfo
	MissingDefault  string
	Secret          string
	ConfigPath      string
	PairLink        string
	Saved           bool
	ErrorMsg        string
	HotkeyCtrl      bool
	HotkeyShift     bool
	HotkeyAlt       bool
	HotkeyTrigger   string
	HotkeyDisplay   string
	VPSMaxOfflineMB int64
	TTLHours        int64
	VPSConfigLoaded bool
	VPSConfigErr    string
}

func (u *WebUI) handleConfig(w http.ResponseWriter, r *http.Request) {
	cfg := u.store.Get()
	u.mu.Lock()
	getDevices := u.getDevices
	getServerCfg := u.getServerCfg
	updateServerCfg := u.updateServerCfg
	u.mu.Unlock()

	var remotes []protocol.DeviceInfo
	if getDevices != nil {
		for _, d := range getDevices() {
			if d.DeviceID != "" && d.DeviceID != cfg.DeviceID {
				remotes = append(remotes, d)
			}
		}
	}

	fillHotkeyFields := func(d *configPageData, raw string) {
		spec, err := config.ParseHotkey(raw)
		if err != nil {
			spec, _ = config.ParseHotkey(config.DefaultQuickSendHotkey)
		}
		d.HotkeyCtrl = spec.Ctrl
		d.HotkeyShift = spec.Shift
		d.HotkeyAlt = spec.Alt
		if spec.MouseButton != "" {
			d.HotkeyTrigger = spec.MouseButton
		} else {
			d.HotkeyTrigger = spec.KeyName
		}
		d.HotkeyDisplay = spec.DisplayLabel()
	}

	data := configPageData{
		Config:        cfg,
		RemoteDevices: remotes,
		Secret:        u.secret,
		ConfigPath:    u.store.Path(),
		PairLink:      "/pair?k=" + u.secret,
	}
	fillHotkeyFields(&data, cfg.QuickSendHotkey)

	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			data.ErrorMsg = "表单解析失败: " + err.Error()
		} else {
			serverURL := strings.TrimRight(strings.TrimSpace(r.FormValue("server_url")), "/")
			token := strings.TrimSpace(r.FormValue("token"))
			deviceName := strings.TrimSpace(r.FormValue("device_name"))
			defaultTargetID := strings.TrimSpace(r.FormValue("default_target_id"))
			batchMode := strings.TrimSpace(r.FormValue("batch_mode"))
			singleImg := strings.TrimSpace(r.FormValue("single_image_mode"))
			lanPort, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("lan_port")))
			retDays, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("cache_retention_days")))
			maxMB, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("cache_max_mb")))
			relayThreads, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("relay_max_threads")))
			hotkeyEnabled := r.FormValue("hotkey_enabled") == "on" || r.FormValue("hotkey_enabled") == "true"

			// Compose custom hotkey from modifier checkboxes + trigger dropdown
			var hkParts []string
			if r.FormValue("hk_ctrl") == "on" {
				hkParts = append(hkParts, "Ctrl")
			}
			if r.FormValue("hk_shift") == "on" {
				hkParts = append(hkParts, "Shift")
			}
			if r.FormValue("hk_alt") == "on" {
				hkParts = append(hkParts, "Alt")
			}
			if trig := strings.TrimSpace(r.FormValue("hk_trigger")); trig != "" {
				hkParts = append(hkParts, trig)
			}
			composedHotkey := strings.Join(hkParts, "+")
			if composedHotkey == "" {
				composedHotkey = config.DefaultQuickSendHotkey
			}
			keysV2 := r.PostForm.Has("keys_v2")
			filesKey, clipboardKey := cfg.FilesKey, cfg.ClipboardKey
			var hkErr error
			if keysV2 {
				filesKey, clipboardKey, composedHotkey, hkErr = ValidateKeys(r.FormValue("files_key"), r.FormValue("clipboard_key"), r.FormValue("drag_key"))
				hotkeyEnabled = composedHotkey != ""
			} else if hotkeyEnabled {
				_, hkErr = config.ParseHotkey(composedHotkey)
			}
			if hkErr != nil {
				data.ErrorMsg = "热键配置无效：" + hkErr.Error()
			} else {
				updated, err := u.store.Update(func(c *config.Config) {
					// Partial preference posts must not disconnect or rotate the
					// device group when no server credentials were submitted.
					if r.PostForm.Has("server_url") {
						c.ServerURL = serverURL
					}
					if r.PostForm.Has("token") {
						c.Token = token
					}
					if r.PostForm.Has("send_policy") {
						c.SendLANOnly = r.PostForm.Has("send_lan_only")
					}
					for _, id := range r.PostForm["hide_device"] {
						if id != "" && id != c.DeviceID && !c.Hidden(id) {
							c.HiddenDeviceIDs = append(c.HiddenDeviceIDs, id)
						}
					}
					c.HiddenDeviceIDs = slices.DeleteFunc(c.HiddenDeviceIDs, func(id string) bool { return slices.Contains(r.PostForm["restore_device"], id) })
					for _, d := range remotes {
						id := d.DeviceID
						if !r.PostForm.Has("alias_" + id) {
							continue
						}
						if c.Aliases == nil {
							c.Aliases = make(map[string]string)
						}
						if c.Pinned == nil {
							c.Pinned = make(map[string]bool)
						}
						c.Aliases[id] = strings.TrimSpace(r.PostForm.Get("alias_" + id))
						c.Pinned[id] = r.PostForm.Has("pin_" + id)
					}
					c.DefaultTargetID = defaultTargetID
					c.AutoSyncClipboardText = false
					c.AutoSyncClipboardImage = false
					c.HotkeyEnabled = hotkeyEnabled
					c.FilesKey, c.ClipboardKey = filesKey, clipboardKey
					if composedHotkey != "" {
						c.QuickSendHotkey = config.NormalizeHotkey(composedHotkey)
					}
					if deviceName != "" {
						c.DeviceName = deviceName
					}
					if lanPort > 0 && lanPort <= 65535 {
						c.LANPort = lanPort
					}
					if batchMode == config.BatchModeAtomic || batchMode == config.BatchModeImmediate {
						c.BatchMode = batchMode
					}
					if singleImg == config.SingleImageBitmap || singleImg == config.SingleImageFile {
						c.SingleImageMode = singleImg
					}
					if retDays > 0 {
						c.CacheRetentionDays = retDays
					}
					if maxMB > 0 {
						c.CacheMaxMB = maxMB
					}
					if relayThreads >= config.MinRelayMaxThreads && relayThreads <= config.MaxRelayMaxThreads {
						c.RelayMaxThreads = relayThreads
					}
				})
				if err != nil {
					data.ErrorMsg = "保存配置失败: " + err.Error()
				} else {
					data.Config = updated
					fillHotkeyFields(&data, updated.QuickSendHotkey)
					data.Saved = true

					// Optionally update VPS buffer size if user entered one (>= 50 MB, no upper cap)
					if rawVPSMB := strings.TrimSpace(r.FormValue("vps_max_offline_mb")); rawVPSMB != "" && updateServerCfg != nil && updated.ServerURL != "" && updated.Token != "" {
						if mb, parseErr := strconv.ParseInt(rawVPSMB, 10, 64); parseErr != nil || mb < 50 {
							data.ErrorMsg = "VPS 缓冲大小无效：下限为 50 MB（无上限）"
							data.Saved = false
						} else {
							ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
							hours, _ := strconv.ParseInt(r.FormValue("ttl_hours"), 10, 32)
							srvCfg, srvErr := updateServerCfg(ctx, mb, hours*3600)
							if srvErr == nil && hours > 0 && srvCfg.OfflineTTLSeconds != hours*3600 {
								srvErr = fmt.Errorf("服务器未应用暂存期限，请检查服务器版本")
							}
							cancel()
							if srvErr != nil {
								data.VPSConfigErr = "同步 VPS 缓冲大小失败：" + srvErr.Error()
							} else {
								data.VPSMaxOfflineMB = srvCfg.MaxOfflineMB
								data.TTLHours = srvCfg.OfflineTTLSeconds / 3600
								data.VPSConfigLoaded = true
							}
						}
					}
				}
			}
		}
	}

	// Keep an absent default selected when saving unrelated preferences.
	data.RemoteDevices = nil
	if id := data.Config.DefaultTargetID; id != "" {
		data.MissingDefault = protocol.IDHint(id)
	}
	for _, d := range remotes {
		if data.Config.Hidden(d.DeviceID) {
			continue
		}
		if d.DeviceID == data.Config.DefaultTargetID {
			data.MissingDefault = ""
		}
		data.RemoteDevices = append(data.RemoteDevices, d)
	}
	for _, id := range data.Config.HiddenDeviceIDs {
		data.HiddenDevices = append(data.HiddenDevices, protocol.DeviceInfo{DeviceID: id})
	}

	// Fetch live VPS buffer config when server is configured and not already loaded
	if !data.VPSConfigLoaded && getServerCfg != nil && data.Config.ServerURL != "" && data.Config.Token != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		srvCfg, err := getServerCfg(ctx)
		cancel()
		if err == nil && srvCfg.MaxOfflineMB > 0 {
			data.VPSMaxOfflineMB = srvCfg.MaxOfflineMB
			data.TTLHours = srvCfg.OfflineTTLSeconds / 3600
			data.VPSConfigLoaded = true
		} else if err != nil && data.VPSConfigErr == "" {
			data.VPSConfigErr = "暂未获取到 VPS 缓冲配置（服务器未升级或离线）"
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = configTmpl.Execute(w, data)
}

var pairTmpl = template.Must(template.New("pair").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>AirClip 配对二维码</title>
<link rel="icon" type="image/x-icon" href="/favicon.ico">
<link rel="icon" type="image/png" href="/favicon.png">
<style>
  :root { --bg:#0f172a; --card:#1e293b; --muted:#94a3b8; --text:#f8fafc; --accent:#4f46e5; --accent2:#6366f1; --border:#334155; }
  * { box-sizing:border-box; }
  body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","Microsoft YaHei UI",sans-serif; background:var(--bg); color:var(--text); display:flex; justify-content:center; padding:32px 16px; }
  .card { width:100%; max-width:560px; background:var(--card); border:1px solid var(--border); border-radius:16px; padding:28px; box-shadow:0 20px 50px rgba(0,0,0,.35); }
  .brand-head { display:flex; align-items:center; gap:10px; margin-bottom:6px; }
  .brand-icon { width:28px; height:28px; border-radius:7px; flex-shrink:0; }
  h1 { margin:0; font-size:22px; }
  .sub { color:var(--muted); font-size:13px; margin:0 0 20px; }
  .ok { background:rgba(16,185,129,.15); border:1px solid rgba(16,185,129,.45); color:#6ee7b7; border-radius:10px; padding:12px 14px; font-size:13px; margin-bottom:18px; }
  .warn { background:rgba(245,158,11,.15); border:1px solid rgba(245,158,11,.45); color:#fde68a; border-radius:10px; padding:12px 14px; font-size:13px; margin-bottom:18px; }
  .warn a { color:#fff; font-weight:600; }
  .qr-wrap { background:#fff; border-radius:14px; padding:16px; width:fit-content; margin:0 auto 20px; }
  .qr-wrap img { display:block; width:260px; height:260px; }
  .meta { background:rgba(15,23,42,.6); border:1px solid var(--border); border-radius:10px; padding:14px; font-size:13px; }
  .row { display:flex; justify-content:space-between; gap:12px; padding:6px 0; border-bottom:1px solid rgba(51,65,85,.6); }
  .row:last-child { border-bottom:none; }
  .k { color:var(--muted); flex-shrink:0; }
  .v { font-family:Consolas,monospace; word-break:break-all; text-align:right; }
  .uri-box { margin-top:16px; }
  .uri-box label { display:block; font-size:12px; color:var(--muted); margin-bottom:6px; }
  .uri-row { display:flex; gap:8px; }
  .uri-row input { flex:1; background:#0f172a; border:1px solid var(--border); color:var(--text); border-radius:8px; padding:9px 10px; font-family:Consolas,monospace; font-size:12px; }
  button, .btn { background:var(--accent); color:#fff; border:none; border-radius:8px; padding:9px 14px; font-size:13px; font-weight:600; cursor:pointer; text-decoration:none; display:inline-block; }
  button:hover, .btn:hover { background:var(--accent2); }
  .actions { display:flex; justify-content:space-between; align-items:center; margin-top:20px; }
  .link { color:#a5b4fc; text-decoration:none; font-size:13px; }
  .link:hover { text-decoration:underline; }
</style>
</head>
<body>
  <div class="card">
    <div class="brand-head"><img class="brand-icon" src="/favicon.png" alt="AirClip"><h1>AirClip 手机扫码配对</h1></div>
    <p class="sub">使用 AirClip Android 客户端扫描下方二维码，即可自动导入配对密钥与局域网直连证书指纹（无需服务器即可局域网直连）。</p>
    {{if .LANReady}}
    <div class="ok">纯局域网直连模式已就绪（无需服务器，直接用手机扫码即可配对）</div>
    {{else if not .Configured}}
    <div class="warn">未检测到可用局域网 IP 且尚未配置中转服务器，请连接局域网后刷新本页，或前往 <a href="{{.ConfigLink}}">配置服务器与密钥</a>。</div>
    {{end}}
    <div class="qr-wrap">
      <img src="{{.QRDataURI}}" alt="AirClip Pair QR Code">
    </div>
    <div class="meta">
      <div class="row"><span class="k">本机名称 / ID</span><span class="v">{{.DeviceName}} ({{.DeviceID}})</span></div>
      <div class="row"><span class="k">服务器地址</span><span class="v">{{if .ServerURL}}{{.ServerURL}}{{else}}纯局域网直连（未配置中转服务器）{{end}}</span></div>
      <div class="row"><span class="k">局域网直连地址</span><span class="v">{{if .PrimaryLAN}}{{.PrimaryLAN}}{{else}}未检测到局域网 IP{{end}}</span></div>
      <div class="row"><span class="k">TLS 证书指纹</span><span class="v">{{.CertFP}}</span></div>
    </div>
    <div class="uri-box">
      <label>配对 URI（可直接复制到手机端导入）</label>
      <div class="uri-row">
        <input id="pairUri" type="text" readonly value="{{.PairURI}}">
        <button type="button" onclick="copyUri(this)">复制</button>
      </div>
    </div>
    <div class="actions">
      <a class="link" href="{{.ConfigLink}}">配置服务器与密钥 &rarr;</a>
      <span style="color:var(--muted);font-size:12px;">配置文件：{{.ConfigPath}}</span>
    </div>
  </div>
<script>
function copyUri(btn) {
  const el = document.getElementById('pairUri');
  el.select();
  const done = () => {
    const old = btn.textContent;
    btn.textContent = '已复制';
    setTimeout(() => btn.textContent = old, 1500);
  };
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(el.value).then(done).catch(() => { document.execCommand('copy'); done(); });
  } else {
    document.execCommand('copy');
    done();
  }
}
</script>
</body>
</html>`))

var configTmpl = template.Must(template.New("config").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>AirClip 配置</title>
<link rel="icon" type="image/x-icon" href="/favicon.ico">
<link rel="icon" type="image/png" href="/favicon.png">
<style>
  :root { --bg:#0f172a; --card:#1e293b; --muted:#94a3b8; --text:#f8fafc; --accent:#4f46e5; --accent2:#6366f1; --border:#334155; }
  * { box-sizing:border-box; }
  body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","Microsoft YaHei UI",sans-serif; background:var(--bg); color:var(--text); display:flex; justify-content:center; padding:32px 16px; }
  .card { width:100%; max-width:560px; background:var(--card); border:1px solid var(--border); border-radius:16px; padding:28px; box-shadow:0 20px 50px rgba(0,0,0,.35); }
  .brand-head { display:flex; align-items:center; gap:10px; margin-bottom:6px; }
  .brand-icon { width:28px; height:28px; border-radius:7px; flex-shrink:0; }
  h1 { margin:0; font-size:22px; }
  .sub { color:var(--muted); font-size:13px; margin:0 0 20px; }
  .ok { background:rgba(16,185,129,.15); border:1px solid rgba(16,185,129,.45); color:#6ee7b7; border-radius:10px; padding:12px 14px; font-size:13px; margin-bottom:16px; }
  .err { background:rgba(239,68,68,.15); border:1px solid rgba(239,68,68,.45); color:#fca5a5; border-radius:10px; padding:12px 14px; font-size:13px; margin-bottom:16px; }
  .field { margin-bottom:14px; }
  label { display:block; font-size:13px; color:#cbd5e1; margin-bottom:6px; font-weight:500; }
  input, select { width:100%; background:#0f172a; border:1px solid var(--border); color:var(--text); border-radius:8px; padding:10px 12px; font-size:13px; }
  input[type="checkbox"] { width:auto; margin:0; accent-color:var(--accent); }
  .checks { background:rgba(15,23,42,.55); border:1px solid var(--border); border-radius:10px; padding:12px 14px; margin-bottom:14px; display:flex; flex-direction:column; gap:10px; }
  .check-item { display:flex; align-items:center; gap:10px; margin:0; font-weight:400; cursor:pointer; }
  .row2 { display:grid; grid-template-columns:1fr 1fr; gap:12px; }
  .token-row { display:flex; gap:8px; }
  .token-row input { flex:1; font-family:Consolas,monospace; }
  button { background:var(--accent); color:#fff; border:none; border-radius:8px; padding:10px 16px; font-size:13px; font-weight:600; cursor:pointer; }
  button:hover { background:var(--accent2); }
  button.sec { background:#334155; }
  button.sec:hover { background:#475569; }
  .actions { display:flex; justify-content:space-between; align-items:center; margin-top:20px; }
  .link { color:#a5b4fc; text-decoration:none; font-size:13px; }
  .link:hover { text-decoration:underline; }
  .hint { font-size:12px; color:var(--muted); margin-top:4px; }
</style>
</head>
<body>
  <div class="card">
    <div class="brand-head"><img class="brand-icon" src="/favicon.png" alt="AirClip"><h1>AirClip 服务器与接收设置</h1></div>
    <p class="sub">保存后会立即写入配置文件并自动生效，无需重启客户端。</p>
    {{if .Saved}}<div class="ok">配置已保存并立即生效！你可以前往 <a class="link" href="{{.PairLink}}">配对二维码页面</a> 供手机扫码。</div>{{end}}
    {{if .ErrorMsg}}<div class="err">{{.ErrorMsg}}</div>{{end}}
    <form method="POST" action="/config?k={{.Secret}}">
      <input type="hidden" name="k" value="{{.Secret}}">
      <div class="field">
        <label>中转服务器地址（可选，留空为纯局域网直连模式）</label>
        <input name="server_url" type="url" placeholder="留空即纯局域网直连；跨网传输可填 https://clip.example.com/airclip" value="{{.Config.ServerURL}}">
        <div class="hint">可选：留空即可在同一 Wi-Fi / 局域网内扫码直连；如需公网跨网传输，填写不带末尾斜杠的地址（例如 https://clip.example.com/airclip）</div>
      </div>
      <div class="field">
        <label>集群共享密钥 (token)</label>
        <div class="token-row">
          <input id="tokenInput" name="token" type="password" placeholder="至少 32 位随机密钥" value="{{.Config.Token}}">
          <button type="button" class="sec" onclick="toggleToken()">显隐</button>
          <button type="button" class="sec" onclick="genToken()">随机生成</button>
        </div>
      </div>
      <div class="row2">
        <div class="field">
          <label>本机显示名称</label>
          <input name="device_name" type="text" value="{{.Config.DeviceName}}">
        </div>
        <div class="field">
          <label>局域网直连端口（重启生效）</label>
          <input name="lan_port" type="number" min="1" max="65535" value="{{.Config.LANPort}}">
        </div>
      </div>
      <div class="row2">
        <div class="field">
          <label>批量接收模式</label>
          <select name="batch_mode">
            <option value="atomic" {{if eq .Config.BatchMode "atomic"}}selected{{end}}>收齐后一次性写入剪贴板（默认）</option>
            <option value="immediate" {{if eq .Config.BatchMode "immediate"}}selected{{end}}>逐个到达立即写入剪贴板</option>
          </select>
        </div>
        <div class="field">
          <label>单张图片写入方式</label>
          <select name="single_image_mode">
            <option value="bitmap" {{if eq .Config.SingleImageMode "bitmap"}}selected{{end}}>优先写入位图 CF_DIB（适合直接 Ctrl+V）</option>
            <option value="file" {{if eq .Config.SingleImageMode "file"}}selected{{end}}>按文件写入 CF_HDROP</option>
          </select>
        </div>
      </div>
      <div class="row2">
        <div class="field">
          <label>缓存保留天数</label>
          <input name="cache_retention_days" type="number" min="1" max="365" value="{{.Config.CacheRetentionDays}}">
        </div>
        <div class="field">
          <label>缓存上限 (MiB)</label>
          <input name="cache_max_mb" type="number" min="64" max="102400" value="{{.Config.CacheMaxMB}}">
        </div>
      </div>
      <div class="field">
        <label>公网大文件并发线程数（1–12，默认 6）</label>
        <input name="relay_max_threads" type="number" min="1" max="12" value="{{.Config.RelayMaxThreads}}">
        <div class="hint">并非越高越好：线程过多会增加 TCP/TLS 握手开销与拥塞丢包，反而可能降速。底层已智能优化，仅对 &gt; 2 MiB 的大文件按体积阶梯并发（2–5 MiB 最多 4 线程，5–15 MiB 最多 6 线程，&gt; 15 MiB 按此上限并发），小中文件始终单流直传。</div>
      </div>
      <div class="field">
        <label>默认发送目标设备</label>
        <select name="default_target_id">
          <option value="" {{if eq .Config.DefaultTargetID ""}}selected{{end}}>自动选择（优先局域网）</option>
          {{if .MissingDefault}}<option value="{{.Config.DefaultTargetID}}" selected>{{.MissingDefault}} · 暂未发现，保留指定目标</option>{{end}}
          {{range .RemoteDevices}}
          <option value="{{.DeviceID}}" {{if eq $.Config.DefaultTargetID .DeviceID}}selected{{end}}>{{.DisplayName}} {{.Hint}} · {{.Platform}} · {{.Presence}}</option>
          {{end}}
        </select>
        <div class="hint">可在手机「关于 AirClip」核对 ID 尾号。多台设备都离线时，请指定发送目标。</div>
        {{if or .RemoteDevices .HiddenDevices}}
        <details><summary>管理本机设备列表</summary>
          <div class="hint">隐藏后不再向该 ID 发送，隐藏默认目标将恢复自动选择。服务器记录保留，可随时恢复显示。</div>
          {{range .RemoteDevices}}<div class="field"><strong>{{.DisplayName}}</strong> {{.Hint}} · {{.Platform}} · {{.Presence}}
          <input type="text" maxlength="48" name="alias_{{.DeviceID}}" value="{{index $.Config.Aliases .DeviceID}}" placeholder="本机别名（留空跟随设备名称）">
          <label class="check-item"><input type="checkbox" name="pin_{{.DeviceID}}" {{if index $.Config.Pinned .DeviceID}}checked{{end}}>离线时仍可选</label>
          <label class="check-item"><input type="checkbox" name="hide_device" value="{{.DeviceID}}">隐藏此设备</label></div>{{end}}
          {{range .HiddenDevices}}<label class="check-item"><input type="checkbox" name="restore_device" value="{{.DeviceID}}">恢复显示 {{.Hint}}</label>{{end}}
        </details>
        {{end}}
        <input type="hidden" name="send_policy" value="1">
        <label class="check-item"><input type="checkbox" name="send_lan_only" {{if .Config.SendLANOnly}}checked{{end}}>未单独配置的设备仅局域网发送</label>
        <div class="hint">这是未设置双向通道的默认值。请在主窗口「设备」中查看和修改各设备实际使用的通道。</div>
      </div>
      {{if .Config.ServerURL}}
      <div class="field">
        <label>暂存保留时间（小时）</label>
        <input name="ttl_hours" type="number" min="1" step="1" placeholder="默认 24" value="{{if .TTLHours}}{{.TTLHours}}{{end}}">
        <div class="hint">暂停不延长保留时间。缩短期限可能清理已有的过期文件。</div>
        <label>VPS 离线缓冲单文件上限 (MB · 下限 50 MB，无上限)</label>
        <input name="vps_max_offline_mb" type="number" min="50" step="1" placeholder="50" value="{{if .VPSConfigLoaded}}{{.VPSMaxOfflineMB}}{{end}}">
        <div class="hint">{{if .VPSConfigErr}}{{.VPSConfigErr}}{{else}}手机离线时小于此上限的文件将暂存在 VPS，打开手机 App 自动拉取（总缓存池会自动同步扩容）。{{end}}</div>
      </div>
      {{end}}
      <div id="shortcuts" class="field" style="scroll-margin:24px">
        <h3>自定义快捷键</h3>
        <input type="hidden" name="keys_v2" value="1">
        <div class="hint">点击输入框后按下组合键。按退格键清除，留空关闭。拖拽请按住修饰键再点鼠标左键或右键。</div>
        <label>发送桌面或资源管理器中选中的文件</label>
        <input readonly type="text" name="files_key" placeholder="未启用 · 例如 Ctrl+Alt+S" value="{{.Config.FilesKey}}">
        <label>拖文件打开投递浮窗</label>
        <input readonly type="text" name="drag_key" placeholder="未启用 · 例如 Alt+MouseLeft" value="{{if .Config.HotkeyEnabled}}{{.Config.QuickSendHotkey}}{{end}}">
        <label>发送剪贴板</label>
        <input readonly type="text" name="clipboard_key" placeholder="未启用 · 例如 Ctrl+Alt+V" value="{{.Config.ClipboardKey}}">
        <script>
          for (const input of document.querySelectorAll('#shortcuts input[readonly]')) {
            const drag=input.name==='drag_key';
            function record(e,key) {
              const parts=[e.ctrlKey&&'Ctrl',e.shiftKey&&'Shift',e.altKey&&'Alt'].filter(Boolean);
              if (!parts.length && !/^F\d+$/.test(key)) return;
              input.value=parts.concat(key).join('+');
            }
            input.onkeydown=e=>{
              if(e.key==='Tab')return;
              e.preventDefault();
              if(['Backspace','Delete'].includes(e.key)){input.value='';return}
              if(!drag && /^(Key[A-Z]|Digit[0-9]|F([1-9]|1[0-2]))$/.test(e.code))record(e,e.code.replace(/^(Key|Digit)/,''));
            };
            if(drag){input.oncontextmenu=e=>e.preventDefault();input.onmousedown=e=>{if(e.button===0||e.button===2)record(e,e.button===0?'MouseLeft':'MouseRight')}}
          }
        </script>
      </div>
      <div class="actions">
        <a class="link" href="{{.PairLink}}">&larr; 返回配对二维码</a>
        <button type="submit">保存配置</button>
      </div>
    </form>
  </div>
<script>
function toggleToken() {
  const el = document.getElementById('tokenInput');
  el.type = el.type === 'password' ? 'text' : 'password';
}
function genToken() {
  const arr = new Uint8Array(24);
  crypto.getRandomValues(arr);
  const b64 = btoa(String.fromCharCode(...arr)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const el = document.getElementById('tokenInput');
  el.value = b64;
  el.type = 'text';
}
</script>
</body>
</html>`))
