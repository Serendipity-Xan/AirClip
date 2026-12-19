package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.json.JSONObject

class LanSendLedgerTest {
    @get:Rule val temp = TemporaryFolder()
    private val config = AirClipConfig("sender", "name", "", "token", "", "", true, 500, false, "system", 0)
    private val device = DeviceInfo("target", "pc", "windows", true, emptyList(), "c".repeat(64), 0L)
    private val id = "b_" + "1".repeat(32)
    private val items = List(10) { i -> LanSource(PushItemRequest("sender", "name", "target", id, i, 10,
        "file", "private.txt", "text/plain", 3, receiptSha256 = "a".repeat(64)), "content://sample/$i") }
    private fun create() = LanSendLedger.create(temp.root, config, device, items)
    private fun reopen() = LanSendLedger.open(temp.root, id)

    @Test fun lostSeventhAckCannotReplayAfterRestart() {
        val batch = create()
        repeat(6) { batch.dispatch(it); batch.confirm(it) }
        batch.dispatch(6)
        val next = reopen()
        assertEquals(LanSendLedger.State.UNKNOWN, next.state(6))
        assertEquals(listOf(7, 8, 9), next.eligible())
        for (i in 0..6) assertTrue(runCatching { next.dispatch(i) }.isFailure)
        next.confirm(6)
        assertEquals(LanSendLedger.State.DELIVERED, reopen().state(6))
        next.dispatch(7)
        assertTrue(runCatching { batch.dispatch(7) }.isFailure)
        assertEquals(listOf(8, 9), reopen().eligible())
    }

    @Test fun resumeNeverReclassifiesUnknownAsUnsent() {
        val batch = create()
        batch.dispatch(0)
        batch.confirm(0)
        batch.dispatch(1)
        batch.dispatch(2)
        assertEquals((3..9).toList(), reopen().eligible())
        assertEquals((2..9).toList(), reopen().plan(setOf(0, 2)))
        assertTrue(runCatching { reopen().dispatch(2) }.isFailure)
        assertEquals((3..9).toList(), reopen().eligible())
        batch.cancel()
        assertTrue(reopen().plan(setOf(1, 2)).isEmpty())
    }

    @Test fun cancelStopsAllUnstartedItemsEvenAfterRestart() {
        val batch = create()
        val job = TransferTasks.Job(id, 1, 10, "item", "pc", 3, true)
        job.bindLanCancellation(batch::cancel)
        job.action("cancelled", true)
        assertTrue(reopen().eligible().isEmpty())
        assertTrue(runCatching { batch.dispatch(2) }.isFailure)
    }

    @Test fun changedGroupTargetOrPolicyCannotReuseScope() {
        val scope = create().scope
        listOf(config.copy(token = "another"), config.copy(connectionEpoch = 1), config.copy(deviceRevision = 1),
            config.copy(routes = mapOf("target" to PairRoute(mask = DIRECT)))).forEach {
            assertNotEquals(scope, LanSendLedger.scope(it, "target"))
        }
        assertNotEquals(scope, LanSendLedger.scope(config, "another"))
    }

    @Test fun contentAndLengthMustMatch() {
        fun hash(data: String) = LanSendLedger.digest(data.byteInputStream(), 3) {}
        assertNotEquals(hash("abc"), hash("abd"))
        assertTrue(runCatching { hash("ab") }.isFailure)
        assertTrue(runCatching { hash("abcd") }.isFailure)
    }

    @Test fun queryHasNoBodyOrPrivateHeadersAndNeedsExactProof() {
        val req = items[6].request
        val query = LanReceiptQuery.request("127.0.0.1:1234", "test", req)
        assertEquals("GET", query.method)
        assertNull(query.body)
        assertEquals(9, query.headers.size)
        assertNull(query.header("X-AirClip-Filename"))
        assertNull(query.header("X-AirClip-From-Name"))
        val body = """{"ok":true,"state":"delivered","from_id":"sender","to_id":"target","batch_id":"$id","batch_index":6,"batch_total":10,"sha256":"${req.receiptSha256}","bytes":3}"""
        assertTrue(LanReceiptQuery.delivered(body, req))
        JSONObject(body).keys().forEach { key ->
            assertFalse(LanReceiptQuery.delivered(JSONObject(body).put(key, "bad").toString(), req))
        }
        assertFalse(LanReceiptQuery.delivered(body + "{}", req))
        assertFalse(LanReceiptQuery.delivered(body, items[5].request))
        assertFalse(LanReceiptQuery.ack("""{"ok":true,"bytes":"3"}""", 3))
        assertFalse(LanReceiptQuery.ack("{}", 3))
    }
}
