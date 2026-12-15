package com.airclip.airclip

import android.content.Context
import android.net.Uri
import android.provider.OpenableColumns
import java.io.ByteArrayInputStream
import java.io.InputStream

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

/**
 * Zero-background on-demand bidirectional clipboard engine (v1.3):
 *  - pullFromComputer: Phone explicitly fetches latest PC clipboard (text OR screenshot PNG)
 *    via LAN direct GET /api/v1/lan/clipboard -> WAN live POST /api/v1/clipboard/pull -> offline fallback.
 *  - pushToComputer: Phone explicitly pushes its current clipboard (text OR image URI)
 *    directly to Windows clipboard via LAN direct -> WAN relay.
 */
object AirClipClipboardSync {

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

        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId)
        val serverBase = config.normalizedServerUrl()

        if (resolved == null) {
            if (serverBase.isNotEmpty()) {
                val pending = AirClipNet.pullPendingItems(context, prefs, postNotification = postNotification)
                if (pending.pulledCount > 0) {
                    return ClipboardActionOutcome(
                        ok = true,
                        direction = "pull",
                        kind = if (pending.textCount > 0) "text" else "image",
                        mode = "offline",
                        textPreview = pending.lastTextPreview,
                        message = if (pending.textCount > 0) "已从收件箱拉取最新剪贴板" else "已从收件箱拉取 ${pending.pulledCount} 项内容"
                    )
                }
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "pull",
                kind = "error",
                message = "未发现可用电脑，请确认电脑端 AirClip 已启动",
                error = "未发现可用电脑"
            )
        }

        val (target, lanAddr) = resolved
        var pullRes: AirClipNet.ClipboardPullHttpResult? = null

        // 1. Tier 1: LAN direct live clipboard read (zero server hop, ~20ms)
        if (lanAddr != null && target.lanCertFp.length == 64) {
            val lanTry = AirClipNet.pullClipboardLan(lanAddr, target.lanCertFp, config.token)
            if (lanTry.ok) {
                pullRes = lanTry
            }
        }

        // 2. Tier 2: WAN live clipboard pull via VPS WebSocket -> HTTP memory handoff
        if (pullRes == null && serverBase.isNotEmpty()) {
            pullRes = AirClipNet.pullClipboardRelay(
                serverUrl = serverBase,
                token = config.token,
                fromDeviceId = config.deviceId,
                toDeviceId = target.deviceId
            )
        }

        if (pullRes == null || !pullRes.ok) {
            // 3. Fallback when PC is offline: check VPS offline inbox for any manually sent clipboard/file
            if (serverBase.isNotEmpty()) {
                val pending = AirClipNet.pullPendingItems(context, prefs, postNotification = postNotification)
                if (pending.pulledCount > 0) {
                    return ClipboardActionOutcome(
                        ok = true,
                        direction = "pull",
                        kind = if (pending.textCount > 0) "text" else "image",
                        mode = "offline",
                        targetName = target.name,
                        textPreview = pending.lastTextPreview,
                        message = if (pending.textCount > 0) {
                            "电脑当前离线，已拉取收件箱中的最新剪贴板"
                        } else {
                            "电脑当前离线，已拉取收件箱中的 ${pending.pulledCount} 项内容"
                        }
                    )
                }
            }
            val errMsg = when {
                pullRes?.targetOffline == true -> "${target.name} 当前不在线，请确认电脑端 AirClip 正在运行"
                !pullRes?.error.isNullOrBlank() -> pullRes!!.error!!
                else -> "无法连接 ${target.name}，请确认同一 Wi-Fi 或已配置公网服务器"
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "pull",
                kind = "error",
                targetName = target.name,
                message = errMsg,
                error = errMsg
            )
        }

        val routeLabel = routeLabel(pullRes.mode)
        val fromName = pullRes.fromDeviceName.ifBlank { target.name }

        when (pullRes.kind) {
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
                    fromDeviceId = pullRes.fromDeviceId.ifBlank { target.deviceId },
                    fromDeviceName = fromName,
                    kind = "text",
                    filename = pullRes.filename.ifBlank { "clipboard.txt" },
                    mimeType = pullRes.mimeType.ifBlank { "text/plain; charset=utf-8" },
                    size = pullRes.body.size.toLong(),
                    mode = pullRes.mode,
                    syncSource = "clipboard"
                )
                // Always write to clipboard on explicit user pull (clear echo guard dedup first).
                EchoGuard.resetForTest()
                val outcome = AirClipReceiverSink.receiveStream(
                    context = context.applicationContext,
                    prefs = prefs,
                    meta = incoming,
                    inputStream = ByteArrayInputStream(pullRes.body),
                    postNotification = postNotification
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
                    fromDeviceId = pullRes.fromDeviceId.ifBlank { target.deviceId },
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

    fun pushToComputer(
        context: Context,
        prefs: AirClipPrefs,
        localClipboardText: String?,
        localClipboardUri: Uri? = null,
        preferredTargetId: String? = null
    ): ClipboardActionOutcome {
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                message = "请先打开 AirClip 完成配对配置",
                error = "未配置配对信息"
            )
        }

        val text = localClipboardText.orEmpty()
        val hasImageUri = localClipboardUri != null && isImageUri(context, localClipboardUri)
        if (text.isBlank() && !hasImageUri) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "empty",
                message = "手机剪贴板为空（无文本或图片）",
                error = "手机剪贴板为空"
            )
        }

        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId)
        if (resolved == null) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                message = "未发现可用电脑，请确认电脑端 AirClip 已启动",
                error = "未发现可用电脑"
            )
        }

        val (target, lanAddr) = resolved
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(8)}"

        if (hasImageUri && localClipboardUri != null) {
            return pushClipboardImageUri(context, prefs, config, target, lanAddr, localClipboardUri, batchId, startMs)
        }

        val (bytes, streamProvider) = AirClipNet.streamTextBytes(text)
        val req = PushItemRequest(
            fromDeviceId = config.deviceId,
            fromDeviceName = config.deviceName,
            toDeviceId = target.deviceId,
            batchId = batchId,
            batchIndex = 0,
            batchTotal = 1,
            kind = "text",
            filename = "clipboard.txt",
            mimeType = "text/plain; charset=utf-8",
            size = bytes.size.toLong(),
            syncSource = "clipboard"
        )

        var res = if (lanAddr != null) {
            AirClipNet.streamPushLan(lanAddr, target.lanCertFp, config.token, req, streamProvider) {}
        } else {
            AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }

        if (!res.ok && lanAddr != null && res.networkFailure && config.normalizedServerUrl().isNotEmpty()) {
            res = AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }

        val durationMs = (System.currentTimeMillis() - startMs).coerceAtLeast(1L)
        val preview = if (text.length > 4000) text.substring(0, 4000) else text
        val snippet = text.replace("\r", " ").replace("\n", " ").trim().let {
            if (it.length > 42) it.substring(0, 42) + "…" else it
        }

        if (res.ok) {
            EchoGuard.recordLocalPushedClipboard(text, prefs)
            prefs.appendHistory(
                TransferHistoryEntry(
                    id = batchId,
                    timestamp = System.currentTimeMillis(),
                    targetId = target.deviceId,
                    targetName = target.name,
                    route = res.mode,
                    fileCount = 1,
                    totalBytes = bytes.size.toLong(),
                    primaryKind = "text",
                    summary = snippet,
                    error = null,
                    durationMs = durationMs,
                    direction = "sent",
                    syncSource = "clipboard",
                    textPreview = preview,
                    savedUri = null
                )
            )
            AirClipReceiverSink.broadcastHistoryUpdated(context)
            val label = routeLabel(res.mode)
            return ClipboardActionOutcome(
                ok = true,
                direction = "push",
                kind = "text",
                mode = res.mode,
                targetName = target.name,
                textPreview = preview,
                message = "已发送手机剪贴板到 ${target.name}（$label）"
            )
        } else {
            val errMsg = res.errorMessage ?: "发送剪贴板失败"
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                targetName = target.name,
                message = errMsg,
                error = errMsg
            )
        }
    }

    private fun pushClipboardImageUri(
        context: Context,
        prefs: AirClipPrefs,
        config: AirClipConfig,
        target: DeviceInfo,
        lanAddr: String?,
        uri: Uri,
        batchId: String,
        startMs: Long
    ): ClipboardActionOutcome {
        val resolver = context.contentResolver
        val mime = resolver.getType(uri)?.ifBlank { "image/png" } ?: "image/png"
        var filename = "clipboard_${System.currentTimeMillis()}.png"
        var size = -1L
        runCatching {
            resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
                if (c.moveToFirst()) {
                    val nameIdx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    val sizeIdx = c.getColumnIndex(OpenableColumns.SIZE)
                    if (nameIdx >= 0) c.getString(nameIdx)?.takeIf { it.isNotBlank() }?.let { filename = it }
                    if (sizeIdx >= 0 && !c.isNull(sizeIdx)) size = c.getLong(sizeIdx)
                }
            }
        }
        val streamProvider: () -> InputStream = {
            resolver.openInputStream(uri) ?: throw IllegalStateException("无法读取剪贴板图片")
        }
        val req = PushItemRequest(
            fromDeviceId = config.deviceId,
            fromDeviceName = config.deviceName,
            toDeviceId = target.deviceId,
            batchId = batchId,
            batchIndex = 0,
            batchTotal = 1,
            kind = "image",
            filename = filename,
            mimeType = mime,
            size = size,
            syncSource = "clipboard"
        )
        var res = if (lanAddr != null) {
            AirClipNet.streamPushLan(lanAddr, target.lanCertFp, config.token, req, streamProvider) {}
        } else {
            AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }
        if (!res.ok && lanAddr != null && res.networkFailure && config.normalizedServerUrl().isNotEmpty()) {
            res = AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }
        val durationMs = (System.currentTimeMillis() - startMs).coerceAtLeast(1L)
        return if (res.ok) {
            prefs.appendHistory(
                TransferHistoryEntry(
                    id = batchId,
                    timestamp = System.currentTimeMillis(),
                    targetId = target.deviceId,
                    targetName = target.name,
                    route = res.mode,
                    fileCount = 1,
                    totalBytes = res.bytesTransferred.coerceAtLeast(0L),
                    primaryKind = "image",
                    summary = filename,
                    error = null,
                    durationMs = durationMs,
                    direction = "sent",
                    syncSource = "clipboard",
                    textPreview = null,
                    savedUri = uri.toString()
                )
            )
            AirClipReceiverSink.broadcastHistoryUpdated(context)
            ClipboardActionOutcome(
                ok = true,
                direction = "push",
                kind = "image",
                mode = res.mode,
                targetName = target.name,
                message = "已发送剪贴板图片到 ${target.name}（${routeLabel(res.mode)}）"
            )
        } else {
            val errMsg = res.errorMessage ?: "发送剪贴板图片失败"
            ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                targetName = target.name,
                message = errMsg,
                error = errMsg
            )
        }
    }

    private fun isImageUri(context: Context, uri: Uri): Boolean {
        val mime = runCatching { context.contentResolver.getType(uri) }.getOrNull().orEmpty()
        return mime.startsWith("image/", ignoreCase = true)
    }

    private fun routeLabel(mode: String): String = when (mode) {
        "lan" -> "局域网直连"
        "p2p" -> "P2P 国内直连"
        "stream" -> "公网实时"
        "offline" -> "离线暂存"
        else -> "已完成"
    }

    fun resolveTargetAndRoute(
        config: AirClipConfig,
        prefs: AirClipPrefs,
        preferredTargetId: String?
    ): Pair<DeviceInfo, String?>? {
        var remoteDevices = prefs.getRemoteDevices()
        if (config.normalizedServerUrl().isNotEmpty() && config.token.isNotBlank()) {
            val reg = AirClipNet.registerAndFetchDevices(config, timeoutMs = 2500)
            if (reg.isSuccess) {
                val prevById = remoteDevices.associateBy { it.deviceId }
                val fresh = reg.getOrThrow().first
                    .filter { it.deviceId != config.deviceId }
                    .map { d ->
                        val prev = prevById[d.deviceId]
                        d.copy(
                            lanAddrs = (d.lanAddrs + (prev?.lanAddrs ?: emptyList())).distinct(),
                            lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() }
                        )
                    }
                if (fresh.isNotEmpty()) {
                    remoteDevices = fresh
                    prefs.saveCachedDevices(fresh)
                }
            }
        }

        var target = pickTarget(remoteDevices, preferredTargetId, config.defaultTargetId)

        if (target == null || target.lanAddrs.isEmpty() || target.lanCertFp.length != 64) {
            val udpDevices = AirClipNet.discoverLanViaUdp(config.token, timeoutMs = 550)
                .filter { it.deviceId != config.deviceId }
            if (udpDevices.isNotEmpty()) {
                val mergedMap = LinkedHashMap<String, DeviceInfo>()
                remoteDevices.forEach { mergedMap[it.deviceId] = it }
                udpDevices.forEach { u ->
                    val existing = mergedMap[u.deviceId]
                    mergedMap[u.deviceId] = if (existing != null) {
                        existing.copy(
                            online = true,
                            lanAddrs = (u.lanAddrs + existing.lanAddrs).distinct(),
                            lanCertFp = u.lanCertFp.ifBlank { existing.lanCertFp }
                        )
                    } else u
                }
                remoteDevices = mergedMap.values.toList()
                prefs.saveCachedDevices(remoteDevices)
                target = pickTarget(remoteDevices, preferredTargetId, config.defaultTargetId)
            }
        }

        val chosen = target ?: return null

        val candidateAddrs = buildList {
            if (chosen.bestLanAddr.isNotBlank()) add(chosen.bestLanAddr)
            addAll(chosen.lanAddrs)
            if (config.manualLanAddr.isNotBlank()) add(config.manualLanAddr)
        }.distinct()

        val lanProbe = if (candidateAddrs.isNotEmpty() && chosen.lanCertFp.length == 64) {
            AirClipNet.probeLanAddresses(
                lanAddrs = candidateAddrs,
                certFp = chosen.lanCertFp,
                token = config.token,
                expectedDeviceId = chosen.deviceId,
                timeoutMs = config.lanProbeTimeoutMs
            )
        } else {
            null
        }

        return Pair(chosen, lanProbe?.addr)
    }

    private fun pickTarget(
        devices: List<DeviceInfo>,
        preferredId: String?,
        defaultId: String
    ): DeviceInfo? {
        if (devices.isEmpty()) return null
        if (!preferredId.isNullOrBlank()) {
            devices.firstOrNull { it.deviceId == preferredId }?.let { return it }
        }
        if (defaultId.isNotBlank()) {
            devices.firstOrNull { it.deviceId == defaultId }?.let { return it }
        }
        return devices.firstOrNull { it.online } ?: devices.first()
    }
}
