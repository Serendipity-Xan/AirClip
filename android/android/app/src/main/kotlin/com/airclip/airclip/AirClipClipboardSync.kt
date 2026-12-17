package com.airclip.airclip

import android.content.Context
import java.io.ByteArrayInputStream

data class ClipboardActionOutcome(
    val ok: Boolean,
    val direction: String, // "pull" | "push"
    val kind: String = "empty", // "text" | "image" | "empty" | "files" | "error"
    val mode: String? = null,
    val targetName: String? = null,
    val textPreview: String? = null,
    val savedUri: String? = null,
    val message: String,
    val error: String? = null
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "ok" to ok,
        "direction" to direction,
        "kind" to kind,
        "mode" to mode,
        "target_name" to targetName,
        "text_preview" to textPreview,
        "saved_uri" to savedUri,
        "message" to message,
        "error" to error
    )
}

/** Live pulls never consume pending items. Active sends use UploadForegroundService. */
object AirClipClipboardSync {

    // A live pull owns one peer. Pending transfers have a separate entry point and receipt lifecycle.
    internal fun pullLive(original: AirClipConfig, resolved: ResolvedTarget?, preferredId: String?,
                          current: () -> AirClipConfig): AirClipNet.ClipboardPullHttpResult {
        fun failed(message: String) = AirClipNet.ClipboardPullHttpResult(false, kind = "error", error = message)
        if (resolved == null) return failed("未发现可用电脑，请确认电脑端 AirClip 已启动")
        val (peer, address) = resolved
        val id = peer.deviceId
        val requested = preferredId?.takeIf { it.isNotBlank() } ?: original.defaultTargetId
        if (id.isBlank() || id == original.deviceId || (requested.isNotBlank() && requested != id)) {
            return failed("目标设备不匹配，请重新拉取")
        }
        val allowed = original.allowed(id)
        fun valid() = current().let {
            it.isConfigured && it.connectionEpoch == original.connectionEpoch && it.deviceId == original.deviceId && it.token == original.token &&
                it.normalizedServerUrl() == original.normalizedServerUrl() && it.allowed(id) == allowed
        }
        fun checked(result: AirClipNet.ClipboardPullHttpResult) = when {
            !valid() -> failed("设备组或通道已更改，请重新拉取")
            result.ok && result.fromDeviceId != id -> failed("剪贴板来源不匹配")
            else -> result
        }
        val wan = allowed and (DIRECT or RELAY) != 0
        if (!valid()) return failed("设备组或通道已更改，请重新拉取")
        if (allowed and LAN != 0 && address != null && peer.lanCertFp.length == 64) {
            val lan = AirClipNet.pullClipboardLan(address, peer.lanCertFp, original.token, fromId = original.deviceId)
            // A lost response may have already started a reverse file transfer.
            return checked(lan)
        }
        if (!wan || !valid()) return failed("目标电脑的传输通道不可用，请重新拉取")
        return checked(AirClipNet.pullClipboardRelay(original.normalizedServerUrl(), original.token,
            original.deviceId, id, allowContent = allowed and RELAY != 0))
    }

