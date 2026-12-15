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
        var config = prefs.loadConfig()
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

        val useLan = config.effectiveLanEnabled

        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId)
        config = prefs.loadConfig()
        val serverBase = config.normalizedServerUrl()

        if (resolved == null) {
            if (config.effectiveVpsEnabled && (preferredTargetId.isNullOrBlank() || config.allowed(preferredTargetId) and RELAY != 0)) {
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
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "未发现可用电脑，请确认电脑端 AirClip 已启动"
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "pull",
                kind = "error",
                message = errMsg,
                error = errMsg
            )
        }

        val (target, lanAddr) = resolved
        val allowed=config.allowed(target.deviceId)
        if(allowed==0) return ClipboardActionOutcome(false,"pull",message="当前通道需要连接服务器，请启用局域网或重新连接服务器")
        val useVps = allowed and (DIRECT or RELAY) != 0
        var pullRes: AirClipNet.ClipboardPullHttpResult? = null

        // 1. Tier 1: LAN direct live clipboard read (zero server hop, ~20ms)
        if (useLan && lanAddr != null && target.lanCertFp.length == 64) {
            val lanTry = AirClipNet.pullClipboardLan(lanAddr, target.lanCertFp, config.token,fromId=config.deviceId)
            if (lanTry.ok) {
                pullRes = lanTry
            } else if (!useVps) {
                pullRes = lanTry
            }
        }

        // 2. Tier 2: WAN live clipboard pull via VPS WebSocket -> HTTP memory handoff
        if (pullRes == null && useVps) {
            pullRes = AirClipNet.pullClipboardRelay(
                serverUrl = serverBase,
                token = config.token,
                fromDeviceId = config.deviceId,
                toDeviceId = target.deviceId,
                allowContent = allowed and RELAY != 0
            )
        }

        if (pullRes == null || !pullRes.ok) {
            // 3. Fallback when PC is offline: check VPS offline inbox for any manually sent clipboard/file
            if (allowed and RELAY != 0) {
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
                !config.allowVps -> "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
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
        var config = prefs.loadConfig()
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

        val isForceVpsMissingServer = config.routes.isEmpty() && !config.allowLan && config.allowVps && config.serverUrl.isBlank()
        if (isForceVpsMissingServer) {
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                message = "强制 VPS 模式需要先配置服务器地址",
                error = "强制 VPS 模式需要先配置服务器地址"
            )
        }

        val useLan = config.effectiveLanEnabled

        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId)
        config = prefs.loadConfig()
        if (resolved == null) {
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "未发现可用电脑，请确认电脑端 AirClip 已启动"
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                message = errMsg,
                error = errMsg
            )
        }

        val (target, lanAddr) = resolved
        val useVps=config.allowed(target.deviceId) and (DIRECT or RELAY)!=0
        if(config.allowed(target.deviceId)==0) return ClipboardActionOutcome(false,"push",message="当前通道需要连接服务器，请启用局域网或重新连接服务器")
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(8)}"

        if (hasImageUri) {
            return pushClipboardImageUri(context, prefs, config, target, lanAddr, localClipboardUri, batchId, startMs)
        }

        if (!useVps && (!useLan || lanAddr == null)) {
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "纯局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi 且电脑端 AirClip 正在运行"
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                targetName = target.name,
                message = errMsg,
                error = errMsg
            )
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

        val res = Routes.sendSingle(prefs, target, lanAddr, req, streamProvider)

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
            val errMsg = if (!config.allowVps && res.networkFailure) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                res.errorMessage ?: "发送剪贴板失败"
            }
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
        val useVps=config.allowed(target.deviceId) and (DIRECT or RELAY)!=0
        val useLan = config.effectiveLanEnabled
        if (!useVps && (!useLan || lanAddr == null)) {
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "纯局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi 且电脑端 AirClip 正在运行"
            }
            return ClipboardActionOutcome(
                ok = false,
                direction = "push",
                kind = "error",
                targetName = target.name,
                message = errMsg,
                error = errMsg
            )
        }

        val res = Routes.sendSingle(prefs, target, lanAddr, req, streamProvider)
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
            val errMsg = if (!config.allowVps && res.networkFailure) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                res.errorMessage ?: "发送剪贴板图片失败"
            }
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
    ): Triple<DeviceInfo, String?, Boolean>? {
        var vpsFresh = false
        val isForceVpsMissingServer = config.routes.isEmpty() && !config.allowLan && config.allowVps && config.serverUrl.isBlank()
        val useVps = config.effectiveVpsEnabled
        val useLan = !isForceVpsMissingServer && config.effectiveLanEnabled

        var remoteDevices = prefs.getRemoteDevices()
        if (useVps && config.token.isNotBlank()) {
            val reg = AirClipNet.registerAndFetchDevices(config, timeoutMs = 2500)
            if (reg.isSuccess) {
                vpsFresh = true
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
                    prefs.saveCachedDevices(fresh)
                    remoteDevices = prefs.getRemoteDevices()
                }
            }
        }

        Routes.syncServer(prefs)
        var target = pickTarget(prefs.candidates(remoteDevices,config), preferredTargetId, config.defaultTargetId)

        if (useLan && (target == null || target.lanAddrs.isEmpty() || target.lanCertFp.length != 64)) {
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
                target = pickTarget(prefs.candidates(remoteDevices,config), preferredTargetId, config.defaultTargetId)
            }
        }

        val chosen = target ?: return null


        val candidateAddrs = buildList {
            if (chosen.bestLanAddr.isNotBlank()) add(chosen.bestLanAddr)
            addAll(chosen.lanAddrs)
            remove(config.manual(chosen.deviceId))
        }.distinct()

        var activeChosen = chosen
        var lanProbe = if (candidateAddrs.isNotEmpty() && activeChosen.lanCertFp.length == 64) {
            AirClipNet.probeLanAddresses(
                lanAddrs = candidateAddrs,
                certFp = activeChosen.lanCertFp,
                token = config.token,
                expectedDeviceId = activeChosen.deviceId,
                timeoutMs = config.lanProbeTimeoutMs
            )
        } else {
            null
        }

        if (lanProbe == null && !useVps && config.token.isNotBlank()) {
            val freshUdp = AirClipNet.discoverLanViaUdp(config.token, timeoutMs = 600)
                .filter { it.deviceId != config.deviceId }
            if (freshUdp.isNotEmpty()) {
                val mergedMap = LinkedHashMap<String, DeviceInfo>()
                remoteDevices.forEach { mergedMap[it.deviceId] = it }
                freshUdp.forEach { u ->
                    val existing = mergedMap[u.deviceId]
                    mergedMap[u.deviceId] = if (existing != null) {
                        existing.copy(
                            online = true,
                            lanAddrs = (u.lanAddrs + existing.lanAddrs).distinct(),
                            lanCertFp = u.lanCertFp.ifBlank { existing.lanCertFp },
                            lastSeen = u.lastSeen
                        )
                    } else u
                }
                val updatedList = mergedMap.values.toList()
                prefs.saveCachedDevices(updatedList)
                val refreshed = pickTarget(prefs.candidates(updatedList,config), preferredTargetId, config.defaultTargetId)
                if (refreshed != null && refreshed.lanCertFp.length == 64 && refreshed.lanAddrs.isNotEmpty()) {
                    activeChosen = refreshed
                    lanProbe = AirClipNet.probeLanAddresses(
                        lanAddrs = refreshed.lanAddrs,
                        certFp = refreshed.lanCertFp,
                        token = config.token,
                        expectedDeviceId = refreshed.deviceId,
                        timeoutMs = config.lanProbeTimeoutMs
                    )
                }
            }
        }

        if(lanProbe==null) lanProbe=AirClipNet.probeLanAddresses(listOf(config.manual(chosen.deviceId)),activeChosen.lanCertFp,config.token,chosen.deviceId,config.lanProbeTimeoutMs)
        val addr = lanProbe?.addr
        if (addr != null) Routes.syncLan(prefs, activeChosen, addr)
        val fresh = prefs.loadConfig()
        if (fresh.token != config.token) return null
        return Triple(activeChosen, addr?.takeIf { fresh.allowed(activeChosen.deviceId) and LAN != 0 }, vpsFresh)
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
