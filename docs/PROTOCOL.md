# AirClip 通信协议与多端架构规范 (v1)

本文档是 `server/`、`pc-windows/`、`android/` 三端并行开发的**唯一权威契约**。所有端点、Header、JSON 字段、鉴权方式与剪贴板行为必须严格遵守本规范。

---

## 1. 架构总览

- **平等节点模型（Peer-based）**：服务端不区分发送端与接收端，所有接入设备均为平等的 `Device` 节点。
- **路由优先级（局域网优先，公网兜底）**：
  1. 发送端对目标设备的 `lan_addrs` 并发发起 `300ms` 超时的 HTTPS `GET /api/v1/lan/ping`（TLS 证书指纹固定到 `lan_cert_fp`，带 `Authorization: Bearer <token>`）。
  2. 若任一局域网地址探测通过，直接流式上传到 `POST https://<lan_ip>:<port>/api/v1/lan/push`。
  3. 若局域网均不可达，按设备策略选择通道。2D 的 macOS、Windows 和 Android 客户端优先尝试局域网及允许的 P2P，等待原设备直连最多 15 秒。只有用户主动选择“改用公网暂存”，才为当前批次申请暂存许可。在线状态、通道设置及等待超时均不能代替该选择。
  4. 若公网服务端也不可达（纯断外网局域网），可通过 UDP `18444` 端口 HMAC 广播发现局域网内同集群设备。
- **VPS 混合中转（零盘流式直通 + 小文件离线暂存）**：
  - 目标设备在线：服务端用 `io.Pipe` 边收边转发（64KB buffer），**不写 VPS 磁盘**。
  - 目标设备离线或在线通知失败时，只有持有有效许可的请求可写入 VPS 暂存区。限额及保留时间取自当前服务端设置，见 4.5 和 8.1。

---

## 2. 鉴权与 Base URL

- 集群共享密钥：`token`（至少 32 位 URL 安全随机字符串）。
- 所有受保护的 HTTP / WebSocket 请求必须携带：`Authorization: Bearer <token>`（WebSocket 也允许 `?token=<token>` 兜底）。
- `server_url` 统一不带末尾斜杠，例如 `https://clip.example.com/airclip` 或 `http://127.0.0.1:18080`。所有服务端路由均挂在 `<server_url>/api/v1/...` 下（服务端支持通过环境变量 `AIRCLIP_BASE_PATH` 或 Nginx 去掉前缀后统一监听 `/api/v1/...`）。

---

## 3. 核心数据结构

### 3.1 `DeviceInfo`
```json
{
  "device_id": "win-a1b2c3d4",
  "name": "My-PC",
  "platform": "windows",
  "online": true,
  "lan_addrs": ["192.168.1.105:18443"],
  "lan_cert_fp": "64位小写hex的SHA256证书指纹",
  "last_seen": 1734188000
}
```
- `platform`: `"windows"` | `"android"` | `"macos"` | `"linux"` | `"ios"`

### 3.2 `TransferMeta`
```json
{
  "transfer_id": "tr_01abc...",
  "batch_id": "b_01xyz...",
  "batch_index": 0,
  "batch_total": 3,
  "from_device_id": "and-11223344",
  "from_device_name": "Xiaomi 14",
  "to_device_id": "win-a1b2c3d4",
  "kind": "image",
  "filename": "Screenshot_20261214.png",
  "mime_type": "image/png",
  "size": 1234567,
  "mode": "stream",
  "sync_source": "share",
  "created_at": 1734188000
}
```
- `kind`: `"image"` | `"video"` | `"file"` | `"text"`
- `mode`: `"lan"` | `"stream"` | `"offline"`
- `sync_source`（可选，默认 `"share"`）: `"share"` | `"clipboard"`
- `batch_index`: 从 `0` 开始，范围 `[0, batch_total - 1]`。

---

## 4. 服务端 REST & WebSocket API

### 4.1 健康检查（免鉴权）
- `GET /api/v1/health`
- Response `200`: `{"ok": true, "version": "1.0.0"}`

