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
import java.io.FileInputStream
import java.io.IOException
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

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
        if (pendingJobs.get() == 0) ensureForeground("正在准备发送...", null, 0, 0, true)

        if (intent == null) {
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        val targetDeviceId = intent.getStringExtra(EXTRA_TARGET_DEVICE_ID)?.trim().orEmpty().ifBlank { null }
        val syncSource = intent.getStringExtra(EXTRA_SYNC_SOURCE)?.trim().orEmpty().ifBlank { "share" }

        if (intent.action == ACTION_CLIPBOARD_PULL) {
            val auth = prefs.loadConfig()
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
                    val current = prefs.loadConfig()
                    check(sameGroup(auth, current) && auth.defaultTargetId == current.defaultTargetId) { "配对或目标已更改，请重新拉取" }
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

        val clipboard = intent.action == ACTION_CLIPBOARD_PUSH
        val textPayload = intent.getStringExtra(EXTRA_TEXT)
        val config = prefs.loadConfig()
        val wanted = targetDeviceId ?: config.defaultTargetId.takeIf { it.isNotBlank() }
            ?: prefs.getRemoteDevices().singleOrNull()?.deviceId
        val uriList = extractUrisFromIntent(intent)

        if (textPayload == null && uriList.isEmpty()) {
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        pendingJobs.incrementAndGet()
        worker.execute {
            try {
                check(sameGroup(config, prefs.loadConfig()) && config.defaultTargetId == prefs.loadConfig().defaultTargetId) {
                    "目标或配对设置已更改，请重新发送"
                }
                val image = clipboard && uriList.firstOrNull()?.let {
                    runCatching { contentResolver.getType(it)?.startsWith("image/", true) }.getOrNull()
                } == true
                if (clipboard && !image && textPayload.isNullOrBlank()) throw IOException("手机剪贴板为空（无文本或图片）")
                val text = if (image) null else textPayload
                val selection = if (text != null) {
                    val data = text.toByteArray(Charsets.UTF_8)
                    listOf(UriMeta(Uri.EMPTY, "clipboard.txt", "text/plain; charset=utf-8", data.size.toLong(), "text", data))
                } else uriList.mapIndexed { index, uri -> inspectUri(uri, index) }
                processSelection(selection, wanted, config, syncSource, text)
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
        if (Looper.myLooper() != Looper.getMainLooper()) {
            mainHandler.post { finishService() }
            return
        }
        if (pendingJobs.get() != 0) return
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

    private fun sameGroup(a: AirClipConfig, b: AirClipConfig) = a.connectionEpoch == b.connectionEpoch &&
        a.deviceId == b.deviceId && a.token == b.token &&
        a.serverUrl == b.serverUrl && a.disconnected == b.disconnected && b.isConfigured

    private fun processSelection(metas: List<UriMeta>, wanted: String?, config: AirClipConfig,
                                 syncSource: String, text: String?) {
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(16)}"
        val devices = prefs.getRemoteDevices()
        val selectedId = wanted ?: devices.firstOrNull { it.lanReachable }?.deviceId
            ?: devices.firstOrNull { it.online }?.deviceId ?: devices.singleOrNull()?.deviceId
        val peer = devices.firstOrNull { it.deviceId == selectedId }?.name ?: "目标设备"
        val tasks = metas.mapIndexed { i, m ->
            TransferTasks.add(TransferTasks.Job(batchId, i, metas.size, m.filename, peer, m.size, true))
        }
        val bytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val summary = text?.let(::snippetText) ?: buildBatchSummary(metas)
        var target: DeviceInfo? = null
        fun note(value: String) {
            tasks.filter { it.active }.forEach { it.note(value) }
            updateProgressNotification("AirClip 正在连接目标设备", value, 0, 100, true)
        }
        try {
            check(config.isConfigured) { "请先打开 AirClip 完成配对配置" }
            TransferProgressBus.publishProgress(applicationContext, batchId, "sending", metas.first().filename,
                1, metas.size, 0, bytes.takeIf { it > 0 } ?: -1L, 0, "", peer, force = true)
            val deadline = android.os.SystemClock.elapsedRealtime() + 15_000L
            val initial = AirClipClipboardSync.resolveTargetAndRoute(config, prefs, selectedId, ::note)
                ?: prefs.getCachedDevices().firstOrNull { it.deviceId == selectedId }?.let {
                    AirClipClipboardSync.ResolvedTarget(it.copy(online = false), null, false)
                } ?: throw IOException("未找到目标设备，请确认电脑已启动 AirClip")
            target = initial.device
            val id = initial.device.deviceId
            val fresh = prefs.loadConfig()
            check(sameGroup(config, fresh) && config.defaultTargetId == fresh.defaultTargetId &&
                (selectedId == null || selectedId == id) && id != fresh.deviceId) {
                "目标或配对设置已更改，请重新发送"
            }
            val mask = fresh.allowed(id)
            check(mask != 0) { "没有可用通道，请启用局域网或连接服务器" }
            fun valid(): Boolean {
                val current = prefs.loadConfig()
                return sameGroup(fresh, current) && current.allowed(id) == mask &&
                    current.routes[id]?.policy == fresh.routes[id]?.policy &&
                    current.defaultTargetId == fresh.defaultTargetId && tasks.none { it.state == "cancelled" }
            }
            val items = metas.mapIndexed { i, m -> PushItemRequest(fresh.deviceId, fresh.deviceName, id,
                batchId, i, metas.size, m.kind, m.filename, m.mimeType, m.size, syncSource) }
            var route = initial
            var choice: SendWindow? = null
            var directFailed = false
            var failedLan: String? = null
            while (tasks.any { it.active }) {
                check(valid()) { "设备组、目标或通道已更改，已停止发送" }
                val available = if (directFailed) mask and DIRECT.inv() else mask
                if (!route.readyFor(id, available, failedLan)) {
                    check(available != 0) { "直连不可用，未上传" }
                    val window = SendWindow(items, mask and RELAY != 0, ::valid, deadline, android.os.SystemClock::elapsedRealtime)
                    check(window.waiting()) { "等待已超时或授权失效，未上传" }
                    note("等待与 ${initial.device.name} 直连，最多 15 秒 · 点此查看选项")
                    val description = if (text == null) summary else "文本 · ${formatBytes(bytes)}"
                    SendPrompt.present(window, initial.device, description, items.size)
                    try {
                        while (window.waiting()) {
                            Thread.sleep(350)
                            if (!window.waiting()) break
                            if (available and (LAN or DIRECT) == 0) continue
                            val next = AirClipClipboardSync.resolveTargetAndRoute(fresh, prefs, id) ?: continue
                            val candidate = if (failedLan != null && next.address == failedLan) {
                                // A cached ping can still answer after a failed upload connection.
                                // Check signalling independently, without sending to that address again.
                                if (available and DIRECT == 0 || !window.waiting()) continue
                                val live = AirClipNet.registerAndFetchDevices(fresh, 900).getOrNull()?.first
                                    ?.firstOrNull { it.deviceId == id && it.online } ?: continue
                                next.copy(device = live, address = null, vpsFresh = true)
                            } else next
                            if (candidate.readyFor(id, available, failedLan)) {
                                if (window.choose(false)) route = candidate
                                break
                            }
                        }
                        if (window.permits(items.first())) choice = window
                        else if (!route.readyFor(id, available, failedLan)) {
                            throw IOException("等待已取消、授权失效或已超时，未上传")
                        }
                    } finally {
                        SendPrompt.close(window)
                    }
                }
                check(valid()) { "批次或通道授权已失效" }
                try {
                    check(choice != null || android.os.SystemClock.elapsedRealtime() < deadline) { "等待直连已超时，未上传" }
                    sendBatch(metas, tasks, fresh, route, startMs, items, choice, text, deadline, ::valid)
                    return
                } catch (e: PeerOffline) {
                    if (choice != null || tasks.any { it.state == "done" }) throw IOException("连接中断，请核对已收项目，未自动重投")
                    if (e.direct) directFailed = true
                    if (route.address != null) failedLan = route.address
                    route = initial.copy(address = null, vpsFresh = false)
                }
            }
        } catch (e: Exception) {
            val reason = e.message?.takeIf { it.isNotBlank() } ?: "传输中断，请检查连接"
            tasks.filter { it.active }.forEach { it.fail(reason, null) }
            val failed = tasks.firstOrNull { it.state == "failed" } ?: return
            val name = target?.name ?: peer
            TransferProgressBus.publishCompleted(applicationContext, batchId, "sending", failed.name,
                failed.index + 1, metas.size, bytes, failed.route, name, reason)
            recordAndNotifyFailure(batchId, target?.deviceId ?: wanted.orEmpty(), name, metas.size, bytes,
                choosePrimaryKind(metas), summary, reason, startMs, syncSource, text?.let { ReceivedText.preview(it, ReceivedText.HISTORY_LIMIT) })
        } finally {
            tasks.filter { it.state == "cancelled" }.forEach { it.finish(false) }
            if (tasks.all { it.state == "cancelled" }) {
                TransferProgressBus.publishCompleted(applicationContext, batchId, "sending", summary,
                    1, metas.size, 0L, tasks.first().route, target?.name ?: peer, "已取消")
            }
        }
    }

    private class PeerOffline(val direct: Boolean = false) : IOException()
    private class RouteRejected : IOException("对方已关闭当前传输通道，请核对设置后重发")

    private fun sendBatch(
        metas: List<UriMeta>, tasks: List<TransferTasks.Job>, config: AirClipConfig,
        resolved: AirClipClipboardSync.ResolvedTarget, startMs: Long,
        items: List<PushItemRequest>, consent: SendWindow?, text: String?, deadline: Long, valid: () -> Boolean
    ) {
        val (target, lanAddr, vpsFresh) = resolved
        tasks.forEach { it.peer = target.name }
        val batchId = tasks.first().batch
        val fileTotal = metas.size
        val knownTotalBytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val expectedBusTotal = knownTotalBytes.takeIf { it > 0 } ?: -1L
        val primaryKind = choosePrimaryKind(metas)
        val batchSummary = text?.let(::snippetText) ?: buildBatchSummary(metas)
        val syncSource = items.first().syncSource
        fun permitted(via: Int) = valid() && prefs.loadConfig().allowsTransfer(config, target.deviceId, via)
        fun begin(index: Int, address: String?, route: String) {
            val task = tasks[index]
            val via = if (address != null) LAN else DIRECT
            check(permitted(via)) { "通道已关闭或连接配置已更改" }
            task.route = route
            if (address != null) {
                task.connect(AirClipNet.getLanHttp1Client(target.lanCertFp), "https://$address/api/v1/lan/control", config.token) { permitted(LAN) }
            } else {
                task.connect(AirClipNet.relayHttpClient, config.normalizedServerUrl() + "/api/v1/relay/control", config.token) { permitted(DIRECT) }
            }
            task.await()
            check(permitted(via)) { "通道已关闭或连接配置已更改" }
            task.note("")
        }
        val notifyLock = Any()
        var lastNotifyTime = 0L
        var lastBusTime = 0L
        var lastSpeedTime = System.currentTimeMillis()
        var lastSpeedBytes = 0L
        var smoothedBps = 0.0
        val perItemProgress = ConcurrentHashMap<Int, Long>()

        fun resetSpeedWindow() {
            synchronized(notifyLock) {
                var currentTotal = 0L
                for (v in perItemProgress.values) {
                    currentTotal += v
                }
                lastSpeedTime = System.currentTimeMillis()
                lastSpeedBytes = currentTotal
                smoothedBps = 0.0
            }
        }

        fun notifyBatchProgress(
            routeCode: String,
            routeTag: String,
            currentItemNumber: Int,
            currentFilename: String,
            forceBus: Boolean = false
        ) {
            val now = System.currentTimeMillis()
            val safeItemNum = currentItemNumber.coerceIn(1, fileTotal)
            var publishBus = false
            var publishNotif = false
            var currentTotal = 0L
            var speedBps = 0L
            var speedStr = ""
            var percent = -1

            synchronized(notifyLock) {
                val busDue = forceBus || (now - lastBusTime >= 120L)
                val notifDue = (now - lastNotifyTime >= 300L)
                if (!busDue && !notifDue) return

                for (v in perItemProgress.values) {
                    currentTotal += v
                }
                val dtMs = now - lastSpeedTime
                val deltaBytes = (currentTotal - lastSpeedBytes).coerceAtLeast(0L)
                if (dtMs >= 200L) {
                    val instantBps = (deltaBytes * 1000.0) / dtMs.toDouble()
                    smoothedBps = if (smoothedBps <= 0.0) {
                        instantBps
                    } else {
                        smoothedBps * 0.4 + instantBps * 0.6
                    }
                    lastSpeedTime = now
                    lastSpeedBytes = currentTotal
                } else if (smoothedBps <= 0.0 && currentTotal > 0L) {
                    val elapsedMs = (now - startMs).coerceAtLeast(1L)
                    smoothedBps = (currentTotal * 1000.0) / elapsedMs.toDouble()
                }
                speedBps = smoothedBps.toLong().coerceAtLeast(0L)

                if (busDue) {
                    lastBusTime = now
                    publishBus = true
                }
                if (notifDue) {
                    lastNotifyTime = now
                    publishNotif = true
                    speedStr = formatSpeed(smoothedBps / (1024.0 * 1024.0))
                    percent = if (knownTotalBytes > 0L) {
                        ((currentTotal * 100L) / knownTotalBytes).toInt().coerceIn(0, 100)
                    } else {
                        -1
                    }
                }
            }

            if (publishBus) {
                TransferProgressBus.publishProgress(
                    context = applicationContext,
                    transferId = batchId,
                    direction = "sending",
                    filename = currentFilename,
                    fileIndex = safeItemNum,
                    fileTotal = fileTotal,
                    bytesDone = currentTotal,
                    bytesTotal = expectedBusTotal,
                    speedBps = speedBps,
                    route = routeCode,
                    peerName = target.name,
                    force = forceBus
                )
            }

            if (publishNotif) {
                val subtitle = buildString {
                    append(routeTag)
                    if (metas.size > 1) {
                        append(" · $safeItemNum/${metas.size}")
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

        fun makeStreamProvider(meta: UriMeta): () -> java.io.InputStream = {
            check(valid()) { "发送授权已失效" }
            val raw = meta.textBytes?.inputStream() ?: contentResolver.openInputStream(meta.uri)
                ?: throw IOException("无法读取文件: ${meta.filename}")
            object : java.io.FilterInputStream(raw) {
                override fun read(b: ByteArray, off: Int, len: Int): Int {
                    if (!valid()) throw IOException("发送授权已失效")
                    return super.read(b, off, len)
                }
            }
        }

        fun pushLanItem(address: String, i: Int, report: (Long) -> Unit): PushItemResult {
            val meta = metas[i]
            val req = items[i]
            val source = makeStreamProvider(meta)
            fun single() = AirClipNet.streamPushLan(address, target.lanCertFp, config.token, req, source, report)
            if (!AirClipNet.shouldUseLanMultipart(meta.size, meta.kind)) return single()
            val fd = runCatching { contentResolver.openFileDescriptor(meta.uri, "r") }.getOrNull() ?: return single()
            // Only switch to the stream before the first request. A late exception may follow a commit.
            return fd.use { descriptor ->
                FileInputStream(descriptor.fileDescriptor).use { file ->
                    val channel = file.channel
                    if (runCatching { channel.size() }.getOrDefault(-1L) < meta.size) return single()
                    val reader = AirClipNet.fileChannelChunkReader(channel)
                    AirClipNet.streamPushLanMultipart(address, target.lanCertFp, config.token, req,
                        chunkReader = AirClipNet.RandomAccessChunkReader { offset, length ->
                            check(permitted(LAN)) { "局域网通道已关闭" }
                            reader.readChunk(offset, length)
                        }, fallbackStreamProvider = source,
                        onProgress = report)
                }
            }
        }

        fun pending() = tasks.indices.filter { tasks[it].active }
        fun progress(i: Int, sent: Long, route: String) {
            val job = tasks[i]
            if (!job.active) return
            job.progress(sent)
            perItemProgress[i] = job.bytes
            notifyBatchProgress(route, routeDisplayName(route), i + 1, job.name)
        }
        val transferredTotal = AtomicLong(tasks.filter { it.state == "done" }.sumOf { it.bytes })
        var finalMode = "lan"
        fun done(i: Int, bytes: Long) {
            tasks[i].finish(true)
            if (tasks[i].state != "done") return
            perItemProgress[i] = bytes
            transferredTotal.addAndGet(bytes)
        }
        fun sendLocal(address: String) {
            val mode = "lan"
            val indices = pending()
            if (indices.isEmpty()) return
            val first = indices.first()
            indices.forEach {
                tasks[it].route = mode
                tasks[it].setBytes(0)
                perItemProgress.remove(it)
            }
            notifyBatchProgress(mode, routeDisplayName(mode), first + 1, metas[first].filename, forceBus = true)
            val results = ConcurrentHashMap<Int, PushItemResult>()
            val (large, small) = indices.partition { AirClipNet.shouldUseLanMultipart(metas[it].size, metas[it].kind) }
            fun send(i: Int) {
                if (results.isNotEmpty() || !tasks[i].active) return
                val res = try {
                    begin(i, address, mode)
                    pushLanItem(address, i) { progress(i, it, mode) }
                } catch (e: Exception) {
                    PushItemResult(false, -1, "failed", 0, errorMessage = e.message ?: "无法读取文件")
                }
                if (tasks[i].active) {
                    if (res.ok) done(i, res.bytesTransferred) else results[i] = res
                }
            }
            // A parallel request may still complete after another request has failed. Join before falling back.
            runFileWorkers(small, AirClipNet.LAN_BATCH_FILE_CONCURRENCY, ::send)
            large.forEach(::send)
            for ((i, res) in results) {
                if (!tasks[i].active || res.networkFailure) continue
                if (res.errorCode == "ROUTE_DISABLED") throw RouteRejected()
                throw IOException(res.errorMessage ?: "第 ${i + 1} 个文件发送失败")
            }
        }

        if (consent == null && lanAddr != null && permitted(LAN)) sendLocal(lanAddr)
        if (pending().isNotEmpty()) {
            if (consent == null && lanAddr != null && (!vpsFresh || !target.online)) throw PeerOffline()
            if (!permitted(DIRECT) && !permitted(RELAY)) {
                throw IOException("局域网不可用，未启用公网通道")
            }
            resetSpeedWindow()
        }
        val serverUrl = config.normalizedServerUrl()
        val direct = pending()
        var fallback = ""
        if (consent == null && direct.isNotEmpty() && permitted(DIRECT)) {
            if (target.online || !vpsFresh) {
                val result = AirClipP2P.sendBatchOverP2P(
                    serverUrl = serverUrl, token = config.token, fromDeviceId = config.deviceId,
                    toDeviceId = target.deviceId, prefs = prefs,
                    setupRemainingMs = { deadline - android.os.SystemClock.elapsedRealtime() },
                    items = direct.map { i ->
                        AirClipP2P.BatchItem(items[i]) {
                            begin(i, null, "p2p")
                            makeStreamProvider(metas[i])().buffered(64 * 1024)
                        }
                    },
                    onStatus = { message ->
                        direct.filter { tasks[it].active }.forEach { tasks[it].note(message) }
                        updateProgressNotification("正在发送到 ${target.name}", message, 0, 100, true)
                    },
                    onItemProgress = { index, bytes -> progress(direct[index], bytes, "p2p") }
                )
                direct.take(result.completedCount).forEach { i -> tasks[i].finish(true) }
                if (result.completedCount > 0) {
                    finalMode = "p2p"
                    transferredTotal.addAndGet(result.bytesTransferred)
                }
                if (!result.ok) {
                    if (result.errorCode == "ROUTE_DISABLED") throw RouteRejected()
                    if (result.errorCode == "P2P_TRANSFER_ERROR") throw IOException("P2P 回执不明，请核对接收结果，未自动重投")
                    if (result.completedCount != 0) throw IOException("已有项目送达，未自动重投")
                    throw PeerOffline(direct = !result.targetOffline && result.errorCode != "TARGET_OFFLINE")
                }
            } else fallback = "对方未连接信令服务，跳过 P2P"
        }
        val relay = pending()
        var relaySummary: RelayBatchSummary? = null
        if (relay.isNotEmpty()) {
            // Server presence alone never authorizes an active upload.
            if (consent == null) throw PeerOffline()
            if (!permitted(RELAY)) throw IOException(fallback.ifBlank { "未启用公网中转" })
            relay.forEach { i ->
                tasks[i].fallback(fallback)
                tasks[i].setBytes(0)
                perItemProgress.remove(i)
            }
            resetSpeedWindow()
            val failures = ConcurrentHashMap<Int, String>()
            val concurrency = minOf(4, config.relayMaxThreads.coerceAtLeast(1), relay.size)
            val lanes = (config.relayMaxThreads / concurrency).coerceAtLeast(1)
            val receipts = ConcurrentHashMap<Int, PushItemResult>()
            fun sendOne(i: Int, job: TransferTasks.Job, resume: String?, manual: Boolean) {
                if (!job.active) return
                val meta = metas[i]
                job.peer = target.name
                job.route = "stream"
                job.fallback(fallback)
                val result = try {
                    check(permitted(RELAY)) { "配置已变化，请重新选择文件" }
                    job.connect(AirClipNet.relayHttpClient, "$serverUrl/api/v1/relay/control", config.token) { permitted(RELAY) }
                    job.await()
                    AirClipNet.streamPushRelaySmart(serverUrl, config.token, items[i],
                        makeStreamProvider(meta), lanes, enabled = { permitted(RELAY) }, resumeId = resume,
                        consent = consent, cleanupAllowed = {
                            prefs.loadConfig().allowsTransfer(config, target.deviceId, RELAY)
                        }) { sent ->
                        if (manual) job.progress(sent) else progress(i, sent, "stream")
                    }
                } catch (e: Exception) {
                    PushItemResult(false, -1, "failed", job.bytes, errorMessage = e.message ?: "无法发送文件")
                }
                if (job.state == "cancelled") { job.finish(false); return }
                if (result.ok) {
                    job.route = result.mode
                    if (manual) {
                        job.finish(true)
                        prefs.appendHistory(TransferHistoryEntry(id = "$batchId:$i", timestamp = System.currentTimeMillis(),
                            targetId = target.deviceId, targetName = target.name, route = result.mode,
                            fileCount = 1, totalBytes = result.bytesTransferred, primaryKind = meta.kind,
                            summary = meta.filename, error = null, durationMs = System.currentTimeMillis() - job.start,
                            direction = "sent", syncSource = syncSource, fallback = fallback.ifBlank { null }))
                        broadcastUpdate()
                    } else {
                        done(i, result.bytesTransferred)
                        if (job.state == "done") receipts[i] = result
                    }
                } else {
                    val reason = result.errorMessage ?: "中转中断"
                    failures[i] = reason
                    if (result.errorCode == "RELAY_RETRY" && result.relayResumeId != null) {
                        job.fail(reason) {
                            val next = TransferTasks.add(TransferTasks.Job(batchId, i, metas.size, meta.filename, target.name, meta.size, true))
                            next.setBytes(job.bytes)
                            sendOne(i, next, result.relayResumeId, true)
                        }
                    } else job.fail(reason)
                }
            }
            runFileWorkers(relay, concurrency) { i -> sendOne(i, tasks[i], null, false) }
            if (failures.isNotEmpty()) throw IOException(failures.values.first())
            relaySummary = RelayBatchSummary(items, receipts)
            finalMode = relaySummary.route
        }

        val delivered = metas.filterIndexed { i, _ -> tasks[i].state == "done" }
        if(delivered.isEmpty()) {
            TransferProgressBus.publishCompleted(applicationContext,batchId,"sending",batchSummary,1,fileTotal,0L,finalMode,target.name,"已取消")
            return
        }
        val finalTransferredBytes = transferredTotal.get()
        TransferProgressBus.publishCompleted(
            context = applicationContext,
            transferId = batchId,
            direction = "sending",
            filename = if (metas.size == 1) metas[0].filename else batchSummary,
            fileIndex = fileTotal,
            fileTotal = fileTotal,
            bytesTotal = finalTransferredBytes,
            route = finalMode,
            peerName = target.name,
            error = null
        )

        val durationMs = System.currentTimeMillis() - startMs
        val entry = TransferHistoryEntry(
            id = batchId,
            timestamp = System.currentTimeMillis(),
            targetId = target.deviceId,
            targetName = target.name,
            route = finalMode,
            fileCount = delivered.size,
            totalBytes = finalTransferredBytes,
            primaryKind = primaryKind,
            summary = if (delivered.size == metas.size) batchSummary else "${delivered.size} 个文件",
            fallback = fallback.ifBlank { null },
            error = null,
            durationMs = durationMs,
            direction = "sent",
            syncSource = syncSource,
            textPreview = text?.let { ReceivedText.preview(it, ReceivedText.HISTORY_LIMIT) },
            savedUri = if (syncSource == "clipboard" && text == null) metas.first().uri.toString() else null
        )
        if (text != null && syncSource == "clipboard") EchoGuard.recordLocalPushedClipboard(text, prefs)
        val history = relaySummary?.history(entry) ?: listOf(entry)
        history.forEach(prefs::appendHistory)
        broadcastUpdate()
        if (history.size > 1) {
            postResultNotification("${target.name} · 部分文件已暂存，等待领取", mixedRelayMessage(history, ::formatBytes), false)
            return
        }

        val countLabel = if (delivered.size == 1) delivered[0].filename else "${delivered.size} 个文件"
        val resultMsg = if (finalMode == "offline") {
            "目标电脑离线，已暂存服务器 · ${formatBytes(finalTransferredBytes)}"
        } else {
            "${routeDisplayName(finalMode)} · ${formatBytes(finalTransferredBytes)}"
        }
        postResultNotification(
            title = when (finalMode) {
                "offline" -> "${target.name} · 已暂存，等待领取"
                "stream" -> "${target.name} · 服务器已转发"
                else -> "已发送 $countLabel 到 ${target.name}"
            },
            message = resultMsg,
            isError = false
        )
    }

    private fun runFileWorkers(indices: List<Int>, limit: Int, send: (Int) -> Unit) {
        if (indices.size <= 1 || limit <= 1) return indices.forEach(send)
        val pool = Executors.newFixedThreadPool(minOf(indices.size, limit))
        try {
            val jobs = indices.map { i -> java.util.concurrent.Callable { send(i) } }
            pool.invokeAll(jobs).forEach { it.get() }
        } finally {
            pool.shutdownNow()
        }
    }

    private data class UriMeta(
        val uri: Uri,
        val filename: String,
        val mimeType: String,
        val size: Long,
        val kind: String,
        val textBytes: ByteArray? = null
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

        fun queueClipboard(context: Context, prefs: AirClipPrefs, localClipboardText: String?,
                           localClipboardUri: Uri?, preferredTargetId: String?): ClipboardActionOutcome {
            val reason = when {
                !prefs.loadConfig().isConfigured -> "请先完成配对"
                localClipboardUri == null && localClipboardText.isNullOrBlank() -> "手机剪贴板为空"
                else -> runCatching {
                    startForClipboardPush(context, localClipboardText, localClipboardUri, preferredTargetId)
                }.exceptionOrNull()?.let { "无法启动发送服务" }
            }
            return ClipboardActionOutcome(reason == null, "push", if (reason == null) "queued" else "error",
                message = reason ?: "已加入发送队列，离线时可在通知中查看选项", error = reason)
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
