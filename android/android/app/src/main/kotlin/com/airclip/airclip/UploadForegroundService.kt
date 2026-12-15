package com.airclip.airclip

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import android.widget.Toast
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import java.io.IOException
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.Future
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

class UploadForegroundService : Service() {

    private val worker = Executors.newSingleThreadExecutor()
    private val mainHandler = Handler(Looper.getMainLooper())
    private val pendingJobs = AtomicInteger(0)
    @Volatile
    private var lastStartId: Int = 0
    private lateinit var notificationManager: NotificationManager
    private lateinit var prefs: AirClipPrefs

    override fun onCreate() {
        super.onCreate()
        prefs = AirClipPrefs(this)
        notificationManager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        ensureNotificationChannels()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        lastStartId = startId
        ensureForeground("正在准备发送...", null, 0, 0, true)

        if (intent == null) {
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        val targetDeviceId = intent.getStringExtra(EXTRA_TARGET_DEVICE_ID)?.trim().orEmpty().ifBlank { null }
        val syncSource = intent.getStringExtra(EXTRA_SYNC_SOURCE)?.trim().orEmpty().ifBlank { "share" }

        if (intent.action == ACTION_CLIPBOARD_PULL) {
            pendingJobs.incrementAndGet()
            worker.execute {
                try {
                    updateProgressNotification(
                        title = "AirClip 获取电脑剪贴板",
                        subtitle = "正在读取电脑最新剪贴板...",
                        progress = 0,
                        max = 100,
                        indeterminate = true
                    )
                    val outcome = AirClipClipboardSync.pullFromComputer(
                        context = applicationContext,
                        prefs = prefs,
                        preferredTargetId = targetDeviceId,
                        postNotification = true
                    )
                    val toastText = if (outcome.ok) outcome.message else (outcome.error ?: outcome.message)
                    mainHandler.post {
                        Toast.makeText(applicationContext, toastText, Toast.LENGTH_SHORT).show()
                    }
                } catch (e: Exception) {
                    mainHandler.post {
                        Toast.makeText(applicationContext, e.message ?: "获取电脑剪贴板失败", Toast.LENGTH_SHORT).show()
                    }
                } finally {
                    if (pendingJobs.decrementAndGet() <= 0) {
                        finishService()
                    }
                }
            }
            return START_NOT_STICKY
        }

        if (intent.action == ACTION_CLIPBOARD_PUSH) {
            val clipText = intent.getStringExtra(EXTRA_TEXT)
            val clipUris = extractUrisFromIntent(intent)
            val clipUri = clipUris.firstOrNull()
            pendingJobs.incrementAndGet()
            worker.execute {
                try {
                    updateProgressNotification(
                        title = "AirClip 发送手机剪贴板",
                        subtitle = "正在发送到电脑剪贴板...",
                        progress = 0,
                        max = 100,
                        indeterminate = true
                    )
                    val outcome = AirClipClipboardSync.pushToComputer(
                        context = applicationContext,
                        prefs = prefs,
                        localClipboardText = clipText,
                        localClipboardUri = clipUri,
                        preferredTargetId = targetDeviceId
                    )
                    val toastText = if (outcome.ok) outcome.message else (outcome.error ?: outcome.message)
                    mainHandler.post {
                        Toast.makeText(applicationContext, toastText, Toast.LENGTH_SHORT).show()
                    }
                } catch (e: Exception) {
                    mainHandler.post {
                        Toast.makeText(applicationContext, e.message ?: "发送手机剪贴板失败", Toast.LENGTH_SHORT).show()
                    }
                } finally {
                    if (pendingJobs.decrementAndGet() <= 0) {
                        finishService()
                    }
                }
            }
            return START_NOT_STICKY
        }

        val textPayload = intent.getStringExtra(EXTRA_TEXT)
        val uriList = extractUrisFromIntent(intent)

        if (textPayload == null && uriList.isEmpty()) {
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        pendingJobs.incrementAndGet()
        worker.execute {
            try {
                if (textPayload != null) {
                    processTextJob(textPayload, targetDeviceId, syncSource)
                } else {
                    processUrisJob(uriList, targetDeviceId)
                }
            } catch (e: Exception) {
                postResultNotification(
                    title = "AirClip 发送失败",
                    message = e.message ?: "发生未知错误",
                    isError = true
                )
            } finally {
                if (pendingJobs.decrementAndGet() <= 0) {
                    finishService()
                }
            }
        }

        return START_NOT_STICKY
    }

    override fun onDestroy() {
        worker.shutdownNow()
        super.onDestroy()
    }

    private fun finishService() {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                stopForeground(STOP_FOREGROUND_REMOVE)
            } else {
                @Suppress("DEPRECATION")
                stopForeground(true)
            }
        } catch (_: Exception) {
        }
        stopSelf(lastStartId)
    }

