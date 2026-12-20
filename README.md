<div align="center">

# AirClip

**轻量、高速、低功耗的跨端文件与剪贴板直传工具（Android、Windows、macOS 与自建中转）**

**Lightweight, ultra-fast, low-power cross-device file & clipboard delivery (Android, Windows, macOS and self-hosted relay)**

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Flutter](https://img.shields.io/badge/Flutter-Material%203-02569B?logo=flutter&logoColor=white)](https://flutter.dev/)
[![Release](https://img.shields.io/github/v/release/Serendipity-Xan/AirClip?color=10B981)](https://github.com/Serendipity-Xan/AirClip/releases)

[中文文档](#-中文文档) · [English](#-english) · [下载安装包 / Releases](https://github.com/Serendipity-Xan/AirClip/releases) · [协议规范](docs/PROTOCOL.md)

</div>

---

## 🇨🇳 中文文档

**代理与 VPN**　从 1.5.0-preview.1+9 起，Windows 和 Android 客户端默认直连，不使用环境变量或系统 HTTP 代理。仅允许代理上网的网络可能无法连接中转服务。VPN 和 TUN 仍可接管系统流量。若要让 AirClip 单独直连，可在代理软件的规则模式下为 Windows 添加前置规则 `PROCESS-NAME,AirClip.exe,DIRECT`，或在 Android VPN 的分应用设置中排除 AirClip。重新启动客户端后，在代理软件中核对实际出口。

### 下载与平台支持

从 [v1.8.0 下载页](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.8.0) 选择 Windows、Android 或 Linux 文件，下载后对照 `SHA256SUMS.txt` 校验。自建用户建议同步更新客户端和服务端。详见 [v1.8.0 发布说明](docs/releases/v1.8.0.md)。

| 平台 | 下载文件 | 使用范围 |
|---|---|---|
| Windows x64 | `AirClip.exe` | 局域网、P2P 和自建中转 |
| Android ARM64 | `AirClip-arm64-v8a.apk` | 支持 64 位 ARM 应用的安卓系统 |
| Android ARM32 或 x86_64 | [v1.7.0 历史下载](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.7.0) | 这两种架构的最后一版 |
| macOS 13+，Apple Silicon | [v1.6.0 历史下载](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.6.0) | 仅局域网，支持文件、剪贴板、拖放与独立快捷键 |
| Linux 服务端 | `airclip-server-linux-amd64` 或 `airclip-server-linux-arm64` | 按 CPU 架构选择 |

**跨网使用提醒**　目前 P2P 直连成功率偏低，尤其在手机使用移动数据时。同网建议优先使用局域网。P2P 需要服务器参与信令交换，只开启 P2P 不会授权公网中转。跨网需要可靠送达时可按需开启中转。未收到回执时请先核对接收端，避免重复发送。

**从源码构建 Mac 的升级提示**　从 v1.6.0 升级到此分支后，原 Mac 文件拉取开关停止生效，包括曾经关闭的配置。未隐藏且通道策略允许的同组设备可在局域网按需拉取文本、截图和已复制的普通文件（含多选）。目录、链接、受保护内容及 AirClip 私有文件不会作为复制文件回传。关闭自动写入只影响本机收件。请只与可信设备共享设备组密钥。

**Mac 安装和配对**　打开 DMG，把 AirClip 拖至“应用程序”。此版本采用 Ad-hoc 签名，未经 Apple 公证。请核对来源与校验值，按 macOS 的安全提示操作。让手机和 Mac 连入同一局域网。手机已与 Windows 配对时，在 Mac 的“设备”页导入原配对链接，手机无需重新扫码。配对链接含密钥，请勿公开分享。

下文的公网直连、中转和离线暂存功能适用于 Windows 与 Android。Windows 和 Android 已移除 USB 专用通道。

### 项目简介

**AirClip** 专为解决「手机截图、批量照片、大视频和剪贴板传电脑繁琐」而生：在手机相册或截屏界面点 **系统分享 → AirClip**，应用根据设备设置和授权，在 **局域网直连、公网 P2P、自建公网中转** 中选择可用通道投递到电脑，直接写入 Windows 剪贴板（`Ctrl+V` 即粘贴，原生兼容 DeskBox 等剪贴板历史工具）；同时支持电脑向手机反向发送文件与双向剪贴板同步。

### 核心特点

- **极速三层智能路由（自动选路，无需手动切换）**
  | 优先级 | 路由方式 | 典型场景 | 技术亮点 |
  | :---: | :--- | :--- | :--- |
  | **Tier 1** | **局域网 HTTPS 直连** | 同一 Wi-Fi / 局域网 | `300ms` 并发探测、自签 ECDSA TLS 证书指纹固定（防公共 Wi-Fi 窃听）、UDP `18444` 离线局域网发现，跑满 50–100 MB/s |
  | **Tier 2** | **公网 P2P UDP 直连** | 手机 4G/5G ↔ 电脑宽带 | 服务端协助交换连接信息。打洞成功后，两端直接传输加密数据，实际可用性取决于网络环境 |
  | **Tier 3** | **自建 VPS 自适应多路中转** | 双对称 NAT / 目标离线兜底 | 服务端 **4 MiB 环形内存缓冲（`RingPipe`）** 零落盘流式直通；支持 **1–12 线程可选（默认 6）** 与 `>2 MiB` 体积阶梯并发（小中文件直走复用单流，免额外 RTT）；目标离线时自动暂存（单文件上限可自定义，下限 50 MB 无上限） |

- **智能剪贴板与按平台自适应落盘**
  - **Windows 接收端**：单张图片自动写入位图 `CF_DIB`（可直接 `Ctrl+V` 贴进微信/飞书/文档，同时本地保留原图）；批量多图 / 视频 / 任意文件流式落盘后合并写入文件列表 `CF_HDROP`（支持 **批次原子写入** 与 **逐个到达写入** 一键切换）；纯文本写入 `CF_UNICODETEXT`。内置 `OpenClipboard` 短重试与 7 天缓存保留，完美兼容 **DeskBox** 等第三方剪贴板管理器。
  - **Android 接收端**：图片/视频零拷贝流式写入系统相册（`MediaStore` `Pictures/AirClip`、`Movies/AirClip`），普通文件保存至 `Download/AirClip`，纯文本自动写入剪贴板并弹通知。
- **手动剪贴板与桌面快捷方式**
  - 打开 Android 应用即可前台接收。需要在切换应用后继续接收时，可开启「后台保持在线」。实际在线状态受系统权限和省电策略影响。
  - **双向手动按需同步**：手机端提供「**← 取电脑剪贴板**」（支持实时拉取电脑最新文本或截图 PNG，同 Wi-Fi 局域网直读，跨网经 VPS 纯内存直转不落盘，电脑截图自动存入相册）与「**发手机剪贴板 →**」，支持长按应用图标菜单与一键固定到手机桌面快捷方式；
  - **Windows 端拖拽悬浮投递区 & 自定义键鼠热键**：默认 **`Ctrl + Shift + 鼠标左键`** 按住文件拖动自动弹出置顶浮窗「**发送至 AirClip**」，多设备时并排显示各设备卡片、拖到哪台发到哪台；支持在本地设置页自定义 `Ctrl/Shift/Alt` + 鼠标左/中/右键或键盘按键，并支持右键 **「发送到 → AirClip」** 与 15 秒自动等待手机打开首页开传。
- **多端平等节点模型**：协议不写死角色，2 台设备时零弹窗静默直发，≥3 台设备时支持设为默认目标或每次分享弹出轻量设备选择器。
- **极轻量 & 高颜值**：
  - **Go 服务端**：单二进制 ~6 MB，常驻内存仅 **~6 MB**；
  - **Windows 托盘端**：纯 Go 零 CGO 单文件 `AirClip.exe`（~10 MB，桌面界面使用 WebView2，无黑框常驻、支持开机自启与扫码配对页）；
  - **Android 端**：**Flutter Material 3（FlClash 风格大圆角卡片 + 亮/暗/跟随系统 + 6 款强调色 + 隐藏后台任务 `excludeFromRecents`）** + **纯原生 Kotlin 分享与流式传输引擎**（从系统分享入口发送时无需唤醒 Flutter 引擎）。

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
1. 前往 [Releases](https://github.com/Serendipity-Xan/AirClip/releases) 下载 `AirClip.exe` 和 `AirClip-arm64-v8a.apk`。
2. 电脑双击运行 `AirClip.exe`（首次启动会自动生成 32 位局域网安全密钥），右键系统托盘 → **显示配对二维码**；手机打开 AirClip 点 **扫码配对电脑** 扫一下即可同一 Wi-Fi 满速互传！（支持 UDP `18444` 自动发现，换 IP 也能自动重连；电脑传文件时打开手机首页无需点其他按钮即自动开传）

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
$env:GOOS='windows'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go test -v ./...
go build -trimpath -ldflags="-H windowsgui -s -w" -o dist/AirClip.exe ./cmd/airclip

# 3. Android 端（Flutter Material 3 + 原生 Kotlin）
cd ../android
flutter analyze
flutter test
# 正式分发前请配置签名并核对证书，缺少配置时本地构建会回退到调试签名。
flutter build apk --release --target-platform android-arm64
```

---

## 🇺🇸 English

**Proxies and VPNs**　Starting with 1.5.0-preview.1+9, Windows and Android clients ignore HTTP proxy settings and proxy environment variables. Proxy-only networks may block relay access. VPN and TUN routing still applies. For a direct route, use a high-priority `PROCESS-NAME,AirClip.exe,DIRECT` rule in compatible Windows proxies or exclude AirClip in your Android VPN. Restart AirClip and verify the route in your proxy client.

### Downloads and network limits

Get Windows x64, Android ARM64 and Linux server binaries (amd64 or arm64) from [v1.8.0](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.8.0). Android ARM32 and x86_64 users can still download [v1.7.0](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.7.0). Upgrade clients and the self-hosted server together.

P2P connections often fail, especially on mobile data. Prefer LAN on the same network. P2P requires a signaling server. Allow relay transfers separately if needed. Check the receiving device before retrying a transfer with a missing receipt.

### macOS support

Download `AirClip-macOS-arm64-v1.6.0.dmg` from [v1.6.0](https://github.com/Serendipity-Xan/AirClip/releases/tag/v1.6.0) for Apple Silicon running macOS 13 or later. Verify the checksum and drag AirClip into Applications. The app is ad hoc signed and has no Apple notarization. This version supports LAN transfers only. If your phone is already paired with Windows, import the original private pairing link on the Mac. The WAN routes below apply to Windows and Android.

### Overview

**AirClip** is a lightweight, high-speed, low-power cross-device file and clipboard delivery suite designed around zero-friction daily workflows: tap **Share → AirClip** on any Android screenshot, batch gallery selection, large video, or text snippet, and it lands straight in your Windows clipboard (`Ctrl+V` ready, fully compatible with clipboard managers like DeskBox). It also supports full bidirectional PC → Phone file delivery and echo-safe clipboard synchronization.

### Key Features

- **3-Tier Automatic Smart Routing**
  - **Tier 1 — LAN Direct HTTPS (50–100 MB/s)**: `300ms` concurrent LAN probe with pinned self-signed ECDSA TLS SHA-256 fingerprints (safe on shared Wi-Fi) + authenticated UDP `18444` offline-LAN discovery.
  - **Tier 2 — Direct P2P UDP Hole Punching (WAN)** uses server-assisted signaling. When a direct connection succeeds, the peers exchange encrypted data over UDP.
  - **Tier 3 — Adaptive Multi-Stream Self-Hosted Relay**: Backed by an in-memory **4 MiB `RingPipe`** (zero VPS disk usage when online), configurable **1–12 parallel TCP threads (default 6)** with smart volume tiering (`≤ 2 MiB` stays on single keep-alive stream; `> 2 MiB` scales by size), and customizable offline buffer size (minimum 50 MiB, no upper cap).
- **Smart Platform-Adaptive Delivery**
  - **Windows**: Single images write as `CF_DIB` bitmaps (while preserving originals in local cache) for instant `Ctrl+V` into chats/docs; multi-photo batches, videos, and arbitrary files stream to disk and write as `CF_HDROP` (toggleable between **atomic batch write** and **per-file immediate write**). Includes `OpenClipboard` retry logic and rolling cache retention for seamless **DeskBox** clipboard history compatibility.
  - **Android**: Zero-copy streaming directly into `MediaStore` (`Pictures/AirClip`, `Movies/AirClip`) for instant Gallery visibility, `Download/AirClip` for documents, and `ClipboardManager` for text.
- **Manual Clipboard (Text + PC Screenshots) & Windows Drag Drop-Zone**
  - **Android**: Open the app to receive transfers in the foreground. Optional background receiving depends on Android permissions and battery settings. Dedicated **Pull PC Clipboard** (fetches live Windows text or PNG screenshots via LAN or zero-disk VPS handoff) and **Push Phone Clipboard** buttons, plus launcher App Shortcuts & 1-tap pinned Home Screen shortcuts.
  - **Windows**: Customizable keyboard/mouse global hotkey (default **`Ctrl + Shift + Left Mouse Button`**) that pops up a floating topmost **"Send to AirClip"** multi-device drop-zone overlay while dragging files—drop onto any device card to send immediately. Automatically waits up to 15s for the Android app to open in pure-LAN mode or prompts when using VPS offline buffering.
- **Ultra-Lightweight Footprint & FlClash-Inspired UI**
  - **Go Server**: ~6 MB static binary, ~6 MB RSS RAM.
  - **Windows Client**: Pure Go (`CGO_ENABLED=0`) single-file tray binary (~10 MB, WebView2 desktop UI).
  - **Android Client**: **Flutter Material 3 UI** inspired by FlClash (rounded tonal surfaces, Light/Dark/System themes, 6 accent seeds, **Hide from Recents** toggle) paired with a **pure native Kotlin share & streaming engine** that handles share intents in `<30ms` without waking the Flutter engine.

### Quick Start

- **Zero-Server Pure LAN (2 steps, no VPS needed)**:
  1. Download `AirClip.exe` and `AirClip-arm64-v8a.apk` from [GitHub Releases](https://github.com/Serendipity-Xan/AirClip/releases).
  2. Launch `AirClip.exe` (auto-generates a 32-char LAN secret on first run), right-click tray → **Show Pairing QR Code**, and scan with the Android app to connect directly over Wi-Fi (with TLS cert pinning & UDP `18444` auto-discovery).
- **LAN + WAN P2P / Self-Hosted Relay**:
  1. Run `airclip-server-linux-amd64` behind Nginx or Caddy with HTTPS and unbuffered streaming (see [deploy/](deploy/)).
  2. Configure your server URL & shared token in the Windows tray settings, then scan the Pairing QR Code from Android.

### Protocol & Documentation

- [docs/PROTOCOL.md](docs/PROTOCOL.md) — Core multi-peer signaling, LAN TLS pinning, offline spool, and clipboard spec
- [docs/P2P_PROTOCOL.md](docs/P2P_PROTOCOL.md) — v1.2 STUN + UDP hole-punching wire format (`ACP1`), AES-256-GCM SACK tunnel, and multipart relay spec

### License

[MIT](LICENSE)
