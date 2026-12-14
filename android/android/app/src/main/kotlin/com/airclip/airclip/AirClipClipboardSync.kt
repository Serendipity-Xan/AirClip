package com.airclip.airclip

import android.content.Context

data class ClipboardSyncOutcome(
    val ok: Boolean,
    val pushed: Boolean,
    val pushedMode: String? = null,
    val pushedTargetName: String? = null,
    val pulledCount: Int = 0,
    val pulledTextCount: Int = 0,
    val pulledFileCount: Int = 0,
    val skippedReason: String? = null,
    val message: String,
    val error: String? = null
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "ok" to ok,
        "pushed" to pushed,
        "pushed_mode" to pushedMode,
        "pushed_target_name" to pushedTargetName,
        "pulled_count" to pulledCount,
        "pulled_text_count" to pulledTextCount,
        "pulled_file_count" to pulledFileCount,
        "skipped_reason" to skippedReason,
        "message" to message,
        "error" to error
    )
}

/**
 * Shared low-power bidirectional clipboard sync logic used by:
 *  - Quick Settings Tile -> ClipboardQuickSyncActivity -> UploadForegroundService
 *  - Dashboard 1-tap "同步剪贴板" button
 *  - App foreground resume auto-sync (`autoSyncClipboardOnResume`)
 */
object AirClipClipboardSync {

    fun performSync(
        context: Context,
        prefs: AirClipPrefs,
        localClipboardText: String?,
        preferredTargetId: String?,
        isAutoResume: Boolean,
        postReceiveNotifications: Boolean = true
    ): ClipboardSyncOutcome {
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            return ClipboardSyncOutcome(
                ok = false,
                pushed = false,
                message = "请先打开 AirClip 完成配对配置",
                error = "未配置服务器或密钥"
            )
        }
        if (!config.clipboardSyncEnabled) {
            return ClipboardSyncOutcome(
                ok = false,
                pushed = false,
                skippedReason = "disabled",
                message = "实时接收与剪贴板同步未开启",
                error = "请先开启「实时接收与剪贴板同步」"
            )
        }

        EchoGuard.ensureHydrated(prefs)

        // 1. Pull pending offline items from VPS first (coalesced so only latest clipboard item applies)
        val pullSummary = if (config.normalizedServerUrl().isNotEmpty()) {
            AirClipNet.pullPendingItems(
                context = context,
                prefs = prefs,
                postNotification = postReceiveNotifications
            )
        } else {
            PullPendingSummary(ok = true, pulledCount = 0, textCount = 0, fileCount = 0)
        }

        val text = localClipboardText.orEmpty()
        // Strictly incremental sync: push ONLY if clipboard text genuinely changed since last synced state
        val shouldPush = when {
            text.isBlank() -> false
            pullSummary.textCount > 0 -> false // PC just delivered newer clipboard text
            else -> EchoGuard.shouldPushIncremental(text, prefs = prefs)
        }

        if (!shouldPush) {
            val msg = when {
                pullSummary.pulledCount > 0 && pullSummary.textCount > 0 && pullSummary.fileCount > 0 ->
                    "已增量同步 ${pullSummary.textCount} 条最新剪贴板与 ${pullSummary.fileCount} 个文件"
                pullSummary.textCount > 0 ->
                    "已同步 PC 最新剪贴板到本机"
                pullSummary.fileCount > 0 ->
                    "已接收 ${pullSummary.fileCount} 个离线文件"
                text.isNotBlank() && EchoGuard.isRemoteEcho(text, prefs = prefs) ->
                    "剪贴板已是最新（防回声跳过）"
                text.isNotBlank() && EchoGuard.isAlreadySynced(text, prefs = prefs) ->
                    "剪贴板无新增变化（已跳过）"
                else ->
                    "剪贴板已是最新"
            }
            return ClipboardSyncOutcome(
                ok = pullSummary.ok || pullSummary.pulledCount > 0,
                pushed = false,
                pulledCount = pullSummary.pulledCount,
                pulledTextCount = pullSummary.textCount,
                pulledFileCount = pullSummary.fileCount,
                skippedReason = if (text.isBlank()) "empty" else "unchanged_or_echo",
                message = msg,
                error = if (pullSummary.pulledCount == 0 && !pullSummary.ok) pullSummary.error else null
            )
        }

        // 2. Push changed local clipboard text to target PC (LAN-first -> Relay fallback)
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(8)}"
        val resolved = resolveTargetAndRoute(config, prefs, preferredTargetId)
        if (resolved == null) {
            val msg = if (pullSummary.pulledCount > 0) {
                "已拉取 ${pullSummary.pulledCount} 项，但未找到可推送的电脑设备"
            } else {
                "未找到可用的目标电脑设备"
            }
            return ClipboardSyncOutcome(
                ok = pullSummary.pulledCount > 0,
                pushed = false,
                pulledCount = pullSummary.pulledCount,
                pulledTextCount = pullSummary.textCount,
                pulledFileCount = pullSummary.fileCount,
                message = msg,
                error = "未找到可用的目标设备"
            )
        }

        val (target, lanAddr) = resolved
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
            val entry = TransferHistoryEntry(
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
            prefs.appendHistory(entry)
            AirClipReceiverSink.broadcastHistoryUpdated(context)

            val routeLabel = when (res.mode) {
                "lan" -> "局域网直连"
                "p2p" -> "P2P 国内直连"
                "stream" -> "公网流式"
                "offline" -> "离线暂存"
                else -> "已同步"
            }
            val msg = if (pullSummary.pulledCount > 0) {
                "已同步剪贴板到 ${target.name}（$routeLabel），并接收 ${pullSummary.pulledCount} 项"
            } else {
                "已同步剪贴板到 ${target.name}（$routeLabel）"
            }
            return ClipboardSyncOutcome(
                ok = true,
                pushed = true,
                pushedMode = res.mode,
                pushedTargetName = target.name,
                pulledCount = pullSummary.pulledCount,
                pulledTextCount = pullSummary.textCount,
                pulledFileCount = pullSummary.fileCount,
                message = msg
            )
        } else {
            val errMsg = res.errorMessage ?: "同步剪贴板失败"
            if (!isAutoResume) {
                val entry = TransferHistoryEntry(
                    id = batchId,
                    timestamp = System.currentTimeMillis(),
                    targetId = target.deviceId,
                    targetName = target.name,
                    route = "failed",
                    fileCount = 1,
                    totalBytes = bytes.size.toLong(),
                    primaryKind = "text",
                    summary = snippet,
                    error = errMsg,
                    durationMs = durationMs,
                    direction = "sent",
                    syncSource = "clipboard",
                    textPreview = preview,
                    savedUri = null
                )
                prefs.appendHistory(entry)
                AirClipReceiverSink.broadcastHistoryUpdated(context)
            }
            return ClipboardSyncOutcome(
                ok = false,
                pushed = false,
                pulledCount = pullSummary.pulledCount,
                pulledTextCount = pullSummary.textCount,
                pulledFileCount = pullSummary.fileCount,
                message = errMsg,
                error = errMsg
            )
        }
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
