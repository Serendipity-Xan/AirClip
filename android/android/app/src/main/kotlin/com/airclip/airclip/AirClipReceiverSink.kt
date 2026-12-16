package com.airclip.airclip

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.provider.MediaStore
import androidx.core.app.NotificationCompat
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.util.Locale
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * Platform-adaptive zero-copy receiver sink for Android.
 *
 * - image -> MediaStore.Images (Pictures/AirClip) — appears immediately in Gallery
 * - video -> MediaStore.Video (Movies/AirClip) — 64KB zero-temp streaming
 * - file  -> MediaStore.Downloads (Download/AirClip)
 * - text  -> UTF-8 (<= 1 MiB) -> EchoGuard -> ClipboardManager + notification with quick "复制" action
 */
object AirClipReceiverSink {
    private const val BUFFER_SIZE = 262_144 // 256 KiB
    private const val MAX_TEXT_BYTES = 1024 * 1024 // 1 MiB
    private const val MAX_HISTORY_TEXT_PREVIEW_CHARS = 4000
    private const val CHANNEL_RECEIVED = "airclip_received"
    private const val NOTIF_BASE_ID = 4600
    private val notifCounter = AtomicInteger(0)
    private val mainHandler = Handler(Looper.getMainLooper())

    data class IncomingMeta(
        val transferId: String,
        val batchId: String,
        val batchIndex: Int,
        val batchTotal: Int,
        val fromDeviceId: String,
        val fromDeviceName: String,
        val kind: String, // "image" | "video" | "file" | "text"
        val filename: String,
        val mimeType: String,
        val size: Long,
        val mode: String, // "lan" | "usb" | "p2p" | "stream" | "offline"
        val syncSource: String // "share" | "clipboard"
    )

    data class ReceiveOutcome(
        val ok: Boolean,
        val bytesReceived: Long,
        val kind: String,
        val savedUri: String? = null,
        val textPreview: String? = null,
        val error: String? = null,
        val skipped: Boolean = false
    )

    fun receiveStream(
        context: Context,
        prefs: AirClipPrefs,
        meta: IncomingMeta,
        inputStream: InputStream,
        postNotification: Boolean = true
    ): ReceiveOutcome {
        val appCtx = context.applicationContext
        val startMs = System.currentTimeMillis()
        val normalizedKind = normalizeKind(meta.kind, meta.mimeType)
        val normalizedSyncSource = if (meta.syncSource.equals("clipboard", ignoreCase = true)) {
            "clipboard"
        } else {
            "share"
        }

        val job=TransferTasks.receive(context,meta)
        val source=job.wrap(inputStream)
        val outcome=try {
            when (normalizedKind) {
                "text" -> handleTextStream(
                    appCtx,
                    prefs,
                    meta,
                    normalizedSyncSource,
                    source,
                    startMs,
                    postNotification
                )
                else -> handleMediaOrFileStream(
                    appCtx,
                    prefs,
                    meta,
                    normalizedKind,
                    normalizedSyncSource,
                    source,
                    startMs,
                    postNotification
                )
            }
        } catch (e: Exception) {
            ReceiveOutcome(
                ok = false,
                bytesReceived = 0L,
                kind = normalizedKind,
                error = e.message ?: "接收数据失败"
            )
        }
        job.finish(outcome.ok)
        if(job.state=="cancelled" && meta.mode=="offline") runCatching {prefs.loadConfig().let {AirClipNet.ackRelayItem(it.normalizedServerUrl(),it.token,meta.transferId)}}
        return outcome
    }

