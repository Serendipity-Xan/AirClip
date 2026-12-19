package com.airclip.airclip

import android.system.Os
import android.system.OsConstants
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.io.IOException

/** The key names an intent, not content. Only domain-separated hashes reach disk. */
internal class LanReceiveItem private constructor(
    private val group: String,
    private val epoch: Long,
    val from: String,
    private val to: String,
    private val batch: String,
    val index: Int,
    val total: Int,
    val size: Long,
    val sha256: String,
    val gap: String?,
    val previousGap: String?,
    val restartAfter: String?
) {
    val identity = ReceiverLifetime.Batch(epoch, from, to, batch)
    val controlled get() = gap != null || previousGap != null || restartAfter != null
    val summaryPeer get() = hash("lan-rx-summary-v1\n$group\n$epoch\n$from\n$to")
    val batchCancellation = Cancellation(hash("lan-rx-cancel-v1\n$group\n$epoch\n$from\n$to\n$batch"), total)
    data class Cancellation(val key: String, val total: Int) {
        val proof get() = "$total\n${hash("cancelled\n$key\n$total")}"
    }
    fun ordinalKey(i: Int) = hash("lan-rx-v1\n$group\n$epoch\n$from\n$to\n$batch\n$i")
    val key = ordinalKey(index)
    val claim = hash("reserved\n$key\n$total\n$size\n$sha256")
    val confirmation = hash("delivered\n$key\n$claim")
    fun controlledConfirmation(key: String, claim: String) =
        hash("delivered-gap-v1\n${batchCancellation.key}\n$total\n$key\n$claim")

    fun authorized(c: AirClipConfig): Boolean = c.isConfigured && c.deviceId == to &&
        c.connectionEpoch == epoch && c.allowed(from) and LAN != 0 && fingerprint(c) == group

    fun delivered(): JSONObject = response("delivered")
    fun unknown(): JSONObject = response("unknown")

    fun partial(id: String, chunkSize: Int, chunkCount: Int, received: String): JSONObject =
        response("partial").put("transfer_id", id).put("chunk_size", chunkSize)
            .put("chunk_count", chunkCount).put("received", received)

    private fun response(state: String): JSONObject = JSONObject().put("ok", true).put("state", state)
        .put("from_id", from).put("to_id", to).put("batch_id", batch)
        .put("batch_index", index).put("batch_total", total).put("bytes", size).put("sha256", sha256)

    companion object {
        private val device = Regex("[!-~]{1,160}")
        private val batchId = Regex("b_[0-9a-f]{32}")
        private val sha = Regex("[0-9a-f]{64}")
        private val gapNonce = Regex("[0-9a-f]{32}")
        private val fields = setOf("receipt", "from-id", "to-id", "batch-id", "batch-index", "batch-total", "size", "sha256")
        private fun hash(s: String) = AirClipNet.sha256Hex(s.toByteArray())
        fun summaryPeer(c: AirClipConfig, from: String) =
            hash("lan-rx-summary-v1\n${fingerprint(c)}\n${c.connectionEpoch}\n$from\n${c.deviceId}")
        private fun fingerprint(c: AirClipConfig) = hash("lan-group-v1\n${hash(c.token)}\n${c.serverUrl}")

        // A sender cannot evade an existing batch marker by removing receipt headers or changing total.
        fun legacyCancellation(c: AirClipConfig, from: String, batch: String): Cancellation? {
            if (!device.matches(from) || !device.matches(c.deviceId) || from == c.deviceId || !batchId.matches(batch)) return null
            return Cancellation(hash("lan-rx-cancel-v1\n${fingerprint(c)}\n${c.connectionEpoch}\n$from\n${c.deviceId}\n$batch"), 0)
        }

        fun parse(c: AirClipConfig, headers: Map<String, String>, query: Boolean): LanReceiveItem? {
            fun field(name: String) = headers["x-airclip-$name"].orEmpty()
            if (field("receipt") != "1") return null
            if (query) {
                if ("transfer-encoding" in headers || (headers["content-length"] ?: "0") != "0" ||
                    headers.keys.any { it.startsWith("x-airclip-") && it.removePrefix("x-airclip-") !in fields }) return null
            } else if (field("kind").ifEmpty { "file" } !in setOf("file", "image", "video")) return null
            val from = field("from-id")
            val to = field("to-id")
            val batch = field("batch-id")
            val index = field("batch-index").toIntOrNull() ?: return null
            val total = field("batch-total").toIntOrNull() ?: return null
            val size = field("size").toLongOrNull() ?: return null
            val digest = field("sha256")
            if (!device.matches(from) || from == to || to != c.deviceId || !device.matches(to) ||
                !batchId.matches(batch) || !sha.matches(digest) || index !in 0 until total || size < 0 ||
                index.toString() != field("batch-index") || total.toString() != field("batch-total") ||
                size.toString() != field("size")) return null
            val gap = headers["x-airclip-gap-id"]
            val previous = headers["x-airclip-previous-gap"]
            val restart = headers["x-airclip-restart-after"]
            if (gap != null || previous != null || restart != null) {
                val prior = previous ?: restart
                if (total < 2 || (gap != null) != (index < total - 1) || (prior != null) != (index > 0) ||
                    (previous != null && restart != null) || gap == prior || (gap != null && !gapNonce.matches(gap)) ||
                    (prior != null && !gapNonce.matches(prior))) return null
            }
            return LanReceiveItem(fingerprint(c), c.connectionEpoch, from, to, batch, index, total, size, digest, gap, previous, restart)
        }
    }
}

