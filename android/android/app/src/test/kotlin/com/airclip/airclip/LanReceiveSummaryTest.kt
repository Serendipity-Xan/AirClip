package com.airclip.airclip

import org.junit.After
import org.junit.Assert.*
import org.junit.Test
import java.io.File
import java.nio.file.Files

class LanReceiveSummaryTest {
    private val now = 1_800_000_000_000L
    private val cfg = AirClipConfig("phone-receiver", "same", "", "Synthetic-Summary-Token", "", "", true, 300, false, "system", 0)
    private val sender = "desk-source-123"
    private val batch = "b_${AirClipNet.randomHex(16)}"
    private val temp = Files.createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "rx-summary").toFile()
    private val ledger = LanReceiveLedger(File(temp, "receipts"))
    private val index = File(temp, "lan-rx-summary-v1")

    @After fun cleanup() { temp.deleteRecursively() }

    private fun item(n: Int, total: Int = 3, id: String = batch, from: String = sender): LanReceiveItem {
        val headers = mutableMapOf("x-airclip-from-id" to from, "x-airclip-to-id" to cfg.deviceId,
            "x-airclip-batch-id" to id, "x-airclip-batch-index" to "$n", "x-airclip-batch-total" to "$total",
            "x-airclip-size" to "18", "x-airclip-sha256" to "9".repeat(64), "x-airclip-receipt" to "1")
        if (n + 1 < total) headers["x-airclip-gap-id"] = "2".repeat(32)
        if (n > 0) headers["x-airclip-previous-gap"] = "3".repeat(32)
        return checkNotNull(LanReceiveItem.parse(cfg, headers, false))
    }

    private fun record(item: LanReceiveItem, saved: Boolean = true, time: Long = now) {
        assertTrue(ledger.reserve(item))
        LanReceiveSummary.reserved(ledger.directory, item, time)
        if (saved) ledger.confirm(item)
        LanReceiveSummary.finished(item)
    }

    private fun list(config: AirClipConfig = cfg, peers: Set<String> = setOf(sender), time: Long = now) =
        LanReceiveSummary.listForTest(temp, config, peers, time)

    @Test fun exactResultsAreReadOnlyAndUnseenTailIsNotPending() {
        record(item(0))
        val partial = item(1)
        record(partial, false)
        File(ledger.directory, partial.key).appendText("torn")
        val before = ledger.directory.listFiles()!!.associate { it.name to it.readText() }
        val row = list().single()
        assertEquals(9, row.size)
        assertNotEquals(partial.batchCancellation.key, row["history_id"])
        assertEquals(0, row["failed"])
        assertEquals(3, row["total"])
        assertEquals(1, row["saved"])
        assertEquals(1, row["pending"])
        assertEquals(false, row["cancelled"])
        assertEquals(false, row["unconfirmed"])
        assertTrue(Regex("[a-f0-9]{12}").matches(row["key"] as String))
        assertEquals(row, list().single())
        assertEquals(before, ledger.directory.listFiles()!!.associate { it.name to it.readText() })
        val raw = index.listFiles()!!.single().readText()
        for (secret in listOf(batch, sender, cfg.deviceId, cfg.token, partial.sha256, temp.absolutePath)) {
            assertFalse(raw.contains(secret))
        }
        assertTrue(ledger.cancelBatch(partial))
        assertEquals(true, list().single()["cancelled"])
        File(ledger.directory, "cancel-${partial.batchCancellation.key}").writeText("broken")
        assertEquals(false, list().single()["cancelled"])
        assertEquals(true, list().single()["unconfirmed"])
    }

    @Test fun scopePermissionAndDeadlineAlwaysFilter() {
        record(item(0))
        assertTrue(list(cfg.copy(token = "other")).isEmpty())
        assertTrue(list(cfg.copy(serverUrl = "https://synthetic.invalid")).isEmpty())
        assertTrue(list(cfg.copy(connectionEpoch = 2)).isEmpty())
        assertTrue(list(cfg.copy(deviceId = "different")).isEmpty())
        assertTrue(list(cfg.copy(routes = mapOf(sender to PairRoute(mask = DIRECT)))).isEmpty())
        assertTrue(list(peers = emptySet()).isEmpty())
        assertTrue(list(time = now + 7L * 86400000).isEmpty())
        assertTrue(list(time = now - 1).isEmpty())
        record(item(0, from = "other-desk"))
        assertEquals(1, list().size)
        assertEquals(2, list(peers = setOf(sender, "other-desk")).size)
    }

    @Test fun activeAndCompleteAreHiddenAndPreIndexClaimsAreNotInvented() {
        val first = item(0, 2)
        assertTrue(ledger.reserve(first))
        assertTrue(list().isEmpty())
        LanReceiveSummary.reserved(ledger.directory, first, now)
        assertTrue(list().isEmpty())
        ledger.confirm(first)
        LanReceiveSummary.finished(first)
        assertEquals(1, list().single()["saved"])
        record(item(1, 2))
        assertTrue(list().isEmpty())
    }

    @Test fun badIndexDoesNotAffectDeliveryOrClaimExclusion() {
        index.writeText("not a directory")
        val first = item(0)
        record(first)
        assertTrue(list().isEmpty())
        assertFalse(ledger.reserve(first))
        assertEquals(LanReceiveLedger.State.DELIVERED, ledger.lookup(first))
        index.delete()
        record(item(0, id = "b_${AirClipNet.randomHex(16)}"))
        index.listFiles()!!.single().appendText("torn")
        assertTrue(list().isEmpty())
    }

    @Test fun cachedRowsStillRespectRevocationCancellationAndGapsWithoutRenewal() {
        val first = item(0)
        val job = TransferTasks.add(TransferTasks.Job(batch, 0, 3, "synthetic", "peer", 18, false))
        val dir = ledger.directory
        var elapsed = 0L
        fun cached(config: AirClipConfig = cfg) = LanReceiveSummary.listForTest(temp, config, setOf(sender), now, true)
        try {
            assertTrue(LanReceiveGaps.admit(ledger, first, cfg, elapsed))
            record(first)
            assertTrue(LanReceiveGaps.confirmed(dir, first, job, elapsed, { elapsed }, { true }) {})
            job.finish(true)
            assertTrue(cached().isEmpty())
            elapsed = 120_001L
            assertEquals(1, cached().single()["saved"])
            assertTrue(cached(cfg.copy(connectionEpoch = 42)).isEmpty())
            assertTrue(ledger.cancelBatch(first))
            assertEquals(true, cached().single()["cancelled"])
            assertNotNull(LanReceiveGaps.next(dir, 119_999L)) // summary reads did not sweep the slot
        } finally {
            job.finish(false)
            LanReceiveGaps.next(dir, Long.MAX_VALUE)
        }
    }

    @Test fun dev18SingleSuccessAndPublicationGapAreNotPending() {
        val good = item(0, 1)
        record(good)
        assertTrue(list().isEmpty())
        val published = item(0, 1, "b_${AirClipNet.randomHex(16)}")
        assertTrue(ledger.reserve(published))
        LanReceiveSummary.reserved(ledger.directory, published, now)
        LanReceiveSummary.note(published, LanReceiveSummary.Outcome.SAVED)
        LanReceiveSummary.finished(published) // death before protocol confirmation
        assertTrue(list().isEmpty())
        assertEquals(LanReceiveLedger.State.UNKNOWN, ledger.lookup(published))
        assertFalse(ledger.reserve(published))
        val failed = item(0, 1, "b_${AirClipNet.randomHex(16)}")
        assertTrue(ledger.reserve(failed))
        LanReceiveSummary.reserved(ledger.directory, failed, now)
        LanReceiveSummary.note(failed, LanReceiveSummary.Outcome.DIGEST)
        LanReceiveSummary.finished(failed)
        assertEquals(1, list().single()["failed"])
        assertEquals("文件校验不符", list().single()["reason"])
        assertEquals(0, list().single()["pending"])
        record(item(0, 1, "b_${AirClipNet.randomHex(16)}"), saved = false)
        assertEquals(1, list().single { it["failed"] == 0 }["pending"])
    }

    @Test fun dev18RemoveStackKeepsProofsAndLaterItemsVisible() {
        val first = item(0)
        record(first)
        val stopped = item(0, id = "b_${AirClipNet.randomHex(16)}")
        record(stopped, saved = false)
        assertTrue(ledger.cancelBatch(stopped))
        val before = ledger.directory.listFiles()!!.associate { it.name to it.readText() }
        val data = mutableMapOf<String, String>()
        val history = LocalHistory(historyStore(data))
        fun display(h: LocalHistory, reuse: Boolean = false, slots: MutableMap<String, Int>? = null) =
            LanReceiveSummary.listForTest(temp, cfg, setOf(sender), now, reuse, h, slots)
        val rows = display(history, true)
        val ids = rows.map { it["history_id"] as String }.toSet()
        assertEquals(2, ids.size)
        assertTrue(history.remove(true, emptySet(), ids) {
            val slots = mutableMapOf<String, Int>()
            display(history, true, slots)
            slots
        })
        assertTrue(display(history, true).isEmpty())
        val reopened = LocalHistory(historyStore(data.toMutableMap()))
        assertTrue(display(reopened).isEmpty())
        assertEquals(before, ledger.directory.listFiles()!!.associate { it.name to it.readText() })
        assertEquals(LanReceiveLedger.State.DELIVERED, ledger.lookup(first))
        assertEquals(LanReceiveLedger.CancelState.CONFIRMED, ledger.cancelled(stopped.batchCancellation))
        assertFalse(ledger.reserve(stopped))
        record(item(1))
        assertEquals(2, display(reopened).single()["saved"])
        assertFalse((display(reopened).single()["history_id"] as String) in ids)
        record(item(0, 1, "b_${AirClipNet.randomHex(16)}"), saved = false)
        assertEquals(2, display(reopened).size)
    }

    @Test fun boundedRecentBatchesAndStableKeys() {
        repeat(67) { i -> record(item(0, id = "b_${AirClipNet.randomHex(16)}"), time = now - 67 + i) }
        assertEquals(64, index.listFiles()!!.size)
        assertEquals(20, list().map { it["key"] }.distinct().size)
        assertEquals(list(), list())
    }
}
