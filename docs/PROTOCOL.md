# AirClip 通信协议与多端架构规范 (v1)

本文档是 `server/`、`pc-windows/`、`android/` 三端并行开发的**唯一权威契约**。所有端点、Header、JSON 字段、鉴权方式与剪贴板行为必须严格遵守本规范。

---

## 1. 架构总览

- **平等节点模型（Peer-based）**：服务端不区分发送端与接收端，所有接入设备均为平等的 `Device` 节点。
- **路由优先级（局域网优先，公网兜底）**：
  1. 发送端对目标设备的 `lan_addrs` 并发发起 `300ms` 超时的 HTTPS `GET /api/v1/lan/ping`（TLS 证书指纹固定到 `lan_cert_fp`，带 `Authorization: Bearer <token>`）。
  2. 若任一局域网地址探测通过，直接流式上传到 `POST https://<lan_ip>:<port>/api/v1/lan/push`。
  3. 若局域网均不可达，自动降级流式上传到公网服务端 `POST <server_url>/api/v1/relay/push`。
  4. 若公网服务端也不可达（纯断外网局域网），可通过 UDP `18444` 端口 HMAC 广播发现局域网内同集群设备。
- **VPS 混合中转（零盘流式直通 + 小文件离线暂存）**：
  - 目标设备在线：服务端用 `io.Pipe` 边收边转发（64KB buffer），**不写 VPS 磁盘**。
  - 目标设备离线：单文件 `<= 50 MiB (52428800 bytes)` 暂存 VPS（默认 TTL 24h，总离线池上限 `200 MiB`）；超过 50 MiB 返回 `409 Conflict` (`TARGET_OFFLINE_TOO_LARGE`)。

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

### 4.5 公网中转上传（与局域网直传使用完全一致的 Header）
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
  - 目标离线且 `<= 50 MiB` 暂存成功：`202 Accepted`
    ```json
    {"ok": true, "transfer_id": "tr_...", "mode": "offline", "bytes": 123456}
    ```
  - 目标离线且 `> 50 MiB`：`409 Conflict`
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
  - 接收端完整落盘并处理完 `offline` 文件后调用，服务端立即删除该暂存文件。
  - Response `200`: `{"ok": true}`

---

## 5. 局域网直连协议（Windows 端内置 HTTPS + UDP 发现）

### 5.1 HTTPS 直连端口（默认 `18443`，可自动回退空闲端口）
- Windows 端首次启动生成持久化自签 ECDSA P-256 证书，计算 DER 字节的 SHA-256（64 位小写 hex）作为 `lan_cert_fp`。
- `GET /api/v1/lan/ping` (需鉴权 `Authorization: Bearer <token>`)
  - Response `200`:
    ```json
    {"ok": true, "device_id": "win-...", "name": "My-PC", "platform": "windows"}
    ```
- `POST /api/v1/lan/push` (需鉴权 `Authorization: Bearer <token>`)
  - Header 与 Body 格式**与 4.5 `POST /api/v1/relay/push` 完全一致**。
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