/**
 * One create-exclusive record per intent. Never truncate or reclaim a reservation, even
 * after a failed copy: a process may have died immediately after making the file visible.
 * A torn append is not proof of publication. The original claim still prevents a replay.
 */
internal class LanReceiveLedger(private val dir: File, private val syncDirectory: Boolean = false) {
    val directory = dir.absoluteFile.normalize()
    enum class State { UNKNOWN, CONFLICT, DELIVERED }

    private fun marker(batch: LanReceiveItem.Cancellation) = File(directory, "controlled-${batch.key}")
    private fun proof(batch: LanReceiveItem.Cancellation) =
        AirClipNet.sha256Hex("lan-controlled-v1\n${batch.key}\n${batch.total}".toByteArray())

    // Even a torn marker excludes untracked writes. Only an intact, exact marker
    // can authorize a restart. Never infer negotiation from an old delivery.
    fun tracked(batch: LanReceiveItem.Cancellation) = synchronized(lock) { marker(batch).exists() }

    private fun matches(batch: LanReceiveItem.Cancellation): Boolean {
        val file = marker(batch)
        return file.isFile && file.length() == 64L && file.readText() == proof(batch)
    }

    fun begin(item: LanReceiveItem): Boolean = synchronized(lock) {
        require(item.controlled && item.index == 0)
        if (!directory.isDirectory && !directory.mkdirs()) throw IOException("无法创建接收记录")
        val file = marker(item.batchCancellation)
        if (File(directory, item.key).exists() || !file.createNewFile()) return false
        append(file, proof(item.batchCancellation))
        syncEntry()
        true
    }

    private var restartKey = AirClipNet.randomHex(32)
    fun invalidateRestarts() = synchronized(lock) { restartKey = AirClipNet.randomHex(32) }

    // Re-read the adjacent immutable proof instead of trusting request metadata.
    // Bound to the listener and removal generation. GET creates no lease or row.
    fun restartId(item: LanReceiveItem, prior: Int): String? = synchronized(lock) {
        if (prior < 0 || prior >= item.total - 1 || !matches(item.batchCancellation) ||
            File(directory, item.ordinalKey(prior + 1)).exists()) return null
        val key = item.ordinalKey(prior)
        val file = File(directory, key)
        if (!file.isFile || file.length() != 128L) return null
        val record = file.readText()
        val claim = record.take(64)
        if (record != claim + item.controlledConfirmation(key, claim)) return null
        if (prior == item.index && claim != item.claim) return null
        val mac = javax.crypto.Mac.getInstance("HmacSHA256")
        mac.init(javax.crypto.spec.SecretKeySpec(restartKey.toByteArray(), "HmacSHA256"))
        val message = "lan-restart-v1\n${TransferTasks.removalEpoch}\n$key\n$record"
        AirClipNet.bytesToHex(mac.doFinal(message.toByteArray())).take(32)
    }

    fun reserve(item: LanReceiveItem): Boolean = synchronized(lock) {
        if (!dir.isDirectory && !dir.mkdirs()) throw IOException("无法创建接收记录")
        val file = File(dir, item.key)
        if (!file.createNewFile()) return false
        append(file, item.claim)
        syncEntry()
        true
    }

    // A reservation with a torn confirmation still identifies the item, not its outcome.
    fun matchesClaim(item: LanReceiveItem): Boolean = synchronized(lock) {
        val file = File(dir, item.key)
        file.length() in 64L..128L && file.readText().startsWith(item.claim)
    }

