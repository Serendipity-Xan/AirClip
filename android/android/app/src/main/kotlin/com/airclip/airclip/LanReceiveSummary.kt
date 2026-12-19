package com.airclip.airclip

import android.content.Context
import java.io.File
import java.io.RandomAccessFile
import java.util.WeakHashMap

/** Display only. No task id, filename, payload digest, address or restart authority.
 * Slot files are independent of the immutable receipt directory. Reservation and
 * local publication notes are display evidence only, never protocol receipts. */
internal object LanReceiveSummary {
    private const val WEEK = 7L * 24 * 60 * 60 * 1000
    private const val SLOTS = 64
    private const val ITEMS = 2048
    private const val MAX_SIZE = 512L * (ITEMS + 1)
    private val hex = Regex("[0-9a-f]{64}")
    private fun hash(text: String) = AirClipNet.sha256Hex(text.toByteArray())
    private fun index(directory: File) = File(directory.parentFile, "lan-rx-summary-v1")
    private fun slot(root: File, n: Int) = File(root, "$n.idx")
    private val active = WeakHashMap<LanReceiveItem, File>()
    private val writer = Any()
    private var lastSlot: File? = null
    private var lastBatch: String? = null
    private val version = java.util.concurrent.atomic.AtomicLong()
    private val cacheLock = Any()
    private val cache = linkedMapOf<File, Snapshot>()

    private data class Row(val peer: String, val batch: LanReceiveItem.Cancellation, val at: Long,
                           val saved: Int, val pending: Int, val slot: Int, val historyId: String,
                           val failures: List<String>)
    private data class Snapshot(val at: Long, val row: Row?)

    private fun line(value: String) = "$value ${hash(value)}\n"
    private fun fields(line: String): List<String> {
        val value = line.substringBeforeLast(' ')
        check(hash(value) == line.substringAfterLast(' '))
        return value.split(' ')
    }

    // Common case: append a single bounded line to the current batch. Only a new
    // batch consults the fixed slot headers; never enumerate the receipt tree.
    private fun target(root: File, batch: String): File {
        if (batch == lastBatch) lastSlot?.takeIf { it.parentFile == root && it.isFile }?.let { return it }
        var oldest: File? = null
        for (n in 0 until SLOTS) {
            val file = slot(root, n)
            if (file.length() in 1..MAX_SIZE) {
                val existing = runCatching { file.bufferedReader().use { fields(checkNotNull(it.readLine())).first() } }.getOrNull()
                if (existing == batch) return file
            }
            if (oldest == null || file.lastModified() < oldest.lastModified()) oldest = file
        }
        return checkNotNull(oldest)
    }

    fun reserved(directory: File, item: LanReceiveItem, now: Long = System.currentTimeMillis()) {
        synchronized(active) { active[item] = directory }
        runCatching {
            synchronized(writer) {
                val root = index(directory)
                check(root.isDirectory || root.mkdirs())
                val batch = item.batchCancellation.key
                val file = target(root, batch)
                val header = "$batch ${item.summaryPeer} ${item.total}"
                RandomAccessFile(file, "rw").use { out ->
                    val previous = if (out.length() in 1..MAX_SIZE) out.readLine() else null
                    if (previous != line(header).trimEnd()) {
                        // A changed total cannot replace a live batch with another interpretation.
                        if (previous?.startsWith("$batch ") == true) return@use
                        out.setLength(0)
                        out.seek(0)
                        out.writeBytes(line(header))
                    }
                    val entry = line("$now ${item.index} ${item.key} ${item.claim} $batch")
                    if (out.length() + entry.length > MAX_SIZE) return@use
                    out.seek(out.length())
                    out.writeBytes(entry)
                }
                lastSlot = file
                lastBatch = batch
                synchronized(cacheLock) {
                    version.incrementAndGet()
                    cache.remove(file)
                }
            }
        }
    }

