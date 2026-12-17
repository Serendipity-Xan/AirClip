package com.airclip.airclip

import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.IOException

class ReceivedTextTest {
    private val limit = 1024 * 1024

    @Before
    @After
    fun resetCursor() = EchoGuard.resetForTest()

    @Test
    fun explicitPullRestoresSameTextWhileAutomaticSyncStillDeduplicates() {
        EchoGuard.markBaseline("甲\r\n")
        var local = "乙"
        fun receive(source: String, pull: Boolean) =
            EchoGuard.applyRemoteText("甲\n", null, source, pull) { local = "甲\n" }

        assertFalse(receive("clipboard", false))
        assertEquals("乙", local)
        assertTrue(receive("clipboard", true))
        assertEquals("甲\n", local)
        assertFalse(EchoGuard.shouldPushIncremental(local))
        local = "乙"
        assertTrue(receive("clipboard", true))
        assertEquals("甲\n", local)
        assertFalse(receive("clipboard", false))
        assertTrue(receive("share", false))
    }

    @Test
    fun directPullCarriesIntentThroughFileStartWithoutDisablingAutomaticDedup() {
        EchoGuard.markBaseline("甲")
        var local = "乙"
        fun receive(extra: String): Boolean {
            val start = checkNotNull(AirClipP2P.decodeFileStartJson(
                """{"batch_id":"b","batch_index":0,"batch_total":1,"from_device_id":"computer","to_device_id":"phone","kind":"text","sync_source":"clipboard","size":3$extra}"""
            ))
            val text = ReceivedText.decode(ReceivedText.readBytes("甲".byteInputStream(), start.size))
            return EchoGuard.applyRemoteText(text, null, start.syncSource, start.explicitTextPull) { local = text }
        }
        assertFalse(receive(""))
        assertFalse(receive(",\"explicit_pull\":\"true\""))
        assertEquals("乙", local)
        assertTrue(receive(",\"explicit_pull\":true"))
        assertEquals("甲", local)
        assertFalse(receive(""))
    }

    @Test
    fun failedWriteLeavesCursorUnchangedAndRetryWritesBeforeRecording() {
        EchoGuard.recordRemoteClipboard("旧")
        assertThrows(SecurityException::class.java) {
            EchoGuard.applyRemoteText("新", null, "clipboard", true) { throw SecurityException() }
        }
        assertTrue(EchoGuard.isAlreadySynced("旧"))
        assertTrue(EchoGuard.shouldPushIncremental("新"))
        assertTrue(EchoGuard.applyRemoteText("新", null, "clipboard", false) {
            assertTrue(EchoGuard.isAlreadySynced("旧"))
        })
        assertTrue(EchoGuard.isAlreadySynced("新"))
    }

    @Test
    fun exactLimitIsIntactAndAnyOverflowIsRejectedEvenWithoutLength() {
        val text = "a".repeat(limit - 3) + "界"
        val bytes = text.toByteArray()
        assertEquals(text, ReceivedText.decode(ReceivedText.readBytes(bytes.inputStream(), limit.toLong())))
        val crossing = ("a".repeat(limit - 2) + "界").toByteArray()
        for (body in listOf(bytes + 32.toByte(), crossing)) {
            for (size in listOf(-1L, limit.toLong(), body.size.toLong())) {
                val error = assertThrows(IOException::class.java) {
                    ReceivedText.readBytes(body.inputStream(), size)
                }
                assertTrue(error.message.orEmpty().contains("1 MiB"))
            }
        }
    }

    @Test
    fun lengthMismatchAndIncompleteUtf8CannotBecomeSuccessfulText() {
        val bytes = "甲".toByteArray()
        for (size in listOf(0L, 2L, 4L)) {
            assertThrows(IOException::class.java) { ReceivedText.readBytes(bytes.inputStream(), size) }
        }
        assertThrows(IOException::class.java) { ReceivedText.decode(bytes.copyOf(2)) }
    }

    @Test
    fun previewsPreserveWhitespaceAndNeverSplitSurrogatePairs() {
        for (size in listOf(ReceivedText.HISTORY_LIMIT, ReceivedText.NOTIFICATION_LIMIT)) {
            val prefix = " \t" + "甲".repeat(size - 4) + "\n"
            assertEquals(prefix + " ", ReceivedText.preview(prefix + " ", size))
            assertEquals(prefix, ReceivedText.preview(prefix + "😀尾", size))
        }
        for (text in listOf(" \t\r\n ", " 甲\r\n乙 ")) {
            val row = TransferHistoryEntry.fromJson(JSONObject().put("text_preview", text))
            assertEquals(text, TransferHistoryEntry.fromJson(row.toJson()).textPreview)
        }
    }
}
