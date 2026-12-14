# AirClip v1.2 极速传输协议规范（P2P 国内直连 + 多路并发中转）

本文档补充 [PROTOCOL.md](PROTOCOL.md)，是 `server/`、`pc-windows/`、`android/` 三端实现 **v1.2 三层路由（LAN → P2P UDP 国内直连 → 多路并发 VPS 中转）** 的唯一权威契约。所有字段、字节序、加密与窗口规则必须严格一致。

---

## 1. 三层路由优先级

1. **Tier 1 — 局域网 HTTPS 直连**（`300ms` TLS 指纹探测，通过即直连，50–100 MB/s）。
2. **Tier 2 — 公网 P2P 国内直连（STUN + UDP 打洞 + AES-256-GCM 加密 SACK 可靠传输）**：
   - 当目标设备在线且局域网不可达时自动触发；
   - 中转服务器只传 <1 KB 信令，数据流量走点对点直连，彻底绕开慢速或跨国拥堵中转；
   - 整个批次（Batch）所有文件复用同一条 P2P 隧道连续发送；
   - 打洞超时（默认 `2.0s`）或目标离线时无缝降级至 Tier 3。
3. **Tier 3 — 公网 VPS 多路并发中转兜底**：
   - 服务端使用 **4 MiB 环形内存缓冲管道（`RingPipe`）** 解耦上传与下载两条 WAN TCP 链路；
   - 批量多文件：发送端开 **4 路并发** 同时上传多个文件；
   - 单文件 `> 2 MiB` 且配置线程数 `> 1`：走 **自适应多路并发分片上传（Multipart Parallel Relay）**，用户可在 `1..12` 线程间配置（默认 `6`，`2–5 MiB` 上限 `4` 线程、`5–15 MiB` 上限 `6` 线程、`> 15 MiB` 按设定上限并发）；`≤ 2 MiB` 小中文件直接走复用单流，避免额外 `init/complete` RTT 与握手开销。服务端内存有序重组（8 MiB 乱序窗口）并流式喂给 `RingPipe`（在线）或离线暂存文件（离线 ≤50 MiB）。

---

## 2. Tier 2：P2P 信令协议（VPS 协调）

### 2.1 国内 STUN 服务器列表（并发查询，600ms 超时）
- `stun.miwifi.com:3478`
- `stun.chat.bilibili.com:3478`
- `stun.hitv.com:3478`
- （可选备用）`stun.qq.com:3478`

两端在绑定本地 UDP 套接字后，向上述 STUN 服务器并发发送标准 RFC 5389 Binding Request（20 字节），收集去重后的公网映射 `ip:port` 与本机局域网 `ip:port` 作为 `candidates`。

### 2.2 发起方调用 `POST /api/v1/p2p/offer`（需鉴权，长轮询最多 2.5s）
- Request JSON:
  ```json
  {
    "session_id": "p2p_0123456789abcdef",
    "from_device_id": "and-11223344",
    "to_device_id": "win-a1b2c3d4",
    "candidates": ["198.51.100.20:54321", "192.168.1.5:54321"]
  }
  ```
- 服务端行为：
  - 若 `to_device_id` 不在线：立即返回 `409 Conflict` `{"ok":false,"code":"TARGET_OFFLINE","error":"target device offline"}`。
  - 若在线：向目标设备 WS 推送：
    ```json
    {
      "type": "p2p_offer",
      "session_id": "p2p_0123456789abcdef",
      "from_device_id": "and-11223344",
      "candidates": ["198.51.100.20:54321", "192.168.1.5:54321"]
    }
    ```
  - 目标设备收到 `p2p_offer` 后：
    1. 立即绑定新 UDP 套接字并并发 STUN 查询拿到自己的 `candidates`；
    2. 立即通过 WS 回复服务端：
       ```json
       {
         "type": "p2p_answer",
         "session_id": "p2p_0123456789abcdef",
         "candidates": ["203.0.113.10:6043", "192.168.1.105:59941"]
       }
       ```
    3. 同时**立即**开始用该 UDP 套接字向发起方的所有 `candidates` 每 80ms 发送 `PUNCH`（Role=`0x02`）包，持续最多 2.0s。
  - 服务端收到 `p2p_answer` 后立即唤醒等待中的 `POST /api/v1/p2p/offer` 并返回 `200 OK`：
    ```json
    {
      "ok": true,
      "session_id": "p2p_0123456789abcdef",
      "candidates": ["203.0.113.10:6043", "192.168.1.105:59941"]
    }
    ```
  - 若 2.5s 内未收到 `p2p_answer`，返回 `504 Gateway Timeout` `{"ok":false,"code":"P2P_TIMEOUT","error":"p2p answer timeout"}`。
  - 发起方拿到响应后**立即**向目标的所有 `candidates` 每 80ms 发送 `PUNCH`（Role=`0x01`）包，持续最多 2.0s。