    // The sink publishes the file and ordinary card before ledger.confirm().
    // Remember definitive local results for that exact claim across a crash in
    // between. Never convert an exception or an interrupted append to failure.
    enum class Outcome(val reason: String) {
        SAVED(""), LENGTH("文件长度不符"), DIGEST("文件校验不符"), TEMP("无法创建接收文件"),
        STORAGE("无法写入本机存储")
    }

    fun note(item: LanReceiveItem, outcome: Outcome) {
        val directory = synchronized(active) { active[item] } ?: return
        runCatching {
            synchronized(writer) {
                val batch = item.batchCancellation.key
                val file = target(index(directory), batch)
                val header = line("$batch ${item.summaryPeer} ${item.total}").trimEnd()
                if (!file.isFile || file.bufferedReader().use { it.readLine() } != header) return@runCatching
                val entry = line("result ${item.claim} ${outcome.name}")
                if (file.length() + entry.length <= MAX_SIZE) file.appendText(entry)
                synchronized(cacheLock) {
                    version.incrementAndGet()
                    cache.remove(file)
                }
            }
        }
    }

    fun finished(item: LanReceiveItem) {
        val directory = synchronized(active) { active.remove(item) } ?: return
        synchronized(cacheLock) {
            version.incrementAndGet()
            cache.entries.removeAll { it.key.parentFile == index(directory) && it.value.row?.batch?.key == item.batchCancellation.key }
        }
    }

    private fun read(file: File, ledger: LanReceiveLedger, now: Long, skip: (String) -> Boolean): Row? {
        if (!file.isFile || file.length() !in 1..MAX_SIZE) return null
        // Skip busy slots before reading their body; their result is still changing.
        val text = file.bufferedReader().use { input ->
            val first = checkNotNull(input.readLine())
            if (skip(first.substringBefore(' '))) return null
            first + "\n" + input.readText()
        }
        check(text.endsWith('\n'))
        val lines = text.dropLast(1).split('\n')
        check(lines.size in 2..(ITEMS * 2 + 1))
        val (id, peer, count) = fields(lines.first())
        val total = count.toInt()
        check(total > 0 && hex.matches(peer) && hex.matches(id))
        val (notes, claims) = lines.drop(1).partition { it.startsWith("result ") }
        check(claims.size in 1..ITEMS && notes.size <= claims.size)
        val tail = fields(claims.last())
        if (now - tail.first().toLong() !in 0 until WEEK) return null
        val outcomes = notes.associate {
            val (_, claim, status) = fields(it)
            claim to Outcome.valueOf(status)
        }
        val failures = mutableListOf<String>()
        val batch = LanReceiveItem.Cancellation(id, total)
        val seen = mutableSetOf<Int>()
        var saved = 0
        var at = 0L
        for (line in claims) {
            val (time, ordinal, key, claim, owner) = fields(line)
            val i = ordinal.toInt()
            check(owner == id && i in 0 until total && seen.add(i) && hex.matches(key) && hex.matches(claim))
            at = maxOf(at, time.toLong())
            val outcome = outcomes[claim]
            if (ledger.summarySaved(key, claim, batch) || outcome == Outcome.SAVED) saved++
            else if (outcome != null) failures.add(outcome.reason)
        }
        if (saved == total || now - at !in 0 until WEEK) return null
        // A later reservation (even in a resumed batch) has a distinct snapshot.
        val historyId = hash("history-rx-v1\n$id\n${tail[2]}")
        return Row(peer, batch, at, saved, seen.size - saved - failures.size,
            file.nameWithoutExtension.toInt(), historyId, failures)
    }

    private fun snapshot(ledger: LanReceiveLedger, now: Long, reuse: Boolean, busy: Set<String>): List<Row> {
        val root = index(ledger.directory)
        if (!root.isDirectory) return emptyList()
        val start = version.get()
        val rows = (0 until SLOTS).mapNotNull { n ->
            val file = slot(root, n)
            val hit = if (reuse) synchronized(cacheLock) { cache[file] } else null
            if (hit != null && now - hit.at in 0 until 30_000L) return@mapNotNull hit.row
            var skipped = false
            val row = runCatching {
                read(file, ledger, now) { id -> (id in busy).also { skipped = it } }
            }.getOrNull()
            if (reuse && !skipped) synchronized(cacheLock) {
                if (start == version.get()) {
                    cache[file] = Snapshot(now, row)
                    if (cache.size > SLOTS) cache.remove(cache.keys.first())
                }
            }
            row
        }.sortedByDescending { it.at }
        // Avoid publishing a snapshot assembled across a delivery transition.
        return if (start == version.get()) rows else emptyList()
    }

