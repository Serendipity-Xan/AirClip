package com.airclip.airclip

import android.system.Os
import android.system.OsConstants
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.security.MessageDigest

internal data class LanSource(val request: PushItemRequest, val uri: String)

/** App-private, no backup. Immutable manifest + monotonic markers: never restore an
 * earlier mutable snapshot over a dispatched item. Single process, one owner per batch. */
internal class LanSendLedger private constructor(
    private val dir: File, val scope: String, val group: String, val cert: String,
    val peer: String, val sources: List<LanSource>
) {
    val id = dir.name
    val target = sources.first().request.toDeviceId
    private val manifest get() = File(dir, "manifest")
    private val stop get() = File(dir, "cancelled")
    val cancelled get() = stop.exists() || !manifest.isFile || stop in uncertainStops
    val stopUnconfirmed get() = stop in uncertainStops
    val controlled get() = File(dir, "gap-v1").isFile
    fun requireGap() = synchronized(markerLock) {
        if (!controlled) mark(File(dir, "gap-v1"))
    }
    private fun itemStop(index: Int) = File(dir, "$index.cancelled")
    fun skipped(index: Int) = itemStop(index).let { it.exists() || it in uncertainStops }
    enum class State(val label: String) { UNSENT("未发送"), UNKNOWN("待确认"), DELIVERED("已送达") }

    fun state(index: Int): State = when {
        File(dir, "$index.done").isFile -> State.DELIVERED
        File(dir, "$index.sent").exists() -> State.UNKNOWN
        else -> State.UNSENT
    }

    fun eligible() = plan(emptySet())

    // Only freshly verified partials may join the plan. They must stay UNKNOWN on disk
    // until complete is acknowledged and must never pass through dispatch() again.
    fun plan(partials: Set<Int>): List<Int> = if (cancelled) emptyList() else sources.indices.filter { index ->
        if (skipped(index)) return@filter false
        when (state(index)) {
            State.UNSENT -> true
            State.UNKNOWN -> index in partials
            State.DELIVERED -> false
        }
    }

    // CREATE_NEW is also the last line of defence against concurrent/repeated taps.
    fun dispatch(index: Int) = synchronized(markerLock) {
        check(index in sources.indices && !cancelled && !skipped(index) && state(index) == State.UNSENT)
        mark(File(dir, "$index.sent"))
    }

    fun confirm(index: Int) {
        check(index in sources.indices && state(index) == State.UNKNOWN)
        mark(File(dir, "$index.done"))
    }

    fun cancel() { persistStop(stop) }

    fun stopSending(index: Int, whole: Boolean): Boolean {
        require(index in sources.indices)
        return persistStop(if (whole) stop else itemStop(index))
    }

    // Serialize with dispatch, including clicks on an older Job whose ledger has been
    // reopened. Keep the manifest for read-only reconciliation even on a full volume.
    private fun persistStop(file: File): Boolean = synchronized(markerLock) {
        if (!manifest.isFile) return false
        if (file.isFile && file !in uncertainStops) return true
        uncertainStops.add(file)
        val saved = runCatching {
            if (file.isFile) {
                FileOutputStream(file, true).use { it.fd.sync() }
                syncDir(dir)
            } else if (file == stop && File(dir, "reserve").renameTo(file)) {
                syncDir(dir)
            } else mark(file)
        }.isSuccess
        if (saved) uncertainStops.remove(file)
        saved
    }

    fun remove(): Boolean {
        if (manifest.exists() && !manifest.delete()) return false
        // Never remove dispatch markers while a readable manifest still exists.
        syncDir(dir)
        val removed = dir.deleteRecursively()
        if (removed) uncertainStops.filter { it.parentFile == dir }.forEach { uncertainStops.remove(it) }
        return removed
    }

    private fun mark(file: File) {
        check(file.createNewFile())
        FileOutputStream(file, true).use { it.fd.sync() }
        syncDir(dir)
    }

    companion object {
        private val markerLock = Any()
        private val uncertainStops = java.util.concurrent.ConcurrentHashMap.newKeySet<File>()

        private fun syncDir(dir: File) {
            // Local JVM tests have only mock android.system.* classes.
            if (System.getProperty("java.vm.name") != "Dalvik") return
            val fd = Os.open(dir.absolutePath, OsConstants.O_RDONLY, 0)
            try { Os.fsync(fd) } finally { Os.close(fd) }
        }

        fun group(config: AirClipConfig): String = AirClipNet.sha256Hex(JSONArray(listOf(
            config.connectionEpoch, config.deviceId, config.serverUrl, config.token, config.disconnected
        )).toString().toByteArray())

        fun scope(config: AirClipConfig, target: String): String = AirClipNet.sha256Hex(JSONArray(listOf(
            group(config), target, config.deviceRevision, config.allowed(target), config.routes[target]?.policy?.json(),
            config.defaultTargetId
        )).toString().toByteArray())

        fun digest(input: InputStream, expected: Long, copy: OutputStream? = null, guard: () -> Unit): String {
            val hash = MessageDigest.getInstance("SHA-256")
            val block = ByteArray(256 * 1024)
            var left = expected
            while (true) {
                guard()
                val n = input.read(block)
                if (n == -1) break
                check(n > 0 && n <= left)
                hash.update(block, 0, n)
                copy?.write(block, 0, n)
                left -= n
            }
            check(left == 0L)
            return AirClipNet.bytesToHex(hash.digest())
        }

        fun create(root: File, config: AirClipConfig, device: DeviceInfo, sources: List<LanSource>): LanSendLedger {
            val id = sources.first().request.batchId
            require(LanReceiptQuery.batchPattern.matches(id) && LanReceiptQuery.hashPattern.matches(device.lanCertFp))
            val rows = JSONArray()
            sources.forEachIndexed { index, src ->
                val req = src.request
                require(req.batchId == id && req.batchIndex == index && req.batchTotal == sources.size &&
                    req.fromDeviceId == config.deviceId && req.toDeviceId == device.deviceId &&
                    req.kind in setOf("file", "image", "video") && req.size >= 0 && src.uri.isNotBlank() &&
                    LanReceiptQuery.hashPattern.matches(req.receiptSha256))
                rows.put(JSONObject().put("uri", src.uri).put("size", req.size).put("hash", req.receiptSha256)
                    .put("kind", req.kind).put("filename", req.filename).put("mime", req.mimeType).put("sync", req.syncSource))
            }
            val data = JSONObject().put("id", id).put("scope", scope(config, device.deviceId)).put("group", group(config))
                .put("cert", device.lanCertFp).put("from", config.deviceId).put("to", device.deviceId)
                .put("peer", device.name).put("rows", rows).toString().toByteArray()
            val dir = File(root, id)
            check(dir.mkdirs())
            val temp = File(dir, "writing")
            FileOutputStream(temp).use {
                it.write(AirClipNet.sha256Hex(data).toByteArray())
                it.write(data)
                it.fd.sync()
            }
            // Preallocate a directory entry for a batch stop before the first dispatch.
            check(File(dir, "reserve").createNewFile())
            check(temp.renameTo(File(dir, "manifest")))
            syncDir(dir)
            syncDir(root)
            root.parentFile?.let { syncDir(it) }
            return LanSendLedger(dir, scope(config, device.deviceId), group(config), device.lanCertFp, device.name, sources)
        }

        fun open(root: File, id: String): LanSendLedger {
            require(LanReceiptQuery.batchPattern.matches(id))
            val dir = File(root, id)
            val raw = File(dir, "manifest").readText()
            val data = raw.substring(64)
            check(AirClipNet.sha256Hex(data.toByteArray()) == raw.take(64))
            val obj = JSONObject(data)
            check(obj.getString("id") == id)
            val rows = obj.getJSONArray("rows")
            val items = List(rows.length()) { index ->
                val row = rows.getJSONObject(index)
                LanSource(PushItemRequest(obj.getString("from"), "", obj.getString("to"), id, index, rows.length(),
                    row.getString("kind"), row.getString("filename"), row.getString("mime"), row.getLong("size"),
                    row.getString("sync"), row.getString("hash")), row.getString("uri"))
            }
            return LanSendLedger(dir, obj.getString("scope"), obj.getString("group"), obj.getString("cert"), obj.getString("peer"), items)
        }
    }
}
