package com.airclip.airclip

import android.content.Context
import android.content.Intent

/**
 * Thread-safe in-memory real-time transfer progress bus for large file sending & receiving.
 *
 * Emits throttled (~120ms) package-scoped broadcasts [ACTION_TRANSFER_PROGRESS] so MainActivity's
 * EventChannel can push live progress cards to Flutter without polling or waking background tasks.
 */
object TransferProgressBus {

    const val ACTION_TRANSFER_PROGRESS = "com.airclip.ACTION_TRANSFER_PROGRESS"

    private const val THROTTLE_MS = 120L
    private const val COMPLETED_RETENTION_MS = 2_500L
    private const val ACTIVE_STALE_TIMEOUT_MS = 60_000L

    private data class Snapshot(
        val active: Boolean,
        val transferId: String,
        val direction: String,
        val filename: String,
        val fileIndex: Int,
        val fileTotal: Int,
        val bytesDone: Long,
        val bytesTotal: Long,
        val speedBps: Long,
        val route: String,
        val peerName: String,
        val completed: Boolean,
        val error: String?,
        val updatedAtMs: Long
    ) {
        fun toMap(): Map<String, Any?> = mapOf(
            "active" to active,
            "transfer_id" to transferId,
            "direction" to direction,
            "filename" to filename,
            "file_index" to fileIndex,
            "file_total" to fileTotal,
            "bytes_done" to bytesDone,
            "bytes_total" to bytesTotal,
            "speed_bps" to speedBps,
            "route" to route,
            "peer_name" to peerName,
            "completed" to completed,
            "error" to error
        )
    }

    private val lock = Any()
    private var latestSnapshot: Snapshot? = null
    private var lastBroadcastMs: Long = 0L
    private var lastBroadcastTransferId: String = ""
    private var lastBroadcastRoute: String = ""
    private var lastBroadcastFileIndex: Int = -1

    /**
     * Returns the current active transfer snapshot or a recently completed snapshot within 2.5s;
     * otherwise returns null so stale progress is never shown when returning to foreground.
     */
    fun getCurrentSnapshotMap(): Map<String, Any?>? {
        val now = System.currentTimeMillis()
        val snap = synchronized(lock) {
            val cur = latestSnapshot ?: return null
            if (!cur.active) {
                if (now - cur.updatedAtMs > COMPLETED_RETENTION_MS) {
                    latestSnapshot = null
                    return null
                }
            } else if (now - cur.updatedAtMs > ACTIVE_STALE_TIMEOUT_MS) {
                latestSnapshot = null
                return null
            }
            cur
        }
        return snap.toMap()
    }

    fun publishProgress(
        context: Context,
        transferId: String,
        direction: String,
        filename: String,
        fileIndex: Int,
        fileTotal: Int,
        bytesDone: Long,
        bytesTotal: Long,
        speedBps: Long,
        route: String,
        peerName: String,
        force: Boolean = false
    ) {
        val now = System.currentTimeMillis()
        val safeTotal = fileTotal.coerceAtLeast(1)
        val safeIndex = fileIndex.coerceIn(1, safeTotal)
        val safeDone = bytesDone.coerceAtLeast(0L)
        val safeSpeed = speedBps.coerceAtLeast(0L)

        val shouldBroadcast: Boolean
        synchronized(lock) {
            latestSnapshot = Snapshot(
                active = true,
                transferId = transferId,
                direction = direction,
                filename = filename,
                fileIndex = safeIndex,
                fileTotal = safeTotal,
                bytesDone = safeDone,
                bytesTotal = bytesTotal,
                speedBps = safeSpeed,
                route = route,
                peerName = peerName,
                completed = false,
                error = null,
                updatedAtMs = now
            )
            shouldBroadcast = force ||
                transferId != lastBroadcastTransferId ||
                route != lastBroadcastRoute ||
                safeIndex != lastBroadcastFileIndex ||
                (now - lastBroadcastMs) >= THROTTLE_MS
            if (shouldBroadcast) {
                lastBroadcastMs = now
                lastBroadcastTransferId = transferId
                lastBroadcastRoute = route
                lastBroadcastFileIndex = safeIndex
            }
        }

        if (shouldBroadcast) {
            sendProgressBroadcast(context)
        }
    }

    fun publishCompleted(
        context: Context,
        transferId: String,
        direction: String,
        filename: String,
        fileIndex: Int,
        fileTotal: Int,
        bytesTotal: Long,
        route: String,
        peerName: String,
        error: String? = null
    ) {
        val now = System.currentTimeMillis()
        val safeTotal = fileTotal.coerceAtLeast(1)
        val safeIndex = fileIndex.coerceIn(1, safeTotal)
        val normalizedError = error?.trim()?.ifBlank { null }
        val isSuccess = normalizedError == null

        synchronized(lock) {
            val prevDone = latestSnapshot?.takeIf { it.transferId == transferId }?.bytesDone ?: 0L
            val finalDone = when {
                isSuccess && bytesTotal > 0L -> bytesTotal
                isSuccess -> prevDone
                else -> prevDone
            }
            latestSnapshot = Snapshot(
                active = false,
                transferId = transferId,
                direction = direction,
                filename = filename,
                fileIndex = safeIndex,
                fileTotal = safeTotal,
                bytesDone = finalDone,
                bytesTotal = bytesTotal,
                speedBps = 0L,
                route = route,
                peerName = peerName,
                completed = isSuccess,
                error = normalizedError,
                updatedAtMs = now
            )
            lastBroadcastMs = now
            lastBroadcastTransferId = transferId
            lastBroadcastRoute = route
            lastBroadcastFileIndex = safeIndex
        }

        sendProgressBroadcast(context)
    }

    fun clear() {
        synchronized(lock) {
            latestSnapshot = null
            lastBroadcastMs = 0L
            lastBroadcastTransferId = ""
            lastBroadcastRoute = ""
            lastBroadcastFileIndex = -1
        }
    }

    private fun sendProgressBroadcast(context: Context) {
        val appCtx = context.applicationContext ?: context
        val intent = Intent(ACTION_TRANSFER_PROGRESS).setPackage(appCtx.packageName)
        runCatching { appCtx.sendBroadcast(intent) }
    }
}