### 4.2 设备注册/刷新（供低功耗无常驻 WS 的设备调用，如 Android）
- `POST /api/v1/devices/register` (需鉴权)
- Request:
  ```json
  {
    "device_id": "and-11223344",
    "name": "Xiaomi 14",
    "platform": "android",
    "lan_addrs": [],
    "lan_cert_fp": ""
  }
  ```
- Response `200`:
  ```json
  {
    "ok": true,
    "devices": [DeviceInfo, ...]
  }
  ```

### 4.3 查询设备列表
- `GET /api/v1/devices` (需鉴权)
- Response `200`: `{"ok": true, "devices": [DeviceInfo, ...]}`

### 4.4 长连接信令（供常驻接收端调用，如 Windows）
- `GET /api/v1/ws` (需鉴权，支持 Header `Authorization: Bearer <token>` 或 Query `?token=<token>`)
- 连接建立后客户端**首帧**发送：
  ```json
  {
    "type": "hello",
    "device_id": "win-a1b2c3d4",
    "name": "My-PC",
    "platform": "windows",
    "lan_addrs": ["192.168.1.105:18443"],
    "lan_cert_fp": "..."
  }
  ```
- 服务端回复：
  ```json
  {
    "type": "welcome",
    "devices": [DeviceInfo, ...],
    "pending_items": [TransferMeta, ...]
  }
  ```
- 后续客户端可随时更新局域网地址：
  ```json
  {
    "type": "update_lan",
    "lan_addrs": ["192.168.1.105:18443"],
    "lan_cert_fp": "..."
  }
  ```
- 服务端推送事件：
  - 设备列表变化：`{"type": "devices_updated", "devices": [DeviceInfo, ...]}`
  - 新的传输到达：`{"type": "incoming_transfer", "transfer": TransferMeta}`
- 心跳：服务端每 25s 发 WS Ping，60s 无响应断开并标记设备离线。

### 4.5 公网中转上传与逐项暂存许可

#### 主动发送的逐批授权（2C–2D）

用户确认的是当时显示的目标和整批选择。追加项目、切换设备组或更换服务器后，客户端须使旧选择失效。未获同意、拒绝、取消、超时都不能触发暂存上传。按下列顺序处理每个项目。

1. 向同一服务器发出经 Bearer 鉴权的 `POST /api/v1/relay/authorize`，请求体为空。携带 `X-AirClip-Storage: allow` 及下文列出的设备、批次、序号、总数、类型和大小等头。目标须已注册。
2. 仅接受 `200 OK`，响应对象含 `ok` 为 `true` 和 `permit` 为 64 位小写十六进制串。票据保存在服务进程内，60 秒内可使用一次，最多同时保留 4096 张。容量耗尽返回 `429 STORAGE_PERMIT_LIMIT`。不得记录票据或通过 WS、待收列表转发。
3. 将 `X-AirClip-Permit` 放在本项的 `POST /api/v1/relay/push` 或 `POST /api/v1/relay/multipart/init` 中。服务端校验组、发送方、接收方、批次、序号、总数、大小和类型，并原子消费票据。分片后续请求使用已获准的会话。客户端在发正文前复核设备组、目标、连接和策略，不能自动降级到没有授权保障的旧接口。
4. 新服允许未带票据的旧端进行在线流式传输。无票据的请求若需落盘（含分片临时文件），或提供的票据无效，返回 `409 STORAGE_CONSENT_REQUIRED`。旧客户端可能已发出正文，只有升级客户端才能保证发送前拦截。旧服不支持授权预检时，升级后的三端均停止本次服务器上传。组密钥只认证设备组，真实用户选择由客户端保证。
5. `202 offline` 只证明服务器暂存，`200 stream` 只证明 V1 流转发完成。均不能单独证明接收应用已完成收件。提交后回执不明时不得自动重投。

#### 仅在线传输许可（2C–2D）

