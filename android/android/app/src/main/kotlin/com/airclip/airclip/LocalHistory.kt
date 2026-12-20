package com.airclip.airclip

import android.content.SharedPreferences
import org.json.JSONArray
import java.io.File

/** Ordinary history and receipt hide markers are local display state only. */
internal class LocalHistory(
    private val prefs: SharedPreferences,
    private val nowMs: () -> Long = System::currentTimeMillis,
    private val bodyDir: File? = null,
    private val onFailure: () -> Unit = {}
) {
    companion object {
        private const val HISTORY = "history_json"
        private const val WEEK = 7L * 24 * 60 * 60 * 1000
        private const val OTHER_ITEMS = 120
        // Activities and services each own a different AirClipPrefs instance.
        private val lock = Any()
        private val id = Regex("[0-9a-f]{32}")
        private val token = Regex("[0-9a-f]{64}")
        private fun hidden(slot: Int) = "history_rx_hidden_$slot"
        private var sweptDir: File? = null
        private var lastWarning = 0L
    }

    fun visible(slot: Int, value: String) = synchronized(lock) { prefs.getString(hidden(slot), null) != value }

    private fun warn() {
        // A damaged index or a full disk must not turn background refresh into repeated toasts.
        val now = System.currentTimeMillis()
        if (now - lastWarning > 30_000 || now < lastWarning) {
            lastWarning = now
            runCatching { onFailure() }
        }
    }

    private fun encode(items: List<TransferHistoryEntry>) = JSONArray().apply {
        items.forEach { put(it.toJson()) }
    }.toString()

    private fun retained(items: List<TransferHistoryEntry>): List<TransferHistoryEntry> {
        val cutoff = nowMs() - WEEK
        var others = 0
        return items.filter { item ->
            when {
                item.primaryKind != "text" -> others++ < OTHER_ITEMS
                item.timestamp <= cutoff -> false
                // Older Android versions also labelled manual pushes as clipboard.
                item.error == null && item.route != "failed" -> true
                else -> others++ < OTHER_ITEMS
            }
        }
    }

    private data class Snapshot(val items: List<TransferHistoryEntry>, val changed: Boolean)

    // Do not turn a decode failure into an empty history that the next append overwrites.
    private fun load(): Snapshot {
        val array = JSONArray(prefs.getString(HISTORY, "[]") ?: "[]")
        val ids = mutableSetOf<String>()
        var changed = false
        val rows = (0 until array.length()).map { index ->
            val entry = TransferHistoryEntry.fromJson(array.getJSONObject(index))
            if (id.matches(entry.historyId) && ids.add(entry.historyId)) entry else {
                changed = true
                entry.copy(historyId = AirClipNet.randomHex(16).also { ids.add(it) })
            }
        }
        val items = retained(rows)
        return Snapshot(items, changed || items.size != rows.size)
    }

    // Android updates its in-memory preferences before reporting disk failure.
    // Restore only our own keys so a later unrelated write cannot publish a failed change.
    private fun commit(changes: Map<String, String>): Boolean {
        val before = changes.keys.associateWith { prefs.getString(it, null) }
        fun write(values: Map<String, String?>): Boolean {
            val edit = prefs.edit()
            for ((key, value) in values) {
                if (value == null) edit.remove(key) else edit.putString(key, value)
            }
            return edit.commit()
        }
        if (runCatching { write(changes) }.getOrDefault(false)) return true
        runCatching { write(before) }
        warn()
        return false
    }

    // Write a private body before publishing its id. Remove unreferenced bodies only
    // after committing the index, including orphans from a previous process death.
    private fun sweep(items: List<TransferHistoryEntry>) {
        val dir = bodyDir ?: return
        val keep = items.filter { it.hasFullText }.mapTo(mutableSetOf()) { it.historyId }
        val ok = runCatching {
            !dir.exists() || dir.listFiles()?.filter { id.matches(it.name) && it.name !in keep }
                ?.map { it.delete() }?.all { it } == true
        }.getOrDefault(false)
        sweptDir = if (ok) dir else null
        if (!ok) warn()
    }

    fun read(): List<TransferHistoryEntry> = synchronized(lock) {
        try {
            val (items, changed) = load()
            if (changed) {
                if (commit(mapOf(HISTORY to encode(items)))) sweep(items)
            } else if (sweptDir != bodyDir) sweep(items)
            items
        } catch (_: Exception) {
            warn()
            emptyList()
        }
    }

    fun fullText(historyId: String): String? = synchronized(lock) {
        if (!id.matches(historyId)) return null
        val item = read().firstOrNull { it.historyId == historyId && it.hasFullText } ?: return null
        val preview = item.textPreview ?: return null
        if (preview.toByteArray().size.toLong() == item.totalBytes) return preview
        val file = File(bodyDir ?: return null, historyId)
        runCatching {
            check(file.length() == item.totalBytes)
            ReceivedText.decode(file.readBytes()).takeIf { it.startsWith(preview) }
        }.getOrNull()
    }

    fun append(entry: TransferHistoryEntry): Boolean = synchronized(lock) {
        var created: File? = null
        var saved = false
        try {
            val (existing, changed) = load()
            val body = entry.textBody?.takeIf {
                entry.primaryKind == "text" && entry.syncSource == "share" && entry.error == null && entry.route != "failed"
            }
            val item = entry.copy(historyId = AirClipNet.randomHex(16), textBody = null,
                hasFullText = body != null, totalBytes = body?.toByteArray()?.size?.toLong() ?: entry.totalBytes,
                textPreview = body?.let { ReceivedText.preview(it, ReceivedText.HISTORY_LIMIT) } ?: entry.textPreview)
            val items = retained(listOf(item) + existing)
            if (body != null && body != item.textPreview && item in items) {
                val dir = requireNotNull(bodyDir)
                check(dir.isDirectory || dir.mkdirs())
                val file = File(dir, item.historyId)
                check(file.createNewFile())
                created = file
                file.outputStream().use { stream ->
                    stream.write(body.toByteArray())
                    stream.fd.sync()
                }
            }
            saved = commit(mapOf(HISTORY to encode(items)))
            if (saved && (changed || sweptDir != bodyDir || items.size <= existing.size)) sweep(items)
            saved
        } catch (_: Exception) {
            warn()
            false
        } finally {
            if (!saved && created != null) runCatching { created.delete() }
        }
    }

    // Freeze the selection at the UI action. Transfers can finish while a dialog is open.
    fun remove(received: Boolean, records: Set<String>, batches: Set<String>,
               resolve: () -> Map<String, Int>): Boolean {
        require(records.all(id::matches))
        require(batches.size <= 64 && batches.all(token::matches) && (received || batches.isEmpty()))
        require(records.isNotEmpty() || batches.isNotEmpty())
        val slots = if (batches.isEmpty()) emptyMap() else resolve()
        if (!slots.keys.containsAll(batches)) return false
        return synchronized(lock) {
            try {
                val (items, changed) = load()
                val kept = items.filterNot { (it.direction == "received") == received && it.historyId in records }
                val changes = mutableMapOf<String, String>()
                if (changed || kept.size != items.size) changes[HISTORY] = encode(kept)
                for (batch in batches) changes[hidden(slots.getValue(batch))] = batch
                if (changes.isEmpty()) return true
                commit(changes).also { if (it) sweep(kept) }
            } catch (_: Exception) {
                warn()
                false
            }
        }
    }
}
