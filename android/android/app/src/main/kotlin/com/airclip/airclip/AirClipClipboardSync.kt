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
                          allowWan: Boolean = false, current: () -> AirClipConfig): AirClipNet.ClipboardPullHttpResult =
        pullLive(original, resolved, preferredId, allowWan, LivePullRequest(), { true }, current)

    internal fun pullLive(original: AirClipConfig, resolved: ResolvedTarget?, preferredId: String?,
                          allowWan: Boolean, request: LivePullRequest, visible: () -> Boolean,
                          current: () -> AirClipConfig): AirClipNet.ClipboardPullHttpResult {
        fun failed(message: String) = AirClipNet.ClipboardPullHttpResult(false, kind = "error", error = message)
        if (resolved == null) return failed("未发现来源设备，请刷新设备列表")
        val (peer, address) = resolved
        val id = peer.deviceId
        if (id.isBlank() || id != preferredId || id == original.deviceId || original.deviceId.isBlank() ||
            id != id.trim() || original.routes[id]?.conflict != null) return failed("请选择本次拉取的来源设备")
        if (peer.clipboardPullSupported == false) return failed(LivePullRequest.UNSUPPORTED).copy(kind = "unsupported")
        val allowed = original.allowed(id)
        fun valid() = current().let {
            it.isConfigured && it.connectionEpoch == original.connectionEpoch && it.deviceId == original.deviceId && it.token == original.token &&
                it.normalizedServerUrl() == original.normalizedServerUrl() && it.allowed(id) == allowed &&
                it.deviceRevision == original.deviceRevision && it.manual(id) == original.manual(id) &&
                it.routes[id]?.conflict == null && visible()
        }
        fun checked(result: AirClipNet.ClipboardPullHttpResult) = when {
            !valid() -> failed(LivePullRequest.REVOKED)
            result.kind !in listOf("queued", "file", "image") && !request.current() -> failed(LivePullRequest.CHANGED)
            result.ok && result.fromDeviceId != id -> failed("剪贴板来源不匹配")
            else -> result
        }
        if (!valid()) return failed(LivePullRequest.REVOKED)
        request.refusal()?.let { return failed(it) }
        if (address != null) {
            if (allowed and LAN == 0 || peer.lanCertFp.length != 64 ||
                !LanClipboardResponse.local(address, original.manual(id))) return failed("局域网通道不可用，请刷新设备")
        } else {
            if (allowed and RELAY == 0) return failed("局域网不可达，本次未通过公网获取")
            if (peer.platform != "windows") return failed("无法确认来源设备的公网拉取授权，请使用局域网或升级来源设备")
            if (!allowWan) return failed("局域网不可达，可在首页选择通过公网获取").copy(kind = "wan_choice")
        }
        // Never retry or change channels after starting a request. Reverse files may already be in flight.
        return checked(request.execute(original, peer, address, ::valid))
    }

    internal fun pullFromDevice(
        context: Context,
        prefs: AirClipPrefs,
        choice: TargetChoice,
        config: AirClipConfig,
        request: LivePullRequest,
        postNotification: Boolean = false,
        allowWan: Boolean = false
    ): ClipboardActionOutcome {
        val preferredTargetId = choice.id
        val epoch = TransferTasks.removalEpoch
        fun visible() = epoch == TransferTasks.removalEpoch && prefs.targetChoices().let { current ->
            current.accepts(choice) && current.devices.single { it.deviceId == choice.id }.let {
                current.config.pullRestriction(it) == null
            }
        }
        fun stopped(msg: String) = ClipboardActionOutcome(false, "pull", kind = "error", message = msg, error = msg)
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

        if (!visible()) return stopped(LivePullRequest.REVOKED)
        request.refusal()?.let { return stopped(it) }
        var failure = stopped(LivePullRequest.REVOKED)
        val resolved = PullPreflight.resolve(prefs, choice, config) { message, kind ->
            failure = stopped(message).copy(kind = kind)
        }
        if (resolved == null) {
            request.refusal()?.let { return stopped(it) }
            return if (visible()) failure else stopped(LivePullRequest.REVOKED)
        }
        val pullRes = pullLive(config, resolved, preferredTargetId, allowWan, request, ::visible) { prefs.loadConfig() }
        if (pullRes.kind == "unsupported") prefs.noteUnsupportedPull(choice)
        val target = resolved.device
        if (!pullRes.ok) {
            val message = if (pullRes.targetOffline) {
                "${target.name} 当前不在线，请确认来源设备上的 AirClip 正在运行"
            } else pullRes.error ?: "无法连接来源设备"
            return ClipboardActionOutcome(false, "pull", kind = pullRes.kind, targetName = target.name,
                message = message, error = message)
        }

        val routeLabel = routeLabel(pullRes.mode)
        val fromName = target.name
        fun authorized() = prefs.loadConfig().let {
            visible() && it.manual(choice.id) == config.manual(choice.id) && it.routes[choice.id]?.conflict == null &&
                it.normalizedServerUrl() == config.normalizedServerUrl() && it.allowed(choice.id) == config.allowed(choice.id) &&
                it.allowsTransfer(config, choice.id, if (pullRes.mode == "lan") LAN else RELAY)
        }
        if (!authorized()) return stopped(LivePullRequest.REVOKED)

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
                if (!request.current()) return stopped(LivePullRequest.CHANGED)
                val incoming = AirClipReceiverSink.IncomingMeta(
                    transferId = "clip_${AirClipNet.randomHex(6)}",
                    batchId = "clip_${AirClipNet.randomHex(6)}",
                    batchIndex = 0,
                    batchTotal = 1,
                    fromDeviceId = target.deviceId,
                    fromDeviceName = fromName,
                    kind = "text",
                    filename = "clipboard.txt",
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
                    explicitPull = true,
                    pullWriteAllowed = { authorized() && request.current() }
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
                    message = if (outcome.ok) "已复制 $fromName 的剪贴板（$routeLabel）：$snippet" else (outcome.error ?: "写入剪贴板失败"),
                    error = outcome.error
                )
            }

            "image", "file" -> {
                val file = pullRes.kind == "file"
                if (!file && pullRes.body.isEmpty()) {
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
                    kind = pullRes.kind,
                    filename = if (file) pullRes.filename else "clipboard_${System.currentTimeMillis()}.png",
                    mimeType = if (file) "application/octet-stream" else "image/png",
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
                    kind = pullRes.kind,
                    mode = pullRes.mode,
                    targetName = fromName,
                    savedUri = outcome.savedUri,
                    message = when {
                        !outcome.ok -> outcome.error ?: "保存失败"
                        file -> "已保存文件到下载目录（$routeLabel）"
                        else -> "已保存图片到相册（$routeLabel）"
                    },
                    error = outcome.error
                )
            }

            "files" -> {
                val msg = pullRes.message ?: "请在来源设备通过系统分享发送文件"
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

    internal fun resolveTargetAndRoute(
        config: AirClipConfig,
        prefs: AirClipPrefs,
        preferredTargetId: String?,
        note: (String) -> Unit = {},
        pinTarget: Boolean = false,
        pullChoice: TargetChoice? = null,
        allowServer: Boolean = true
    ): ResolvedTarget? {
        if (config.needsTargetSelection && preferredTargetId.isNullOrBlank()) return null
        var devices = prefs.getRemoteDevices()
        var selected = preferredTargetId
        fun target() = pickTarget(prefs.candidates(devices, config), selected)?.also {
            if (pinTarget) selected = it.deviceId
        }
        fun valid() = prefs.loadConfig().let {
            it.connectionEpoch == config.connectionEpoch && it.token == config.token && it.deviceId == config.deviceId &&
                (!pinTarget || it.normalizedServerUrl() == config.normalizedServerUrl()) &&
                (pullChoice == null || prefs.targetChoices().accepts(pullChoice) &&
                    it.routes[pullChoice.id]?.conflict == null && it.manual(pullChoice.id) == config.manual(pullChoice.id))
        }
        fun merge(found: List<DeviceInfo>, server: Boolean) {
            val byId = devices.associateBy { it.deviceId }.toMutableMap()
            if (server) byId.replaceAll { _, d -> d.copy(online = false, publicOnline = null) }
            for (d in found) {
                if (d.deviceId == config.deviceId) continue
                if (pullChoice != null && (d.deviceId != pullChoice.id ||
                    d.lanCertFp.isNotBlank() && d.lanCertFp != pullChoice.fingerprint)) continue
                val prev = byId[d.deviceId]
                byId[d.deviceId] = d.copy(
                    lanAddrs = (d.lanAddrs + prev?.lanAddrs.orEmpty()).distinct(),
                    lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() },
                    bestLanAddr = prev?.bestLanAddr.orEmpty(),
                    platform = if (pullChoice == null) d.platform else prev?.platform.orEmpty()
                )
            }
            devices = byId.values.toList()
            if (pullChoice == null && valid()) prefs.saveCachedDevices(devices, config.connectionEpoch, config.deviceRevision)
        }
        fun probe(peer: DeviceInfo?, fresh: Boolean): ResolvedTarget? {
            if (peer == null || !valid()) return null
            if (pullChoice != null && (peer.deviceId != pullChoice.id || peer.lanCertFp != pullChoice.fingerprint ||
                config.allowed(peer.deviceId) and LAN == 0)) return null
            val candidates = if (pullChoice == null) addresses(config, peer) else {
                (listOf(peer.bestLanAddr) + peer.lanAddrs + config.manual(peer.deviceId))
                    .filter { LanClipboardResponse.local(it, config.manual(peer.deviceId)) }
            }
            val result = AirClipNet.probeLanAddresses(candidates, peer.lanCertFp, config.token,
                peer.deviceId, config.lanProbeTimeoutMs) ?: return null
            val address = result.addr
            if (pullChoice != null && result.deviceId != peer.deviceId) return null
            note("正在核对局域网通道设置")
            Routes.syncLan(prefs, peer, address, config.connectionEpoch)
            if (!valid() || prefs.loadConfig().allowed(peer.deviceId) and LAN == 0) return null
            val source = if (pullChoice == null) peer else peer.copy(clipboardPullSupported = result.clipboardPullSupported)
            return ResolvedTarget(source, address, fresh)
        }

        note("正在探测局域网直连")
        val cached = target()
        if (pullChoice != null && cached?.clipboardPullSupported == false) return ResolvedTarget(cached, null, false)
        probe(cached, false)?.let { return it }
        val discovered = if (cached != null && config.allowed(cached.deviceId) and LAN == 0 && config.effectiveVpsEnabled)
            emptyList() else AirClipNet.discoverLanViaUdp(config.token, if (cached == null) 450 else 260)
        if (discovered.isNotEmpty()) {
            merge(discovered, false)
            probe(target(), false)?.let { return it }
        }
        if (!valid()) return null
        if (!allowServer || !config.effectiveVpsEnabled) return target()?.let { ResolvedTarget(it, null, false) }

        note("正在更新设备在线状态和传输通道设置")
        val policy = java.util.concurrent.FutureTask { Routes.syncServer(prefs) }
        Thread(policy, "AirClip-RouteSync").start()
        val reg = AirClipNet.registerAndFetchDevices(config, timeoutMs = 1300)
        policy.get()
        if (!valid() || prefs.loadConfig().normalizedServerUrl() != config.normalizedServerUrl()) return null
        if (pullChoice != null && reg.getOrNull()?.first?.any { it.deviceId == pullChoice.id &&
                it.lanCertFp.isNotBlank() && it.lanCertFp != pullChoice.fingerprint } == true) return null
        if (reg.isSuccess) merge(reg.getOrThrow().first, true)
        val chosen = target() ?: return null
        val fresh = reg.getOrNull()?.first?.any { it.deviceId == chosen.deviceId } == true
        if (cached == null || cached.deviceId != chosen.deviceId || chosen.lanCertFp != cached.lanCertFp ||
            addresses(config, chosen) != addresses(config, cached)) {
            probe(chosen, fresh)?.let { return it }
        }
        return ResolvedTarget(chosen, null, fresh)
    }

    private fun pickTarget(
        devices: List<DeviceInfo>,
        preferredId: String?
    ): DeviceInfo? {
        if (devices.isEmpty()) return null
        if (!preferredId.isNullOrBlank()) {
            return devices.firstOrNull { it.deviceId == preferredId }
        }
        return devices.singleOrNull()
    }
}
