# macOS B5：路由与回执验证（仅回环）

基线 `e9b24e2d590dca61fd7e49bac1df288115526c80`，darwin/arm64，Go 1.27.5。按 v1.8.0 交接 B5 复核 [P2P](P2P_PROTOCOL.md)、[逐项授权](PROTOCOL.md) 与 [V2](RELAY_V2.md)。**下表不是跨网真机验收。**

## 复跑

在仓库根目录运行 `python3 pc-macos/Tests/relay_loopback.py`。需要本地 Go、已有模块缓存、Python 3 和可用的 race 工具链。脚本用 `GOPROXY=off GOTOOLCHAIN=local` 构建本仓库服务器并设置 `AIRCLIP_RELAY_TEST`，以 `-race -shuffle=on -count=1` 跑限定用例。临时 HOME、编译缓存、服务器数据、测试证书和合成收发件均在仓库下的临时目录，用后清除。不启动桌面程序，不读写系统剪贴板。

仅设置 `AIRCLIP_RELAY_TEST` 或传空 STUN 列表不足以隔离：正常 helper 启动 LAN 发现，枚举本地地址还会用 UDP 选择出口。[脚本](../pc-macos/Tests/relay_loopback.py) 用 Go 测试构建 overlay 将 LAN/UDP 绑定和候选地址限定在回环，清空发现目标、关闭 STUN；不替换路由选择、授权、收发、回执或服务端实现。此方式只针对所列用例，不是通用网络沙箱。若网络实现变化，应复查隔离边界。

## 回环证据

| 场景 | 观察结果 |
|---|---|
| `MacNetworkEndToEnd` | 独立 helper 进程经反向代理连接本地服务；401 后修正密钥、断开/恢复、策略冲突与裁决、服务重启通过。控制通道不自动领取暂存或发正文。 |
| `DisconnectedLANDelivery` | 双端 `lan`，10,240 字节、单副本、摘要一致，服务器请求 0。 |
| `MacDirectBothWays` | 真实信令和本地 UDP，双向 `p2p`，143,803 / 143,814 字节，摘要一致，2 次 offer，无中转正文。 |
| `DirectConsentEndToEnd` | 注入过时的在线状态，服务实际返回 `409 TARGET_OFFLINE`。仅 P2P、允许中转但取消两例均为 0 授权、0 上传、0 暂存。接受新提示后，旧选择和重复点击未造成额外上传：1 授权、1 push、1 待收，状态 `stored` 而非成功。 |
| `SessionRelayDelivery` | 发送端同意后才申请许可，接收端手动领取。V1 文本 17 字节；V2 文件 2,720,017 字节，注入 PUT/GET 中断后单份落盘，双端 `stream`，摘要一致。 |
| `StoragePermitEndToEnd`、`ManualOfflineDelivery` | 6 / 3,200,004 字节，单流、分片各一，逐项许可、目标和内容核对通过。另测撤回和手动领取：27,000 字节、1 次 pull、1 次 commit。 |
| `RemoteClipboard*` | Go 手机适配器模拟请求。直连文本/图片不经 HTTP 返回正文；两文件经 P2P 或仅在线中转，核对内容且目标和默认设备均无暂存。 |
| 回执丢失 | UDP 丢弃结束 ACK 时不重投中转。实际 `202` 暂存后代理改回 `502`：待收仍为 1；实际接收端发布且服务器 `delivered:true` 后改回 `504`：1 次 push、0 待收。两例发送端均 `failed` + `unconfirmed:true`，提示先核对接收端，不能当作明确未送达。 |

修复前，暂存已成功但 `502` 触发普通失败，文件可进入重试路径。共享 sender 现在仅在 V1 中转 push / multipart complete 处理不明确的 `502/503/504`，不改变 LAN、预检或 V2 重试。保留明确的 `502 STREAM_ABORTED`、单流 `504 RECEIVER_TIMEOUT`；分片 complete 也可能在领取后的排空阶段超时，不能据此判定未领取。Mac 现有历史逻辑以 `unconfirmed` 禁用直接重试。未验证原生界面展示。

## 仍需真机验证

- 手机使用移动数据、Mac 使用独立网络，分别记录 LAN 不可用、仅 P2P 成败、拒绝、同意在线转发/离线暂存、回执丢失。对照两端时间线、实际路由、授权/上传次数与字节、待收、提交、文件摘要、重试入口；不得记录令牌、票据、正文或完整设备标识。丢回执先核对接收端及服务器待收，避免重复发送。
- 尚未测试公网 STUN、NAT 打洞、真实代理/运营商网络、Android/Windows 真机、原生剪贴板或 B2 合并后交互。Windows 共享逻辑的可移植测试在 Mac 上运行；交叉编译不代表 Windows 运行验收。完整 Windows 应用测试构建缺本地 `go-ole` 和 `go-webview2` 缓存，未下载。
