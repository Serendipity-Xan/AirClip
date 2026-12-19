package com.airclip.airclip

import android.content.SharedPreferences
import java.lang.reflect.Proxy
import java.util.concurrent.Executors
import org.junit.Assert.*
import org.junit.Test

internal fun historyStore(data: MutableMap<String, String>): SharedPreferences {
    val loader = SharedPreferences::class.java.classLoader
    return Proxy.newProxyInstance(loader, arrayOf(SharedPreferences::class.java)) { _, method, args ->
        when (method.name) {
            "getString" -> data[args[0]] ?: args[1]
            "edit" -> {
                val changes = mutableMapOf<String, String>()
                Proxy.newProxyInstance(loader, arrayOf(SharedPreferences.Editor::class.java)) { editor, op, values ->
                    when (op.name) {
                        "putString" -> {
                            changes[values[0] as String] = values[1] as String
                            editor
                        }
                        "apply", "commit" -> { data.putAll(changes); true }
                        else -> error(op.name)
                    }
                }
            }
            else -> error(method.name)
        }
    } as SharedPreferences
}

class Dev18HistoryTest {
    private val entry = TransferHistoryEntry("same", 1L, "peer", "same", "lan", 1, 123L,
        "image", "same.png", null, 10L, "received", savedUri = "content://synthetic/example")

    @Test fun duplicateLegacyIdsMigrateOnceAndClearPreservesOtherTabAndNewcomers() {
        val old = entry.toJson().apply { remove("history_id") }
        val data = mutableMapOf("history_json" to "[$old,$old]", "unrelated" to "untouched")
        val prefs = AirClipPrefs(historyStore(data))
        val records = prefs.getHistory().map { it.historyId }.toSet()
        assertEquals(2, records.size)
        assertEquals(records, AirClipPrefs(historyStore(data)).getHistory().map { it.historyId }.toSet())
        prefs.appendHistory(entry.copy(direction = "sent"))
        val sent = prefs.getHistory().first().historyId
        prefs.appendHistory(entry)
        assertTrue(prefs.localHistory.remove(true, records + sent, emptySet()) { error("summary read") })
        val reopened = AirClipPrefs(historyStore(data.toMutableMap()))
        assertEquals(listOf("received", "sent"), reopened.getHistory().map { it.direction })
        assertTrue(reopened.localHistory.remove(false, setOf(sent), emptySet()) { error("summary read") })
        assertEquals(entry.savedUri, reopened.getHistory().single().savedUri)
        assertEquals("untouched", data["unrelated"])
    }

    @Test fun staleSelectionAndShortDisplayKeyCannotClearEitherList() {
        val data = mutableMapOf<String, String>()
        val history = LocalHistory(historyStore(data))
        history.append(entry)
        val ids = setOf(history.read().single().historyId)
        val batch = "a".repeat(64)
        val before = data.toMap()
        assertFalse(history.remove(true, ids, setOf(batch)) { emptyMap() })
        for ((received, key) in listOf(true to batch.take(12), false to batch)) {
            val error = runCatching {
                history.remove(received, ids, setOf(key)) { mapOf(key to 1) }
            }.exceptionOrNull()
            assertTrue(error is IllegalArgumentException)
        }
        assertEquals(before, data)
        assertTrue(history.remove(true, ids, setOf(batch)) { mapOf(batch to 1) })
        val reopened = LocalHistory(historyStore(data.toMutableMap()))
        assertTrue(reopened.read().isEmpty())
        assertFalse(reopened.visible(1, batch))
        assertTrue(reopened.visible(1, "b".repeat(64)))
    }

    @Test fun concurrentWritersDoNotRestoreRemovedEntries() {
        val store = historyStore(mutableMapOf())
        val prefs = AirClipPrefs(store)
        prefs.appendHistory(entry)
        val old = prefs.getHistory().single().historyId
        val pool = Executors.newFixedThreadPool(4)
        try {
            val jobs = (1..16).map { pool.submit { AirClipPrefs(store).appendHistory(entry) } }
            assertTrue(prefs.localHistory.remove(true, setOf(old), emptySet()) { emptyMap() })
            jobs.forEach { it.get() }
            val ids = prefs.getHistory().map { it.historyId }
            assertEquals(16, ids.distinct().size)
            assertFalse(old in ids)
        } finally { pool.shutdownNow() }
    }
}