手机主动拉取普通文件时，用 `X-AirClip-Storage: online` 申请只允许在线转发的票据。除 `ok:true` 和 `permit` 外，响应必须明确给出 `online_only:true`。只有原设备在线且服务端支持该约束才能发正文。服务端在预检和实际转发时检查连接，票据属性由服务器保存，客户端不能在后续请求中改成 `allow`。掉线、信令通知失败、V2 回到 V1 均不能转入离线暂存。

#### V1 单流传输
- `POST /api/v1/relay/push` (需鉴权)
- Headers:
  - `Authorization: Bearer <token>`
  - `X-AirClip-From-Id`: 发送方 `device_id`
  - `X-AirClip-From-Name`: URL 编码（UTF-8 QueryEscape/PathEscape）的发送方名称
  - `X-AirClip-To-Id`: 目标 `device_id`
  - `X-AirClip-Batch-Id`: 批次 ID（同一次分享的多个文件共用）
  - `X-AirClip-Batch-Index`: 0-based 序号
  - `X-AirClip-Batch-Total`: 总文件数（>=1）
  - `X-AirClip-Kind`: `image` | `video` | `file` | `text`
  - `X-AirClip-Filename`: URL 编码的文件名（`kind=text` 时可传 `clipboard.txt`）
  - `X-AirClip-Mime`: MIME 类型（如 `image/png`, `video/mp4`, `text/plain`）
  - `X-AirClip-Size`: 字节数（未知时传 `-1`）
  - `X-AirClip-Sync-Source`（可选，v1.1）：`share`（默认，手动分享/发送） | `clipboard`（剪贴板同步，用于 UI 徽章区分与回声防循环）
- Body: 原始文件字节流（`kind=text` 时为 UTF-8 文本原文）。
- Responses:
  - 目标在线流式完成：`200 OK`
    ```json
    {"ok": true, "transfer_id": "tr_...", "mode": "stream", "bytes": 123456}
    ```
  - 目标离线，持有效许可且在限额内，暂存成功返回 `202 Accepted`
    ```json
    {"ok": true, "transfer_id": "tr_...", "mode": "offline", "bytes": 123456}
    ```
  - 目标离线且超过当前单文件限额时返回 `409 Conflict`，以下示例使用 50 MiB
    ```json
    {"ok": false, "code": "TARGET_OFFLINE_TOO_LARGE", "error": "目标设备离线，超过 50MB 的文件不暂存服务器"}
    ```
  - 目标设备不存在：`404 Not Found` (`{"ok": false, "code": "TARGET_NOT_FOUND", "error": "..."}`)
  - 离线缓存池满：`507 Insufficient Storage` (`{"ok": false, "code": "OFFLINE_QUOTA_FULL", "error": "..."}`)
  - 目标在线但 20s 内未拉取：`504 Gateway Timeout` (`{"ok": false, "code": "RECEIVER_TIMEOUT", "error": "..."}`)

### 4.6 公网中转拉取、离线待收查询 & 确认删除
- `GET /api/v1/relay/pending?device_id=<device_id>` (需鉴权，v1.1)
  - 供低功耗无常驻 WS 的设备（如 Android）在前台打开、下拉刷新或点击快捷磁贴时按需查询发给自己的离线暂存条目（含电脑离线同步过来的剪贴板文本/截图/小文件）。
  - Response `200`:
    ```json
    {"ok": true, "items": [TransferMeta, ...]}
    ```
- `GET /api/v1/relay/pull/{transfer_id}` (需鉴权)
  - 响应 Header 携带 `X-AirClip-*`（含可选 `X-AirClip-Sync-Source`）元数据与 `Content-Type`，Body 为原始字节流。
  - 若是 `stream` 模式，直接从 `io.Pipe` 流式输出；读完即结束并自动释放。
  - 若是 `offline` 模式，从暂存文件流式输出。
- `DELETE /api/v1/relay/ack/{transfer_id}` (需鉴权)
  - 未协商应用回执的旧接收端完整处理 `offline` 文件后调用，服务端删除暂存文件。若此时已有协商 `commit-v1` 的领取正在下载或等待提交，迟到的旧确认返回 `409 TRANSFER_IN_PROGRESS`，保留当前领取。
  - Response `200`: `{"ok": true}`

