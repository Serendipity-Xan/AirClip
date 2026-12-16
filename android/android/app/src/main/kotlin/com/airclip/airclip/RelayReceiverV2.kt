package com.airclip.airclip

import android.content.Context
import android.os.SystemClock
import java.io.File
import java.io.IOException
import com.airclip.airclip.AirClipReceiverSink.IncomingMeta
import com.airclip.airclip.AirClipReceiverSink.ReceiveOutcome

internal object RelayReceiverV2 {
    private const val RECEIPT_MS = 600_000L
    private const val IDLE_MS = 90_000L
    private val reservations = mutableMapOf<String, Long>()
    private var cleanedCache = false
    private val validId = Regex("[A-Za-z0-9_-]{1,128}")

    @Synchronized private fun reserve(id: String): Boolean {
        val now = SystemClock.elapsedRealtime()
        reservations.entries.removeAll { it.value <= now }
        if (id in reservations) return false
        reservations[id] = Long.MAX_VALUE
        return true
    }

    @Synchronized private fun release(id: String) {
        reservations[id] = SystemClock.elapsedRealtime() + RECEIPT_MS
    }

    @Synchronized private fun tempFile(context: Context): File {
        val dir = File(context.cacheDir, "relay-v2")
        dir.mkdirs()
        if (!cleanedCache) {
            // Checkpoints are process-local. Clear files left by a killed process once at startup.
            dir.listFiles()?.filter { it.name.endsWith(".part") }?.forEach { it.delete() }
            cleanedCache = true
        }
        return File.createTempFile("rx-", ".part", dir)
    }

    internal fun allowed(c: AirClipConfig, base: String, token: String, meta: TransferMeta) =
        c.effectiveVpsEnabled && c.normalizedServerUrl() == base && c.token == token && c.isConfigured &&
            c.deviceId == meta.toDeviceId && meta.fromDeviceId.isNotBlank() && meta.fromDeviceId != c.deviceId &&
            Routes.canPull(c, meta)

    internal fun supported(meta: TransferMeta) = meta.relayVersion == 2 && meta.mode == "stream" &&
        meta.size > 0L && meta.chunkSize == RelayDownload.CHUNK && meta.kind in setOf("file", "image", "video") &&
        validId.matches(meta.transferId) && meta.batchId.isNotBlank() && meta.batchIndex in 0 until meta.batchTotal

    private fun skipped(kind: String) = ReceiveOutcome(true, 0, kind, skipped = true)

    fun receive(context: Context, prefs: AirClipPrefs, base: String, token: String, meta: TransferMeta,
                postNotification: Boolean): Result<ReceiveOutcome> = runCatching {
        require(supported(meta)) { "中转文件元数据无效" }
        check(allowed(prefs.loadConfig(), base, token, meta)) { "中转已关闭或接收设备不匹配" }
        if (!reserve(meta.transferId)) return@runCatching skipped(meta.kind)
        Session(context.applicationContext, prefs, base, token, meta, postNotification).begin()
    }

    private class Session(val context: Context, val prefs: AirClipPrefs, val base: String, val token: String,
                          val meta: TransferMeta, val postNotification: Boolean) {
        private val incoming = IncomingMeta(meta.transferId, meta.batchId, meta.batchIndex, meta.batchTotal,
            meta.fromDeviceId, meta.fromDeviceName, meta.kind, meta.filename, meta.mimeType, meta.size,
            meta.mode, meta.syncSource)
        private val startedAt = System.currentTimeMillis()
        private var temp: File? = null
        private var download: RelayDownload<ReceiveOutcome>? = null

        private fun checkAllowed() {
            if (!allowed(prefs.loadConfig(), base, token, meta)) throw IOException("服务器已断开或中转配置已更改")
        }

        private fun cleanup(cancel: Boolean) {
            release(meta.transferId)
            temp?.delete()
            if (cancel) runCatching {
                RelayReadHttp(AirClipNet.relayHttpClient, base, token, meta.transferId, ::checkAllowed).delete()
            }
        }

        fun begin(): ReceiveOutcome {
            val task = TransferTasks.receive(context, incoming)
            task.retryCleanup { cleanup(cancel = true) }
            try {
                checkAllowed()
                val state = download ?: RelayDownload<ReceiveOutcome>(meta.size, tempFile(context).also { temp = it })
                    .also { download = it }
                task.setBytes(state.position)
                val outcome = run(task, state)
                task.finish(true)
                cleanup(cancel = false)
                return outcome
            } catch (e: Exception) {
                if (e is RelayGone) task.action("cancelled", fromPeer = true)
                if (e is RelayExpired || e is IllegalStateException) {
                    cleanup(cancel = false)
                    task.fail(e.message ?: "中转会话无法恢复", null)
                } else {
                    task.fail(e.message ?: "中转接收失败") {
                        checkAllowed()
                        ForegroundReceiverManager.retryRelayReceive { begin() }
                    }
                }
                throw e
            }
        }

        private fun run(task: TransferTasks.Job, state: RelayDownload<ReceiveOutcome>): ReceiveOutcome {
            val concurrency = prefs.loadConfig().relayMaxThreads
            var deadline = SystemClock.elapsedRealtime() + IDLE_MS
            var backoff = 400L
            var reason = "长时间未收到新分块"
            fun checkpoint() {
                val before = SystemClock.elapsedRealtime()
                task.await()
                deadline += SystemClock.elapsedRealtime() - before
                checkAllowed()
                if (SystemClock.elapsedRealtime() >= deadline) throw IOException("接收超时，$reason")
            }
            while (true) {
                checkpoint()
                val http = RelayReadHttp(AirClipNet.relayHttpClient, base, token, meta.transferId) {
                    task.await()
                    checkAllowed()
                }
                try {
                    return state.attempt(http, concurrency, ::checkpoint, { position ->
                        deadline = SystemClock.elapsedRealtime() + IDLE_MS
                        backoff = 400L
                        task.note("")
                        task.progress(position)
                    }) { file ->
                        task.note("正在保存文件")
                        val outcome = AirClipReceiverSink.receivePreassembledFile(context, prefs, incoming, file,
                            startedAt, postNotification) {
                            task.await()
                            checkAllowed()
                        }
                        if (!outcome.ok) throw IOException(outcome.error ?: "保存文件失败")
                        deadline = SystemClock.elapsedRealtime() + IDLE_MS
                        task.note("等待中转确认")
                        outcome
                    } ?: skipped(meta.kind)
                } catch (e: RelayRetry) {
                    reason = e.message ?: "连接中断"
                    task.note("等待网络恢复，正在重试 · $reason")
                    val until = SystemClock.elapsedRealtime() + backoff
                    while (true) {
                        checkpoint()
                        val left = until - SystemClock.elapsedRealtime()
                        if (left <= 0) break
                        Thread.sleep(minOf(200L, left))
                    }
                    backoff = minOf(5000L, backoff * 2)
                }
            }
        }
    }
}