    private fun query(directory: File, now: Long, reuse: Boolean, history: LocalHistory?,
                      slots: MutableMap<String, Int>?, authorized: () -> Set<String>): List<Map<String, Any>> {
        val ledger = LanReceiveLedger(directory)
        fun activeKeys() = synchronized(active) {
            active.filterValues { it == ledger.directory }.keys.mapTo(mutableSetOf()) { it.batchCancellation.key }
        }.apply { addAll(LanReceiveGaps.summaryActive(ledger.directory)) }
        val rows = snapshot(ledger, now, reuse, activeKeys())
        // Re-check authorization even on cache hits. Never consult a live lease to
        // infer a result, renew its timeout, or reconstruct a control handshake.
        val visible = authorized()
        val busy = activeKeys()
        return rows.asSequence().filter { it.peer in visible && it.batch.key !in busy && now - it.at in 0 until WEEK }
            // Freeze the existing recent window before hiding entries, so a clear
            // doesn't immediately refill the panel with older slots.
            // A new batch may push the 20th selection out of the visible window
            // while a dialog is open. Revalidate those IDs across all bounded slots.
            .distinctBy { it.batch.key }.take(if (slots == null) 20 else SLOTS)
            .filter { history?.visible(it.slot, it.historyId) != false }.map { row ->
                slots?.put(row.historyId, row.slot)
                val state = ledger.cancelled(row.batch)
                mapOf<String, Any>("key" to hash("display\n${row.batch.key}").take(12), "total" to row.batch.total,
                    "history_id" to row.historyId, "failed" to row.failures.size,
                    "reason" to row.failures.distinct().joinToString("、"),
                    "saved" to row.saved, "pending" to row.pending,
                    "cancelled" to (state == LanReceiveLedger.CancelState.CONFIRMED),
                    "unconfirmed" to (state == LanReceiveLedger.CancelState.UNAVAILABLE || state == LanReceiveLedger.CancelState.BLOCKED))
            }.toList()
    }

    private fun visible(config: AirClipConfig, ids: Collection<String>): Set<String> = ids.filter {
        config.isConfigured && it.isNotBlank() && it != config.deviceId && config.allowed(it) and LAN != 0 &&
            config.routes[it]?.conflict == null
    }.mapTo(mutableSetOf()) { LanReceiveItem.summaryPeer(config, it) }

    fun list(context: Context, slots: MutableMap<String, Int>? = null): List<Map<String, Any>> {
        val prefs = AirClipPrefs(context.applicationContext)
        return query(File(context.applicationContext.noBackupFilesDir, "lan-receipts-v1"),
            System.currentTimeMillis(), true, prefs.localHistory, slots) {
            synchronized(Routes) { visible(prefs.loadConfig(), prefs.getRemoteDevices().map { it.deviceId }) }
        }
    }

    // Serialize validation and removal without holding the history writer lock
    // while reading authorization, receipts, or in-flight gap state.
    @Synchronized
    fun remove(context: Context, received: Boolean, records: Set<String>, batches: Set<String>): Boolean =
        AirClipPrefs(context).localHistory.remove(received, records, batches) {
            val slots = mutableMapOf<String, Int>()
            list(context, slots)
            slots
        }

    internal fun listForTest(temp: File, cfg: AirClipConfig, peers: Set<String>, now: Long = System.currentTimeMillis(),
                             reuse: Boolean = false, history: LocalHistory? = null, slots: MutableMap<String, Int>? = null) =
        query(File(temp, "receipts"), now, reuse, history, slots) { visible(cfg, peers) }
}