---

#### 2C 本地扩展 · 应用交付回执与同进程续传

- `GET /api/v1/relay/outgoing?device_id=<发送方>` 返回 `items`，每项在 `TransferMeta` 基础上附带 `expires_at`（Unix 秒）和 `in_flight`。`DELETE /api/v1/relay/outgoing/{transfer_id}?device_id=<发送方>` 按单项撤回。无法匹配或过期返回 404，领取中或正在等待提交返回 `409 TRANSFER_IN_PROGRESS`，撤回成功返回 `200` 和 `ok:true`。清理本地记录不发送撤回请求。
- Mac 在 `welcome` 后处理邀请，待收列表仅用于展示。选择领取时 V1 GET 携带 `X-AirClip-Receipt: commit-v1`。仅在服务端回显同一值且收件应用已提交后，向 `POST /api/v1/relay/commit/{transfer_id}` 发送空请求体，带组认证，交换两端设备 ID，保留原批次号、序号、总数及实际大小。协商成功的离线 GET 还会返回 `X-AirClip-Receipt-Id`，提交时必须原样带回。服务端为每次领取生成新的随机值，过期领取的旧提交不能作用于后续领取。旧服未回显 `commit-v1` 时仅离线项沿用 DELETE，不能据此向发端证明交付。
- 协商成功的在线 V1 单流与分片均等待应用提交，`delivered:true` 才确认，超时返回 `504 DELIVERY_UNCONFIRMED`。离线项提交后清理并向原发送方发 WS `relay_committed`，`transfer` 为原元数据。若发送方不在线，不能从列表消失推断成功。组密钥无法证明设备的独立身份。
- 离线剪贴板仍只保留同一目标最新的待收文本。旧文本已开始领取时，新文本不打断当前下载和提交。旧领取超时或放弃后，被替换的文本不再排回待收列表。
- 已授权且目标在线的非空二进制、可按范围读取的项目可携票据请求 `POST /api/v2/relay/init`。建立会话即消费许可，明确不支持时保留给 V1。响应不明不得重新建会或另投。断流只在原进程原传输号下恢复，按分片和最终确认记录结果。重新启动后不恢复该会话。
- Mac 为每次 V2 领取在内存生成随机 128 位标识，分片 GET 和 ACK 均带 `X-AirClip-Pull-Id`（32 位十六进制）。新服务器从首个有效分片 GET 绑定该标识，拒绝其他领取实例继续下载或确认（`409`），重连时不再重发已绑定的邀请。即使只传一片、最终确认丢失，原领取仍可重试，新进程无法接手。旧接收端首次 GET 不带标识时沿用旧协议。旧服务器不能提供该保护，代理需透传此头。

## 5. 局域网直连协议（Windows 端内置 HTTPS + UDP 发现）

### 5.1 HTTPS 直连端口（默认 `18443`，可自动回退空闲端口）
- Windows 端首次启动生成持久化自签 ECDSA P-256 证书，计算 DER 字节的 SHA-256（64 位小写 hex）作为 `lan_cert_fp`。
- `GET /api/v1/lan/ping` (需鉴权 `Authorization: Bearer <token>`)
  - Response `200`:
    ```json
    {"ok": true, "device_id": "win-...", "name": "My-PC", "platform": "windows"}
    ```
- `POST /api/v1/lan/push` (需鉴权 `Authorization: Bearer <token>`)
  - 元数据头和正文格式沿用 4.5 的单流传输。局域网直传不申请或携带暂存许可。
  - Response `200`:
    ```json
    {"ok": true, "mode": "lan", "bytes": 123456}
    ```

### 5.2 UDP 局域网发现（端口 `18444`，用于断外网兜底）
- 发现请求（UDP 广播到 `255.255.255.255:18444`）：
  `AIRCLIP_DISCOVER_V1:<nonce_hex>:<hmac_sha256_hex(token, "discover:" + nonce_hex)>`
