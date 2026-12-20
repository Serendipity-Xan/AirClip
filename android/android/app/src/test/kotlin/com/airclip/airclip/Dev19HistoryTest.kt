package com.airclip.airclip

import android.content.SharedPreferences
import java.lang.reflect.Proxy
import org.json.JSONArray
import org.junit.Assert.*
import org.junit.Test
import org.junit.Rule
import org.junit.rules.TemporaryFolder

class Dev19HistoryTest {
    @get:Rule val temp = TemporaryFolder()
    private val now = 1_800_000_000_000L
    private val week = 7L * 24 * 60 * 60 * 1000
    private val body = " \t首行😀\r\n" + "字".repeat(4096) + "\n尾行  "
    private val text = TransferHistoryEntry("reused", now, "peer", "device", "lan", 1,
        body.toByteArray().size.toLong(), "text", "首行", null, 1L, textPreview = body)
    private val file = text.copy(primaryKind = "file", summary = "sample.txt", textPreview = null)

    @Test fun mixedHistoryPreservesRepeatedSendsAndBothDirectionsAcrossRestart() {
        val data = mutableMapOf<String, String>()
        val prefs = AirClipPrefs(historyStore(data)) { now }
        val expected = mutableListOf<String>()
        repeat(121) { index ->
            val value = if (index == 0 || index == 120) body else "第 $index 条"
            expected.add(value)
            prefs.appendHistory(text.copy(textPreview = value, totalBytes = value.toByteArray().size.toLong(),
                direction = if (index % 2 == 0) "sent" else "received"))
            if (index == 1) prefs.appendHistory(file)
            if (index == 2) prefs.appendHistory(file.copy(primaryKind = "image"))
        }
        val rows = AirClipPrefs(historyStore(data.toMutableMap())) { now }.getHistory()
        val texts = rows.filter { it.primaryKind == "text" }
        assertEquals(121, texts.size)
        assertEquals(expected.reversed(), texts.map { it.textPreview })
        assertEquals(121, texts.map { it.historyId }.distinct().size)
        assertEquals(2, rows.count { it.primaryKind != "text" })
    }

    @Test fun sevenDaysExpiresTextOnReadAndAppendButLeavesFileAndSummaryState() {
        var time = now
        val data = mutableMapOf("history_rx_hidden_2" to "untouched")
        val prefs = AirClipPrefs(historyStore(data)) { time }
        prefs.appendHistory(text)
        prefs.appendHistory(file)
        prefs.appendHistory(text.copy(timestamp = now + 1, direction = "received"))
        time += week - 1
        assertEquals(3, prefs.getHistory().size)
        time++
        assertEquals(listOf("received", "sent"), prefs.getHistory().map { it.direction })
        assertEquals(2, JSONArray(data.getValue("history_json")).length())
        time++
        prefs.appendHistory(file.copy(timestamp = time))
        assertFalse(data.getValue("history_json").contains("尾行"))
        assertEquals(listOf("file", "file"), AirClipPrefs(historyStore(data)) { time }.getHistory().map { it.primaryKind })
        assertEquals("untouched", data["history_rx_hidden_2"])
    }

    @Test fun legacyPreviewAndDuplicateIdsMigrateOnceAndLargeClearKeepsNewRecords() {
        val old = text.copy(textPreview = "仅预览").toJson().apply { remove("history_id") }
        val data = mutableMapOf("history_json" to JSONArray().apply { repeat(121) { put(old) } }.toString())
        val prefs = AirClipPrefs(historyStore(data)) { now }
        val selected = prefs.getHistory().map { it.historyId }.toSet()
        assertEquals(121, selected.size)
        val restarted = AirClipPrefs(historyStore(data.toMutableMap())) { now }
        assertEquals(selected, restarted.getHistory().map { it.historyId }.toSet())
        assertTrue(restarted.getHistory().all { it.textPreview == "仅预览" && it.totalBytes == text.totalBytes })
        restarted.appendHistory(text.copy(direction = "received"))
        restarted.appendHistory(text)
        assertTrue(restarted.localHistory.remove(false, selected, emptySet()) { error("summary read") })
        assertEquals(listOf("sent", "received"), restarted.getHistory().map { it.direction })
    }

