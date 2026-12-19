package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okhttp3.Request
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.IOException
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit

class LanActiveSendCancelTest {
    @get:Rule val dir = TemporaryFolder()
    private val config = AirClipConfig("from", "name", "", "test", "", "", true, 500, false, "system", 0)
    private val initial = "127.0.0.1:1001"
    private val peer = DeviceInfo("to", "pc", "windows", false, emptyList(), "c".repeat(64), 0)
    private val id = "b_" + AirClipNet.randomHex(16)
    private val sources = List(2) { i -> LanSource(PushItemRequest("from", "name", "to", id, i, 2, "file",
        "test", "application/octet-stream", 3L, receiptSha256 = "a".repeat(64)), "content://test/$i") }
    private val ledger by lazy { LanSendLedger.create(dir.root, config, peer, sources) }
    private fun reopen() = LanSendLedger.open(dir.root, id)
    private fun proof(state: String) = JSONObject().put("ok", true).put("state", state)
        .put("bytes", 3).put("from_id", "from").put("to_id", "to").put("batch_id", id)
        .put("batch_total", 2).put("batch_index", 0).put("sha256", "a".repeat(64))

    @Test fun exactUnknownStopsWithoutInventingDeliveryAndLaterProofStillCounts() {
        ledger.dispatch(0)
        val receipt = proof("unknown").put("gap_cancelled", true)
        for ((key, value) in listOf("from_id" to "other", "to_id" to "other", "bytes" to 4,
            "batch_id" to "different", "batch_index" to 1, "batch_total" to 3, "sha256" to "b".repeat(64),
            "ok" to false, "state" to "bogus")) {
            assertNull(LanGapSender.recordDelivered(ledger, 0, JSONObject(receipt.toString()).put(key, value).toString()))
            assertFalse(ledger.cancelled)
        }
        assertNull(LanGapSender.recordDelivered(ledger, 0, receipt.toString()))
        assertTrue(reopen().cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, reopen().state(0))
        assertTrue(reopen().plan(setOf(0)).isEmpty())
        assertNotNull(LanGapSender.recordDelivered(reopen(), 0, proof("delivered").toString()))
        assertEquals(LanSendLedger.State.DELIVERED, reopen().state(0))
        assertTrue(reopen().eligible().isEmpty())
    }

    @Test fun unconfirmedIsNotConfirmationButDoesNotEraseDelivery() {
        ledger.dispatch(0)
        for (state in listOf("unknown", "delivered")) {
            assertThrows(IllegalStateException::class.java) {
                LanGapSender.recordDelivered(ledger, 0, proof(state).put("gap_cancel_unconfirmed", true).toString())
            }
            assertFalse(reopen().cancelled)
        }
        assertEquals(LanSendLedger.State.DELIVERED, reopen().state(0))
    }

    @Test fun stopProofCannotAlsoGrantPartialResume() {
        val body = proof("partial").put("chunk_size", 262144).put("chunk_count", 1)
            .put("transfer_id", "abc").put("received", "00")
        assertNotNull(LanReceiptQuery.partial(body.toString(), sources.first().request))
        for (flag in listOf("gap_cancelled", "gap_cancel_unconfirmed")) {
            assertNull(LanReceiptQuery.partial(JSONObject(body.toString()).put(flag, true).toString(), sources.first().request))
        }
    }

    @Test fun manualResumeCannotSkipAnUnansweredOrMismatchedStopCheck() {
        ledger.dispatch(0)
        for (bad in listOf("", "{}", proof("unknown").put("gap_cancelled", true).put("to_id", "other").toString(),
            proof("unknown").put("gap_cancel_unconfirmed", true).toString())) {
            assertThrows(IllegalStateException::class.java) { LanGapSender.beforeResume(ledger, 0, bad) }
            assertFalse(ledger.cancelled)
        }
        assertFalse(LanGapSender.beforeResume(ledger, 0, """{"ok":true,"state":"unknown"}"""))
        assertFalse(ledger.cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, ledger.state(0))
    }

    @Test fun reconnectProofIsNotLostWhenTheOuterQueryGoesOffline() {
        ledger.requireGap()
        ledger.dispatch(0)
        val req = sources.first().request.copy()
        var authorized = false
        LanGapSender.track(ledger, req) { authorized }
        val body = proof("unknown").put("gap_cancelled", true).toString()
        assertThrows(IllegalStateException::class.java) { req.observeReceipt?.invoke(body) }
        assertFalse(ledger.cancelled)
        authorized = true
        req.observeReceipt?.invoke(body)
        assertTrue(reopen().cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, reopen().state(0))
        assertTrue(reopen().plan(setOf(0)).isEmpty())
    }