- 响应（单播回发送方 JSON）：
  ```json
  {
    "device_id": "win-...",
    "name": "My-PC",
    "platform": "windows",
    "lan_port": 18443,
    "lan_cert_fp": "...",
    "nonce": "<nonce_hex>",
    "sig": "<hmac_sha256_hex(token, 'reply:' + nonce_hex + ':' + device_id + ':' + lan_cert_fp)>"
  }
  ```

---

## 6. 配对二维码 URI 规范

```text
airclip://pair?url=<url_encoded_server_url>&token=<token>&target_id=<device_id>&target_name=<url_encoded_name>&lan=<url_encoded_ip:port>&fp=<lan_cert_fp>
```
- `target_id`、`target_name`、`lan`、`fp` 为可选增强字段，扫描后移动端可立即缓存该电脑的局域网直连信息。

---

## 7. Windows 剪贴板写入与 DeskBox 兼容规范

1. **单张图片（`batch_total == 1 && kind == "image"`）**：
   - 先保存原图到 `%LOCALAPPDATA%\AirClip\cache\<batch_id>\<filename>`。
   - 若单图模式为「位图优先（默认）」：解码 PNG/JPEG/WebP/BMP 为 32-bit `CF_DIB` 写入剪贴板（若解码失败则自动降级写 `CF_HDROP`）。
   - 若单图模式为「按文件粘贴」：写 `CF_HDROP`。
2. **多图 / 视频 / 普通文件（`batch_total > 1` 或 `kind == "video" | "file"`）**：
   - 保存到 `%LOCALAPPDATA%\AirClip\cache\<batch_id>\<filename>`。
   - **批次原子模式（默认）**：等 `batch_id` 下所有 `batch_total` 个文件收齐（或 15s 无新分片超时兜底）后，按 `batch_index` 排序，一次性写入 `CF_HDROP`（UTF-16 `DROPFILES`）。
   - **逐个到达模式（可切换）**：每到达一个文件立即写入 `CF_HDROP`（单文件）。
3. **纯文本（`kind == "text"`）**：
   - 直接写入 `CF_UNICODETEXT`（UTF-16LE）。
4. **DeskBox 防抢锁与缓存保留**：
   - `OpenClipboard` 失败时重试最多 10 次（间隔 30ms）。
   - 缓存目录保留最近 7 天且总容量不超过 2 GiB（启动时及每次写入后异步清理过期批次），防止从 DeskBox 历史回填旧文件时路径失效。

---

## 8. v1.3 新增接口：动态 VPS 缓冲配置与按需剪贴板拉取

### 8.1 动态 VPS 离线缓冲配置
- `GET /api/v1/server/config`（需 Bearer 鉴权）：返回当前服务端单文件/总池离线缓冲限制（`max_offline_mb`、`min_offline_mb`、`max_offline_file_bytes`、`max_offline_total_bytes`）。
- `PUT /api/v1/server/config`（需 Bearer 鉴权）：请求体 `{"max_offline_mb": 200}`，下限强制 `>= 50` MB，无上限；服务端立即热更新并持久化到 `data/server_config.json`，总缓存池同步自适应扩容。

### 8.2 按需实时剪贴板拉取（零后台、零落盘）
- **局域网直连**：`GET https://<peer-lan>/api/v1/lan/clipboard`（需 Bearer 鉴权 + 证书指纹校验），对端实时读取当前剪贴板（UTF-8 文本或 PNG 截图），通过响应头 `X-AirClip-Kind` / `X-AirClip-Mime` / `X-AirClip-Filename` / `X-AirClip-Message` + 原始响应体直接返回。
- **跨公网内存直转**：
  1. 发起方调用 `POST /api/v1/clipboard/pull`（JSON `{"from_device_id":"...","to_device_id":"..."}`）。
  2. 服务端向在线目标设备下发 WS 帧 `{"type":"clipboard_pull_request","request_id":"cp_...","from_device_id":"..."}`。
  3. 目标设备读取当前剪贴板后回调 `POST /api/v1/clipboard/pull/{request_id}`（相同 `X-AirClip-*` 响应头 + 原始体，≤25 MiB），服务端纯内存转交给等待中的发起方响应。

