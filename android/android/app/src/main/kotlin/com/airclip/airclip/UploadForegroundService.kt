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
    // Only an admitted transfer owns the receiver, never an authorization prompt.
    private var protectingReceiver = false
    @Volatile private var awaitingSelection = false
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

    override fun onTaskRemoved(rootIntent: Intent?) {
        BackgroundOnlineService.taskRemoved(this)
        super.onTaskRemoved(rootIntent)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        lastStartId = startId
        if (pendingJobs.get() == 0) {
            awaitingSelection = intent?.hasExtra(EXTRA_OPERATION) == true
            ensureForeground("正在准备发送...", null, 0, 0, true)
        }

        val epoch = intent?.getStringExtra(EXTRA_EPOCH)
        val operation = SendPrompt.claim(intent?.getStringExtra(EXTRA_OPERATION))
        if (intent == null || epoch == null || epoch != TransferTasks.removalEpoch) {
            operation?.let { SendPrompt.finish(it, "原操作已失效，请重新选择") }
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        val resumeId = intent.getStringExtra(EXTRA_LAN_RESUME)
        if (resumeId != null) {
            // Do not queue a manual resume behind an open-ended consent prompt.
            if (pendingJobs.get() != 0) {
                postResultNotification("未继续发送", "请等当前发送结束后手动继续", true)
                return START_NOT_STICKY
            }
            beginJob()
            worker.execute {
                try {
                    if (epoch != TransferTasks.removalEpoch) return@execute
                    protectReceiver()
                    val requested = intent.getIntArrayExtra(EXTRA_LAN_PARTIALS) ?: IntArray(0)
                    val message = LanOutbox.resume(applicationContext, resumeId, epoch, requested) { !worker.isShutdown }
                    postResultNotification("局域网发送记录", message, false)
                } catch (_: Exception) {
                    postResultNotification("继续发送中止", "请核对局域网发送记录，未自动重投", true)
                } finally {
                    broadcastUpdate()
                    if (pendingJobs.decrementAndGet() <= 0) finishService()
                }
            }
            return START_NOT_STICKY
        }

        if (operation == null || pendingJobs.get() != 0) {
            operation?.let { SendPrompt.finish(it, "请等当前传输结束后重新发送") }
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }
        val targetDeviceId = intent.getStringExtra(EXTRA_TARGET_DEVICE_ID)?.trim().orEmpty()
        val syncSource = intent.getStringExtra(EXTRA_SYNC_SOURCE)?.trim().orEmpty().ifBlank { "share" }

        val clipboard = intent.action == ACTION_CLIPBOARD_PUSH
        val textPayload = intent.getStringExtra(EXTRA_TEXT)
        val config = operation.config
        val wanted = operation.target.id
        val uriList = extractUrisFromIntent(intent)

        if (textPayload == null && uriList.isEmpty()) {
            SendPrompt.finish(operation, "内容已失效，请重新选择")
            if (pendingJobs.get() == 0) finishService()
            return START_NOT_STICKY
        }

        beginJob()
        worker.execute {
            try {
                check(epoch == TransferTasks.removalEpoch) { "已退出，未发送，请重新确认" }
                check(sameGroup(config, prefs.loadConfig()) && config.defaultTargetId == prefs.loadConfig().defaultTargetId) {
                    "目标或配对设置已更改，请重新发送"
                }
                check(wanted == targetDeviceId && prefs.targetChoices().accepts(operation.target)) { "请重新选择目标设备" }
                val image = clipboard && uriList.firstOrNull()?.let {
                    runCatching { contentResolver.getType(it)?.startsWith("image/", true) }.getOrNull()
                } == true
                if (clipboard && !image && textPayload.isNullOrBlank()) throw IOException("手机剪贴板为空（无文本或图片）")
                val text = if (image) null else textPayload
                val selection = if (text != null) {
                    val data = text.toByteArray(Charsets.UTF_8)
                    listOf(UriMeta(Uri.EMPTY, "clipboard.txt", "text/plain; charset=utf-8", data.size.toLong(), "text", data))
                } else uriList.mapIndexed { index, uri -> inspectUri(uri, index) }
                processSelection(selection, wanted, config, syncSource, text, epoch, operation)
            } catch (e: Exception) {
                SendPrompt.finish(operation, e.message ?: "内容已失效，请重新选择")
                postResultNotification(
                    title = "AirClip 发送失败",
                    message = e.message ?: "发生未知错误",
                    isError = true
                )
            } finally {
                awaitingSelection = false
                SendPrompt.finish(operation)
                if (pendingJobs.decrementAndGet() <= 0) {
                    finishService()
                }
            }
        }

        return START_NOT_STICKY
    }

    private fun beginJob() {
        pendingJobs.incrementAndGet()
    }

    @Synchronized private fun protectReceiver() {
        check(!worker.isShutdown) { "发送服务已停止" }
        if (!protectingReceiver) {
            ForegroundReceiverManager.onSendStarted(applicationContext)
            protectingReceiver = true
        }
    }

    @Synchronized private fun releaseReceiver() {
        if (!protectingReceiver) return
        protectingReceiver = false
        ForegroundReceiverManager.onSendFinished()
    }

    override fun onDestroy() {
        worker.shutdownNow()
        releaseReceiver()
        super.onDestroy()
    }

    private fun finishService() {
        if (Looper.myLooper() != Looper.getMainLooper()) {
            mainHandler.post { finishService() }
            return
        }
        if (pendingJobs.get() != 0) return
        releaseReceiver()
        // An already delivered newer start must not lose its foreground notification.
        if (!stopSelfResult(lastStartId)) return
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                stopForeground(STOP_FOREGROUND_REMOVE)
            } else {
                @Suppress("DEPRECATION")
                stopForeground(true)
            }
        } catch (_: Exception) {
        }
    }

    private fun sameGroup(a: AirClipConfig, b: AirClipConfig) = a.connectionEpoch == b.connectionEpoch &&
        a.deviceId == b.deviceId && a.token == b.token &&
        a.serverUrl == b.serverUrl && a.disconnected == b.disconnected && b.isConfigured

    private fun processSelection(metas: List<UriMeta>, wanted: String?, config: AirClipConfig,
                                 syncSource: String, text: String?, epoch: String, operation: SendPrompt.Operation) {
        check(epoch == TransferTasks.removalEpoch) { "已退出，未发送，请重新确认" }
        val startMs = System.currentTimeMillis()
        val batchId = "b_${AirClipNet.randomHex(16)}"
        val devices = prefs.getRemoteDevices()
        val selectedId = wanted?.takeIf { it.isNotBlank() && it != config.deviceId && !prefs.isRemoved(it) }
            ?: throw IOException("请先在 AirClip 中选择有效的目标设备")
        val peer = devices.firstOrNull { it.deviceId == selectedId }?.name ?: "目标设备"
        val tasks = metas.mapIndexed { i, m ->
            TransferTasks.Job(batchId, i, metas.size, m.filename, peer, m.size, true)
        }
        val bytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val summary = text?.let(::snippetText) ?: buildBatchSummary(metas)
        var target: DeviceInfo? = null
        val admitted = java.util.concurrent.atomic.AtomicBoolean(false)
        fun note(value: String) {
            tasks.filter { it.active }.forEach { it.note(value) }
            updateProgressNotification("AirClip 正在连接目标设备", value, 0, 100, true)
        }
        try {
            check(config.isConfigured) { "请先打开 AirClip 完成配对配置" }
            releaseReceiver() // The previous batch's lease must not cover discovery or consent.
            val chosen = devices.singleOrNull { it.deviceId == selectedId } ?: error("设备已失效，请重新选择")
            target = chosen
            val size = if (metas.all { it.size >= 0 }) formatBytes(bytes) else "大小未知"
            operation.summary = "${chosen.name} · $selectedId\n${metas.size} 件 · $size"
            val items = metas.mapIndexed { i, m -> PushItemRequest(config.deviceId, config.deviceName, selectedId,
                batchId, i, metas.size, m.kind, m.filename, m.mimeType, m.size, syncSource) }
            prepareSend(operation, chosen, items, metas, tasks, epoch, ::note) { fresh, decision, choice, valid ->
                check(valid()) { "发送授权已失效，请重新选择" }
                TransferTasks.admitSend(epoch, tasks)
                admitted.set(true)
                tasks.first().await(valid)
                protectReceiver()
                sendBatch(metas, tasks, fresh, decision, startMs, items, choice, text, epoch, operation, valid)
            }
        } catch (e: Exception) {
            val reason = if (epoch != TransferTasks.removalEpoch) "已暂停，请核对原任务后手动继续"
                else e.message?.takeIf { it.isNotBlank() } ?: "传输中断，请检查连接"
            if (operation.gate.userCancelled()) {
                if (admitted.get() && !TransferTasks.withdrawUnsent(epoch, tasks)) {
                    tasks.filter { it.active }.forEach { it.fail("已取消发送，请核对接收记录", null) }
                }
                return
            }
            if (!admitted.get()) {
                val message = if (epoch == TransferTasks.removalEpoch) reason else "已退出，未发送，请重新确认"
                SendPrompt.finish(operation, message)
                postResultNotification("AirClip 未发送", message, isError = true)
                return
            }
            SendPrompt.finish(operation, reason)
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

    private fun prepareSend(
        op: SendPrompt.Operation, peer: DeviceInfo, items: List<PushItemRequest>, metas: List<UriMeta>,
        tasks: List<TransferTasks.Job>, epoch: String, note: (String) -> Unit,
        send: (AirClipConfig, SendRouteCheck.Decision, SendWindow?, () -> Boolean) -> Unit
    ) {
        val id = peer.deviceId
        val cfg = op.config
        val gate = op.gate
        val sizes = metas.map { it.size }
        fun current(): Boolean {
            val c = prefs.loadConfig()
            return !worker.isShutdown && epoch == TransferTasks.removalEpoch && !gate.cancelled() &&
                sameGroup(cfg, c) && !prefs.isRemoved(id) && c.routes[id]?.conflict == null &&
                c.deviceRevision == cfg.deviceRevision && c.manual(id) == cfg.manual(id) &&
                c.defaultTargetId == cfg.defaultTargetId && tasks.none { it.state == "cancelled" }
        }
        fun verifyTarget() {
            check(current() && prefs.targetChoices().accepts(op.target) && peer.lanCertFp == op.target.fingerprint) {
                "设备、配对或权限已变化，请重新选择"
            }
        }
        var lastResume = -1L
        var nextDiscovery = 0L
        var frozen = false
        note("正在核验目标设备…")
        while (true) {
            if (gate.cancelled()) throw IOException("已取消发送")
            check(current()) { "设备组或通道设置已变化，请重新选择" }
            val ticket = gate.check()
            if (ticket == null) {
                Thread.sleep(200)
                continue
            }
            verifyTarget()
            val returned = ticket.resume != lastResume
            if (returned || ticket.requested != null) {
                verifySources(metas, freeze = frozen, valid = ::current)
                lastResume = ticket.resume
            }
            val now = android.os.SystemClock.elapsedRealtime()
            val discover = returned || ticket.requested != null || now >= nextDiscovery
            if (discover) nextDiscovery = now + 10_000L
            val latest = prefs.targetChoices().devices.singleOrNull { it.deviceId == id }
                ?: throw IOException("目标已隐藏或移除，请重新选择")
            val decision = SendRouteCheck.run(prefs, cfg, latest, sizes, discover, ::current)
            if (ticket != gate.check()) {
                if (decision.probe == null && decision.offer == null && !gate.wasOffered()) throw IOException(decision.reason)
                continue
            }
            verifyTarget()
            val fresh = prefs.loadConfig()
            if (decision.offer != null && !frozen) {
                val freezeStart = android.os.SystemClock.elapsedRealtime()
                // Establish content identity before showing any button. A long read may stale the probe.
                verifySources(metas, freeze = true, valid = ::current)
                frozen = true
                if (android.os.SystemClock.elapsedRealtime() - freezeStart > 500L) continue
            }
            if (decision.probe != null && gate.wasOffered() && !returned && ticket.requested == null) {
                verifySources(metas, true, ::current)
            }
            val refreshedMask = cfg.allowed(id) and fresh.allowed(id)
            if (decision.mask != refreshedMask ||
                (decision.offer != null && decision.offer.policy != fresh.routes[id]?.policy)) {
                throw IOException("通道权限已发生变化，请重新选择")
            }
            val result = gate.resolve(ticket, decision.probe != null, decision.offer, decision.reason)
            when (result) {
                SendGate.Result.STALE -> continue
                SendGate.Result.STOP -> throw IOException(decision.reason)
                SendGate.Result.WAIT -> {
                    val established = gate.check()
                    if (established?.requested == null) note("请在原页面确认发送到 ${peer.name}")
                    SendPrompt.update(op)
                    val waiting = established
                    for (i in 1..20) {
                        if (waiting == null || waiting.requested != null || gate.check() != waiting) break
                        Thread.sleep(100)
                    }
                }
                else -> {
                    if (gate.wasOffered()) SendPrompt.update(op)
                    fun valid(): Boolean {
                        val c = prefs.loadConfig()
                        return current() && c.allowed(id) == fresh.allowed(id) && c.routes[id]?.policy == fresh.routes[id]?.policy
                    }
                    val consent = if (result == SendGate.Result.LOCAL) null else {
                        val option = requireNotNull(decision.offer).option
                        SendWindow(items, option, ::valid).also { check(it.choose(option)) { "本批授权已失效" } }
                    }
                    verifyTarget()
                    if (!gate.admit()) continue
                    send(fresh, decision, consent, ::valid)
                    return
                }
            }
        }
    }

    private fun verifySources(metas: List<UriMeta>, freeze: Boolean, valid: () -> Boolean) {
        try {
            metas.forEachIndexed { i, m ->
                if (m.textBytes != null) return@forEachIndexed
                check(valid() && m.uri.scheme == "content")
                val fresh = inspectUri(m.uri, i)
                check(fresh == m)
                requireNotNull(contentResolver.openInputStream(m.uri)).use { stream ->
                    if (freeze) m.identity.verify(stream, m.size, valid = valid)
                }
            }
        } catch (_: Exception) { throw IOException("原文件、内容或读取权限已变化，请重新选择") }
    }

    private class RouteRejected : IOException("对方已关闭当前传输通道，请核对设置后重发")

    private fun sendBatch(
        metas: List<UriMeta>, tasks: List<TransferTasks.Job>, config: AirClipConfig,
        decision: SendRouteCheck.Decision, startMs: Long,
        items: List<PushItemRequest>, consent: SendWindow?, text: String?, epoch: String,
        operation: SendPrompt.Operation, valid: () -> Boolean
    ) {
        val resolved = decision.route
        val (target, lanAddr, vpsFresh) = resolved
        tasks.forEach { it.peer = target.name }
        val batchId = tasks.first().batch
        val fileTotal = metas.size
        val knownTotalBytes = metas.sumOf { it.size.coerceAtLeast(0) }
        val expectedBusTotal = knownTotalBytes.takeIf { it > 0 } ?: -1L
        val primaryKind = choosePrimaryKind(metas)
        val batchSummary = text?.let(::snippetText) ?: buildBatchSummary(metas)
        val syncSource = items.first().syncSource
        fun permitted(via: Int) = decision.mask and via != 0 && valid() &&
            prefs.loadConfig().allowsTransfer(config, target.deviceId, via)
        val startLock = Any()
        var announced = false
        fun started() = synchronized(startLock) {
            if (!announced) {
                check(valid() && prefs.targetChoices().accepts(operation.target) && operation.gate.start()) {
                    "授权或设备已变化，请核对原批次后重新选择"
                }
                announced = true
                awaitingSelection = false
                val message = when {
                    lanAddr != null && operation.gate.wasOffered() -> "已通过局域网开始发送"
                    consent?.option == SendOption.STORAGE -> "正在上传到服务器暂存"
                    else -> "正在发送到 ${target.name}"
                }
                SendPrompt.finish(operation, message)
            }
        }
        fun begin(index: Int, address: String?, route: String) {
            val task = tasks[index]
            val via = if (address != null) LAN else DIRECT
            check(permitted(via)) { "通道已关闭或连接配置已更改" }
            task.route = route
            if (address != null) {
                task.connectLan(AirClipNet.getLanHttp1Client(target.lanCertFp).forSend(), "https://$address/api/v1/lan/control", config.token, items[index]) { permitted(LAN) }
            } else {
                task.connect(AirClipNet.relayHttpClient, config.normalizedServerUrl() + "/api/v1/relay/control", config.token) { permitted(DIRECT) }
            }
            task.await { permitted(via) }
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

        fun makeStreamProvider(meta: UriMeta, job: TransferTasks.Job): () -> java.io.InputStream = {
            job.await(valid)
            val source = meta.textBytes?.inputStream() ?: contentResolver.openInputStream(meta.uri)
                ?: throw IOException("无法读取文件: ${meta.filename}")
            val raw = if (meta.identity.hash != null) {
                try {
                    meta.identity.pinned(cacheDir, source, meta.size, valid)
                } catch (_: Exception) {
                    throw IOException("原文件已变化、读取权限失效或空间不足，请重新选择")
                }
            } else source
            object : java.io.FilterInputStream(raw) {
                override fun read(): Int {
                    job.await(valid)
                    return super.read()
                }
                override fun read(b: ByteArray, off: Int, len: Int): Int {
                    job.await(valid)
                    return super.read(b, off, len)
                }
            }
        }

        fun sendingStream(meta: UriMeta, job: TransferTasks.Job): java.io.InputStream {
            check(prefs.targetChoices().accepts(operation.target)) { "设备身份或权限已变化，请重新确认" }
            val input = makeStreamProvider(meta, job)()
            try { started() } catch (e: Exception) { input.close(); throw e }
            return input
        }

        fun pushLanItem(address: String, i: Int, req: PushItemRequest, pinned: FileInputStream? = null, report: (Long) -> Unit): PushItemResult {
            val meta = metas[i]
            if (pinned != null) {
                val task = tasks[i]
                val source = { task.await { permitted(LAN) }; started(); pinned }
                val reader = AirClipNet.fileChannelChunkReader(pinned.channel)
                if (!AirClipNet.shouldUseLanMultipart(meta.size, meta.kind)) {
                    return AirClipNet.streamPushLan(address, target.lanCertFp, config.token, req, source) {
                        task.await { permitted(LAN) }; report(it)
                    }
                }
                return AirClipNet.streamPushLanMultipart(address, target.lanCertFp, config.token, req,
                    AirClipNet.RandomAccessChunkReader { offset, length ->
                        task.await { permitted(LAN) }
                        started()
                        reader.readChunk(offset, length)
                    }, source, report,
                    rediscover = if (req.receiptSha256.isNotEmpty()) ({ AirClipNet.discoverLanViaUdp(config.token) }) else null,
                    enabled = { permitted(LAN) })
            }
            if (meta.identity.hash != null) {
                val stream = contentResolver.openInputStream(meta.uri) ?: error("原文件不可读，请重新选择")
                return meta.identity.pinned(cacheDir, stream, meta.size) { permitted(LAN) }.use { file ->
                    pushLanItem(address, i, req, file, report)
                }
            }
            val source = { sendingStream(meta, tasks[i]) }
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
                            tasks[i].await { permitted(LAN) }
                            started()
                            reader.readChunk(offset, length)
                        }, fallbackStreamProvider = source,
                        onProgress = report,
                        rediscover = if (req.receiptSha256.isEmpty()) null else ({
                            check(permitted(LAN))
                            AirClipNet.discoverLanViaUdp(config.token)
                        }), enabled = { permitted(LAN) })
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
            indices.forEach {
                tasks[it].route = mode
                tasks[it].setBytes(0)
                perItemProgress.remove(it)
            }
            if (text == null && metas.all { it.size >= 0 }) {
                val probe = requireNotNull(decision.probe)
                check(probe.deviceId == target.deviceId && probe.receiptVersion >= 0 && permitted(LAN)) {
                    "目标身份或回执能力异常，未发送"
                }
                if (probe.receiptVersion == 1) {
                    check(indices.size == metas.size)
                    updateProgressNotification("正在核对原文件", "局域网 · ${metas.size} 项", 0, 100, true)
                    val sources = items.mapIndexed { i, req ->
                        val hash = metas[i].identity.hash ?: try {
                            makeStreamProvider(metas[i], tasks[i])().use { stream ->
                                LanSendLedger.digest(stream, req.size) { tasks[i].await { permitted(LAN) } }
                            }
                        } catch (_: Exception) { throw IOException("无法核对原文件或读取权限，请重新选择") }
                        LanSource(req.copy(receiptSha256 = hash), metas[i].uri.toString())
                    }
                    LanOutbox.send(applicationContext, config, target, address, sources, tasks, { permitted(LAN) }, ::done, probe,
                        waiting = { i ->
                            tasks[i].note("等待局域网恢复，尚未发送")
                            updateProgressNotification("等待局域网恢复", "第 ${i + 1} 项尚未发送", 0, 100, true)
                        }) { endpoint, request, pinned ->
                        val i = request.batchIndex
                        begin(i, endpoint, mode)
                        pushLanItem(endpoint, i, request, pinned) { progress(i, it, mode) }
                    }
                    return
                }
                val warning = "对端为旧版，仅本次直传，不支持中断恢复和回执核对"
                updateProgressNotification("局域网直传", warning, 0, 100, true)
                mainHandler.post { Toast.makeText(applicationContext, warning, Toast.LENGTH_LONG).show() }
            }
            val results = ConcurrentHashMap<Int, PushItemResult>()
            val (large, small) = indices.partition { AirClipNet.shouldUseLanMultipart(metas[it].size, metas[it].kind) }
            fun send(i: Int) {
                if (results.isNotEmpty() || !tasks[i].active) return
                val res = try {
                    begin(i, address, mode)
                    pushLanItem(address, i, items[i]) { progress(i, it, mode) }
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
                if (!tasks[i].active) continue
                if (res.networkFailure) throw IOException("局域网发送未确认，未自动重投")
                if (res.errorCode == "ROUTE_DISABLED") throw RouteRejected()
                throw IOException(res.errorMessage ?: "第 ${i + 1} 个文件发送失败")
            }
        }

        if (consent == null && lanAddr != null && permitted(LAN)) sendLocal(lanAddr)
        if (pending().isNotEmpty()) {
            if (consent == null) throw IOException("局域网连接中断，请核对接收记录，未自动重投")
            check(vpsFresh && consent.option == resolved.offerFor(target.deviceId, decision.mask) &&
                consent.permitsBatch(items)) { "本批公网授权已失效" }
            resetSpeedWindow()
        }
        val serverUrl = config.normalizedServerUrl()
        val direct = pending()
        var fallback = ""
        if (consent?.option == SendOption.ONLINE && direct.isNotEmpty() && permitted(DIRECT)) {
            if (vpsFresh && target.online) {
                var started = false
                tasks[direct.first()].await(valid)
                val setupDeadline = android.os.SystemClock.elapsedRealtime() + 15_000L
                val result = AirClipP2P.sendBatchOverP2P(
                    serverUrl = serverUrl, token = config.token, fromDeviceId = config.deviceId,
                    toDeviceId = target.deviceId, prefs = prefs,
                    setupRemainingMs = { if (permitted(DIRECT)) setupDeadline - android.os.SystemClock.elapsedRealtime() else 0L },
                    items = direct.map { i ->
                        AirClipP2P.BatchItem(items[i]) {
                            started = true
                            begin(i, null, "p2p")
                            sendingStream(metas[i], tasks[i]).buffered(64 * 1024)
                        }
                    },
                    onStatus = { message ->
                        direct.filter { tasks[it].active }.forEach { tasks[it].note(message) }
                        updateProgressNotification(if (started) "正在发送到 ${target.name}" else "正在连接 ${target.name}", message, 0, 100, true)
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
                    if (result.targetOffline || result.errorCode == "TARGET_OFFLINE") throw IOException("对方已离线，未暂存")
                    if (epoch != TransferTasks.removalEpoch || started || !result.canTryOnlineRelay() ||
                        tasks.any { it.state == "done" || it.bytes > 0 }) {
                        throw IOException("连接中断，请核对接收结果，未自动重投")
                    }
                    if (!permitted(RELAY)) throw IOException(result.errorMessage ?: "P2P 连接失败，未启用在线中转")
                    fallback = "P2P 连接失败，改用在线中转"
                } else check(result.completedCount == direct.size) { "P2P 回执不完整，未自动重投" }
            } else throw IOException("在线状态已失效，未上传")
        }
        val relay = pending()
        var relaySummary: RelayBatchSummary? = null
        if (relay.isNotEmpty()) {
            // Server presence alone never authorizes an active upload.
            check(consent != null && relay.size == items.size && consent.permitsBatch(items)) { "本批未授权中转或已有项目送达，未重投" }
            if (!permitted(RELAY)) throw IOException("未启用公网中转")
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
                    job.await { permitted(RELAY) }
                    AirClipNet.streamPushRelaySmart(serverUrl, config.token, items[i],
                        { sendingStream(meta, job) }, lanes, enabled = { permitted(RELAY) }, resumeId = resume,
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

        if (tasks.any { it.state == "done" } && !announced) started()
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
            "已暂存服务器，等待对方领取 · ${formatBytes(finalTransferredBytes)}"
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
    ) {
        val identity = SendContentIdentity()
    }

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
            "AirClip_${index + 1}$suffix"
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
            .setContentText(subtitle ?: "正在连接…")
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setProgress(max, progress, indeterminate)
            .apply { if (!awaitingSelection) setContentIntent(pi) }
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
        const val ACTION_CLIPBOARD_PUSH = "com.airclip.ACTION_CLIPBOARD_PUSH"
        private const val EXTRA_EPOCH = "removal_epoch"
        private const val EXTRA_OPERATION = "send_operation"

        private fun dispatch(context: Context, request: Intent, target: TargetChoice) {
            val host = context as? android.app.Activity ?: error("请在原页面重新发送")
            val op = SendPrompt.open(host, target)
            try {
                request.putExtra(EXTRA_OPERATION, op.key)
                ContextCompat.startForegroundService(context, request)
            } catch (e: Exception) {
                SendPrompt.finish(op)
                throw e
            }
        }
        private const val EXTRA_LAN_RESUME = "lan_resume"
        private const val EXTRA_LAN_PARTIALS = "lan_partials"

        internal fun resumeLan(context: Context, id: String, epoch: String, requested: IntArray) {
            ContextCompat.startForegroundService(context, Intent(context, UploadForegroundService::class.java)
                .putExtra(EXTRA_EPOCH, epoch).putExtra(EXTRA_LAN_RESUME, id).putExtra(EXTRA_LAN_PARTIALS, requested))
        }
        private const val EXTRA_URIS = "extra_uris"
        private const val EXTRA_TEXT = "extra_text"
        private const val EXTRA_TARGET_DEVICE_ID = "extra_target_device_id"
        private const val EXTRA_SYNC_SOURCE = "extra_sync_source"
        private const val CHANNEL_PROGRESS = "airclip_progress"
        private const val CHANNEL_RESULT = "airclip_result"
        private const val ONGOING_NOTIFICATION_ID = 4101
        private const val RESULT_NOTIFICATION_BASE_ID = 4200
        private val resultCounter = AtomicInteger(0)

        internal fun startForUris(context: Context, uris: List<Uri>, target: TargetChoice) {
            if (uris.isEmpty()) return
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                putExtra(EXTRA_EPOCH, TransferTasks.removalEpoch)
                putParcelableArrayListExtra(EXTRA_URIS, ArrayList(uris))
                putExtra(EXTRA_SYNC_SOURCE, "share")
                putExtra(EXTRA_TARGET_DEVICE_ID, target.id)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
            // Attach ClipData so Android transfers temporary read grants for EVERY content:// URI
            val clip = ClipData.newRawUri("AirClipBatch", uris[0])
            for (i in 1 until uris.size) {
                clip.addItem(ClipData.Item(uris[i]))
            }
            intent.clipData = clip
            dispatch(context, intent, target)
        }

        internal fun startForText(
            context: Context,
            text: String,
            target: TargetChoice,
            syncSource: String = "share"
        ) {
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                putExtra(EXTRA_EPOCH, TransferTasks.removalEpoch)
                putExtra(EXTRA_TEXT, text)
                putExtra(EXTRA_SYNC_SOURCE, syncSource)
                putExtra(EXTRA_TARGET_DEVICE_ID, target.id)
            }
            dispatch(context, intent, target)
        }

        internal fun queueClipboard(context: Context, prefs: AirClipPrefs, localClipboardText: String?,
                           localClipboardUri: Uri?, target: TargetChoice, epoch: String = TransferTasks.removalEpoch): ClipboardActionOutcome {
            val reason = when {
                !prefs.loadConfig().isConfigured -> "请先完成配对"
                localClipboardUri == null && localClipboardText.isNullOrBlank() -> "手机剪贴板为空"
                else -> runCatching {
                    check(epoch == TransferTasks.removalEpoch)
                    startForClipboardPush(context, localClipboardText, localClipboardUri, target, epoch)
                }.exceptionOrNull()?.let { "无法启动发送服务" }
            }
            return ClipboardActionOutcome(reason == null, "push", if (reason == null) "queued" else "error",
                message = reason ?: "正在连接…", error = reason)
        }

        internal fun startForClipboardPush(
            context: Context,
            clipText: String?,
            clipUri: Uri?,
            target: TargetChoice,
            epoch: String = TransferTasks.removalEpoch
        ) {
            val intent = Intent(context, UploadForegroundService::class.java).apply {
                putExtra(EXTRA_EPOCH, epoch)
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
                putExtra(EXTRA_TARGET_DEVICE_ID, target.id)
            }
            dispatch(context, intent, target)
        }
    }
}
