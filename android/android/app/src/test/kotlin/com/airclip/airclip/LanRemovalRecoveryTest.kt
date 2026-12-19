package com.airclip.airclip

import java.io.IOException
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import okhttp3.Request
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class LanRemovalRecoveryTest {
    @get:Rule val dir = TemporaryFolder()
    private val config = AirClipConfig("from", "name", "", "test", "", "", true, 500, false, "system", 0)
    private val addr = "127.0.0.1:1001"
    private val peer = DeviceInfo("to", "pc", "windows", false, emptyList(), "c".repeat(64), 0)
    private val id = "b_" + AirClipNet.randomHex(16)
    private val nonce = "e".repeat(32)
    private val sources = List(2) { i -> LanSource(PushItemRequest("from", "name", "to", id, i, 2, "file",
        "test", "application/octet-stream", 3L, receiptSha256 = "a".repeat(64)), "content://test/$i") }
    private val ledger by lazy { LanSendLedger.create(dir.root, config, peer, sources).also { it.requireGap() } }
    private fun reopen() = LanSendLedger.open(dir.root, id)
    private fun job(index: Int) = TransferTasks.Job(id, index, 2, "test", "pc", 3L, true).apply { route = "lan" }
    private fun proof() = JSONObject().put("ok", true).put("state", "delivered")
        .put("bytes", 3).put("from_id", "from").put("to_id", "to").put("batch_id", id)
        .put("batch_total", 2).put("batch_index", 0).put("sha256", "a".repeat(64))
    private fun headers(req: PushItemRequest) = Request.Builder().url("https://$addr/").also {
        LanGapSender.headers(it, req)
    }.build()

    @Test fun removalReleasesTheWorkerWithoutUnlockingOrCancellingTheOldSend() {
        val oldEpoch = TransferTasks.removalEpoch
        val original = job(0)
        val next = job(0)
        val executor = Executors.newSingleThreadExecutor()
        try {
            TransferTasks.admitSend(oldEpoch, listOf(original))
            original.bindLanSender(ledger) { true }
            ledger.dispatch(0)
            original.progress(2)
            original.action("paused")
            val worker = executor.submit<Boolean> {
                try { original.await(); false } catch (_: IOException) { true }
            }
            TransferTasks.pauseForRemoval()
            TransferTasks.remoteGroup(id, "999/running")
            TransferTasks.action(listOf(original.id), "running")
            assertTrue(worker.get(2, TimeUnit.SECONDS))
            assertEquals("paused", original.state)
            assertEquals(2L, original.bytes)
            assertFalse(reopen().cancelled)
            assertEquals(LanSendLedger.State.UNKNOWN, reopen().state(0))
            assertEquals(listOf(1), reopen().eligible())
            original.finish(false)
            assertTrue(LanOutbox.resumableJob(id, 0))
            assertThrows(IllegalStateException::class.java) { TransferTasks.admitLanResume(oldEpoch, listOf(next)) }
            TransferTasks.admitLanResume(TransferTasks.removalEpoch, listOf(next))
            assertSame(next, TransferTasks.get(id, 0))
            assertTrue(executor.submit<Boolean> { next.await(); true }.get(2, TimeUnit.SECONDS))
        } finally {
            original.finish(false); original.dismiss(); next.finish(true); executor.shutdownNow()
        }
    }

    @Test fun removalNonceIsRotatedAndCannotClearAnIndependentPause() {
        val row = TransferTasks.add(TransferTasks.Job(id, 0, 2, "test", "pc", 3L, false))
        try {
            row.bindLanReceiver("from", "to", true) { true }
            TransferTasks.pauseForRemoval()
            val stale = checkNotNull(row.removalPauseId())
            TransferTasks.pauseForRemoval()
            val fresh = checkNotNull(row.removalPauseId())
            assertNotEquals(stale, fresh)
            assertFalse(row.resumeRemoval(stale))
            assertTrue(row.resumeRemoval(fresh))
            assertFalse(row.resumeRemoval(fresh))
            row.action("paused")
            TransferTasks.pauseForRemoval()
            assertNull(row.removalPauseId())
            assertEquals("paused", row.state)
        } finally { row.finish(true) }
    }

    @Test fun removalInterruptsOnlyTheSocketOwnedByTheExpiredSend() {
        val row = job(0)
        TransferTasks.admitSend(TransferTasks.removalEpoch, listOf(row))
        val client = okhttp3.OkHttpClient()
        val req = Request.Builder().url("https://$addr/").build()
        val old = client.newCall(req)
        val other = client.newCall(req)
        try {
            row.trackSendCall(old)
            TransferTasks.pauseForRemoval()
            assertTrue(old.isCanceled())
            assertFalse(other.isCanceled())
            assertThrows(IOException::class.java) { row.trackSendCall(other) }
            assertFalse(other.isCanceled())
        } finally { row.untrackSendCall(old); row.finish(true) }
    }

    @Test fun removalBetweenDispatchAndAckRetainsPublicationButNeverStartsTail() {
        val jobs = sources.indices.map(::job)
        val epoch = TransferTasks.removalEpoch
        TransferTasks.admitSend(epoch, jobs)
        val sent = mutableListOf<Int>()
        val releases = mutableListOf<String>()
        try {
            assertThrows(IllegalStateException::class.java) {
                LanBatchGate.send(ledger, addr, config.token, { emptyList() }, jobs = jobs,
                    originalProbe = LanProbeResult(addr, 1, "to", "pc", 1, 1, 1),
                    done = { i, _ -> jobs[i].finish(true) }, release = { _, gap, _ -> releases.add(gap) }) { _, item ->
                    sent.add(item.batchIndex)
                    TransferTasks.pauseForRemoval()
                    PushItemResult(true, 200, "lan", 3)
                }
            }
            assertTrue(releases.isEmpty())
            assertEquals(listOf(0), sent)
            assertEquals(LanSendLedger.State.DELIVERED, reopen().state(0))
            assertEquals(listOf(1), reopen().eligible())
        } finally { jobs.forEach { it.finish(false); it.dismiss() } }
    }

    @Test fun exactRestartDoesNotPollTheExpiredGapOrLeakTheNonce() {
        ledger.dispatch(0); ledger.confirm(0)
        val reopened = reopen()
        val slot = checkNotNull(LanGapSender.handoff(reopened, 1) { proof().put("restart_id", nonce).toString() })
        assertNull(slot.gap)
        assertEquals(nonce, slot.restart)
        val calls = mutableListOf<Request>()
        val current = TransferTasks.add(job(1))
        try {
            LanBatchGate.send(reopened, addr, config.token, { error("no discovery") }, jobs = listOf(current),
                originalProbe = LanProbeResult(addr, 1, "to", "pc", 1, 1, 1), restartAfter = slot.restart,
                verifyProbe = { LanProbeResult(it, 1, "to", "pc", 1, 1, 1) }) { _, req ->
                calls.add(headers(req))
                PushItemResult(true, 200, "lan", 3)
            }
            assertEquals(nonce, calls.single().header("X-AirClip-Restart-After"))
            assertNull(calls.single().header("X-AirClip-Previous-Gap"))
            assertNull(calls.single().header("X-AirClip-Gap-Id"))
            assertNull(headers(reopen().sources[1].request).header("X-AirClip-Restart-After"))
            assertEquals(LanSendLedger.State.DELIVERED, reopen().state(1))
        } finally { current.finish(true) }
    }

    @Test fun malformedAndAmbiguousRestartNeverAuthorizeNewData() {
        ledger.dispatch(0); ledger.confirm(0)
        for (bad in listOf(proof().put("restart_id", nonce.uppercase()), proof().put("restart_id", ""),
            proof().put("restart_id", nonce).put("gap_id", "b".repeat(32)),
            proof().put("restart_id", nonce).put("from_id", "other"))) {
            assertThrows(IllegalStateException::class.java) { LanGapSender.handoff(ledger, 1) { bad.toString() } }
        }
        assertNull(LanGapSender.handoff(ledger, 1) { proof().toString() })
        assertFalse(reopen().cancelled)
        assertEquals(listOf(1), reopen().eligible())
    }

    @Test fun removalPauseIsOnlyEchoedOnExplicitResumeNotOnRejoin() {
        val req = sources[0].request
        val partial = proof().put("state", "partial").put("chunk_size", 262144).put("chunk_count", 1)
            .put("transfer_id", "old").put("received", "00").put("removal_pause_id", nonce)
        assertNull(LanReceiptQuery.partial(partial.toString(), req))
        val old = checkNotNull(LanReceiptQuery.partial(partial.toString(), req, manual = true))
        val rotation = LanReceiptQuery.rotate(addr, "test", req, old)
        assertEquals(nonce, rotation.header("X-AirClip-Removal-Pause"))
        assertNull(LanReceiptQuery.request(addr, "test", req).header("X-AirClip-Removal-Pause"))
        for (bad in listOf("", nonce.uppercase(), 123)) {
            assertNull(LanReceiptQuery.partial(partial.put("removal_pause_id", bad).toString(), req, manual = true))
        }
        partial.remove("removal_pause_id")
        val normal = checkNotNull(LanReceiptQuery.partial(partial.toString(), req))
        assertNull(LanReceiptQuery.rotate(addr, "test", req, normal).header("X-AirClip-Removal-Pause"))
    }
}