---

## 3. Tier 2：`AirClip P2P-UDP v1` 字节级传输协议

### 3.1 密钥派生
- `session_key`（32 字节，用于 AES-256-GCM 与 HMAC-SHA256）：
  ```text
  session_key = SHA256(UTF8("airclip-p2p-key-v1:" + token + ":" + session_id))
  ```
- 角色常量：
  - `ROLE_INITIATOR = 0x01`（发起发送方）
  - `ROLE_RESPONDER = 0x02`（应答接收方）

### 3.2 打洞握手包（明文头部 + 16 字节 HMAC，固定 22 字节）
- `0..3`：Magic `"ACP1"` (`0x41 0x43 0x50 0x31`)
- `4`：Type：`0x01` (`PUNCH`) 或 `0x02` (`PUNCH_ACK`)
- `5`：Sender Role：`0x01` 或 `0x02`
- `6..21`：`HMAC_SHA256(session_key, UTF8("punch:") || [role_byte] || UTF8(":" + session_id))[0:16]`（16 字节，常量时间比对）
- 打洞成功判定：
  - 任意一方收到合法 `PUNCH`（Role 为对方）时，锁定来源 `remoteAddr` 并连续回发 3 个 `PUNCH_ACK`（带上自己的 Role）；
  - 发起方收到合法 `PUNCH_ACK`（或合法 `PUNCH` 并已回复 `PUNCH_ACK`）即认为直连打通，锁定来源 `remoteAddr`，开始传输文件帧！
  - 应答方收到合法 `PUNCH`（回发 `PUNCH_ACK`）或直接收到合法加密 `FILE_START` 帧即锁定 `remoteAddr` 并进入接收状态。

### 3.3 加密数据与控制帧（AES-256-GCM）
- **明文 16 字节帧头（同时作为 AES-GCM 的 AAD）**：
  - `0..3`：Magic `"ACP1"` (`0x41 0x43 0x50 0x31`)
  - `4`：Frame Type：
    - `0x10` = `FILE_START`（载荷为 UTF-8 JSON，见 3.4）
    - `0x11` = `FILE_START_ACK`（载荷为空，确认 `file_idx` 已就绪）
    - `0x12` = `DATA`（载荷为原始文件分片，最大 **`1200` 字节**，分片序号为 `seq` 从 0 递增）
    - `0x13` = `SACK`（载荷固定 **40 字节**：`ack_base_seq` uint32 BE [4B] + `sack_bitmap` 256-bit [32B，bit `i` 表示 `ack_base_seq + 1 + i` 已收到，大端字节序内 `byte[i/8] & (1 << (i%8))`] + `rwnd` uint32 BE [4B]）
    - `0x14` = `FILE_END`（载荷固定 **40 字节**：`total_bytes` uint64 BE [8B] + `sha256` [32B]）
    - `0x15` = `FILE_END_ACK`（载荷固定 **1 字节**：`0x00` = OK，`0x01` = SHA256/SIZE 校验失败）
    - `0x16` = `SESSION_CLOSE`（载荷为空，批次结束优雅关闭）
  - `5`：Sender Role（`0x01` 或 `0x02`）
  - `6..7`：`file_idx`（`uint16 BE`，从 0 开始，对应批次内各文件）
  - `8..11`：`seq`（`uint32 BE`；对 `DATA` 为 0-based 分片号；对其他控制帧为 0 或单调序号）
  - `12..15`：`nonce_counter`（`uint32 BE`，发送方每发一个 UDP 包严格自增 1，重传也自增，彻底杜绝 GCM Nonce 复用）
- **AES-256-GCM 12 字节 Nonce 构造**：
  - `0`：Sender Role (`0x01` 或 `0x02`)
  - `1..3`：`0x00, 0x00, 0x00`
  - `4..7`：`seq`（`uint32 BE`）
  - `8..11`：`nonce_counter`（`uint32 BE`）
- **完整 UDP 载荷**：`Header(16B) || Ciphertext || GCM_Tag(16B)`。

