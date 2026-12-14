<div align="center">

# AirClip

**轻量、高速、低功耗的跨端文件与剪贴板直传工具（Android ↔ Windows + 自建中转）**  
**Lightweight, ultra-fast, low-power cross-device file & clipboard delivery (Android ↔ Windows + Self-hosted Relay)**

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Flutter](https://img.shields.io/badge/Flutter-Material%203-02569B?logo=flutter&logoColor=white)](https://flutter.dev/)
[![Release](https://img.shields.io/github/v/release/Serendipity-Xan/AirClip?color=10B981)](https://github.com/Serendipity-Xan/AirClip/releases)

[中文文档](#-中文文档) · [English](#-english) · [下载安装包 / Releases](https://github.com/Serendipity-Xan/AirClip/releases) · [协议规范](docs/PROTOCOL.md)

</div>

---

## 🇨🇳 中文文档

### 项目简介

**AirClip** 专为解决「手机截图、批量照片、大视频和剪贴板传电脑繁琐」而生：在手机相册或截屏界面点 **系统分享 → AirClip**，内容自动通过 **局域网直连 → 公网 P2P 打洞直连 → 自建公网多路并发中转** 投递到电脑，直接写入 Windows 剪贴板（`Ctrl+V` 即粘贴，原生兼容 DeskBox 等剪贴板历史工具）；同时支持电脑向手机反向发送文件与双向剪贴板同步。

### 核心特点

- **极速三层智能路由（自动选路，无需手动切换）**
  | 优先级 | 路由方式 | 典型场景 | 技术亮点 |
  | :---: | :--- | :--- | :--- |
  | **Tier 1** | **局域网 HTTPS 直连** | 同一 Wi-Fi / 局域网 | `300ms` 并发探测、自签 ECDSA TLS 证书指纹固定（防公共 Wi-Fi 窃听）、UDP `18444` 离线局域网发现，跑满 50–100 MB/s |
  | **Tier 2** | **公网 P2P UDP 直连** | 手机 4G/5G ↔ 电脑宽带 | 服务端仅做 <1 KB 信令协调，STUN + UDP 双边打洞直连，AES-256-GCM 硬件加密 + 256 包 SACK 滑动窗口可靠传输，彻底绕开慢速跨境中转 |
  | **Tier 3** | **自建 VPS 自适应多路中转** | 双对称 NAT / 目标离线兜底 | 服务端 **4 MiB 环形内存缓冲（`RingPipe`）** 零落盘流式直通；支持 **1–12 线程可选（默认 6）** 与 `>2 MiB` 体积阶梯并发（小中文件直走复用单流，免额外 RTT）；目标离线时 ≤50 MB 暂存且剪贴板自动合并仅留最新 |

- **智能剪贴板与按平台自适应落盘**
  - **Windows 接收端**：单张图片自动写入位图 `CF_DIB`（可直接 `Ctrl+V` 贴进微信/飞书/文档，同时本地保留原图）；批量多图 / 视频 / 任意文件流式落盘后合并写入文件列表 `CF_HDROP`（支持 **批次原子写入** 与 **逐个到达写入** 一键切换）；纯文本写入 `CF_UNICODETEXT`。内置 `OpenClipboard` 短重试与 7 天缓存保留，完美兼容 **DeskBox** 等第三方剪贴板管理器。
  - **Android 接收端**：图片/视频零拷贝流式写入系统相册（`MediaStore` `Pictures/AirClip`、`Movies/AirClip`），普通文件保存至 `Download/AirClip`，纯文本自动写入剪贴板并弹通知。
- **可选双向增量剪贴板同步（防回声死循环 + 深度省电）**
  - 两端内置持久化 **SHA-256 EchoGuard**（自动统一换行符），仅同步新增变化，服务端与客户端双层合并离线积压剪贴板（只保留最新一条，绝不全量回放历史，文件/分享全部保留）；
  - **Windows 端**：监听系统剪贴板（可分别开关自动同步文本 ≤64 KB / 单张截图 ≤10 MB）、全局快捷键 **`Ctrl+Alt+S`** 一键发送当前剪贴板、资源管理器一键安装 **右键「发送到 → AirClip」**；
  - **Android 端**：**剪贴板同步默认关闭（零后台耗电）**，与「实时接收」捆绑并在开启时弹出明确耗电警示；开启后启用最大程度省电优化（熄屏/切移动网络自动释放 Wi-Fi 组播锁、纯阻塞零轮询监听、断网静默挂起零重连、50 秒精简心跳），支持常驻后台 / 15 / 30 分钟自动休眠、电池优化白名单入口以及下拉控制中心 **快捷设置磁贴（「AirClip 剪贴板」）**。
- **多端平等节点模型**：协议不写死角色，2 台设备时零弹窗静默直发，≥3 台设备时支持设为默认目标或每次分享弹出轻量设备选择器。
- **极轻量 & 高颜值**：
  - **Go 服务端**：单二进制 ~6 MB，常驻内存仅 **~6 MB**；
  - **Windows 托盘端**：纯 Go 零 CGO 单文件 `AirClip.exe`（~10 MB，无 Electron/WebView，无黑框常驻、支持开机自启与扫码配对页）；
  - **Android 端**：**Flutter Material 3（FlClash 风格大圆角卡片 + 亮/暗/跟随系统 + 6 款强调色 + 隐藏后台任务 `excludeFromRecents`）** + **纯原生 Kotlin 分享与流式传输引擎**（点系统分享不唤醒 Flutter 引擎，`<30ms` 响应、64 KB 流式零拷贝、传完即退 0% 空闲耗电）。

### 架构概览

```mermaid
flowchart LR
    A["Android (FlClash UI + Native Kotlin Share)"] -->|Tier 1: 300ms LAN HTTPS| W["Windows Tray (Pure Go + DeskBox-safe Clipboard)"]
    A <-->|Tier 2: STUN + UDP Hole Punching AES-256-GCM SACK| W
    A <-->|Tier 3: Signaling / Adaptive 1-12x Multipart RingPipe Relay| S["Self-hosted Go Server (6MB RAM)"]
    S <-->|WebSocket + Streaming Pull| W
```

### 快速开始

#### 方式 A：纯局域网直连（无需自建服务器，2 步开箱即用）
1. 前往 [Releases](https://github.com/Serendipity-Xan/AirClip/releases) 下载 `AirClip-windows-amd64.exe` 和 `AirClip-android-arm64-v8a.apk`。
2. 电脑双击运行 `AirClip-windows-amd64.exe`（首次启动会自动生成 32 位局域网安全密钥），右键系统托盘 → **显示配对二维码**；手机打开 AirClip 点 **扫码直连电脑** 扫一下即可同一 Wi-Fi 满速互传！（支持 UDP `18444` 自动发现，换 IP 也能自动重连；手机开启「实时接收」即可双向互传）

#### 方式 B：局域网 + 公网 P2P / 自建中转（跨网可用）
1. 下载服务端 `airclip-server-linux-amd64`（或使用 [deploy/](deploy/) 中的 Docker Compose / Systemd / Nginx 模板，务必在 Nginx 中设置 `client_max_body_size 0; proxy_request_buffering off; proxy_buffering off;`，完整配置见 [deploy/nginx-airclip-location.conf](deploy/nginx-airclip-location.conf)）：
   ```bash
   export AIRCLIP_LISTEN=127.0.0.1:18080
   export AIRCLIP_TOKEN=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')
   export AIRCLIP_DATA_DIR=/var/lib/airclip
   ./airclip-server-linux-amd64
   ```
2. 电脑右键托盘 → **配置服务器与密钥**，填入服务端 HTTPS 地址与 `AIRCLIP_TOKEN`；
3. 右键托盘 → **显示配对二维码**，手机扫码一键同步全部配置！

### 从源码构建

```powershell
# 1. Go 服务端（交叉编译 Linux）
cd server
go test -v -race ./...
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -trimpath -ldflags="-s -w" -o dist/airclip-server-linux-amd64 ./cmd/airclip-server

# 2. Windows 托盘端（纯 Go 零 CGO）
cd ../pc-windows
go test -v ./...
$env:GOOS='windows'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -trimpath -ldflags="-H windowsgui -s -w" -o dist/AirClip.exe ./cmd/airclip

# 3. Android 端（Flutter Material 3 + 原生 Kotlin）
cd ../android
flutter analyze
flutter test
flutter build apk --release --split-per-abi
```

---

## 🇺🇸 English

### Overview

**AirClip** is a lightweight, high-speed, low-power cross-device file and clipboard delivery suite designed around zero-friction daily workflows: tap **Share → AirClip** on any Android screenshot, batch gallery selection, large video, or text snippet, and it lands straight in your Windows clipboard (`Ctrl+V` ready, fully compatible with clipboard managers like DeskBox). It also supports full bidirectional PC → Phone file delivery and echo-safe clipboard synchronization.

### Key Features

- **3-Tier Automatic Smart Routing**
  - **Tier 1 — LAN Direct HTTPS (50–100 MB/s)**: `300ms` concurrent LAN probe with pinned self-signed ECDSA TLS SHA-256 fingerprints (safe on shared Wi-Fi) + authenticated UDP `18444` offline-LAN discovery.
  - **Tier 2 — Direct P2P UDP Hole Punching (WAN)**: Self-hosted server handles only <1 KB signaling; peers discover public mappings via STUN, perform simultaneous HMAC-authenticated UDP hole punching, and stream batches over an **AES-256-GCM encrypted, 256-packet SACK sliding-window** tunnel — bypassing slow/congested relay hops completely.
  - **Tier 3 — Adaptive Multi-Stream Self-Hosted Relay**: Backed by an in-memory **4 MiB `RingPipe`** (zero VPS disk usage when online), configurable **1–12 parallel TCP threads (default 6)** with smart volume tiering (`≤ 2 MiB` stays on single keep-alive stream; `> 2 MiB` scales by size), and automatic ≤ 50 MiB offline store-and-forward with incremental clipboard coalescing.
- **Smart Platform-Adaptive Delivery**
  - **Windows**: Single images write as `CF_DIB` bitmaps (while preserving originals in local cache) for instant `Ctrl+V` into chats/docs; multi-photo batches, videos, and arbitrary files stream to disk and write as `CF_HDROP` (toggleable between **atomic batch write** and **per-file immediate write**). Includes `OpenClipboard` retry logic and rolling cache retention for seamless **DeskBox** clipboard history compatibility.
  - **Android**: Zero-copy streaming directly into `MediaStore` (`Pictures/AirClip`, `Movies/AirClip`) for instant Gallery visibility, `Download/AirClip` for documents, and `ClipboardManager` for text.
- **Opt-In Incremental Bidirectional Clipboard Sync (Echo-Safe & Power-Optimized)**
  - Persisted CRLF-normalized SHA-256 **EchoGuard** prevents feedback loops and only syncs genuine incremental changes; both server and client coalesce offline clipboard backlogs to the latest item only while preserving all files/shares.
  - **Windows**: `WM_CLIPBOARDUPDATE` listener with independent text/screenshot toggles, global hotkey **`Ctrl+Alt+S`**, native multi-file picker, and 1-click Explorer **Send To → AirClip** integration.
  - **Android**: Strictly **OFF by default (0% idle battery)** and bundled with **Live Receiver** behind an explicit battery-impact confirmation dialog; when enabled, applies deep power optimizations (zero-polling blocking UDP socket, automatic `MulticastLock` release on screen-off / cellular, offline reconnect suspension, 50s keepalive), configurable always-on / 15 / 30 min auto-sleep, battery-whitelist shortcut, and native **Quick Settings Tile (`AirClip 剪贴板`)**.
- **Ultra-Lightweight Footprint & FlClash-Inspired UI**
  - **Go Server**: ~6 MB static binary, ~6 MB RSS RAM.
  - **Windows Client**: Pure Go (`CGO_ENABLED=0`) single-file tray binary (~10 MB, no Electron/WebView).
  - **Android Client**: **Flutter Material 3 UI** inspired by FlClash (rounded tonal surfaces, Light/Dark/System themes, 6 accent seeds, **Hide from Recents** toggle) paired with a **pure native Kotlin share & streaming engine** that handles share intents in `<30ms` without waking the Flutter engine (0% idle battery drain).

### Quick Start

- **Zero-Server Pure LAN (2 steps, no VPS needed)**:
  1. Download `AirClip-windows-amd64.exe` and `AirClip-android-arm64-v8a.apk` from [GitHub Releases](https://github.com/Serendipity-Xan/AirClip/releases).
  2. Launch `AirClip-windows-amd64.exe` (auto-generates a 32-char LAN secret on first run), right-click tray → **Show Pairing QR Code**, and scan with the Android app to connect directly over Wi-Fi (with TLS cert pinning & UDP `18444` auto-discovery).
- **LAN + WAN P2P / Self-Hosted Relay**:
  1. Run `airclip-server-linux-amd64` behind Nginx or Caddy with HTTPS and unbuffered streaming (see [deploy/](deploy/)).
  2. Configure your server URL & shared token in the Windows tray settings, then scan the Pairing QR Code from Android.

### Protocol & Documentation

- [docs/PROTOCOL.md](docs/PROTOCOL.md) — Core multi-peer signaling, LAN TLS pinning, offline spool, and clipboard spec
- [docs/P2P_PROTOCOL.md](docs/P2P_PROTOCOL.md) — v1.2 STUN + UDP hole-punching wire format (`ACP1`), AES-256-GCM SACK tunnel, and multipart relay spec

### License

[MIT](LICENSE)