    /**
     * Commits a pre-assembled local temp file (e.g., from parallel LAN multipart FileChannel writes)
     * into Android MediaStore / external storage, publishes completion on TransferProgressBus,
     * records history and posts a notification. Relay v2 owns its temp file across retries.
     */
    fun receivePreassembledFile(
        context: Context,
        prefs: AirClipPrefs,
        meta: IncomingMeta,
        sourceFile: File,
        startedAtMs: Long = System.currentTimeMillis(),
        postNotification: Boolean = true,
        relayCheckpoint: (() -> Unit)? = null
    ): ReceiveOutcome {
        val appCtx = context.applicationContext
        val normalizedKind = normalizeKind(meta.kind, meta.mimeType)
        val normalizedSyncSource = if (meta.syncSource.equals("clipboard", ignoreCase = true)) {
            "clipboard"
        } else {
            "share"
        }
        val safeName = sanitizeFilename(meta.filename, normalizedKind)
        val mime = meta.mimeType.ifBlank { defaultMimeForKind(normalizedKind) }
        val transferId = meta.transferId.ifBlank { "rx_${AirClipNet.randomHex(6)}" }
        val fileIndex = (meta.batchIndex + 1).coerceAtLeast(1)
        val fileTotal = meta.batchTotal.coerceAtLeast(fileIndex)
        val route = meta.mode.ifBlank { "lan" }
        val peerName = meta.fromDeviceName.ifBlank { "远端设备" }
        val expectedTotal = if (meta.size > 0L) meta.size else sourceFile.length()

        return try {
            val checkCopy: (Long) -> Unit = { relayCheckpoint?.invoke() }
            val (savedUri, bytesWritten) = FileInputStream(sourceFile).use { fis ->
                val required = expectedTotal.takeIf { relayCheckpoint != null }
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                    saveViaMediaStoreQ(appCtx, normalizedKind, safeName, mime, fis, checkCopy, required)
                } else {
                    saveLegacyExternal(appCtx, normalizedKind, safeName, mime, fis, checkCopy, required)
                }
            }

            // Once published, optional UI or history failures must never trigger a second copy.
            runCatching { TransferProgressBus.publishCompleted(
                context = appCtx,
                transferId = transferId,
                direction = "receiving",
                filename = safeName,
                fileIndex = fileIndex,
                fileTotal = fileTotal,
                bytesTotal = if (bytesWritten > 0L) bytesWritten else expectedTotal.coerceAtLeast(0L),
                route = route,
                peerName = peerName,
                error = null
            ) }

            val durationMs = (System.currentTimeMillis() - startedAtMs).coerceAtLeast(1L)
            val entry = TransferHistoryEntry(
                id = transferId,
                timestamp = System.currentTimeMillis(),
                targetId = meta.fromDeviceId,
                targetName = peerName,
                route = route,
                fileCount = 1,
                totalBytes = bytesWritten,
                primaryKind = normalizedKind,
                summary = safeName,
                error = null,
                durationMs = durationMs,
                direction = "received",
                syncSource = normalizedSyncSource,
                textPreview = null,
                savedUri = savedUri.toString()
            )
            runCatching { prefs.appendHistory(entry) }
            runCatching { broadcastHistoryUpdated(appCtx) }

            if (postNotification) runCatching {
                postFileReceivedNotification(
                    context = appCtx,
                    fromName = meta.fromDeviceName,
                    filename = safeName,
                    kind = normalizedKind,
                    mime = mime,
                    bytes = bytesWritten,
                    mode = meta.mode,
                    savedUri = savedUri
                )
            }

            ReceiveOutcome(
                ok = true,
                bytesReceived = bytesWritten,
                kind = normalizedKind,
                savedUri = savedUri.toString()
            )
        } catch (e: Exception) {
            TransferProgressBus.publishCompleted(
                context = appCtx,
                transferId = transferId,
                direction = "receiving",
                filename = safeName,
                fileIndex = fileIndex,
                fileTotal = fileTotal,
                bytesTotal = expectedTotal.coerceAtLeast(0L),
                route = route,
                peerName = peerName,
                error = e.message ?: "保存接收文件失败"
            )
            ReceiveOutcome(
                ok = false,
                bytesReceived = 0L,
                kind = normalizedKind,
                error = e.message ?: "保存接收文件失败"
            )
        } finally {
            if (relayCheckpoint == null) runCatching { sourceFile.delete() }
        }
    }

    private fun handleTextStream(
        context: Context,
        prefs: AirClipPrefs,
        meta: IncomingMeta,
        syncSource: String,
        inputStream: InputStream,
        startMs: Long,
        postNotification: Boolean
    ): ReceiveOutcome {
        val baos = ByteArrayOutputStream()
        val buf = ByteArray(8192)
        var total = 0L
        while (true) {
            val read = inputStream.read(buf)
            if (read == -1) break
            if (total + read > MAX_TEXT_BYTES) {
                val allowed = (MAX_TEXT_BYTES - total).toInt().coerceAtLeast(0)
                if (allowed > 0) {
                    baos.write(buf, 0, allowed)
                    total += allowed
                }
                break
            }
            baos.write(buf, 0, read)
            total += read
        }

        val text = baos.toString(Charsets.UTF_8.name())
        EchoGuard.ensureHydrated(prefs)

        val storedPreview = if (text.length > MAX_HISTORY_TEXT_PREVIEW_CHARS) {
            text.substring(0, MAX_HISTORY_TEXT_PREVIEW_CHARS)
        } else {
            text
        }

        // Incremental deduplication: skip redundant clipboard writes/notifications if identical content was already synced
        if (syncSource == "clipboard" && EchoGuard.isAlreadySynced(text, prefs)) {
            EchoGuard.recordRemoteClipboard(text, prefs = prefs)
            return ReceiveOutcome(
                ok = true,
                bytesReceived = total,
                kind = "text",
                textPreview = storedPreview
            )
        }

        EchoGuard.recordRemoteClipboard(text, prefs = prefs)
        writeClipboardOnMain(context, text)
        val summary = snippetText(text).ifBlank { "空文本" }
        val durationMs = (System.currentTimeMillis() - startMs).coerceAtLeast(1L)

        val entry = TransferHistoryEntry(
            id = meta.transferId.ifBlank { "rx_${AirClipNet.randomHex(6)}" },
            timestamp = System.currentTimeMillis(),
            targetId = meta.fromDeviceId,
            targetName = meta.fromDeviceName.ifBlank { "远端设备" },
            route = meta.mode.ifBlank { "offline" },
            fileCount = 1,
            totalBytes = total,
            primaryKind = "text",
            summary = summary,
            error = null,
            durationMs = durationMs,
            direction = "received",
            syncSource = syncSource,
            textPreview = storedPreview,
            savedUri = null
        )
        prefs.appendHistory(entry)
        broadcastHistoryUpdated(context)

        if (postNotification) {
            postTextReceivedNotification(context, meta.fromDeviceName, text, meta.mode, syncSource)
        }

        return ReceiveOutcome(
            ok = true,
            bytesReceived = total,
            kind = "text",
            textPreview = storedPreview
        )
    }

    private fun handleMediaOrFileStream(
        context: Context,
        prefs: AirClipPrefs,
        meta: IncomingMeta,
        kind: String,
        syncSource: String,
        inputStream: InputStream,
        startMs: Long,
        postNotification: Boolean
    ): ReceiveOutcome {
        val safeName = sanitizeFilename(meta.filename, kind)
        val mime = meta.mimeType.ifBlank { defaultMimeForKind(kind) }
        val transferId = meta.transferId.ifBlank { "rx_${AirClipNet.randomHex(6)}" }
        val fileIndex = (meta.batchIndex + 1).coerceAtLeast(1)
        val fileTotal = meta.batchTotal.coerceAtLeast(fileIndex)
        val route = meta.mode.ifBlank { "offline" }
        val peerName = meta.fromDeviceName.ifBlank { "远端设备" }
        val expectedTotal = if (meta.size > 0L) meta.size else -1L

        TransferProgressBus.publishProgress(
            context = context,
            transferId = transferId,
            direction = "receiving",
            filename = safeName,
            fileIndex = fileIndex,
            fileTotal = fileTotal,
            bytesDone = 0L,
            bytesTotal = expectedTotal,
            speedBps = 0L,
            route = route,
            peerName = peerName,
            force = true
        )

        var lastBusTime = System.currentTimeMillis()
        var lastSpeedTime = lastBusTime
        var lastSpeedBytes = 0L
        var smoothedBps = 0.0

        val onReceiveProgress: (Long) -> Unit = { bytesDone ->
            val now = System.currentTimeMillis()
            if (now - lastBusTime >= 120L) {
                val dtMs = now - lastSpeedTime
                val deltaBytes = (bytesDone - lastSpeedBytes).coerceAtLeast(0L)
                if (dtMs >= 200L) {
                    val instantBps = (deltaBytes * 1000.0) / dtMs.toDouble()
                    smoothedBps = if (smoothedBps <= 0.0) {
                        instantBps
                    } else {
                        smoothedBps * 0.4 + instantBps * 0.6
                    }
                    lastSpeedTime = now
                    lastSpeedBytes = bytesDone
                } else if (smoothedBps <= 0.0 && bytesDone > 0L) {
                    val elapsedMs = (now - startMs).coerceAtLeast(1L)
                    smoothedBps = (bytesDone * 1000.0) / elapsedMs.toDouble()
                }
                lastBusTime = now
                TransferProgressBus.publishProgress(
                    context = context,
                    transferId = transferId,
                    direction = "receiving",
                    filename = safeName,
                    fileIndex = fileIndex,
                    fileTotal = fileTotal,
                    bytesDone = bytesDone,
                    bytesTotal = expectedTotal,
                    speedBps = smoothedBps.toLong().coerceAtLeast(0L),
                    route = route,
                    peerName = peerName,
                    force = false
                )
            }
        }

        val (savedUri, bytesWritten) = try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                saveViaMediaStoreQ(context, kind, safeName, mime, inputStream, onReceiveProgress)
            } else {
                saveLegacyExternal(context, kind, safeName, mime, inputStream, onReceiveProgress)
            }
        } catch (e: Exception) {
            TransferProgressBus.publishCompleted(
                context = context,
                transferId = transferId,
                direction = "receiving",
                filename = safeName,
                fileIndex = fileIndex,
                fileTotal = fileTotal,
                bytesTotal = expectedTotal.coerceAtLeast(0L),
                route = route,
                peerName = peerName,
                error = e.message ?: "接收文件失败"
            )
            throw e
        }

        TransferProgressBus.publishCompleted(
            context = context,
            transferId = transferId,
            direction = "receiving",
            filename = safeName,
            fileIndex = fileIndex,
            fileTotal = fileTotal,
            bytesTotal = if (bytesWritten > 0L) bytesWritten else expectedTotal.coerceAtLeast(0L),
            route = route,
            peerName = peerName,
            error = null
        )

        val durationMs = (System.currentTimeMillis() - startMs).coerceAtLeast(1L)
        val entry = TransferHistoryEntry(
            id = transferId,
            timestamp = System.currentTimeMillis(),
            targetId = meta.fromDeviceId,
            targetName = peerName,
            route = route,
            fileCount = 1,
            totalBytes = bytesWritten,
            primaryKind = kind,
            summary = safeName,
            error = null,
            durationMs = durationMs,
            direction = "received",
            syncSource = syncSource,
            textPreview = null,
            savedUri = savedUri.toString()
        )
        prefs.appendHistory(entry)
        broadcastHistoryUpdated(context)

        if (postNotification) {
            postFileReceivedNotification(
                context = context,
                fromName = meta.fromDeviceName,
                filename = safeName,
                kind = kind,
                mime = mime,
                bytes = bytesWritten,
                mode = meta.mode,
                savedUri = savedUri
            )
        }

        return ReceiveOutcome(
            ok = true,
            bytesReceived = bytesWritten,
            kind = kind,
            savedUri = savedUri.toString()
        )
    }

    private fun saveViaMediaStoreQ(
        context: Context,
        kind: String,
        filename: String,
        mimeType: String,
        inputStream: InputStream,
        onProgress: (Long) -> Unit = {},
        requiredSize: Long? = null
    ): Pair<Uri, Long> {
        val resolver = context.contentResolver
        val (collection, relativePath) = when (kind) {
            "image" -> Pair(
                MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                Environment.DIRECTORY_PICTURES + "/AirClip"
            )
            "video" -> Pair(
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI,
                Environment.DIRECTORY_MOVIES + "/AirClip"
            )
            else -> Pair(
                MediaStore.Downloads.EXTERNAL_CONTENT_URI,
                Environment.DIRECTORY_DOWNLOADS + "/AirClip"
            )
        }

        val values = ContentValues().apply {
            put(MediaStore.MediaColumns.DISPLAY_NAME, filename)
            put(MediaStore.MediaColumns.MIME_TYPE, mimeType)
            put(MediaStore.MediaColumns.RELATIVE_PATH, relativePath)
            put(MediaStore.MediaColumns.IS_PENDING, 1)
        }

        val uri = resolver.insert(collection, values)
            ?: throw IOException("无法创建系统媒体存储项 ($relativePath/$filename)")

        var total = 0L
        try {
            resolver.openOutputStream(uri)?.use { out ->
                val buf = ByteArray(BUFFER_SIZE)
                while (true) {
                    val read = inputStream.read(buf)
                    if (read == -1) break
                    out.write(buf, 0, read)
                    total += read
                    onProgress(total)
                }
                out.flush()
            } ?: throw IOException("无法打开媒体输出流")

            if (requiredSize != null && requiredSize != total) throw IOException("接收文件长度不符")
            val doneValues = ContentValues().apply {
                put(MediaStore.MediaColumns.IS_PENDING, 0)
            }
            if (resolver.update(uri, doneValues, null, null) <= 0) throw IOException("发布接收文件失败")
            return Pair(uri, total)
        } catch (e: Exception) {
            try {
                resolver.delete(uri, null, null)
            } catch (_: Exception) {
            }
            throw e
        }
    }

    @Suppress("DEPRECATION")
    private fun saveLegacyExternal(
        context: Context,
        kind: String,
        filename: String,
        mimeType: String,
        inputStream: InputStream,
        onProgress: (Long) -> Unit = {},
        requiredSize: Long? = null
    ): Pair<Uri, Long> {
        val baseDirType = when (kind) {
            "image" -> Environment.DIRECTORY_PICTURES
            "video" -> Environment.DIRECTORY_MOVIES
            else -> Environment.DIRECTORY_DOWNLOADS
        }
        val publicRoot = Environment.getExternalStoragePublicDirectory(baseDirType)
        val dir = File(publicRoot, "AirClip")
        val targetDir = if (dir.exists() || dir.mkdirs()) {
            dir
        } else {
            File(context.getExternalFilesDir(baseDirType) ?: context.filesDir, "AirClip").apply { mkdirs() }
        }

        val file = resolveUniqueFile(targetDir, filename)
        val staging = if (requiredSize == null) file else File.createTempFile(".airclip-", ".part", targetDir)
        var total = 0L
        try {
            FileOutputStream(staging).use { out ->
                val buf = ByteArray(BUFFER_SIZE)
                while (true) {
                    val read = inputStream.read(buf)
                    if (read == -1) break
                    out.write(buf, 0, read)
                    total += read
                    onProgress(total)
                }
                out.flush()
            }
            if (requiredSize != null) {
                if (requiredSize != total) throw IOException("接收文件长度不符")
                synchronized(this) {
                    if (file.exists() || !staging.renameTo(file)) throw IOException("发布接收文件失败")
                }
            }
        } catch (e: Exception) {
            try {
                staging.delete()
            } catch (_: Exception) {
            }
            throw e
        }

        try {
            MediaScannerConnection.scanFile(context, arrayOf(file.absolutePath), arrayOf(mimeType), null)
        } catch (_: Exception) {
        }
        return Pair(Uri.fromFile(file), total)
    }

    private fun resolveUniqueFile(dir: File, filename: String): File {
        var candidate = File(dir, filename)
        if (!candidate.exists()) return candidate
        val dot = filename.lastIndexOf('.')
        val stem = if (dot > 0) filename.substring(0, dot) else filename
        val ext = if (dot > 0) filename.substring(dot) else ""
        for (i in 1..999) {
            candidate = File(dir, "${stem}_$i$ext")
            if (!candidate.exists()) return candidate
        }
        return File(dir, "${stem}_${System.currentTimeMillis()}$ext")
    }

    private fun writeClipboardOnMain(context: Context, text: String) {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            setClipSafe(context, text)
            return
        }
        val latch = CountDownLatch(1)
        mainHandler.post {
            try {
                setClipSafe(context, text)
            } finally {
                latch.countDown()
            }
        }
        try {
            latch.await(1500L, TimeUnit.MILLISECONDS)
        } catch (_: InterruptedException) {
        }
    }

    private fun setClipSafe(context: Context, text: String) {
        try {
            val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
            cm.setPrimaryClip(ClipData.newPlainText("AirClip", text))
        } catch (_: Exception) {
        }
    }

    private fun ensureReceivedChannel(nm: NotificationManager) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val ch = NotificationChannel(
                CHANNEL_RECEIVED,
                "已接收内容",
                NotificationManager.IMPORTANCE_DEFAULT
            ).apply {
                description = "来自电脑端的剪贴板、图片、视频和文件接收提醒"
            }
            nm.createNotificationChannel(ch)
        }
    }

    private fun postTextReceivedNotification(
        context: Context,
        fromName: String,
        text: String,
        mode: String,
        syncSource: String
    ) {
        val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        ensureReceivedChannel(nm)

        val notifId = NOTIF_BASE_ID + notifCounter.incrementAndGet() % 60
        val openIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val openPi = PendingIntent.getActivity(
            context,
            notifId,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val copyPayload = if (text.length > 65536) text.substring(0, 65536) else text
        val copyIntent = Intent(context, ClipboardCopyReceiver::class.java).apply {
            action = ClipboardCopyReceiver.ACTION_COPY_TEXT
            putExtra(ClipboardCopyReceiver.EXTRA_TEXT, copyPayload)
        }
        val copyPi = PendingIntent.getBroadcast(
            context,
            notifId + 1000,
            copyIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val tag = if (syncSource == "clipboard") "剪贴板" else "文本"
        val title = "收到来自 ${fromName.ifBlank { "电脑" }} 的$tag"
        val body = "${routeDisplayName(mode)} · ${snippetText(text, 80)}"

        val notification = NotificationCompat.Builder(context, CHANNEL_RECEIVED)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text.take(400)))
            .setAutoCancel(true)
            .setContentIntent(openPi)
            .addAction(android.R.drawable.ic_menu_edit, "复制", copyPi)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .build()
        try {
            nm.notify(notifId, notification)
        } catch (_: Exception) {
        }
    }

    private fun postFileReceivedNotification(
        context: Context,
        fromName: String,
        filename: String,
        kind: String,
        mime: String,
        bytes: Long,
        mode: String,
        savedUri: Uri
    ) {
        val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        ensureReceivedChannel(nm)

        val notifId = NOTIF_BASE_ID + notifCounter.incrementAndGet() % 60
        val isApk = filename.endsWith(".apk", ignoreCase = true) ||
            mime.equals(MainActivity.APK_MIME_TYPE, ignoreCase = true)
        val viewIntent = if (isApk) {
            Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
                putExtra(MainActivity.EXTRA_OPEN_APK_URI, savedUri.toString())
                putExtra(MainActivity.EXTRA_OPEN_APK_NAME, filename)
            }
        } else {
            Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(savedUri, mime.ifBlank { "*/*" })
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
        }
        val contentPi = PendingIntent.getActivity(
            context,
            notifId,
            viewIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val destHint = when (kind) {
            "image" -> "已存入相册 Pictures/AirClip"
            "video" -> "已存入相册 Movies/AirClip"
            else -> "已存入 Download/AirClip"
        }
        val title = "收到来自 ${fromName.ifBlank { "电脑" }} 的文件"
        val body = "$filename · ${formatBytes(bytes)} · ${routeDisplayName(mode)} ($destHint)"

        val notification = NotificationCompat.Builder(context, CHANNEL_RECEIVED)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setAutoCancel(true)
            .setContentIntent(contentPi)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .build()
        try {
            nm.notify(notifId, notification)
        } catch (_: Exception) {
        }
    }

    fun broadcastHistoryUpdated(context: Context) {
        val intent = Intent(UploadForegroundService.ACTION_HISTORY_UPDATED).setPackage(context.packageName)
        context.sendBroadcast(intent)
    }

    private fun normalizeKind(kind: String, mimeType: String): String {
        val k = kind.trim().lowercase(Locale.ROOT)
        if (k in setOf("image", "video", "file", "text")) return k
        return when {
            mimeType.startsWith("image/", ignoreCase = true) -> "image"
            mimeType.startsWith("video/", ignoreCase = true) -> "video"
            mimeType.startsWith("text/", ignoreCase = true) -> "text"
            else -> "file"
        }
    }

    private fun defaultMimeForKind(kind: String): String = when (kind) {
        "image" -> "image/png"
        "video" -> "video/mp4"
        "text" -> "text/plain"
        else -> "application/octet-stream"
    }

    private fun sanitizeFilename(raw: String, kind: String): String {
        val cleaned = raw
            .replace('\\', '_')
            .replace('/', '_')
            .replace('\u0000', '_')
            .trim()
            .trimStart('.')
        if (cleaned.isNotEmpty()) return cleaned
        val ext = when (kind) {
            "image" -> ".png"
            "video" -> ".mp4"
            "text" -> ".txt"
            else -> ".bin"
        }
        return "AirClip_${System.currentTimeMillis()}$ext"
    }

    private fun routeDisplayName(route: String): String = when (route) {
        "lan" -> "局域网直连"
        "usb" -> "USB 有线"
        "p2p" -> "P2P 国内直连"
        "stream" -> "公网流式"
        "offline" -> "离线暂存"
        else -> "已接收"
    }

    private fun snippetText(text: String, maxLen: Int = 60): String {
        val clean = text.replace("\r", " ").replace("\n", " ").trim()
        return if (clean.length > maxLen) clean.substring(0, maxLen) + "…" else clean
    }

    private fun formatBytes(bytes: Long): String {
        if (bytes < 1024L) return "$bytes B"
        val kb = bytes / 1024.0
        if (kb < 1024.0) return String.format(Locale.US, "%.1f KB", kb)
        val mb = kb / 1024.0
        if (mb < 1024.0) return String.format(Locale.US, "%.1f MB", mb)
        return String.format(Locale.US, "%.2f GB", mb / 1024.0)
    }
}
