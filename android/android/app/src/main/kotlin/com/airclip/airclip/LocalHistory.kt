package com.airclip.airclip

import android.content.SharedPreferences
import org.json.JSONArray

/** The ordinary list is itself display-only. A receipt slot has a separate local
 * hide marker, never a write to the ledger, gap, cancellation or outbox. */
internal class LocalHistory(private val prefs: SharedPreferences) {
    companion object {
        private const val HISTORY = "history_json"
        private const val MAX_ITEMS = 120
        // Activities and services each own a different AirClipPrefs instance.
        private val lock = Any()
        private val id = Regex("[0-9a-f]{32}")
        private val token = Regex("[0-9a-f]{64}")
        private fun hidden(slot: Int) = "history_rx_hidden_$slot"
    }

    fun visible(slot: Int, value: String) = prefs.getString(hidden(slot), null) != value

    private fun encode(items: List<TransferHistoryEntry>) = JSONArray().apply {
        items.forEach { put(it.toJson()) }
    }.toString()

    // Migrate once, even for byte-identical legacy entries or reused transfer ids.
    private fun load(): List<TransferHistoryEntry> {
        val array = JSONArray(prefs.getString(HISTORY, "[]") ?: "[]")
        val ids = mutableSetOf<String>()
        var changed = false
        val items = (0 until array.length()).mapNotNull { index ->
            val entry = TransferHistoryEntry.fromJson(array.optJSONObject(index) ?: return@mapNotNull null)
            if (id.matches(entry.historyId) && ids.add(entry.historyId)) entry else {
                changed = true
                entry.copy(historyId = AirClipNet.randomHex(16).also { ids.add(it) })
            }
        }
        if (changed) prefs.edit().putString(HISTORY, encode(items)).apply()
        return items
    }

    fun read(): List<TransferHistoryEntry> = synchronized(lock) {
        runCatching { load() }.getOrDefault(emptyList())
    }

    fun append(entry: TransferHistoryEntry) = synchronized(lock) {
        val items = listOf(entry.copy(historyId = AirClipNet.randomHex(16))) + read().take(MAX_ITEMS - 1)
        prefs.edit().putString(HISTORY, encode(items)).apply()
    }

    // Freeze the selection at the UI action. Never clear by direction alone: a
    // transfer may finish during a dialog. Resolve opaque tokens on this host.
    fun remove(received: Boolean, records: Set<String>, batches: Set<String>,
               resolve: () -> Map<String, Int>): Boolean {
        require(records.size <= MAX_ITEMS && records.all(id::matches))
        require(batches.size <= 64 && batches.all(token::matches) && (received || batches.isEmpty()))
        require(records.isNotEmpty() || batches.isNotEmpty())
        val slots = if (batches.isEmpty()) emptyMap() else resolve()
        if (!slots.keys.containsAll(batches)) return false
        return synchronized(lock) {
            val items = load()
            val kept = items.filterNot { (it.direction == "received") == received && it.historyId in records }
            val edit = prefs.edit()
            if (kept.size != items.size) edit.putString(HISTORY, encode(kept))
            for (batch in batches) edit.putString(hidden(slots.getValue(batch)), batch)
            edit.commit()
        }
    }
}