### 3.4 `FILE_START` JSON 载荷
```json
{
  "batch_id": "b_...",
  "batch_index": 0,
  "batch_total": 3,
  "from_device_id": "and-...",
  "from_device_name": "Xiaomi 14",
  "to_device_id": "win-...",
  "kind": "image",
  "filename": "photo.jpg",
  "mime_type": "image/jpeg",
  "size": 2048576,
  "sync_source": "share"
}
```
（注意：JSON 内直接传原始 UTF-8 `from_device_name` 和 `filename`，无需再做 URL 编码。）

### 3.5 可靠滑动窗口参数
- 固定数据块大小：`CHUNK_SIZE = 1200` 字节。
- 发送窗口：`MAX_WINDOW = 256` 包（约 307 KB 在途，匹配 256-bit SACK 位图），初始窗口 `64` 包，每收到推进的 SACK 线性/快速放大至 `256`，发生超时丢包时退避至 `max(32, cwnd*3/4)`。
- 接收端：每收到 8 个 `DATA` 包、或检测到乱序空洞、或距上次发 SACK 满 `15ms` 时发送 `SACK`；收到 `FILE_START` 回 `FILE_START_ACK`；收到 `FILE_END` 且所有分片写齐且 `total_bytes` + `sha256` 校验通过后回发 3 次 `FILE_END_ACK(0x00)` 并交付本地接收器（`mode = "p2p"`）。
- 重传：SACK 位图中某未确认包之后已有 `>= 3` 个更高序号包被确认 → 立即快速重传；否则超过 `RTO = clamp(2.5 * srtt, 60ms, 500ms)` 重传。单文件无进展超时 `15s` 判定断链。

---

## 4. Tier 3：公网 VPS 多路并发分片中转 API

### 4.1 服务端环形缓冲（`RingPipe`）
- 所有在线 `stream` 会话（包括原单流 `/api/v1/relay/push` 与分片 `/api/v1/relay/multipart/*`）底层均由 `io.Pipe` 替换为 **4 MiB 并发安全环形字节缓冲 `RingPipe`**，写入不因接收端高 RTT 锁步停顿。

### 4.2 初始化分片上传：`POST /api/v1/relay/multipart/init`（需鉴权）
- Request Headers：与 `POST /api/v1/relay/push` 完全一致的 `X-AirClip-*` 头部，额外增加：
  - `X-AirClip-Chunk-Size`：分片大小（字节，推荐 `524288` = 512 KiB，允许范围 `65536..2097152`）
  - `X-AirClip-Chunk-Count`：总分片数（`>= 1`）
- Responses：
  - 目标离线且 `X-AirClip-Size > 50 MiB` → 立即返回 `409 Conflict` (`TARGET_OFFLINE_TOO_LARGE`)；
  - 目标不存在 → `404 Not Found` (`TARGET_NOT_FOUND`)；
  - 成功 → `200 OK`：
    ```json
    {
      "ok": true,
      "transfer_id": "tr_...",
      "mode": "stream",
      "chunk_size": 524288,
      "chunk_count": 8
    }
    ```
    （`mode` 为 `"stream"` 或 `"offline"`；若 `"stream"`，服务端立即向目标 WS 推 `incoming_transfer`，目标即刻开拉 `GET /api/v1/relay/pull/{transfer_id}`！）

### 4.3 并行上传分片：`PUT /api/v1/relay/multipart/{transfer_id}/{chunk_index}`（需鉴权）
- 客户端可同时开 **4–6 条独立 TCP 连接** 并发 PUT 分片（`chunk_index` 为 `0 .. chunk_count-1`）。
- 服务端将乱序到达的分片暂存在有界内存重排窗口（单会话最大 `8 MiB` 内存，超出时反压等待靠前分片被消费），每当 `next_expected_chunk` 连续就绪即刻写入 `RingPipe`（在线模式）或按偏移写入离线暂存文件（离线模式，仍严格校验总大小 `<= 50 MiB`）。
- Response `200 OK`：`{"ok": true, "chunk_index": 0, "bytes": 524288}`。

### 4.4 完成分片上传：`POST /api/v1/relay/multipart/{transfer_id}/complete`（需鉴权）
- 全部 `chunk_count` 个分片上传完成后调用；
- 服务端关闭 `RingPipe` 并等待接收端读完（在线模式返回 `200 OK`），或提交离线暂存元数据（离线模式返回 `202 Accepted`）：
  ```json
  {"ok": true, "transfer_id": "tr_...", "mode": "stream", "bytes": 4194304}
  ```
- 若有未上传分片返回 `400 BAD_REQUEST`。