    private fun processTextJob(text: String, preferredTargetId: String?, syncSource: String = "share") {
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(8)}"
        val textPreview = if (text.length > 4000) text.substring(0, 4000) else text
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = "",
                targetName = "未配置",
                fileCount = 1,
                totalBytes = text.toByteArray(Charsets.UTF_8).size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = "请先打开 AirClip 完成配对配置",
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
            return
        }

        val resolved = resolveTargetAndRoute(config, preferredTargetId)
        if (resolved == null) {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = "目标设备",
                fileCount = 1,
                totalBytes = text.toByteArray(Charsets.UTF_8).size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = "未找到可用的目标设备，请先在电脑端启动 AirClip",
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
            return
        }

        val (target, lanAddr, _) = resolved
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
            syncSource = syncSource
        )

        val routeLabel = if (lanAddr != null) "局域网直连" else "公网中转"
        updateProgressNotification(
            title = "正在发送到 ${target.name}",
            subtitle = "$routeLabel · 文本剪贴板",
            progress = 0,
            max = 100,
            indeterminate = true
        )

        var res = if (lanAddr != null) {
            AirClipNet.streamPushLan(lanAddr, target.lanCertFp, config.token, req, streamProvider) {}
        } else {
            AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }

        if (!res.ok && lanAddr != null && res.networkFailure && config.normalizedServerUrl().isNotEmpty()) {
            updateProgressNotification(
                title = "正在发送到 ${target.name}",
                subtitle = "公网中转 · 局域网回退中",
                progress = 0,
                max = 100,
                indeterminate = true
            )
            res = AirClipNet.streamPushRelay(config.normalizedServerUrl(), config.token, req, streamProvider) {}
        }

        val durationMs = System.currentTimeMillis() - startMs
        if (res.ok) {
            if (syncSource == "clipboard") {
                EchoGuard.recordLocalPushedClipboard(text, prefs)
            }
            val entry = TransferHistoryEntry(
                id = batchId,
                timestamp = System.currentTimeMillis(),
                targetId = target.deviceId,
                targetName = target.name,
                route = res.mode,
                fileCount = 1,
                totalBytes = bytes.size.toLong(),
                primaryKind = "text",
                summary = snippetText(text),
                error = null,
                durationMs = durationMs,
                direction = "sent",
                syncSource = syncSource,
                textPreview = textPreview,
                savedUri = null
            )
            prefs.appendHistory(entry)
            broadcastUpdate()
            postResultNotification(
                title = "已发送文本到 ${target.name}",
                message = "${routeDisplayName(res.mode)} · ${snippetText(text)}",
                isError = false
            )
        } else {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = target.deviceId,
                targetName = target.name,
                fileCount = 1,
                totalBytes = bytes.size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = res.errorMessage ?: "发送文本失败",
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
        }
    }

    private fun processUrisJob(uris: List<Uri>, preferredTargetId: String?) {
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(8)}"
        val config = prefs.loadConfig()
        val metas = uris.mapIndexed { idx, uri -> inspectUri(uri, idx) }
        val knownTotalBytes = metas.sumOf { if (it.size > 0) it.size else 0L }
        val primaryKind = choosePrimaryKind(metas)
        val batchSummary = buildBatchSummary(metas)

        if (!config.isConfigured) {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = "",
                targetName = "未配置",
                fileCount = metas.size,
                totalBytes = knownTotalBytes,
                kind = primaryKind,
                summary = batchSummary,
                error = "请先打开 AirClip 完成配对配置",
                startMs = startMs
            )
            return
        }

        updateProgressNotification(
            title = "AirClip 正在连接目标设备",
            subtitle = "正在并发探测局域网通道...",
            progress = 0,
            max = 100,
            indeterminate = true
        )

        val resolved = resolveTargetAndRoute(config, preferredTargetId)
        if (resolved == null) {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = "目标设备",
                fileCount = metas.size,
                totalBytes = knownTotalBytes,
                kind = primaryKind,
                summary = batchSummary,
                error = "未找到可用的目标设备，请先在电脑端启动 AirClip",
                startMs = startMs
            )
            return
        }

        val (target, initialLanAddr, vpsFresh) = resolved
        val notifyLock = Any()
        var lastNotifyTime = 0L
        var lastSpeedTime = System.currentTimeMillis()
        var lastSpeedBytes = 0L
        var smoothedMbps = 0.0
        val perItemProgress = ConcurrentHashMap<Int, Long>()

        fun notifyBatchProgress(routeTag: String, currentItemNumber: Int) {
            synchronized(notifyLock) {
                val now = System.currentTimeMillis()
                if (now - lastNotifyTime < 300L) return
                var currentTotal = 0L
                for (v in perItemProgress.values) {
                    currentTotal += v
                }
                val dtSec = ((now - lastSpeedTime).coerceAtLeast(1L)) / 1000.0
                val deltaBytes = (currentTotal - lastSpeedBytes).coerceAtLeast(0L)
                if (dtSec >= 0.25) {
                    val instantMbps = (deltaBytes / (1024.0 * 1024.0)) / dtSec
                    smoothedMbps = if (smoothedMbps == 0.0) instantMbps else (smoothedMbps * 0.4 + instantMbps * 0.6)
                    lastSpeedTime = now
                    lastSpeedBytes = currentTotal
                }
                lastNotifyTime = now

                val speedStr = formatSpeed(smoothedMbps)
                val percent = if (knownTotalBytes > 0) {
                    ((currentTotal * 100L) / knownTotalBytes).toInt().coerceIn(0, 100)
                } else {
                    -1
                }
                val subtitle = buildString {
                    append(routeTag)
                    if (metas.size > 1) {
                        append(" · ${currentItemNumber.coerceIn(1, metas.size)}/${metas.size}")
                    }
                    if (percent >= 0) {
                        append(" · $percent%")
                    }
                    if (speedStr.isNotEmpty()) {
                        append(" · $speedStr")
                    }
                }
                updateProgressNotification(
                    title = "正在发送到 ${target.name}",
                    subtitle = subtitle,
                    progress = if (percent >= 0) percent else 0,
                    max = 100,
                    indeterminate = percent < 0
                )
            }
        }

        fun makeReq(index: Int, meta: UriMeta): PushItemRequest = PushItemRequest(
            fromDeviceId = config.deviceId,
            fromDeviceName = config.deviceName,
            toDeviceId = target.deviceId,
            batchId = batchId,
            batchIndex = index,
            batchTotal = metas.size,
            kind = meta.kind,
            filename = meta.filename,
            mimeType = meta.mimeType,
            size = meta.size
        )

        fun makeStreamProvider(meta: UriMeta): () -> java.io.InputStream = {
            contentResolver.openInputStream(meta.uri)
                ?: throw IOException("无法读取文件: ${meta.filename}")
        }

        var nextPendingIndex = 0
        var finalMode = if (initialLanAddr != null) "lan" else "stream"
        var transferredTotal = 0L

        // =====================================================================
        // Tier 1: LAN HTTPS Direct (300ms TLS cert-pinned probe passed)
        // =====================================================================
        if (initialLanAddr != null) {
            for (index in metas.indices) {
                val meta = metas[index]
                val req = makeReq(index, meta)
                val res = AirClipNet.streamPushLan(
                    lanAddr = initialLanAddr,
                    certFp = target.lanCertFp,
                    token = config.token,
                    req = req,
                    streamProvider = makeStreamProvider(meta),
                    onProgress = { sent ->
                        perItemProgress[index] = sent
                        notifyBatchProgress("局域网直连", index + 1)
                    }
                )
                if (res.ok) {
                    perItemProgress[index] = res.bytesTransferred
                    transferredTotal += res.bytesTransferred
                    finalMode = res.mode
                    nextPendingIndex = index + 1
                } else if (res.networkFailure && config.normalizedServerUrl().isNotEmpty()) {
                    // LAN dropped mid-batch -> reset current item progress and fall through to Tier 2/3
                    perItemProgress.remove(index)
                    break
                } else {
                    recordAndNotifyFailure(
                        batchId = batchId,
                        targetId = target.deviceId,
                        targetName = target.name,
                        fileCount = metas.size,
                        totalBytes = if (knownTotalBytes > 0) knownTotalBytes else transferredTotal,
                        kind = primaryKind,
                        summary = batchSummary,
                        error = res.errorMessage ?: "第 ${index + 1} 个文件发送失败",
                        startMs = startMs
                    )
                    return
                }
            }
        }

        // =====================================================================
        // Tier 2: P2P UDP 国内直连 (STUN + UDP Hole Punch + AES-256-GCM SACK)
        // Attempted when LAN is unavailable/dropped and target is online (or unknown)
        // =====================================================================
        val serverUrl = config.normalizedServerUrl()
        if (nextPendingIndex < metas.size && serverUrl.isNotEmpty() && (target.online || !vpsFresh)) {
            val remainingIndices = (nextPendingIndex until metas.size).toList()
            val p2pItems = remainingIndices.map { idx ->
                val meta = metas[idx]
                AirClipP2P.BatchItem(
                    req = makeReq(idx, meta),
                    streamProvider = makeStreamProvider(meta)
                )
            }

            updateProgressNotification(
                title = "正在发送到 ${target.name}",
                subtitle = "P2P 国内直连 · 正在建立直连隧道...",
                progress = 0,
                max = 100,
                indeterminate = true
            )

            val p2pRes = AirClipP2P.sendBatchOverP2P(
                serverUrl = serverUrl,
                token = config.token,
                fromDeviceId = config.deviceId,
                toDeviceId = target.deviceId,
                items = p2pItems,
                onStatus = { status ->
                    updateProgressNotification(
                        title = "正在发送到 ${target.name}",
                        subtitle = "P2P 国内直连 · $status",
                        progress = 0,
                        max = 100,
                        indeterminate = true
                    )
                },
                onItemProgress = { relIdx, bytesAcked ->
                    val globalIdx = remainingIndices[relIdx]
                    perItemProgress[globalIdx] = bytesAcked
                    notifyBatchProgress("P2P 国内直连", globalIdx + 1)
                }
            )

            if (p2pRes.ok) {
                transferredTotal += p2pRes.bytesTransferred
                finalMode = "p2p"
                nextPendingIndex = metas.size
            } else {
                // Keep any items already confirmed over P2P, clear incomplete item progress, fall through to Tier 3
                if (p2pRes.completedCount > 0) {
                    nextPendingIndex += p2pRes.completedCount
                    transferredTotal += p2pRes.bytesTransferred
                    finalMode = "p2p"
                }
                for (idx in nextPendingIndex until metas.size) {
                    perItemProgress.remove(idx)
                }
            }
        }

        // =====================================================================
        // Tier 3: VPS Multi-Stream Parallel Relay
        //  - Large files (> 512 KiB): 1 file at a time with 6-way parallel HTTP/1.1 multipart
        //  - Small/medium files (<= 512 KiB): up to 4 concurrent files on pooled OkHttpClient
        // =====================================================================
        if (nextPendingIndex < metas.size) {
            if (serverUrl.isEmpty()) {
                recordAndNotifyFailure(
                    batchId = batchId,
                    targetId = target.deviceId,
                    targetName = target.name,
                    fileCount = metas.size,
                    totalBytes = if (knownTotalBytes > 0) knownTotalBytes else transferredTotal,
                    kind = primaryKind,
                    summary = batchSummary,
                    error = "纯局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi 且电脑端 AirClip 正在运行",
                    startMs = startMs
                )
                return
            }

            updateProgressNotification(
                title = "正在发送到 ${target.name}",
                subtitle = "公网加速中转 · 准备并发通道...",
                progress = 0,
                max = 100,
                indeterminate = true
            )

            val maxThreads = config.relayMaxThreads.coerceIn(
                AirClipNet.MULTIPART_MIN_WORKERS,
                AirClipNet.MULTIPART_MAX_WORKERS
            )
            val remaining = (nextPendingIndex until metas.size).map { it to metas[it] }
            val smallBatch = remaining.filter { (_, m) ->
                !AirClipNet.shouldUseMultipart(m.size, maxThreads, m.kind)
            }
            val largeBatch = remaining.filter { (_, m) ->
                AirClipNet.shouldUseMultipart(m.size, maxThreads, m.kind)
            }

            val completedCounter = AtomicInteger(nextPendingIndex)
            val firstError = AtomicReference<PushItemResult?>(null)
            val tier3Bytes = java.util.concurrent.atomic.AtomicLong(0L)
            val tier3Mode = AtomicReference("stream")

            // 3A. Small/medium files (<= 2 MiB or 1-thread mode): single-stream push (up to 4 concurrent files)
            if (smallBatch.isNotEmpty()) {
                val fileConcurrency = smallBatch.size.coerceAtMost(maxThreads.coerceAtMost(4))
                if (fileConcurrency <= 1) {
                    for ((idx, meta) in smallBatch) {
                        if (firstError.get() != null) break
                        val res = AirClipNet.streamPushRelay(
                            serverUrl = serverUrl,
                            token = config.token,
                            req = makeReq(idx, meta),
                            streamProvider = makeStreamProvider(meta),
                            onProgress = { sent ->
                                perItemProgress[idx] = sent
                                notifyBatchProgress("公网加速中转", completedCounter.get() + 1)
                            }
                        )
                        if (res.ok) {
                            perItemProgress[idx] = res.bytesTransferred
                            tier3Bytes.addAndGet(res.bytesTransferred)
                            tier3Mode.set(res.mode)
                            completedCounter.incrementAndGet()
                        } else {
                            firstError.compareAndSet(null, res)
                            break
                        }
                    }
                } else {
                    val pool = Executors.newFixedThreadPool(fileConcurrency)
                    val futures = ArrayList<Future<*>>(smallBatch.size)
                    try {
                        for ((idx, meta) in smallBatch) {
                            futures.add(pool.submit {
                                if (firstError.get() != null) return@submit
                                val res = AirClipNet.streamPushRelay(
                                    serverUrl = serverUrl,
                                    token = config.token,
                                    req = makeReq(idx, meta),
                                    streamProvider = makeStreamProvider(meta),
                                    onProgress = { sent ->
                                        perItemProgress[idx] = sent
                                        notifyBatchProgress("公网加速中转", completedCounter.get() + 1)
                                    }
                                )
                                if (res.ok) {
                                    perItemProgress[idx] = res.bytesTransferred
                                    tier3Bytes.addAndGet(res.bytesTransferred)
                                    tier3Mode.set(res.mode)
                                    completedCounter.incrementAndGet()
                                } else {
                                    firstError.compareAndSet(null, res)
                                }
                            })
                        }
                        for (f in futures) {
                            if (firstError.get() != null) {
                                f.cancel(true)
                            } else {
                                runCatching { f.get() }
                            }
                        }
                    } finally {
                        pool.shutdownNow()
                    }
                }
            }

            // 3B. Large files (> 2 MiB & maxThreads > 1): 1 file at a time with adaptive parallel multipart
            if (firstError.get() == null) {
                for ((idx, meta) in largeBatch) {
                    val res = AirClipNet.streamPushRelayMultipart(
                        serverUrl = serverUrl,
                        token = config.token,
                        req = makeReq(idx, meta),
                        streamProvider = makeStreamProvider(meta),
                        maxWorkers = maxThreads,
                        onProgress = { sent ->
                            perItemProgress[idx] = sent
                            notifyBatchProgress("公网加速中转", completedCounter.get() + 1)
                        }
                    )
                    if (res.ok) {
                        perItemProgress[idx] = res.bytesTransferred
                        tier3Bytes.addAndGet(res.bytesTransferred)
                        tier3Mode.set(res.mode)
                        completedCounter.incrementAndGet()
                    } else {
                        firstError.compareAndSet(null, res)
                        break
                    }
                }
            }

            val err = firstError.get()
            if (err != null) {
                recordAndNotifyFailure(
                    batchId = batchId,
                    targetId = target.deviceId,
                    targetName = target.name,
                    fileCount = metas.size,
                    totalBytes = if (knownTotalBytes > 0) knownTotalBytes else (transferredTotal + tier3Bytes.get()),
                    kind = primaryKind,
                    summary = batchSummary,
                    error = err.errorMessage ?: "公网加速中转失败",
                    startMs = startMs
                )
                return
            }

            transferredTotal += tier3Bytes.get()
            finalMode = tier3Mode.get()
        }

        val durationMs = System.currentTimeMillis() - startMs
        val entry = TransferHistoryEntry(
            id = batchId,
            timestamp = System.currentTimeMillis(),
            targetId = target.deviceId,
            targetName = target.name,
            route = finalMode,
            fileCount = metas.size,
            totalBytes = transferredTotal,
            primaryKind = primaryKind,
            summary = batchSummary,
            error = null,
            durationMs = durationMs,
            direction = "sent",
            syncSource = "share"
        )
        prefs.appendHistory(entry)
        broadcastUpdate()

        val countLabel = if (metas.size == 1) metas[0].filename else "${metas.size} 个文件"
        val resultMsg = if (finalMode == "offline") {
            "目标电脑离线，已暂存服务器 · ${formatBytes(transferredTotal)}"
        } else {
            "${routeDisplayName(finalMode)} · ${formatBytes(transferredTotal)}"
        }
        postResultNotification(
            title = "已发送 $countLabel 到 ${target.name}",
            message = resultMsg,
            isError = false
        )
    }

    private data class ResolvedRoute(
        val target: DeviceInfo,
        val lanAddr: String?,
        val vpsFresh: Boolean
    )

    private fun resolveTargetAndRoute(
        config: AirClipConfig,
        preferredTargetId: String?
    ): ResolvedRoute? {
        // 1. Refresh from VPS quickly (2.5s timeout) so lan_addrs, lan_cert_fp & online status are fresh
        var remoteDevices = prefs.getRemoteDevices()
        var vpsFresh = false
        if (config.normalizedServerUrl().isNotEmpty() && config.token.isNotBlank()) {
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
                    remoteDevices = fresh
                    prefs.saveCachedDevices(fresh)
                }
            }
        }

        // 2. Pick candidate target
        var target = pickTarget(remoteDevices, preferredTargetId, config.defaultTargetId)

        // 3. If no target or target lacks LAN info, try UDP 18444 HMAC discovery fallback
        if (target == null || target.lanAddrs.isEmpty() || target.lanCertFp.length != 64) {
            val udpDevices = AirClipNet.discoverLanViaUdp(config.token, timeoutMs = 600)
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

        // 4. Concurrent 300ms (configurable) LAN HTTPS ping probe with SHA-256 cert pinning
        val candidateAddrs = buildList {
            if (chosen.bestLanAddr.isNotBlank()) add(chosen.bestLanAddr)
            addAll(chosen.lanAddrs)
            if (config.manualLanAddr.isNotBlank()) add(config.manualLanAddr)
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

        // 5. In pure-LAN mode (or when cached LAN IP became stale due to DHCP change),
        // actively run UDP 18444 discovery to locate the PC's fresh LAN IP and re-probe once.
        if (lanProbe == null && config.normalizedServerUrl().isEmpty() && config.token.isNotBlank()) {
            val freshUdp = AirClipNet.discoverLanViaUdp(config.token, timeoutMs = 650)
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
                val refreshed = pickTarget(updatedList, preferredTargetId, config.defaultTargetId)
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

        return ResolvedRoute(activeChosen, lanProbe?.addr, vpsFresh)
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

    private data class UriMeta(
        val uri: Uri,
        val filename: String,
        val mimeType: String,
        val size: Long,
        val kind: String
    )

    private fun inspectUri(uri: Uri, index: Int): UriMeta {
        var name: String? = null
        var size = -1L

        try {
            contentResolver.query(
                uri,
                arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE),
                null,
                null,
                null
            )?.use { cursor ->
                if (cursor.moveToFirst()) {
                    val nameIdx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    val sizeIdx = cursor.getColumnIndex(OpenableColumns.SIZE)
                    if (nameIdx >= 0) name = cursor.getString(nameIdx)
                    if (sizeIdx >= 0 && !cursor.isNull(sizeIdx)) size = cursor.getLong(sizeIdx)
                }
            }
        } catch (_: Exception) {
        }

        if (size < 0L) {
            try {
                contentResolver.openAssetFileDescriptor(uri, "r")?.use { afd ->
                    if (afd.length >= 0L) size = afd.length
                }
            } catch (_: Exception) {
            }
        }

        var mime = try {
            contentResolver.getType(uri)
        } catch (_: Exception) {
            null
        }.orEmpty()

        val safeName = name?.trim().orEmpty().ifBlank {
            val ext = MimeTypeMap.getSingleton().getExtensionFromMimeType(mime).orEmpty()
            val suffix = if (ext.isNotEmpty()) ".$ext" else ""
            "AirClip_${System.currentTimeMillis()}_${index + 1}$suffix"
        }

        if (mime.isBlank() || mime == "*/*") {
            val ext = safeName.substringAfterLast('.', "").lowercase(Locale.ROOT)
            mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "application/octet-stream"
        }

        val kind = when {
            mime.startsWith("image/", ignoreCase = true) -> "image"
            mime.startsWith("video/", ignoreCase = true) -> "video"
            else -> "file"
        }

        return UriMeta(
            uri = uri,
            filename = safeName,
            mimeType = mime,
            size = size,
            kind = kind
        )
    }

    private fun choosePrimaryKind(metas: List<UriMeta>): String {
        if (metas.isEmpty()) return "file"
        val kinds = metas.map { it.kind }.toSet()
        return if (kinds.size == 1) kinds.first() else "file"
    }

    private fun buildBatchSummary(metas: List<UriMeta>): String {
        if (metas.isEmpty()) return "空文件"
        if (metas.size == 1) return metas[0].filename
        val allImages = metas.all { it.kind == "image" }
        val allVideos = metas.all { it.kind == "video" }
        return when {
            allImages -> "${metas.size} 张图片 (${metas[0].filename} 等)"
            allVideos -> "${metas.size} 个视频 (${metas[0].filename} 等)"
            else -> "${metas.size} 个文件 (${metas[0].filename} 等)"
        }
    }

    private fun recordAndNotifyFailure(
        batchId: String,
        targetId: String,
        targetName: String,
        fileCount: Int,
        totalBytes: Long,
        kind: String,
        summary: String,
        error: String,
        startMs: Long,
        syncSource: String = "share",
        textPreview: String? = null
    ) {
        val entry = TransferHistoryEntry(
            id = batchId,
            timestamp = System.currentTimeMillis(),
            targetId = targetId,
            targetName = targetName,
            route = "failed",
            fileCount = fileCount,
            totalBytes = totalBytes,
            primaryKind = kind,
            summary = summary,
            error = error,
            durationMs = System.currentTimeMillis() - startMs,
            direction = "sent",
            syncSource = syncSource,
            textPreview = textPreview
        )
        prefs.appendHistory(entry)
        broadcastUpdate()
        postResultNotification(
            title = "发送到 $targetName 失败",
            message = error,
            isError = true
        )
    }

    private fun broadcastUpdate() {
        val intent = Intent(ACTION_HISTORY_UPDATED).setPackage(packageName)
        sendBroadcast(intent)
    }

    private fun ensureNotificationChannels() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val progressCh = NotificationChannel(
                CHANNEL_PROGRESS,
                "传输进度",
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = "发送文件时的实时传输速度与进度"
                setShowBadge(false)
            }
            val resultCh = NotificationChannel(
                CHANNEL_RESULT,
                "传输结果",
                NotificationManager.IMPORTANCE_DEFAULT
            ).apply {
                description = "传输完成或失败时的结果提醒"
            }
            notificationManager.createNotificationChannel(progressCh)
            notificationManager.createNotificationChannel(resultCh)
        }
    }

    private fun ensureForeground(
        title: String,
        subtitle: String?,
        progress: Int,
        max: Int,
        indeterminate: Boolean
    ) {
        val notification = buildProgressNotification(title, subtitle, progress, max, indeterminate)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                ONGOING_NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
            )
        } else {
            startForeground(ONGOING_NOTIFICATION_ID, notification)
        }
    }

    private fun updateProgressNotification(
        title: String,
        subtitle: String,
        progress: Int,
        max: Int,
        indeterminate: Boolean
    ) {
        notificationManager.notify(
            ONGOING_NOTIFICATION_ID,
            buildProgressNotification(title, subtitle, progress, max, indeterminate)
        )
    }

    private fun buildProgressNotification(
        title: String,
        subtitle: String?,
        progress: Int,
        max: Int,
        indeterminate: Boolean
    ): Notification {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val pi = PendingIntent.getActivity(
            this,
            0,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        return NotificationCompat.Builder(this, CHANNEL_PROGRESS)
            .setSmallIcon(android.R.drawable.stat_sys_upload)
            .setContentTitle(title)
            .setContentText(subtitle ?: "正在传输...")
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setProgress(max, progress, indeterminate)
            .setContentIntent(pi)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()
    }

    private fun postResultNotification(title: String, message: String, isError: Boolean) {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val pi = PendingIntent.getActivity(
            this,
            1,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val icon = if (isError) android.R.drawable.stat_notify_error else android.R.drawable.stat_sys_upload_done
        val notification = NotificationCompat.Builder(this, CHANNEL_RESULT)
            .setSmallIcon(icon)
            .setContentTitle(title)
            .setContentText(message)
            .setStyle(NotificationCompat.BigTextStyle().bigText(message))
            .setAutoCancel(true)
            .setContentIntent(pi)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .build()
        notificationManager.notify(RESULT_NOTIFICATION_BASE_ID + resultCounter.incrementAndGet() % 50, notification)
    }

    private fun extractUrisFromIntent(intent: Intent): List<Uri> {
        val result = LinkedHashSet<Uri>()
        val extraList: ArrayList<Uri>? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            intent.getParcelableArrayListExtra(EXTRA_URIS, Uri::class.java)
        } else {
            @Suppress("DEPRECATION")
            intent.getParcelableArrayListExtra(EXTRA_URIS)
        }
        if (extraList != null) result.addAll(extraList)

        val clip = intent.clipData
        if (clip != null) {
            for (i in 0 until clip.itemCount) {
                clip.getItemAt(i)?.uri?.let { result.add(it) }
            }
        }
        return result.toList()
    }

    private fun routeDisplayName(route: String): String = when (route) {
        "lan" -> "局域网直连"
        "p2p" -> "P2P 国内直连"
        "stream" -> "公网流式"
        "offline" -> "离线暂存"
        else -> "传输完成"
    }

    private fun snippetText(text: String): String {
        val clean = text.replace("\r", " ").replace("\n", " ").trim()
        return if (clean.length > 42) clean.substring(0, 42) + "…" else clean
    }

    private fun formatSpeed(mbps: Double): String {
        if (mbps <= 0.01) return ""
        return if (mbps >= 1.0) {
            String.format(Locale.US, "%.1f MB/s", mbps)
        } else {
            String.format(Locale.US, "%.0f KB/s", mbps * 1024.0)
        }
    }

    private fun formatBytes(bytes: Long): String {
        if (bytes < 1024L) return "$bytes B"
        val kb = bytes / 1024.0
        if (kb < 1024.0) return String.format(Locale.US, "%.1f KB", kb)
        val mb = kb / 1024.0
        if (mb < 1024.0) return String.format(Locale.US, "%.1f MB", mb)
        return String.format(Locale.US, "%.2f GB", mb / 1024.0)
    }

    companion object {
        const val ACTION_HISTORY_UPDATED = "com.airclip.ACTION_HISTORY_UPDATED"
        const val ACTION_CLIPBOARD_PULL = "com.airclip.ACTION_CLIPBOARD_PULL"
        const val ACTION_CLIPBOARD_PUSH = "com.airclip.ACTION_CLIPBOARD_PUSH"
        private const val EXTRA_URIS = "extra_uris"
        private const val EXTRA_TEXT = "extra_text"
        private const val EXTRA_TARGET_DEVICE_ID = "extra_target_device_id"
        private const val EXTRA_SYNC_SOURCE = "extra_sync_source"
        private const val CHANNEL_PROGRESS = "airclip_progress"
        private const val CHANNEL_RESULT = "airclip_result"
        private const val ONGOING_NOTIFICATION_ID = 4101
        private const val RESULT_NOTIFICATION_BASE_ID = 4200
        private val resultCounter = AtomicInteger(0)

        fun startForUris(context: Context, uris: List<Uri>, targetDeviceId: String?) {
            if (uris.isEmpty()) return
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                putParcelableArrayListExtra(EXTRA_URIS, ArrayList(uris))
                putExtra(EXTRA_SYNC_SOURCE, "share")
                if (!targetDeviceId.isNullOrBlank()) {
                    putExtra(EXTRA_TARGET_DEVICE_ID, targetDeviceId)
                }
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
            // Attach ClipData so Android transfers temporary read grants for EVERY content:// URI
            val clip = ClipData.newRawUri("AirClipBatch", uris[0])
            for (i in 1 until uris.size) {
                clip.addItem(ClipData.Item(uris[i]))
            }
            intent.clipData = clip
            ContextCompat.startForegroundService(context, intent)
        }

        fun startForText(
            context: Context,
            text: String,
            targetDeviceId: String?,
            syncSource: String = "share"
        ) {
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                putExtra(EXTRA_TEXT, text)
                putExtra(EXTRA_SYNC_SOURCE, syncSource)
                if (!targetDeviceId.isNullOrBlank()) {
                    putExtra(EXTRA_TARGET_DEVICE_ID, targetDeviceId)
                }
            }
            ContextCompat.startForegroundService(context, intent)
        }

        fun startForClipboardPull(
            context: Context,
            targetDeviceId: String?
        ) {
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                action = ACTION_CLIPBOARD_PULL
                if (!targetDeviceId.isNullOrBlank()) {
                    putExtra(EXTRA_TARGET_DEVICE_ID, targetDeviceId)
                }
            }
            ContextCompat.startForegroundService(context, intent)
        }

        fun startForClipboardPush(
            context: Context,
            clipText: String?,
            clipUri: Uri?,
            targetDeviceId: String?
        ) {
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                action = ACTION_CLIPBOARD_PUSH
                if (clipText != null) {
                    putExtra(EXTRA_TEXT, clipText)
                }
                if (clipUri != null) {
                    putParcelableArrayListExtra(EXTRA_URIS, arrayListOf(clipUri))
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                    clipData = ClipData.newRawUri("AirClipClipboard", clipUri)
                }
                putExtra(EXTRA_SYNC_SOURCE, "clipboard")
                if (!targetDeviceId.isNullOrBlank()) {
                    putExtra(EXTRA_TARGET_DEVICE_ID, targetDeviceId)
                }
            }
            ContextCompat.startForegroundService(context, intent)
        }
    }
}