    fun isReserved(item: LanReceiveItem): Boolean = synchronized(lock) {
        val file = File(dir, item.key)
        file.length() == 64L && file.readText() == item.claim
    }

    fun confirm(item: LanReceiveItem) = synchronized(lock) {
        val file = File(dir, item.key)
        if (file.length() != 64L || file.readText() != item.claim) throw IOException("接收记录不匹配")
        append(file, if (item.controlled) item.controlledConfirmation(item.key, item.claim) else item.confirmation)
    }

    fun lookup(item: LanReceiveItem): State = synchronized(lock) {
        val file = File(dir, item.key)
        if (!file.exists()) return State.UNKNOWN
        if (file.length() !in 64L..128L) return State.UNKNOWN
        val record = file.readText()
        when {
            !record.startsWith(item.claim) -> State.CONFLICT
            record == item.claim + item.confirmation ||
                record == item.claim + item.controlledConfirmation(item.key, item.claim) -> State.DELIVERED
            else -> State.UNKNOWN
        }
    }

    enum class CancelState { NONE, CONFIRMED, BLOCKED, UNAVAILABLE }

    // No writes, session lookup or restart capability. A torn append proves no delivery.
    fun summarySaved(key: String, claim: String, batch: LanReceiveItem.Cancellation): Boolean {
        val file = File(directory, key)
        check(file.isFile && file.length() in 64L..128L)
        val record = file.readText()
        check(record.startsWith(claim))
        if (record.length != 128) return false
        fun proof(s: String) = AirClipNet.sha256Hex(s.toByteArray())
        return record == claim + proof("delivered\n$key\n$claim") ||
            record == claim + proof("delivered-gap-v1\n${batch.key}\n${batch.total}\n$key\n$claim")
    }

    fun cancelled(batch: LanReceiveItem.Cancellation): CancelState = synchronized(lock) {
        val file = File(directory, "cancel-${batch.key}")
        if (file in uncertainCancellation) return CancelState.UNAVAILABLE
        try {
            if (!file.exists()) {
                if (directory.exists() && (!directory.isDirectory || !directory.canRead() || !directory.canExecute())) {
                    return CancelState.UNAVAILABLE
                }
                return CancelState.NONE
            }
            if (!file.isFile || file.length() !in 66L..75L) return CancelState.UNAVAILABLE
            val record = file.readText()
            val total = record.substringBefore('\n').toIntOrNull()?.takeIf { it >= 2 } ?: return CancelState.UNAVAILABLE
            if (record != batch.copy(total = total).proof) return CancelState.UNAVAILABLE
            if (total == batch.total) CancelState.CONFIRMED else CancelState.BLOCKED
        } catch (_: Exception) { CancelState.UNAVAILABLE }
    }

    // The exclusive marker is independent of immutable per-item delivery evidence.
    // An interrupted write leaves a fail-closed marker, not a cancellation proof.
    fun cancelBatch(item: LanReceiveItem): Boolean = synchronized(lock) {
        require(item.controlled)
        val batch = item.batchCancellation
        val file = File(directory, "cancel-${batch.key}")
        if (cancelled(batch) == CancelState.CONFIRMED) return true
        try {
            if (!directory.isDirectory && !directory.mkdirs()) throw IOException("无法创建接收记录")
            val created = file.createNewFile()
            if (!created && (file.length() != batch.proof.length.toLong() || file.readText() != batch.proof)) {
                throw IOException("批次取消记录不匹配")
            }
            // Re-sync an earlier uncertain full write too; never truncate or overwrite it.
            if (created) append(file, batch.proof)
            else FileOutputStream(file, true).use { it.fd.sync() }
            syncEntry()
            uncertainCancellation.remove(file)
            true
        } catch (_: Exception) {
            uncertainCancellation.add(file)
            false
        }
    }

    private fun syncEntry() {
        if (!syncDirectory) return
        // Make both the new entry and the ledger directory durable before acknowledging.
        for (path in listOf(directory, directory.parentFile!!)) {
            val fd = Os.open(path.path, OsConstants.O_RDONLY, 0)
            try { Os.fsync(fd) } finally { Os.close(fd) }
        }
    }

    private fun append(file: File, value: String) {
        FileOutputStream(file, true).use {
            it.write(value.toByteArray())
            it.fd.sync()
        }
    }

    private companion object {
        val lock = Any()
        val uncertainCancellation = mutableSetOf<File>()
    }
}