    @Test fun activeBodiesLoadOnlyByIdAndAreDeletedOnExpiryOrManualRemoval() {
        val data = mutableMapOf<String, String>()
        var time = now
        val dir = temp.newFolder()
        val local = LocalHistory(historyStore(data), { time }, dir)
        assertTrue(local.append(text.copy(textBody = body)))
        repeat(120) { index ->
            assertTrue(local.append(text.copy(textBody = "第 $index 条", direction = "received")))
        }
        assertTrue(local.append(text.copy(textBody = body, direction = "received")))
        assertFalse(data.getValue("history_json").contains("尾行"))
        val reopened = LocalHistory(historyStore(data.toMutableMap()), { time }, dir)
        val rows = reopened.read()
        assertEquals(122, rows.size)
        assertTrue(rows.all { it.textBody == null && it.hasFullText })
        assertFalse(rows.last().toMap().toString().contains("尾行"))
        assertEquals(ReceivedText.HISTORY_LIMIT, rows.last().textPreview!!.length)
        assertEquals(body, reopened.fullText(rows.last().historyId))
        assertEquals("第 119 条", reopened.fullText(rows[1].historyId))
        assertTrue(reopened.remove(false, setOf(rows.last().historyId), emptySet()) { emptyMap() })
        assertNull(reopened.fullText(rows.last().historyId))
        assertEquals(1, dir.listFiles()!!.size)
        time = now + week - 1
        assertEquals(body, reopened.fullText(rows.first().historyId))
        time++
        assertNull(reopened.fullText(rows.first().historyId))
        assertTrue(dir.listFiles()!!.isEmpty())
    }

    @Test fun blockedBodyWritePreservesIndexAndMissingFileCannotReturnPreview() {
        val data = mutableMapOf("history_json" to "[]")
        val blocked = LocalHistory(historyStore(data), { now }, temp.newFile())
        assertFalse(blocked.append(text.copy(textBody = body)))
        assertEquals("[]", data["history_json"])
        val dir = temp.newFolder()
        val history = LocalHistory(historyStore(data), { now }, dir)
        assertTrue(history.append(text.copy(textBody = body)))
        val row = history.read().single()
        assertTrue(dir.listFiles()!!.single().delete())
        assertNull(history.fullText(row.historyId))
    }

    @Test fun manualClipboardTextUsesShareWithoutExtendingPullOrFailureHistory() {
        assertEquals("share", activeSendSource("text", "clipboard"))
        assertEquals("share", activeSendSource("text", "share"))
        assertEquals("clipboard", activeSendSource("image", "clipboard"))
        val dir = temp.newFolder()
        val data = mutableMapOf<String, String>()
        val history = LocalHistory(historyStore(data), { now }, dir)
        val sample = text.copy(textBody = body, textPreview = "首行")
        assertTrue(history.append(sample.copy(syncSource = "clipboard")))
        assertTrue(history.append(sample.copy(route = "failed", error = "failed")))
        assertTrue(history.read().none { it.hasFullText })
        assertTrue(dir.listFiles()!!.isEmpty())
        assertFalse(data.getValue("history_json").contains("尾行"))
    }

    @Test fun privateMaterialCannotLeakThroughSummaryOrLongBody() {
        val data = mutableMapOf("token" to "synthetic-pairing-secret")
        val prefs = AirClipPrefs(historyStore(data)) { now }
        for (value in listOf("airclip://pair/example", "Bearer example", body + data.getValue("token"))) {
            assertFalse(prefs.appendHistory(text.copy(summary = value.take(15), textBody = value)))
        }
        assertFalse(data.containsKey("history_json"))
    }

    @Test fun unreadableHistoryDoesNotBecomeAnEmptyListOnAppend() {
        for (broken in listOf("[", "[null]")) {
            val data = mutableMapOf("history_json" to broken)
            val prefs = AirClipPrefs(historyStore(data)) { now }
            val written: Any? = prefs.appendHistory(text)
            assertEquals(broken, data["history_json"])
            assertEquals(false, written)
        }
    }

    @Test fun diskFailureDoesNotPublishNewHistoryOrForgetExistingRecords() {
        val data = mutableMapOf("history_json" to "[${file.copy(historyId = "a".repeat(32)).toJson()}]")
        val before = data.toMap()
        val base = historyStore(data)
        val loader = SharedPreferences::class.java.classLoader
        // Android can change its in-memory map even when commit() reports disk full.
        val failing = Proxy.newProxyInstance(loader, arrayOf(SharedPreferences::class.java)) { _, op, args ->
            if (op.name != "edit") return@newProxyInstance op.invoke(base, *(args ?: emptyArray()))
            val edit = base.edit()
            Proxy.newProxyInstance(loader, arrayOf(SharedPreferences.Editor::class.java)) { editor, method, values ->
                val result = method.invoke(edit, *(values ?: emptyArray()))
                when (method.name) {
                    "putString" -> editor
                    "commit" -> false
                    else -> result
                }
            }
        } as SharedPreferences
        val prefs = AirClipPrefs(failing) { now }
        val written: Any? = prefs.appendHistory(text)
        assertEquals(false, written)
        assertEquals(before, data)
        assertFalse(prefs.localHistory.remove(false, setOf("a".repeat(32)), emptySet()) { emptyMap() })
        assertEquals(before, data)
    }
}