    fun pullFromComputer(
        context: Context,
        prefs: AirClipPrefs,
        preferredTargetId: String?,
        postNotification: Boolean = false
    ): ClipboardActionOutcome {
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "pull",
                kind = "error",
                message = "请先打开 AirClip 完成配对配置",
                error = "未配置配对信息"
            )
        }

        val isForceVpsMissingServer = config.routes.isEmpty() && !config.allowLan && config.allowVps && config.serverUrl.isBlank()
        if (isForceVpsMissingServer) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "pull",
                kind = "error",
                message = "强制 VPS 模式需要先配置服务器地址",
                error = "强制 VPS 模式需要先配置服务器地址"
            )
        }

        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId, pinTarget = true)
        val pullRes = pullLive(config, resolved, preferredTargetId) { prefs.loadConfig() }
        val target = resolved?.device
        if (target == null || !pullRes.ok) {
            val message = if (target != null && pullRes.targetOffline) {
                "${target.name} 当前不在线，请确认电脑端 AirClip 正在运行"
            } else pullRes.error ?: "无法连接目标电脑"
            return ClipboardActionOutcome(false, "pull", kind = "error", targetName = target?.name,
                message = message, error = message)
        }

        val routeLabel = routeLabel(pullRes.mode)
        val fromName = pullRes.fromDeviceName.ifBlank { target.name }

        when (pullRes.kind) {
            "queued" -> return ClipboardActionOutcome(true,"pull",kind="files",message=pullRes.message ?: "已提交到正在传输")
            "text" -> {
                if (pullRes.body.isEmpty()) {
                    return ClipboardActionOutcome(
                        ok = true,
                        direction = "pull",
                        kind = "empty",
                        mode = pullRes.mode,
                        targetName = fromName,
                        message = "$fromName 剪贴板为空"
                    )
                }
                val incoming = AirClipReceiverSink.IncomingMeta(
                    transferId = "clip_${AirClipNet.randomHex(6)}",
                    batchId = "clip_${AirClipNet.randomHex(6)}",
                    batchIndex = 0,
                    batchTotal = 1,
                    fromDeviceId = target.deviceId,
                    fromDeviceName = fromName,
                    kind = "text",
                    filename = pullRes.filename.ifBlank { "clipboard.txt" },
                    mimeType = pullRes.mimeType.ifBlank { "text/plain; charset=utf-8" },
                    size = pullRes.body.size.toLong(),
                    mode = pullRes.mode,
                    syncSource = "clipboard"
                )
                val outcome = AirClipReceiverSink.receiveStream(
                    context = context.applicationContext,
                    prefs = prefs,
                    meta = incoming,
                    inputStream = ByteArrayInputStream(pullRes.body),
                    postNotification = postNotification,
                    explicitPull = true
                )
                val snippet = (outcome.textPreview ?: "").replace("\r", " ").replace("\n", " ").trim().let {
                    if (it.length > 28) it.substring(0, 28) + "…" else it
                }
                return ClipboardActionOutcome(
                    ok = outcome.ok,
                    direction = "pull",
                    kind = "text",
                    mode = pullRes.mode,
                    targetName = fromName,
                    textPreview = outcome.textPreview,
                    message = if (outcome.ok) "已复制电脑剪贴板（$routeLabel）：$snippet" else (outcome.error ?: "写入剪贴板失败"),
                    error = outcome.error
                )
            }

            "image" -> {
                if (pullRes.body.isEmpty()) {
                    return ClipboardActionOutcome(
                        ok = true,
                        direction = "pull",
                        kind = "empty",
                        mode = pullRes.mode,
                        targetName = fromName,
                        message = "$fromName 剪贴板图片为空"
                    )
                }
                val incoming = AirClipReceiverSink.IncomingMeta(
                    transferId = "clip_${AirClipNet.randomHex(6)}",
                    batchId = "clip_${AirClipNet.randomHex(6)}",
                    batchIndex = 0,
                    batchTotal = 1,
                    fromDeviceId = target.deviceId,
                    fromDeviceName = fromName,
                    kind = "image",
                    filename = pullRes.filename.ifBlank { "screenshot_${System.currentTimeMillis()}.png" },
                    mimeType = pullRes.mimeType.ifBlank { "image/png" },
                    size = pullRes.body.size.toLong(),
                    mode = pullRes.mode,
                    syncSource = "clipboard"
                )
                val outcome = AirClipReceiverSink.receiveStream(
                    context = context.applicationContext,
                    prefs = prefs,
                    meta = incoming,
                    inputStream = ByteArrayInputStream(pullRes.body),
                    postNotification = postNotification
                )
                return ClipboardActionOutcome(
                    ok = outcome.ok,
                    direction = "pull",
                    kind = "image",
                    mode = pullRes.mode,
                    targetName = fromName,
                    savedUri = outcome.savedUri,
                    message = if (outcome.ok) "已保存电脑截图到相册（$routeLabel）" else (outcome.error ?: "保存截图失败"),
                    error = outcome.error
                )
            }

            "files" -> {
                val msg = pullRes.message ?: "电脑剪贴板当前是文件，请直接拖拽发送给手机"
                return ClipboardActionOutcome(
                    ok = false,
                    direction = "pull",
                    kind = "files",
                    mode = pullRes.mode,
                    targetName = fromName,
                    message = msg,
                    error = msg
                )
            }

            else -> {
                val msg = pullRes.message ?: "$fromName 剪贴板为空"
                return ClipboardActionOutcome(
                    ok = pullRes.kind == "empty",
                    direction = "pull",
                    kind = pullRes.kind,
                    mode = pullRes.mode,
                    targetName = fromName,
                    message = msg,
                    error = if (pullRes.kind == "error") msg else null
                )
            }
        }
    }

    private fun routeLabel(mode: String): String = when (mode) {
        "lan" -> "局域网直连"
        "p2p" -> "P2P 国内直连"
        "stream" -> "公网实时"
        "offline" -> "离线暂存"
        else -> "已完成"
    }

    data class ResolvedTarget(val device: DeviceInfo, val address: String?, val vpsFresh: Boolean)

    private fun addresses(c: AirClipConfig, peer: DeviceInfo) =
        (listOf(peer.bestLanAddr) + peer.lanAddrs + c.manual(peer.deviceId))
            .map { it.trim().removePrefix("https://").trimEnd('/') }.filter { it.isNotBlank() }.distinct()

    fun resolveTargetAndRoute(
        config: AirClipConfig,
        prefs: AirClipPrefs,
        preferredTargetId: String?,
        note: (String) -> Unit = {},
        pinTarget: Boolean = false
    ): ResolvedTarget? {
        var devices = prefs.getRemoteDevices()
        var selected = preferredTargetId
        fun target() = pickTarget(prefs.candidates(devices, config), selected, config.defaultTargetId)?.also {
            if (pinTarget) selected = it.deviceId
        }
        fun valid() = prefs.loadConfig().let {
            it.connectionEpoch == config.connectionEpoch && it.token == config.token && it.deviceId == config.deviceId &&
                (!pinTarget || it.normalizedServerUrl() == config.normalizedServerUrl())
        }
        fun merge(found: List<DeviceInfo>, server: Boolean) {
            val byId = devices.associateBy { it.deviceId }.toMutableMap()
            if (server) byId.replaceAll { _, d -> d.copy(online = false) }
            for (d in found) {
                if (d.deviceId == config.deviceId) continue
                val prev = byId[d.deviceId]
                byId[d.deviceId] = d.copy(
                    lanAddrs = (d.lanAddrs + prev?.lanAddrs.orEmpty()).distinct(),
                    lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() },
                    bestLanAddr = prev?.bestLanAddr.orEmpty()
                )
            }
            devices = byId.values.toList()
            if (valid()) prefs.saveCachedDevices(devices, config.connectionEpoch)
        }
        fun probe(peer: DeviceInfo?, fresh: Boolean): ResolvedTarget? {
            if (peer == null || !valid()) return null
            val address = AirClipNet.probeLanAddresses(addresses(config, peer), peer.lanCertFp, config.token,
                peer.deviceId, config.lanProbeTimeoutMs)?.addr ?: return null
            note("正在核对局域网通道设置")
            Routes.syncLan(prefs, peer, address, config.connectionEpoch)
            if (!valid() || prefs.loadConfig().allowed(peer.deviceId) and LAN == 0) return null
            return ResolvedTarget(peer, address, fresh)
        }

        note("正在探测局域网直连")
        val cached = target()
        probe(cached, false)?.let { return it }
        val discovered = if (cached != null && config.allowed(cached.deviceId) and LAN == 0 && config.effectiveVpsEnabled)
            emptyList() else AirClipNet.discoverLanViaUdp(config.token, if (cached == null) 450 else 260)
        if (discovered.isNotEmpty()) {
            merge(discovered, false)
            probe(target(), false)?.let { return it }
        }
        if (!valid()) return null
        if (!config.effectiveVpsEnabled) return target()?.let { ResolvedTarget(it, null, false) }

        note("正在更新设备在线状态和传输通道设置")
        val policy = java.util.concurrent.FutureTask { Routes.syncServer(prefs) }
        Thread(policy, "AirClip-RouteSync").start()
        val reg = AirClipNet.registerAndFetchDevices(config, timeoutMs = 1300)
        policy.get()
        if (!valid() || prefs.loadConfig().normalizedServerUrl() != config.normalizedServerUrl()) return null
        if (reg.isSuccess) merge(reg.getOrThrow().first, true)
        val chosen = target() ?: return null
        val fresh = reg.isSuccess
        if (cached == null || cached.deviceId != chosen.deviceId || chosen.lanCertFp != cached.lanCertFp ||
            addresses(config, chosen) != addresses(config, cached)) {
            probe(chosen, fresh)?.let { return it }
        }
        return ResolvedTarget(chosen, null, fresh)
    }

    private fun pickTarget(
        devices: List<DeviceInfo>,
        preferredId: String?,
        defaultId: String
    ): DeviceInfo? {
        if (devices.isEmpty()) return null
        if (!preferredId.isNullOrBlank()) {
            return devices.firstOrNull { it.deviceId == preferredId }
        }
        if (defaultId.isNotBlank()) {
            return devices.firstOrNull { it.deviceId == defaultId }
        }
        return devices.firstOrNull {it.lanReachable} ?: devices.firstOrNull { it.online } ?: devices.singleOrNull()
    }
}