    @Test(timeout = 10000) fun exactGroupControlStopsEvenIfReceiptEndpointHasGoneOffline() {
        ledger.requireGap()
        ledger.dispatch(0)
        val job = TransferTasks.add(TransferTasks.Job(id, 0, 2, "test", "pc", 3, true))
        job.bindLanSender(ledger) { true }
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val body = LanExplicitControl.Frame("cancelled", "", "").response(job.id, "123/cancelled")
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(body.toString().toResponseBody()).build()
        }.build()
        try {
            job.action("paused")
            job.connectLan(client, "https://$initial/api/v1/lan/control", config.token, sources[0].request)
            assertTrue(runCatching { job.await() }.isFailure)
            assertTrue(reopen().cancelled)
            assertEquals(LanSendLedger.State.UNKNOWN, reopen().state(0))
            assertTrue(reopen().eligible().isEmpty())
        } finally { job.finish(false) }
    }

    @Test fun failedStopWriteIsReportedAndCannotReopenInProcess() {
        ledger.dispatch(0)
        val job = TransferTasks.add(TransferTasks.Job(id, 0, 2, "test", "pc", 3, true))
        job.bindLanSender(ledger) { true }
        try {
            val obstruction = java.io.File(dir.root, "$id/cancelled")
            check(obstruction.mkdir())
            java.io.File(obstruction, "obstruction").writeText("test")
            assertFalse(TransferTasks.action(listOf(job.id), "cancelled", true))
            assertTrue(obstruction.deleteRecursively())
            assertTrue(reopen().stopUnconfirmed)
            assertTrue(reopen().plan(setOf(0)).isEmpty())
            assertTrue(reopen().stopSending(0, true))
            assertFalse(reopen().stopUnconfirmed)
        } finally { job.finish(false) }
    }

    private fun duringPush(whole: Boolean, controlled: Boolean, ack: Boolean, published: Boolean = ack) {
        val jobs = sources.indices.map { TransferTasks.add(TransferTasks.Job(id, it, 2, "test", "pc", 3, true)) }
        val controls = LinkedBlockingQueue<Request>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            if (request.header("X-AirClip-State") == "cancelled") controls.offer(request)
            throw IOException("synthetic offline peer")
        }.build()
        val probe = LanProbeResult(initial, 1, "to", "pc", 1, 1, if (controlled) 1 else 0)
        val pushed = mutableListOf<Int>()
        try {
            val failed = runCatching {
                LanBatchGate.send(ledger, initial, config.token, { error("no discovery") }, jobs = jobs,
                    originalProbe = probe, release = { _, _, _ -> }, await = { jobs[it].await() },
                    query = { _, _ -> if (published) proof("delivered").toString() else "" },
                    done = { i, _ -> jobs[i].finish(true) }) { _, req ->
                    pushed.add(req.batchIndex)
                    jobs[0].connectLan(client, "https://$initial/api/v1/lan/control", config.token, req)
                    assertTrue(TransferTasks.action(if (whole) jobs.map { it.id } else listOf(jobs[0].id), "cancelled", whole))
                    if (ack) PushItemResult(true, 200, "lan", 3) else LanReceiptQuery.unknown(-1, 2)
                }
            }.exceptionOrNull()
            assertNotNull(failed)
            assertEquals(listOf(0), pushed)
            assertEquals(whole, reopen().cancelled)
            assertEquals(if (published) LanSendLedger.State.DELIVERED else LanSendLedger.State.UNKNOWN, reopen().state(0))
            assertEquals(if (published) "done" else "cancelled", jobs[0].state)
            assertEquals(LanSendLedger.State.UNSENT, reopen().state(1))
            assertEquals(if (whole) emptyList<Int>() else listOf(1), reopen().plan(setOf(0)))
            val control = checkNotNull(controls.poll(3, TimeUnit.SECONDS))
            assertEquals(if (whole && controlled) listOf("1") else emptyList<String>(), control.headers("X-AirClip-Cancel-Batch"))
            assertEquals("from", control.header("X-AirClip-From-Id"))
            assertEquals("to", control.header("X-AirClip-To-Id"))
            assertEquals("1", control.header("X-AirClip-Control-Version"))
        } finally {
            jobs.forEach { it.finish(false); it.dismiss() }
        }
    }

    @Test fun cancelBeforeAckKeepsThePublishedItem() = duringPush(true, true, true)
    @Test fun lostAckAfterLocalStopQueriesOnly() = duringPush(true, true, false, published = true)
    @Test fun cancelDuringPutPersistsOffline() = duringPush(true, true, false)
    @Test fun singleCancelNeverBecomesABatchCommand() = duringPush(false, true, false)
    @Test fun legacyPeerNeverReceivesTheExtension() = duringPush(true, false, false)
}
