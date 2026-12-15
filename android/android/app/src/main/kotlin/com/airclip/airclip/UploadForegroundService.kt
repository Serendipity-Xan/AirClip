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
import java.util.concurrent.Future
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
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

        val routeLabel = if (useLan && lanAddr != null) "局域网直连" else "公网中转"
        updateProgressNotification(
            title = "正在发送到 ${target.name}",
            subtitle = "$routeLabel · 文本剪贴板",
            progress = 0,
            max = 100,
            indeterminate = true
        )

        val res = Routes.sendSingle(prefs, target, lanAddr, req, streamProvider)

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

    private fun processUrisJob(uris: List<Uri>, preferredTargetId: String?, retry: Boolean = true,
                               batchId: String = "b_${AirClipNet.randomHex(8)}") {
        val startMs = System.currentTimeMillis()
        var config = prefs.loadConfig()
        val metas = uris.mapIndexed { idx, uri -> inspectUri(uri, idx) }
        val knownTotalBytes = metas.sumOf { if (it.size > 0) it.size else 0L }
        val primaryKind = choosePrimaryKind(metas)
        val batchSummary = buildBatchSummary(metas)

        val firstFilename = metas.firstOrNull()?.filename ?: batchSummary
        val fileTotal = metas.size.coerceAtLeast(1)
        val expectedBusTotal = if (knownTotalBytes > 0L) knownTotalBytes else -1L
        val initialPeerName = preferredTargetId?.let { id ->
            prefs.getRemoteDevices().firstOrNull { it.deviceId == id }?.name
        } ?: "目标设备"

        if (!config.isConfigured) {
            val errMsg = "请先打开 AirClip 完成配对配置"
            TransferProgressBus.publishCompleted(
                context = applicationContext,
                transferId = batchId,
                direction = "sending",
                filename = firstFilename,
                fileIndex = 1,
                fileTotal = fileTotal,
                bytesTotal = knownTotalBytes,
                route = "",
                peerName = "未配置",
                error = errMsg
            )
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = "",
                targetName = "未配置",
                fileCount = metas.size,
                totalBytes = knownTotalBytes,
                kind = primaryKind,
                summary = batchSummary,
                error = errMsg,
                startMs = startMs
            )
            return
        }

        val isForceVpsMissingServer = config.routes.isEmpty() && !config.allowLan && config.allowVps && config.serverUrl.isBlank()
        if (isForceVpsMissingServer) {
            val errMsg = "强制 VPS 模式需要先配置服务器地址"
            TransferProgressBus.publishCompleted(
                context = applicationContext,
                transferId = batchId,
                direction = "sending",
                filename = firstFilename,
                fileIndex = 1,
                fileTotal = fileTotal,
                bytesTotal = knownTotalBytes,
                route = "",
                peerName = initialPeerName,
                error = errMsg
            )
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = initialPeerName,
                fileCount = metas.size,
                totalBytes = knownTotalBytes,
                kind = primaryKind,
                summary = batchSummary,
                error = errMsg,
                startMs = startMs
            )
            return
        }

        val useLan = config.effectiveLanEnabled

        TransferProgressBus.publishProgress(
            context = applicationContext,
            transferId = batchId,
            direction = "sending",
            filename = firstFilename,
            fileIndex = 1,
            fileTotal = fileTotal,
            bytesDone = 0L,
            bytesTotal = expectedBusTotal,
            speedBps = 0L,
            route = "",
            peerName = initialPeerName,
            force = true
        )

        val connectSubtitle = when {
            !useLan && config.effectiveVpsEnabled -> "正在连接公网通道..."
            !config.effectiveVpsEnabled -> "正在探测局域网直连通道..."
            else -> "正在并发探测局域网通道..."
        }
        updateProgressNotification(
            title = "AirClip 正在连接目标设备",
            subtitle = connectSubtitle,
            progress = 0,
            max = 100,
            indeterminate = true
        )

        val resolved = AirClipClipboardSync.resolveTargetAndRoute(config, prefs, preferredTargetId)
        config = prefs.loadConfig()
        if (resolved == null) {
            val errMsg = when {
                !config.allowVps -> "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
                !config.allowLan -> "强制 VPS 模式：未找到可用的目标设备，请确认服务器连接正常且电脑端已注册"
                else -> "未找到可用的目标设备，请先在电脑端启动 AirClip"
            }
            TransferProgressBus.publishCompleted(
                context = applicationContext,
                transferId = batchId,
                direction = "sending",
                filename = firstFilename,
                fileIndex = 1,
                fileTotal = fileTotal,
                bytesTotal = knownTotalBytes,
                route = "",
                peerName = initialPeerName,
                error = errMsg
            )
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = preferredTargetId.orEmpty(),
                targetName = initialPeerName,
                fileCount = metas.size,
                totalBytes = knownTotalBytes,
                kind = primaryKind,
                summary = batchSummary,
                error = errMsg,
                startMs = startMs
            )
            return
        }

        val (target, initialLanAddr, vpsFresh) = resolved
        val allowed=config.allowed(target.deviceId)
        val useVps=allowed and (DIRECT or RELAY)!=0
        fun unchanged()=prefs.loadConfig().allowed(target.deviceId)==allowed
        if(allowed==0){
            recordAndNotifyFailure(batchId,target.deviceId,target.name,metas.size,knownTotalBytes,primaryKind,batchSummary,"当前通道需要连接服务器，请启用局域网或重新连接服务器，请确认设置后重发",startMs)
            return
        }
        require(target.deviceId != config.deviceId) {"不能向本机发送"}
        val tasks=metas.mapIndexed { i,m -> TransferTasks.add(TransferTasks.Job(batchId,i,metas.size,m.filename,target.name,m.size,true)) }
        try {
        // Re-plan only on an explicit refusal before delivery. Never replay a partially delivered batch.
        fun retryRejected(code: String?, completed: Int): Boolean {
            if (!retry || code != "ROUTE_DISABLED" || completed != 0 || tasks.any { !it.active }) return false
            tasks.forEach { it.finish(false) }
            processUrisJob(uris, target.deviceId, retry = false, batchId = batchId)
            return true
        }
        fun begin(i:Int,lan:String?):Boolean {
            val task=tasks[i]
            if(task.state=="cancelled") return false
            if(lan!=null){
                task.route="lan"
                task.connect(AirClipNet.getLanHttp1Client(target.lanCertFp),"https://$lan/api/v1/lan/control",config.token)
            }else{
                task.route="stream"
                task.connect(AirClipNet.relayHttpClient,config.normalizedServerUrl()+"/api/v1/relay/control",config.token) { !prefs.loadConfig().disconnected }
            }
            return try {task.await();true} catch(_:IOException){false}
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

        fun pushLanItem(
            lanAddr: String,
            index: Int,
            meta: UriMeta,
            onProgress: (Long) -> Unit
        ): PushItemResult {
            if(!begin(index,lanAddr)) return PushItemResult(false,409,"cancelled",0)
            val req = makeReq(index, meta)
            val fallbackProvider = makeStreamProvider(meta)
            if (!AirClipNet.shouldUseLanMultipart(meta.size, meta.kind)) {
                return AirClipNet.streamPushLan(
                    lanAddr = lanAddr,
                    certFp = target.lanCertFp,
                    token = config.token,
                    req = req,
                    streamProvider = fallbackProvider,
                    onProgress = onProgress
                )
            }
            val pfd = try {
                contentResolver.openFileDescriptor(meta.uri, "r")
            } catch (_: Exception) {
                null
            }
            if (pfd == null) {
                return AirClipNet.streamPushLan(
                    lanAddr = lanAddr,
                    certFp = target.lanCertFp,
                    token = config.token,
                    req = req,
                    streamProvider = fallbackProvider,
                    onProgress = onProgress
                )
            }
            return pfd.use { descriptor ->
                try {
                    FileInputStream(descriptor.fileDescriptor).use { fis ->
                        val ch = fis.channel
                        val chSize = try {
                            ch.size()
                        } catch (_: Exception) {
                            -1L
                        }
                        if (chSize >= meta.size && meta.size > 0L) {
                            AirClipNet.streamPushLanMultipart(
                                lanAddr = lanAddr,
                                certFp = target.lanCertFp,
                                token = config.token,
                                req = req,
                                chunkReader = AirClipNet.fileChannelChunkReader(ch),
                                fallbackStreamProvider = fallbackProvider,
                                onProgress = onProgress
                            )
                        } else {
                            AirClipNet.streamPushLan(
                                lanAddr = lanAddr,
                                certFp = target.lanCertFp,
                                token = config.token,
                                req = req,
                                streamProvider = fallbackProvider,
                                onProgress = onProgress
                            )
                        }
                    }
                } catch (_: Exception) {
                    AirClipNet.streamPushLan(
                        lanAddr = lanAddr,
                        certFp = target.lanCertFp,
                        token = config.token,
                        req = req,
                        streamProvider = fallbackProvider,
                        onProgress = onProgress
                    )
                }
            }
        }

        val completedIndices = ConcurrentHashMap.newKeySet<Int>()
        var finalMode = if (useLan && initialLanAddr != null) "lan" else "stream"
        val transferredTotal = AtomicLong(0L)

        // =====================================================================
        // Tier 1: LAN HTTPS Direct (300ms TLS cert-pinned probe passed)
        //  - Small/medium files (<= 8 MiB): up to 4 concurrent files on pooled HTTP/1.1 TLS sockets
        //  - Large files (> 8 MiB): 1 file at a time with 4~6 parallel HTTP/1.1 multipart workers (4 MiB chunks)
        // =====================================================================
        if (useLan && initialLanAddr != null) {
            notifyBatchProgress("lan", "局域网直连", 1, metas[0].filename, forceBus = true)
            val indexedMetas = metas.indices.map { it to metas[it] }
            val smallLan = indexedMetas.filter { (_, m) -> !AirClipNet.shouldUseLanMultipart(m.size, m.kind) }
            val largeLan = indexedMetas.filter { (_, m) -> AirClipNet.shouldUseLanMultipart(m.size, m.kind) }

            val lanCompletedCount = AtomicInteger(0)
            val lanFirstError = AtomicReference<Pair<Int, PushItemResult>?>(null)

            // 1A. Small/medium files concurrently (up to 4)
            if (smallLan.isNotEmpty()) {
                val concurrency = smallLan.size.coerceAtMost(AirClipNet.LAN_BATCH_FILE_CONCURRENCY)
                if (concurrency <= 1) {
                    for ((idx, meta) in smallLan) {
                        if (lanFirstError.get() != null) break
                        val res = pushLanItem(initialLanAddr, idx, meta) { sent ->
                            tasks[idx].progress(sent);perItemProgress[idx] = sent
                            notifyBatchProgress("lan", "局域网直连", lanCompletedCount.get() + 1, meta.filename)
                        }
                        if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                            tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
                            transferredTotal.addAndGet(res.bytesTransferred)
                            completedIndices.add(idx)
                            finalMode = res.mode
                            lanCompletedCount.incrementAndGet()
                        } else {
                            lanFirstError.compareAndSet(null, idx to res)
                            break
                        }
                    }
                } else {
                    val pool = Executors.newFixedThreadPool(concurrency)
                    val futures = ArrayList<Future<*>>(smallLan.size)
                    try {
                        for ((idx, meta) in smallLan) {
                            futures.add(pool.submit {
                                if (lanFirstError.get() != null) return@submit
                                val res = pushLanItem(initialLanAddr, idx, meta) { sent ->
                                    tasks[idx].progress(sent);perItemProgress[idx] = sent
                                    notifyBatchProgress("lan", "局域网直连", lanCompletedCount.get() + 1, meta.filename)
                                }
                                if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                                    tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
                                    transferredTotal.addAndGet(res.bytesTransferred)
                                    completedIndices.add(idx)
                                    finalMode = res.mode
                                    lanCompletedCount.incrementAndGet()
                                } else {
                                    lanFirstError.compareAndSet(null, idx to res)
                                }
                            })
                        }
                        for (f in futures) {
                            if (lanFirstError.get() != null) {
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

            // 1B. Large files (> 8 MiB): 1 file at a time with 4~6 parallel chunk workers
            if (lanFirstError.get() == null) {
                for ((idx, meta) in largeLan) {
                    val res = pushLanItem(initialLanAddr, idx, meta) { sent ->
                        tasks[idx].progress(sent);perItemProgress[idx] = sent
                        notifyBatchProgress("lan", "局域网直连", lanCompletedCount.get() + 1, meta.filename)
                    }
                    if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                        tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
                        transferredTotal.addAndGet(res.bytesTransferred)
                        completedIndices.add(idx)
                        finalMode = res.mode
                        lanCompletedCount.incrementAndGet()
                    } else {
                        lanFirstError.compareAndSet(null, idx to res)
                        break
                    }
                }
            }

            val lanErrPair = lanFirstError.get()
            if (lanErrPair != null) {
                val (failedIdx, failedRes) = lanErrPair
                if (retryRejected(failedRes.errorCode, completedIndices.size)) return
                if (failedRes.networkFailure && useVps && unchanged()) {
                    // LAN dropped mid-batch -> clear incomplete items' progress and fall through to Tier 2/3
                    for (idx in metas.indices) {
                        if (idx !in completedIndices) {
                            perItemProgress.remove(idx)
                        }
                    }
                    resetSpeedWindow()
                } else {
                    val failedMeta = metas[failedIdx]
                    val errMsg = if (!unchanged()) "传输通道已修改，原连接中断，请重新发送" else if (!config.allowVps && failedRes.networkFailure) {
                        "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
                    } else {
                        failedRes.errorMessage ?: "第 ${failedIdx + 1} 个文件发送失败"
                    }
                    TransferProgressBus.publishCompleted(
                        context = applicationContext,
                        transferId = batchId,
                        direction = "sending",
                        filename = failedMeta.filename,
                        fileIndex = failedIdx + 1,
                        fileTotal = fileTotal,
                        bytesTotal = if (knownTotalBytes > 0L) knownTotalBytes else transferredTotal.get(),
                        route = "lan",
                        peerName = target.name,
                        error = errMsg
                    )
                    recordAndNotifyFailure(
                        batchId = batchId,
                        targetId = target.deviceId,
                        targetName = target.name,
                        fileCount = metas.size,
                        totalBytes = if (knownTotalBytes > 0) knownTotalBytes else transferredTotal.get(),
                        kind = primaryKind,
                        summary = batchSummary,
                        error = errMsg,
                        startMs = startMs
                    )
                    return
                }
            }
        }

        var remainingIndices = metas.indices.filter { it !in completedIndices }

        // If VPS is disabled (Force LAN or Pure LAN without server URL), never enter Tier 2 P2P or Tier 3 VPS
        if (remainingIndices.isNotEmpty() && !useVps) {
            val firstPending = remainingIndices.first()
            val errMsg = if (!config.allowVps) {
                "强制局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi"
            } else {
                "纯局域网模式：未连接到目标电脑，请确认在同一 Wi-Fi 且电脑端 AirClip 正在运行"
            }
            TransferProgressBus.publishCompleted(
                context = applicationContext,
                transferId = batchId,
                direction = "sending",
                filename = metas[firstPending].filename,
                fileIndex = firstPending + 1,
                fileTotal = fileTotal,
                bytesTotal = if (knownTotalBytes > 0L) knownTotalBytes else transferredTotal.get(),
                route = "lan",
                peerName = target.name,
                error = errMsg
            )
            recordAndNotifyFailure(
                batchId = batchId,
                targetId = target.deviceId,
                targetName = target.name,
                fileCount = metas.size,
                totalBytes = if (knownTotalBytes > 0) knownTotalBytes else transferredTotal.get(),
                kind = primaryKind,
                summary = batchSummary,
                error = errMsg,
                startMs = startMs
            )
            return
        }

        // =====================================================================
        // Tier 2: P2P UDP 国内直连 (STUN + UDP Hole Punch + AES-256-GCM SACK)
        // Attempted when LAN is unavailable/dropped/disabled and VPS is enabled
        // =====================================================================
        val serverUrl = config.normalizedServerUrl()
        if (remainingIndices.isNotEmpty() && allowed and DIRECT!=0 && unchanged() && (target.online || !vpsFresh)) {
            val p2pIndices = remainingIndices.filter {tasks[it].active}
            if(p2pIndices.isEmpty())return
            val p2pItems = p2pIndices.map { idx ->
                val meta = metas[idx]
                AirClipP2P.BatchItem(
                    req = makeReq(idx, meta),
                    streamProvider = {
                        if(!begin(idx,null)) throw IOException("传输已取消")
                        tasks[idx].route="p2p"
                        makeStreamProvider(meta)()
                    }
                )
            }

            val firstPending = p2pIndices.first()
            notifyBatchProgress("p2p", "P2P 国内直连", completedIndices.size + 1, metas[firstPending].filename, forceBus = true)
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
                prefs = prefs,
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
                    val globalIdx = p2pIndices[relIdx]
                    tasks[globalIdx].progress(bytesAcked)
                    perItemProgress[globalIdx] = bytesAcked
                    notifyBatchProgress("p2p", "P2P 国内直连", globalIdx + 1, metas[globalIdx].filename)
                }
            )

            if (retryRejected(p2pRes.errorCode, completedIndices.size + p2pRes.completedCount)) return
            if (p2pRes.ok) {
                transferredTotal.addAndGet(p2pRes.bytesTransferred)
                completedIndices.addAll(p2pIndices)
                finalMode = "p2p"
            } else {
                // Keep any items already confirmed over P2P, clear incomplete item progress, fall through to Tier 3
                if (p2pRes.completedCount > 0) {
                    val doneCount = p2pRes.completedCount.coerceAtMost(p2pIndices.size)
                    for (i in 0 until doneCount) {
                        completedIndices.add(p2pIndices[i])
                    }
                    transferredTotal.addAndGet(p2pRes.bytesTransferred)
                    finalMode = "p2p"
                }
                for (idx in p2pIndices) {
                    if (idx !in completedIndices) {
                        perItemProgress.remove(idx)
                    }
                }
                resetSpeedWindow()
            }
            completedIndices.forEach {tasks[it].finish(true)}
            remainingIndices = metas.indices.filter { it !in completedIndices && tasks[it].active }
        }

        // =====================================================================
        // Tier 3: VPS Multi-Stream Parallel Relay
        //  - Large files (> 2 MiB): 1 file at a time with adaptive parallel HTTP/1.1 multipart
        //  - Small/medium files (<= 2 MiB): up to 4 concurrent files on pooled OkHttpClient
        // =====================================================================
        if (remainingIndices.isNotEmpty()) {
            if(allowed and RELAY==0 || !unchanged()) {
                recordAndNotifyFailure(batchId,target.deviceId,target.name,metas.size,knownTotalBytes,primaryKind,batchSummary,"直连中断或通道已修改，未转中转，请重发",startMs)
                return
            }
            val firstPending = remainingIndices.first()
            notifyBatchProgress("stream", "公网加速中转", completedIndices.size + 1, metas[firstPending].filename, forceBus = true)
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
            val remaining = remainingIndices.map { it to metas[it] }
            val smallBatch = remaining.filter { (_, m) ->
                !AirClipNet.shouldUseMultipart(m.size, maxThreads, m.kind)
            }
            val largeBatch = remaining.filter { (_, m) ->
                AirClipNet.shouldUseMultipart(m.size, maxThreads, m.kind)
            }

            val completedCounter = AtomicInteger(completedIndices.size)
            val firstError = AtomicReference<PushItemResult?>(null)
            val tier3Bytes = java.util.concurrent.atomic.AtomicLong(0L)
            val tier3Mode = AtomicReference("stream")

            // 3A. Small/medium files (<= 2 MiB or 1-thread mode): single-stream push (up to 4 concurrent files)
            if (smallBatch.isNotEmpty()) {
                val fileConcurrency = smallBatch.size.coerceAtMost(maxThreads.coerceAtMost(4))
                if (fileConcurrency <= 1) {
                    for ((idx, meta) in smallBatch) {
                        if (firstError.get() != null) break
                        if (!begin(idx,null)) continue
                        val res = AirClipNet.streamPushRelay(
                            serverUrl = serverUrl,
                            token = config.token,
                            req = makeReq(idx, meta),
                            streamProvider = makeStreamProvider(meta),
                            onProgress = { sent ->
                                tasks[idx].progress(sent);perItemProgress[idx] = sent
                                notifyBatchProgress("stream", "公网加速中转", completedCounter.get() + 1, meta.filename)
                            }
                        )
                        if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                            tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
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
                                if (!begin(idx,null)) return@submit
                                val res = AirClipNet.streamPushRelay(
                                    serverUrl = serverUrl,
                                    token = config.token,
                                    req = makeReq(idx, meta),
                                    streamProvider = makeStreamProvider(meta),
                                    onProgress = { sent ->
                                        tasks[idx].progress(sent);perItemProgress[idx] = sent
                                        notifyBatchProgress("stream", "公网加速中转", completedCounter.get() + 1, meta.filename)
                                    }
                                )
                                if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                                    tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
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
                    if(!begin(idx,null)) continue
                    val res = AirClipNet.streamPushRelayMultipart(
                        serverUrl = serverUrl,
                        token = config.token,
                        req = makeReq(idx, meta),
                        streamProvider = makeStreamProvider(meta),
                        maxWorkers = maxThreads,
                        onProgress = { sent ->
                            tasks[idx].progress(sent);perItemProgress[idx] = sent
                            notifyBatchProgress("stream", "公网加速中转", completedCounter.get() + 1, meta.filename)
                        }
                    )
                    if (tasks[idx].state=="cancelled") {completedIndices.add(idx)} else if (res.ok) {
                        tasks[idx].finish(true);perItemProgress[idx] = res.bytesTransferred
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
                if (retryRejected(err.errorCode, completedCounter.get())) return
                val errMsg = err.errorMessage ?: "公网加速中转失败"
                TransferProgressBus.publishCompleted(
                    context = applicationContext,
                    transferId = batchId,
                    direction = "sending",
                    filename = batchSummary,
                    fileIndex = (completedCounter.get() + 1).coerceIn(1, fileTotal),
                    fileTotal = fileTotal,
                    bytesTotal = if (knownTotalBytes > 0L) knownTotalBytes else (transferredTotal.get() + tier3Bytes.get()),
                    route = "stream",
                    peerName = target.name,
                    error = errMsg
                )
                recordAndNotifyFailure(
                    batchId = batchId,
                    targetId = target.deviceId,
                    targetName = target.name,
                    fileCount = metas.size,
                    totalBytes = if (knownTotalBytes > 0) knownTotalBytes else (transferredTotal.get() + tier3Bytes.get()),
                    kind = primaryKind,
                    summary = batchSummary,
                    error = errMsg,
                    startMs = startMs
                )
                return
            }

            transferredTotal.addAndGet(tier3Bytes.get())
            finalMode = tier3Mode.get()
        }

        val delivered=metas.filterIndexed {i,_->tasks[i].state=="done"}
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
            bytesTotal = if (knownTotalBytes > 0L) knownTotalBytes else finalTransferredBytes,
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
            summary = if(delivered.size==metas.size)batchSummary else "${delivered.size} 个文件",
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
        } finally { tasks.forEach { if(it.active || it.state=="cancelled") it.finish(false) } }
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