#### 2C 本地扩展 · 确认请求仍在等待

Mac 和 Windows 仅处理当前会话中已登记、未隐藏、允许公网通道的 Android 请求方。读取前及发送正文或排入反向任务前，使用组认证请求 `HEAD /api/v1/clipboard/pull/{request_id}`，头 `X-AirClip-From-Id` 与 `X-AirClip-To-Id` 保持手机发起请求时的方向。仅当这次请求仍在等待且双方 ID 相符时返回 `204`。查不到、连接失效或旧服务器不支持时不发送内容。普通 WS 通知不触发上传。服务端在请求取消或截止时立即停止接纳 HEAD 核验和迟到的响应。桌面端在实时回传文本或 PNG 时分段复核通道和隐藏状态，失效后停止读取剩余正文，已经发出的字节无法撤回。

允许在线中转时，文本、PNG 直接走实时响应，`ok:true` 仅证明服务器已接纳响应。仅直连时，正文通过 P2P 反向传输。普通文件要求请求设备有实时连接，可通过 P2P 或仅在线中转返回。`queued` 只表示已接受任务，实时 HTTP 响应体为空。不能更换目标、打包目录、自动申请离线暂存或额外要求 Mac 共享开关。平台及设备 ID 是组内声明，现有 Bearer 不提供独立设备签名。

#### 2D · 桌面主动拉取 Android

1. 用户在 Mac 或 Windows 上明确选择手机。以完整设备 ID 绑定本次请求，隐藏、切组、切服、取消或撤销相应通道后不得写入。手动拉取独立于自动写入设置。等待期间本机剪贴板有更新时保留新内容。
2. 优先按固定证书指纹及 Bearer 探测 LAN，再向单一地址发送一次 `GET /api/v1/lan/clipboard`。`X-AirClip-From-Id` 是桌面，`X-AirClip-To-Id` 是手机。手机对照当前可见设备，用已知的桌面地址和证书指纹向同一来源 IP 反查 `ping` 的 ID 和平台。校验失败不读取。已经发起读取后不自动换路重投。
3. LAN 探测未成功且允许在线中转时，桌面向 `POST /api/v1/clipboard/pull` 发送与 JSON 一致的两个 ID 头。新服务在 WS 事件中补发 `to_device_id`。手机通过 HEAD 按原方向确认请求仍然有效，读取后再次核验，再将正文回调到该请求。回调头的方向反转，`From` 为手机、`To` 为原桌面。新服务对带身份头发起的请求要求双方 ID 反向匹配，拒绝错配、过期或重复回调。兼容旧手机未带双 ID 头的发起方式。仅 P2P 时，桌面主动拉取不经服务器转发正文，当前需启用 LAN 或在线中转。
4. Android 仅在解锁、屏幕点亮且 AirClip 前台窗口有焦点时响应。只接受单段文本或单张可读图片，拒绝敏感标记、配对内容、文件或混合条目。响应为 UTF-8 文本或 PNG，上限 25 MiB，手机图片展开上限 16,777,216 像素。`empty` 和 `error` 无正文。桌面校验类型、来源、长度和实际内容后直接交给系统剪贴板，页面只接收状态。实时拉取不扫描或领取离线收件。
5. 反方向由手机显式拉取桌面文本时，重复内容也执行写入，系统拒写时不报告成功。仅 P2P 反向回传单项剪贴板文本时，桌面在 `FILE_START` 中保留 `sync_source=clipboard` 并附带布尔值 `explicit_pull=true`。此标记仅用于区分重复写入与自动去重，不改变通道许可或暂存合并规则。旧端忽略或不发送此字段，重复写入需双方升级。Android 文本收件上限为 1 MiB，超限、截断或 UTF-8 无效均报告错误。历史及通知中的预览可能短于原文，复制预览须明确提示。
