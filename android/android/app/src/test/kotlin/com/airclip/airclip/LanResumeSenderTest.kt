package com.airclip.airclip

import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class LanResumeSenderTest {
    private val width = 262144
    private val bytes = ByteArray(width * 4 + 1) { (it * 13).toByte() }
    private val req = PushItemRequest("from", "private", "to", "b_" + "a".repeat(32), 0, 1, "video",
        "secret.mp4", "video/mp4", bytes.size.toLong(), receiptSha256 = AirClipNet.sha256Hex(bytes))
    private val body = """{"ok":true,"state":"partial","from_id":"from","to_id":"to","batch_id":"${req.batchId}","batch_index":0,"batch_total":1,"bytes":${req.size},"sha256":"${req.receiptSha256}","transfer_id":"old","chunk_size":$width,"chunk_count":5,"received":"0b"}"""
    private val old = checkNotNull(LanReceiptQuery.partial(body, req))
    private val reader = AirClipNet.RandomAccessChunkReader { off, len -> bytes.copyOfRange(off.toInt(), off.toInt() + len) }
    private fun rotated(bitmap: String) = LanPartial("new", width, 5, bitmap, req.size)

    @Test fun partialRequiresAllFieldsAndCanonicalGeometry() {
        assertEquals(listOf(0, 1, 3), (0..4).filter(old::has))
        assertEquals(width * 3L, old.receivedBytes)
        assertEquals(width * 3L + 1, rotated("1b").receivedBytes)
        assertFalse(LanReceiptQuery.delivered(body, req))
        JSONObject(body).keys().forEach { key ->
            val incomplete = JSONObject(body).apply { remove(key) }
            assertNull(key, LanReceiptQuery.partial(incomplete.toString(), req))
        }
        listOf("0B", "ff", "0b00", "0", "0g", "").forEach {
            assertNull(LanReceiptQuery.partial(JSONObject(body).put("received", it).toString(), req))
        }
        listOf("chunk_size" to 123, "chunk_count" to 4, "chunk_count" to "5", "bytes" to 1,
            "transfer_id" to "../unsafe", "transfer_id" to "a".repeat(129), "batch_index" to 1,
            "sha256" to "b".repeat(64), "from_id" to "other").forEach { (key, value) ->
            assertNull(LanReceiptQuery.partial(JSONObject(body).put(key, value).toString(), req))
        }
        assertNull(LanReceiptQuery.partial(body + " ".repeat(65536), req))
        assertNull(LanReceiptQuery.partial(body + "{}", req))
    }

    @Test fun rotationUsesSameIdentityHeadersAndNoContent() {
        val query = LanReceiptQuery.request("127.0.0.1:443", "test", req)
        val post = LanReceiptQuery.rotate("127.0.0.1:443", "test", req, old)
        assertEquals(query.headers, post.headers)
        assertEquals(9, post.headers.size)
        assertEquals("/api/v1/lan/multipart/old/resume", post.url.encodedPath)
        assertEquals("POST", post.method)
        assertTrue(post.body!!.isOneShot())
        assertEquals(0L, post.body!!.contentLength())
    }

    @Test fun newerBitmapWinsAndFullBitmapOnlyCompletes() {
        for ((map, missing) in listOf("0b" to listOf(2, 4), "0f" to listOf(4), "1f" to emptyList())) {
            val puts = mutableListOf<Int>()
            var commits = 0
            LanResumeSender.transfer(req, old, reader, {}, { rotated(map) }, { current, index, data ->
                assertEquals("new", current.transferId)
                assertEquals(if (index == 4) 1 else width, data.size)
                puts.add(index)
            }, { current -> assertEquals("new", current.transferId); commits++ }, {})
            assertEquals(missing, puts)
            assertEquals(1, commits)
        }
    }

    @Test fun unchangedIdRollbackLostRotationOrStopCannotUpload() {
        for (case in 0..5) {
            var rotate = 0
            var sent = 0
            val result = runCatching {
                LanResumeSender.transfer(req, old, reader, { check(case != 3 || rotate == 0) }, {
                    rotate++
                    when (case) {
                        0 -> old
                        1 -> rotated("01")
                        2 -> error("response lost")
                        5 -> { bytes[width * 2]++; rotated("0b") }
                        else -> rotated("0b")
                    }
                }, { _, _, _ -> sent++ }, { sent++ }, {})
            }
            if (case == 4) {
                assertTrue(result.isSuccess)
                assertEquals(3, sent)
            } else {
                assertTrue(result.isFailure)
                assertEquals(0, sent)
            }
            assertEquals(1, rotate)
        }
    }

    @Test fun lostCommitAndFailedPutAreNotReplayed() {
        for (lostCommit in listOf(false, true)) {
            var rotations = 0
            var puts = 0
            var commits = 0
            val result = runCatching {
                LanResumeSender.transfer(req, old, reader, {}, { rotations++; rotated("0b") },
                    { _, _, _ -> puts++; check(lostCommit) }, { commits++; error("lost") }, {})
            }
            assertTrue(result.isFailure)
            assertEquals(1, rotations)
            assertEquals(if (lostCommit) 2 else 1, puts)
            assertEquals(if (lostCommit) 1 else 0, commits)
        }
    }

    @Test fun changedSourceFailsBeforeRotation() {
        bytes[0]++
        var calls = 0
        val result = runCatching {
            LanResumeSender.transfer(req, old, reader, {}, { calls++; rotated("0b") },
                { _, _, _ -> calls++ }, { calls++ }, {})
        }
        assertTrue(result.isFailure)
        assertEquals(0, calls)
    }
}
