package com.airclip.airclip

import java.io.IOException
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class LanBatchGateTest {
    @get:Rule val dir = TemporaryFolder()
    private val config = AirClipConfig("from", "name", "", "test", "", "", true, 500, false, "system", 0)
    private val initial = "127.0.0.1:1001"
    private val next = "127.0.0.1:1002"
    private val peer = DeviceInfo("to", "pc", "windows", false, listOf(next), "c".repeat(64), 0)
    private val id = "b_" + "9".repeat(32)
    private val sources = List(2) { i -> LanSource(PushItemRequest("from", "name", "to", id, i, 2, "file",
        "test", "application/octet-stream", 3L, receiptSha256 = "a".repeat(64)), "content://test/$i") }
    private var now = 0L
    private var valid = true
    private val probes = mutableListOf<String>()
    private val ledger by lazy { LanSendLedger.create(dir.root, config, peer, sources) }
    private fun started() {
        ledger.dispatch(0)
        ledger.confirm(0)
    }
    private fun gate(discover: () -> List<DeviceInfo> = { emptyList() },
                     probe: (String) -> LanProbeResult? = { null }) =
        LanBatchGate(ledger, initial, config.token, discover, { valid }, { now }, { now += it }) {
            probes.add(it)
            probe(it)
        }
    private fun proof(addr: String) = LanProbeResult(addr, 1, "to", "pc", 1, 1)
    private fun unsent() = assertEquals(LanSendLedger.State.UNSENT, LanSendLedger.open(dir.root, id).state(1))

    @Test fun longerThanInitialOfferWaitStillFindsTrustedAddress() {
        started()
        var verified = 0
        var notices = 0
        val gate = gate(discover = { if (now < 30000) listOf(peer.copy(deviceId = "to2"),
            peer.copy(lanCertFp = "b".repeat(64)), peer.copy(lanAddrs = listOf("public.invalid:443"))) else listOf(peer) },
            probe = { if (it == next) proof(it) else null })
        assertEquals(next, gate.before(1, {}, { notices++ }, { verified++ }))
        assertTrue(now in 30000L..35000L)
        assertTrue(notices > 0)
        assertEquals(1, verified)
        assertTrue(probes.all { it == initial || it == next })
        unsent()
    }

    @Test fun previousVerifiedEndpointIsFirstAndSourceChangeIsTerminal() {
        started()
        val gate = gate({ error("no discovery") }, ::proof)
        gate.confirmed(PushItemResult(true, 200, "lan", 3, verifiedLanAddr = next))
        assertThrows(IOException::class.java) { gate.before(1, {}, {}, { throw IOException("changed") }) }
        assertEquals(listOf(next), probes)
        unsent()
    }

    @Test fun authenticatedCapabilityLossCannotDowngrade() {
        started()
        val batch = gate { proof(it).copy(resumeVersion = 0) }
        batch.retainCapability(proof(initial))
        assertThrows(IllegalStateException::class.java) { batch.before(1, {}, {}, { error("unexpected read") }) }
        unsent()
    }

    @Test fun timeoutLeavesOriginalItemUnsent() {
        started()
        assertThrows(IOException::class.java) { gate().before(1, {}, {}, { error("no read") }) }
        assertTrue(now in 90000L..90100L)
        unsent()
    }

    @Test fun revokeDuringVerificationOrPauseAfterProbeNeverDispatches() {
        started()
        val gate = gate(probe = ::proof)
        assertThrows(IllegalStateException::class.java) { gate.before(1, {}, {}, { valid = false }) }
        unsent()
        valid = true
        var paused = false
        val pausedGate = this.gate { paused = true; proof(it) }
        assertThrows(IOException::class.java) {
            pausedGate.before(1, { if (paused) throw IOException("paused") }, {}, { error("no read") })
        }
        unsent()
    }

    @Test fun cancelDuringGapStopsDiscoveryAndAllLaterDispatches() {
        started()
        val gate = gate(discover = { ledger.cancel(); listOf(peer) })
        assertThrows(IllegalStateException::class.java) { gate.before(1, {}, {}, {}) }
        assertTrue(ledger.cancelled)
        assertEquals(listOf(initial), probes)
        unsent()
    }

    private fun delivered() = org.json.JSONObject().put("ok", true).put("mode", "lan")
        .put("state", "delivered").put("bytes", 3).put("from_id", "from").put("to_id", "to")
        .put("batch_id", id).put("batch_total", 2).put("batch_index", 0).put("sha256", "a".repeat(64))

    @Test fun restartRecoversOnlyExactPredecessorAndNeverDispatchesItAgain() {
        started()
        val reopened = LanSendLedger.open(dir.root, id)
        val gap = "d".repeat(32)
        assertEquals(gap, LanGapSender.recover(reopened, 1) { predecessor ->
            assertEquals(0, predecessor.batchIndex)
            delivered().put("gap_id", gap).toString()
        })
        assertNull(LanGapSender.recover(reopened, 1) { delivered().toString() })
        for (body in listOf("", "{}", delivered().put("batch_index", 1).toString(),
            delivered().put("to_id", "to2").put("gap_cancelled", true).toString(),
            delivered().put("gap_id", gap.uppercase()).toString(), delivered().put("gap_id", "").toString(),
            delivered().put("gap_cancelled", "true").toString())) {
            assertThrows(IllegalStateException::class.java) { LanGapSender.recover(reopened, 1) { body } }
        }
        assertFalse(ledger.cancelled)
        assertEquals(LanSendLedger.State.DELIVERED, ledger.state(0))
        unsent()
    }

    @Test fun predecessorCancellationSurvivesAnotherReopen() {
        started()
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(ledger, 1) { delivered().put("gap_cancelled", true).toString() }
        }
        val reopened = LanSendLedger.open(dir.root, id)
        assertTrue(reopened.cancelled)
        assertTrue(reopened.eligible().isEmpty())
        assertEquals(LanSendLedger.State.DELIVERED, reopened.state(0))
        unsent()
    }

    @Test fun aPreviouslyPendingFileCannotBypassPredecessorCancellation() {
        started()
        ledger.dispatch(1)
        // A live slot is not permission to rotate the existing partial transfer.
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(ledger, 1) { delivered().put("gap_id", "d".repeat(32)).toString() }
        }
        assertFalse(ledger.cancelled)
        assertEquals(listOf(1), ledger.plan(setOf(1)))
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(ledger, 1) { delivered().put("gap_cancelled", true).toString() }
        }
        val reopened = LanSendLedger.open(dir.root, id)
        assertTrue(reopened.cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, reopened.state(1))
        assertTrue(reopened.plan(setOf(1)).isEmpty())
    }

    @Test fun aPlanThatSkipsAnUnknownItemStillChecksTheLastDeliveredFile() {
        val rows = List(3) { index -> LanSource(sources[0].request.copy(batchIndex = index, batchTotal = 3), "content://test/$index") }
        val outbox = LanSendLedger.create(dir.root, config, peer, rows)
        outbox.dispatch(0)
        outbox.confirm(0)
        outbox.dispatch(1)
        assertEquals(listOf(2), outbox.eligible())
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(outbox, 2) { req ->
                assertEquals(0, req.batchIndex)
                delivered().put("batch_total", 3).put("gap_cancelled", true).toString()
            }
        }
        val reopened = LanSendLedger.open(dir.root, id)
        assertTrue(reopened.cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, reopened.state(1))
        assertEquals(LanSendLedger.State.UNSENT, reopened.state(2))
        assertTrue(reopened.plan(setOf(1)).isEmpty())
    }

    @Test fun withoutAnExactPublicationEarlierPendingItemsCannotBeSkipped() {
        ledger.dispatch(0)
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(ledger, 1) { throw AssertionError("unknown is not a publication") }
        }
        assertFalse(ledger.cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, ledger.state(0))
        unsent()
    }

    @Test fun unconfirmedCancellationStopsRecoveryWithoutPersistingCancellation() {
        started()
        val proof = delivered().put("gap_cancel_unconfirmed", true)
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(ledger, 1) { proof.toString() }
        }
        val reopened = LanSendLedger.open(dir.root, id)
        assertFalse(reopened.cancelled)
        assertEquals(listOf(1), reopened.eligible())
        unsent()
    }

    @Test fun recoveryChecksLatestDeliveredEvenWhenItFollowsThePendingItem() {
        val rows = List(3) { index -> LanSource(sources[0].request.copy(batchIndex = index, batchTotal = 3), "content://test/$index") }
        val outbox = LanSendLedger.create(dir.root, config, peer, rows)
        outbox.dispatch(0)
        outbox.confirm(0)
        outbox.dispatch(1)
        outbox.dispatch(2)
        outbox.confirm(2)
        assertThrows(IllegalStateException::class.java) {
            LanGapSender.recover(outbox, 1) { req ->
                assertEquals(2, req.batchIndex)
                delivered().put("batch_total", 3).put("batch_index", 2).put("gap_cancelled", true).toString()
            }
        }
        assertTrue(LanSendLedger.open(dir.root, id).cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, outbox.state(1))
    }

    @Test fun onlyExactSuccessfulReceiptCanStopABatchAfterAnUncertainPush() {
        ledger.dispatch(0)
        val proof = delivered().put("gap_cancelled", true)
        assertNull(LanGapSender.recordDelivered(ledger, 0, ""))
        assertNull(LanGapSender.recordDelivered(ledger, 0, proof.put("bytes", 4).toString()))
        val rejected = okhttp3.Response.Builder().request(okhttp3.Request.Builder().url("https://$initial/").build())
            .protocol(okhttp3.Protocol.HTTP_1_1).code(409).message("BATCH_CANCELLED").build()
        assertNull(LanGapSender.recordDelivered(ledger, 0, LanReceiptQuery.read(rejected)))
        assertFalse(ledger.cancelled)
        assertEquals(LanSendLedger.State.UNKNOWN, ledger.state(0))
        assertNotNull(LanGapSender.recordDelivered(ledger, 0, proof.put("bytes", 3).toString()))
        val reopened = LanSendLedger.open(dir.root, id)
        assertTrue(reopened.cancelled)
        assertEquals(LanSendLedger.State.DELIVERED, reopened.state(0))
        assertTrue(reopened.eligible().isEmpty())
    }

    @Test fun recoveryRefusesHolesBeforeAnyNetworkOrDispatch() {
        val rows = List(4) { index -> LanSource(sources[0].request.copy(batchIndex = index, batchTotal = 4), "content://test/$index") }
        val outbox = LanSendLedger.create(dir.root, config, peer, rows)
        outbox.dispatch(0)
        outbox.confirm(0)
        val jobs = listOf(1, 3).map { TransferTasks.Job(id, it, 4, "name", "to", 3L, true) }
        assertThrows(IllegalStateException::class.java) {
            LanBatchGate.send(outbox, initial, config.token, { error("no discovery") },
                originalProbe = proof(initial).copy(gapVersion = 1), jobs = jobs,
                recoveredGap = "a".repeat(32)) { _, _ -> throw AssertionError("no dispatch") }
        }
        assertEquals(listOf(1, 2, 3), outbox.eligible())
    }

    @Test fun unknownCannotBeReplayedViaFreshLoop() {
        ledger.dispatch(0)
        var calls = 0
        assertThrows(IllegalStateException::class.java) {
            LanBatchGate.send(ledger, initial, config.token, { emptyList() }) { _, _ -> calls++; error("replayed") }
        }
        assertEquals(0, calls)
        unsent()
    }
}
