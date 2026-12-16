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
        var config = prefs.loadConfig()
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

        val isForceVpsMissingServer = config.routes.isEmpty() && !config.allowLan && config.allowVps && config.serverUrl.isBlank()
        if (isForceVpsMissingServer) {
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = "目标设备",
                fileCount = 1,
                totalBytes = text.toByteArray(Charsets.UTF_8).size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = "强制 VPS 模式需要先配置服务器地址",
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
            return
        }

        val useLan = config.effectiveLanEnabled

        val resolved = AirClipClipboardSync.resolveTargetAndRoute(config, prefs, preferredTargetId)
        config = prefs.loadConfig()
        if (resolved == null) {
            val errMsg = when {
                !config.allowVps -> "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
                !config.allowLan -> "强制 VPS 模式：未找到可用的目标设备，请确认服务器连接正常且电脑端已注册"
                else -> "未找到可用的目标设备，请先在电脑端启动 AirClip"
            }
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = "目标设备",
                fileCount = 1,
                totalBytes = text.toByteArray(Charsets.UTF_8).size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = errMsg,
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
            return
        }

        val (target, lanAddr, _) = resolved
        val useVps=config.allowed(target.deviceId) and (RELAY or DIRECT)!=0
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

        if(config.allowed(target.deviceId)==0){recordAndNotifyFailure(batchId,target.deviceId,target.name,1,bytes.size.toLong(),"text",snippetText(text),"当前通道需要连接服务器，请启用局域网或重新连接服务器",startMs);return}
        if (!useVps && (!useLan || lanAddr == null)) {
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "纯局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi 且电脑端 AirClip 正在运行"
            }
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = target.deviceId,
                targetName = target.name,
                fileCount = 1,
                totalBytes = bytes.size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = errMsg,
                startMs = startMs,
                syncSource = syncSource,
                textPreview = textPreview
            )
            return
        }

        val routeLabel = when {
            resolved.usb -> "USB 有线直连"
            lanAddr != null -> "局域网直连"
            config.allowed(target.deviceId) and DIRECT != 0 -> "P2P 直连"
            else -> "公网中转"
        }
        updateProgressNotification(
            title = "正在发送到 ${target.name}",
            subtitle = "$routeLabel · 文本剪贴板",
            progress = 0,
            max = 100,
            indeterminate = true
        )

        val res = Routes.sendSingle(prefs, target, lanAddr, req, streamProvider, usb = resolved.usb)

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
            val errMsg = if (!config.allowVps && res.networkFailure) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                res.errorMessage ?: "发送文本失败"
            }
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = target.deviceId,
                targetName = target.name,
                fileCount = 1,
                totalBytes = bytes.size.toLong(),
                kind = "text",
                summary = snippetText(text),
                error = errMsg,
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
        val wanted = preferredTargetId ?: config.defaultTargetId.takeIf { it.isNotBlank() }
        val peer = prefs.getRemoteDevices().firstOrNull { it.deviceId == wanted }?.name ?: "目标设备"
        val metas = uris.mapIndexed { index, uri -> inspectUri(uri, index) }
        val tasks = metas.mapIndexed { i, m ->
            TransferTasks.add(TransferTasks.Job(batchId, i, metas.size, m.filename, peer, m.size, true))
        }
        val bytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val summary = buildBatchSummary(metas)
        var target: DeviceInfo? = null
        fun note(value: String) {
            tasks.filter { it.active }.forEach { it.note(value) }
            updateProgressNotification("AirClip 正在连接目标设备", value, 0, 100, true)
        }
        try {
            check(config.isConfigured) { "请先打开 AirClip 完成配对配置" }
            TransferProgressBus.publishProgress(applicationContext, batchId, "sending", metas.first().filename,
                1, metas.size, 0, bytes.takeIf { it > 0 } ?: -1L, 0, "", peer, force = true)
            repeat(2) { attempt ->
                val resolved = AirClipClipboardSync.resolveTargetAndRoute(prefs.loadConfig(), prefs, target?.deviceId ?: wanted, ::note)
                    ?: throw IOException("未找到目标设备，请确认电脑已启动 AirClip")
                target = resolved.device
                val fresh = prefs.loadConfig()
                check(config.deviceId == fresh.deviceId && config.token == fresh.token) { "配对设置已更改，请重新发送" }
                check(resolved.device.deviceId != fresh.deviceId) { "不能向本机发送" }
                check(fresh.allowed(resolved.device.deviceId) != 0) { "没有可用通道，请启用局域网或连接服务器" }
                if (tasks.none { it.active }) return@repeat
                try {
                    sendBatch(metas, tasks, fresh, resolved, startMs)
                    return
                } catch (e: RouteRejected) {
                    // Only a refusal before delivery is unambiguous. Never re-plan past USB consent.
                    if (attempt > 0 || resolved.usb || tasks.any { !it.active }) throw e
                    note("对方通道已更改，正在重新核对设置")
                }
            }
        } catch (e: Exception) {
            val reason = e.message?.takeIf { it.isNotBlank() } ?: "传输中断，请检查连接后重试"
            tasks.filter { it.active }.forEach { it.fail(reason, null) }
            val failed = tasks.firstOrNull { it.state == "failed" } ?: return
            val name = target?.name ?: peer
            TransferProgressBus.publishCompleted(applicationContext, batchId, "sending", failed.name,
                failed.index + 1, metas.size, bytes, failed.route, name, reason)
            recordAndNotifyFailure(batchId, target?.deviceId ?: wanted.orEmpty(), name, metas.size, bytes,
                choosePrimaryKind(metas), summary, reason, startMs)
        } finally {
            tasks.filter { it.state == "cancelled" }.forEach { it.finish(false) }
            if (tasks.all { it.state == "cancelled" }) {
                TransferProgressBus.publishCompleted(applicationContext, batchId, "sending", summary,
                    1, metas.size, 0L, tasks.first().route, target?.name ?: peer, "已取消")
            }
        }
    }

    private class RouteRejected : IOException("对方已关闭当前传输通道，请核对设置后重发")

    private fun sendBatch(
        metas: List<UriMeta>, tasks: List<TransferTasks.Job>, config: AirClipConfig,
        resolved: AirClipClipboardSync.ResolvedTarget, startMs: Long
    ) {
        val (target, initialLanAddr, vpsFresh, usb) = resolved
        tasks.forEach { it.peer = target.name }
        val batchId = tasks.first().batch
        val fileTotal = metas.size
        val knownTotalBytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val expectedBusTotal = knownTotalBytes.takeIf { it > 0 } ?: -1L
        val primaryKind = choosePrimaryKind(metas)
        val batchSummary = buildBatchSummary(metas)
        fun permitted(via: Int) = prefs.loadConfig().allowsTransfer(config, target.deviceId, via)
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

        fun pushLanItem(address: String, i: Int, report: (Long) -> Unit): PushItemResult {
            val meta = metas[i]
            val req = makeReq(i, meta)
            val source = makeStreamProvider(meta)
            fun single() = AirClipNet.streamPushLan(address, target.lanCertFp, config.token, req, source, report)
            if (!AirClipNet.shouldUseLanMultipart(meta.size, meta.kind)) return single()
            val fd = runCatching { contentResolver.openFileDescriptor(meta.uri, "r") }.getOrNull() ?: return single()
            // Only switch to the stream before the first request. A late exception may follow a commit.
            return fd.use { descriptor ->
                FileInputStream(descriptor.fileDescriptor).use { file ->
                    val channel = file.channel
                    if (runCatching { channel.size() }.getOrDefault(-1L) < meta.size) return single()
                    AirClipNet.streamPushLanMultipart(address, target.lanCertFp, config.token, req,
                        chunkReader = AirClipNet.fileChannelChunkReader(channel), fallbackStreamProvider = source,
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
        val transferredTotal = AtomicLong(0L)
        var finalMode = if (usb) "usb" else "lan"
        fun done(i: Int, bytes: Long) {
            tasks[i].finish(true)
            if (tasks[i].state != "done") return
            perItemProgress[i] = bytes
            transferredTotal.addAndGet(bytes)
        }
        fun sendLocal(address: String, mode: String): Boolean {
            val indices = pending()
            if (indices.isEmpty()) return true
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
            if (indices.any { tasks[it].state == "done" }) finalMode = mode
            for ((i, res) in results) {
                if (!tasks[i].active || res.networkFailure) continue
                if (res.errorCode == "ROUTE_DISABLED") throw RouteRejected()
                throw IOException(res.errorMessage ?: "第 ${i + 1} 个文件发送失败")
            }
            return pending().isEmpty()
        }

        if (initialLanAddr != null && permitted(LAN)) {
            val finished = sendLocal(initialLanAddr, if (usb) "usb" else "lan")
            if (!finished && usb) {
                pending().forEach { tasks[it].note("USB 连接中断，正在查找其他局域网地址") }
                val other = AirClipClipboardSync.ordinaryLanAfterUsb(config, prefs, target, initialLanAddr)
                if (other != null && permitted(LAN)) {
                    resetSpeedWindow()
                    sendLocal(other, "lan")
                }
            }
        }
        if (pending().isNotEmpty()) {
            if (!permitted(DIRECT) && !permitted(RELAY)) {
                throw IOException(if (usb) "USB 连接中断，无可用局域网连接，未启用公网通道" else "局域网不可用，未启用公网通道")
            }
            if (usb) {
                updateProgressNotification("USB 连接已中断", "请在传输任务中确认是否使用公网", 0, 100, true)
                val first = pending().firstOrNull() ?: return
                if (!tasks[first].confirmWAN() || !(permitted(DIRECT) || permitted(RELAY))) {
                    throw IOException("未同意切换公网，已停止本次传输")
                }
            }
            resetSpeedWindow()
        }
        val serverUrl = config.normalizedServerUrl()
        val direct = pending()
        var fallback = ""
        if (direct.isNotEmpty() && permitted(DIRECT)) {
            if (target.online || !vpsFresh) {
                val result = AirClipP2P.sendBatchOverP2P(
                    serverUrl = serverUrl, token = config.token, fromDeviceId = config.deviceId,
                    toDeviceId = target.deviceId, prefs = prefs,
                    items = direct.map { i ->
                        AirClipP2P.BatchItem(makeReq(i, metas[i])) {
                            begin(i, null, "p2p")
                            makeStreamProvider(metas[i])()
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
                    fallback = result.errorMessage ?: "P2P 直连未建立"
                }
            } else fallback = "对方未连接信令服务，跳过 P2P"
        }
        val relay = pending()
        if (relay.isNotEmpty()) {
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
            val offline = java.util.concurrent.atomic.AtomicBoolean()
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
                    AirClipNet.streamPushRelaySmart(serverUrl, config.token, makeReq(i, meta),
                        makeStreamProvider(meta), lanes, enabled = { permitted(RELAY) }, resumeId = resume) { sent ->
                        if (manual) job.progress(sent) else progress(i, sent, "stream")
                    }
                } catch (e: Exception) {
                    PushItemResult(false, -1, "failed", job.bytes, errorMessage = e.message ?: "无法发送文件")
                }
                if (job.state == "cancelled") { job.finish(false); return }
                if (result.ok) {
                    job.route = result.mode
                    if (result.mode == "offline") offline.set(true)
                    if (manual) {
                        job.finish(true)
                        prefs.appendHistory(TransferHistoryEntry(id = "$batchId:$i", timestamp = System.currentTimeMillis(),
                            targetId = target.deviceId, targetName = target.name, route = result.mode,
                            fileCount = 1, totalBytes = result.bytesTransferred, primaryKind = meta.kind,
                            summary = meta.filename, error = null, durationMs = System.currentTimeMillis() - job.start,
                            direction = "sent", syncSource = "share", fallback = fallback.ifBlank { null }))
                        broadcastUpdate()
                    } else done(i, result.bytesTransferred)
                } else {
                    val reason = result.errorMessage ?: "中转中断"
                    failures[i] = reason
                    if (result.errorCode == "RELAY_RETRY") {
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
            finalMode = if (offline.get()) "offline" else "stream"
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
            syncSource = "share"
        )
        prefs.appendHistory(entry)
        broadcastUpdate()

        val countLabel = if (delivered.size == 1) delivered[0].filename else "${delivered.size} 个文件"
        val resultMsg = if (finalMode == "offline") {
            "目标电脑离线，已暂存服务器 · ${formatBytes(finalTransferredBytes)}"
        } else {
            "${routeDisplayName(finalMode)} · ${formatBytes(finalTransferredBytes)}"
        }
        postResultNotification(
            title = "已发送 $countLabel 到 ${target.name}",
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
        "usb" -> "USB 有线直连"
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
