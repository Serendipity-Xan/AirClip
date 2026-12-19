package com.airclip.airclip

import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.io.File
import java.io.IOException
import java.nio.file.Files
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger

class LanReceiveLedgerTest {
    private val config = AirClipConfig("android-receiver", "same", "", "Synthetic-Lan-Receipt", "", "", true, 300, false, "system", 0)
    private val bytes = ByteArray(287) { it.toByte() }
    private val batch = "b_" + AirClipNet.randomHex(16)
    private fun headers(index: Int = 6) = mapOf(
        "x-airclip-from-id" to "windows-full-id-01", "x-airclip-to-id" to config.deviceId,
        "x-airclip-batch-id" to batch, "x-airclip-batch-index" to "$index", "x-airclip-batch-total" to "10",
        "x-airclip-size" to "${bytes.size}", "x-airclip-sha256" to AirClipNet.sha256Hex(bytes), "x-airclip-receipt" to "1"
    )

    private fun temporary() = Files.createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "lanrx-").toFile()

    @Test fun concurrentLegacyPublicationLeavesExistingSameNameUntouched() {
        val root = temporary()
        val pool = Executors.newFixedThreadPool(3)
        try {
            val old = File(root, "same.bin").apply { writeText("keep") }
            val published = List(3) { n -> pool.submit<File> {
                val staging = File(root, "$n.part").apply { writeText("payload-$n") }
                AirClipReceiverSink.publishLegacyFile(staging, old.name)
            } }.map { it.get() }
            assertEquals(3, published.distinct().size)
            assertEquals("keep", old.readText())
            published.forEachIndexed { i, file -> assertEquals("payload-$i", file.readText()) }
        } finally {
            pool.shutdownNow()
            root.deleteRecursively()
        }
    }

    @Test fun exclusiveClaimSurvivesReopenAndTornConfirmation() {
        val root = temporary()
        val pool = Executors.newFixedThreadPool(4)
        try {
            val item = LanReceiveItem.parse(config, headers(), true)!!
            val results = List(12) { pool.submit<Boolean> { LanReceiveLedger(root).reserve(item) } }
            assertEquals(1, results.count { it.get() })
            val ledger = LanReceiveLedger(root)
            assertEquals(LanReceiveLedger.State.UNKNOWN, ledger.lookup(item))
            val file = root.listFiles()!!.single()
            file.appendText(item.confirmation.take(37))
            assertEquals(LanReceiveLedger.State.UNKNOWN, ledger.lookup(item))
            assertFalse(ledger.reserve(item))
            assertFalse(file.readText().contains(config.token))
        } finally {
            pool.shutdownNow()
            root.deleteRecursively()
        }
    }

    private inner class Receiver : java.io.Closeable {
        private val root = temporary()
        private val identity = SelfSignedTlsIdentity.generateNew("Synthetic LAN receipt")
        private val http = AirClipNet.getLanHttp1Client(identity.certFingerprintHex).newBuilder()
            .followRedirects(false).retryOnConnectionFailure(false)
            .addNetworkInterceptor { chain ->
                val reply = chain.proceed(chain.request())
                if (dropAck && reply.isSuccessful) {
                    dropAck = false
                    reply.close()
                    throw IOException("simulated lost final response")
                }
                reply
            }.build()
        fun lease() = server!!.nextGap()
        fun revoke() = server!!.revokeGaps(current)
        fun store() = LanReceiveLedger(File(root, "receipts"))
        fun history(history: LocalHistory, slots: MutableMap<String, Int>? = null) =
            LanReceiveSummary.listForTest(root, current, setOf("windows-full-id-01"), history = history, slots = slots)
        val publishedFile get() = File(root, "synthetic-published.bin")
        @Volatile var recordPublication = false
        @Volatile var dropAck = false
        @Volatile var current = config
        @Volatile var removed = false
        @Volatile var failAfterPublish = false
        val copies = AtomicInteger()
        val oldPush = AtomicInteger()
        private var server: LanHttpsReceiverServer? = null
        private var port = 0
        init { restart() }
        fun restart() {
            server?.stop()
            server = LanHttpsReceiverServer.createForTest(config, root, identity,
                streamReceiver = { meta, stream ->
                    oldPush.incrementAndGet()
                    AirClipReceiverSink.ReceiveOutcome(true, stream.readBytes().size.toLong(), meta.kind)
                },
                fileCommitter = { meta, file, _ ->
                    check(file.readBytes().contentEquals(bytes))
                    copies.incrementAndGet()
                    if (recordPublication) {
                        publishedFile.writeBytes(file.readBytes())
                        checkNotNull(meta.onHistoryPublished).invoke()
                    }
                    if (failAfterPublish) throw IOException("simulated crash after publish")
                    AirClipReceiverSink.ReceiveOutcome(true, file.length(), meta.kind)
                }, currentConfig = { current }, removedPeer = { removed })
            port = server!!.start(0)
        }
        override fun close() {
            server?.stop()
            root.deleteRecursively()
        }
        fun call(path: String, fields: Map<String, String> = emptyMap(), body: ByteArray? = null,
                 status: Int = 200, token: String = config.token): JSONObject {
            val req = Request.Builder().url("https://127.0.0.1:$port/api/v1/lan/$path")
                .header("Authorization", "Bearer $token").header("Connection", "close")
            fields.forEach { (k, v) -> req.header(k, v) }
            if (body != null) {
                if (path.endsWith("/0")) req.put(body.toRequestBody()) else req.post(body.toRequestBody())
            }
            return http.newCall(req.build()).execute().use {
                assertEquals(path, status, it.code)
                JSONObject(it.body!!.string())
            }
        }
    }

    private val gap = AirClipNet.randomHex(16)
    private val next = AirClipNet.randomHex(16)
    private val first = headers(0) + ("x-airclip-batch-total" to "3") + ("x-airclip-gap-id" to gap)
    private val second = headers(1) + ("x-airclip-batch-total" to "3") +
        ("x-airclip-previous-gap" to gap) + ("x-airclip-gap-id" to next)
    private val last = headers(2) + ("x-airclip-batch-total" to "3") + ("x-airclip-previous-gap" to next)
    private fun poll(id: String = gap, state: String = "running") = mapOf(
        "x-airclip-from-id" to "windows-full-id-01", "x-airclip-to-id" to config.deviceId,
        "x-airclip-control-version" to "1", "x-airclip-side" to "send", "x-airclip-task" to "gap:$id",
        "x-airclip-state" to state)
    private fun Receiver.control(fields: Map<String, String> = poll(), status: Int = 200) =
        call("control", fields, byteArrayOf(), status)
    private fun slot() = TransferTasks.snapshot().singleOrNull { it["batch"] == batch && it["gap"] == true }

    @Test(timeout = 30000) fun consecutiveGapsRequireExactIdentityExplicitResumeAndSingleUse() {
        Receiver().use { r ->
            assertEquals(1, r.call("ping").get("gap_version"))
            r.call("push", first + ("x-airclip-gap-id" to "A".repeat(32)), bytes, 400)
            r.call("push", first - "x-airclip-receipt" - "x-airclip-sha256", bytes, 400)
            r.call("push", second, bytes, 409)
            r.call("push", first, bytes)
            assertTrue(r.lease()!! in 1..120000L)
            val row = slot()!!
            assertEquals(1, row["index"])
            assertEquals(0L, row["size"])
            assertEquals("gap:$gap", row["id"])
            assertEquals("done", TransferTasks.get(batch, 0)!!.state)
            assertNull(TransferTasks.get(batch, 1))
            r.call("push", second, bytes, 409) // no valid control exchange yet
            val ids = listOf("gap:$gap")
            TransferTasks.action(ids, "paused", true)
            TransferTasks.action(ids, "running", true) // no valid contact yet
            r.control(poll() + ("x-airclip-from-id" to "windows-full-id-02"), 409)
            r.control(poll() - "x-airclip-control-version", 409)
            r.control(poll(next), 409)
            val pause = r.control().getString("pause_id")
            assertEquals("paused", r.control().getString("state"))
            r.call("push", second, bytes, 409)
            r.call("push", headers(1), bytes, 409)
            r.call("push", headers(1) - "x-airclip-receipt" - "x-airclip-sha256", bytes, 409)
            r.call("multipart/init", second, byteArrayOf(), 409)
            TransferTasks.action(ids, "paused", true)
            val again = r.control(poll() + ("x-airclip-resume-id" to pause)).getString("pause_id")
            assertNotEquals(pause, again)
            assertEquals("running", r.control(poll() + ("x-airclip-resume-id" to again)).getString("state"))
            r.call("push", second + ("x-airclip-batch-total" to "4"), bytes, 409)
            r.call("push", last + ("x-airclip-previous-gap" to gap), bytes, 409)
            r.call("push", second + ("x-airclip-previous-gap" to next), bytes, 400)
            r.call("push", second + ("x-airclip-previous-gap" to AirClipNet.randomHex(16)), bytes, 409)
            r.control()
            val transfer = r.call("multipart/init", second, byteArrayOf()).getString("transfer_id")
            r.control(status = 409)
            r.control(poll(next), 409)
            assertNull(slot())
            assertNull(r.lease())
            r.call("multipart/$transfer/0", body = bytes)
            r.call("multipart/$transfer/complete", body = byteArrayOf())
            val peer = poll(next, "paused") + ("x-airclip-pause-id" to pause)
            r.control(peer)
            r.call("push", last, bytes, 409)
            TransferTasks.action(listOf("gap:$next"), "running", true)
            assertEquals(pause, r.control(peer).getString("resume_id"))
            r.control(poll(next))
            r.call("push", last, bytes)
            assertEquals(3, r.copies.get())
            assertNull(r.lease())
            assertNull(slot())
            r.control(poll(next), 409)
        }
    }

    @Test(timeout = 20000) fun receiptOnlyDescribesTheExactUnconsumedGapAndNeverHandshakes() {
        Receiver().use { r ->
            val query = first - "x-airclip-gap-id"
            r.call("push", first, bytes)
            val delivered = r.call("receipt", query)
            assertEquals("delivered", delivered.getString("state"))
            assertEquals(gap, delivered.getString("gap_id"))
            assertFalse(delivered.optBoolean("gap_cancelled"))
            assertEquals(false, slot()!!["gapOnline"])
            r.call("push", second, bytes, 409)
            r.removed = true
            r.call("receipt", query, status = 409)
            r.removed = false
            r.control()
            r.call("push", second, bytes)
            assertFalse(r.call("receipt", query).has("gap_id"))
            TransferTasks.action(listOf("gap:$next"), "cancelled", true)
            val cancelled = r.call("receipt", second - "x-airclip-gap-id" - "x-airclip-previous-gap")
            assertEquals(next, cancelled.getString("gap_id"))
            assertEquals(true, cancelled.get("gap_cancelled"))
            assertNull(r.lease())
        }
    }

    @Test(timeout = 20000) fun localCancellationSurvivesEndAndBlocksHeaderDowngrade() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            TransferTasks.action(listOf("gap:$gap"), "cancelled", true)
            assertNull(r.lease())
            assertNull(slot())
            assertEquals("cancelled", r.control(poll() + ("x-airclip-gap-end" to "1")).getString("state"))
            assertEquals("cancelled", r.control().getString("state"))
            r.call("push", second, bytes, 409)
            r.call("push", headers(1), bytes, 409)
            assertEquals(1, r.copies.get())
        }
    }

    @Test fun leasesExpireWithoutTrafficAndIgnoreUnauthenticatedOrLateControl() {
        val ledger = LanReceiveLedger(temporary())
        val directory = ledger.directory
        val item = LanReceiveItem.parse(config, first, false)!!
        val frame = LanExplicitControl.request(poll())!!
        val owner = TransferTasks.add(TransferTasks.Job(batch, 0, 3, "item", "peer", 287, false))
        try {
            assertTrue(LanReceiveGaps.admit(ledger, item, config, 0))
            assertTrue(LanReceiveGaps.confirmed(directory, item, owner, 1, { 1L }, { true }) {})
            owner.finish(true)
            assertEquals(gap, LanReceiveGaps.delivered(ledger, item, config, 120000).getString("gap_id"))
            assertFalse(LanReceiveGaps.delivered(ledger, item, config, 120001).has("gap_id"))
            assertEquals(1L, LanReceiveGaps.next(directory, 120000))
            assertNotNull(LanReceiveGaps.control(ledger, config, poll(), frame, true, 120000))
            assertNull(LanReceiveGaps.control(ledger, config, poll(next), frame, true, 239999))
            assertEquals(1L, LanReceiveGaps.next(directory, 239999))
            assertNull(LanReceiveGaps.control(ledger, config, poll(), frame, true, 240000))
            assertNull(LanReceiveGaps.next(directory, 240000))
            assertNull(slot())
        } finally {
            owner.finish(false)
            LanReceiveGaps.next(directory, Long.MAX_VALUE)
            directory.deleteRecursively()
        }
    }

    @Test(timeout = 20000) fun cancelledGapSurvivesRegistryLossAndListenerReopen() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            r.control()
            r.call("push", second, bytes)
            assertTrue(TransferTasks.action(listOf("gap:$next"), "cancelled", true))
            r.restart()
            LanReceiveGaps.next(r.store().directory, Long.MAX_VALUE) // discard the in-memory tombstone
            r.control(poll(next), 409)
            for (index in 0..1) {
                val answer = r.call("receipt", headers(index) + ("x-airclip-batch-total" to "3"))
                assertEquals("delivered", answer.getString("state"))
                assertEquals(true, answer.get("gap_cancelled"))
                assertFalse(answer.has("gap_id"))
            }
            assertEquals("BATCH_CANCELLED", r.call("push", last, bytes, 409).getString("code"))
            assertEquals("BATCH_CANCELLED", r.call("push", headers(2), bytes, 409).getString("code"))
            val legacy = headers(2) - "x-airclip-receipt" - "x-airclip-sha256" - "x-airclip-batch-total"
            assertEquals("BATCH_CANCELLED", r.call("multipart/init", legacy, byteArrayOf(), 409).getString("code"))
            assertEquals("unknown", r.call("receipt", headers(2)).getString("state"))
            assertFalse(r.call("receipt", headers(0) + ("x-airclip-from-id" to "other-peer")).has("gap_cancelled"))
            r.current = config.copy(connectionEpoch = 1)
            r.call("push", headers(2), bytes)
            assertFalse(r.call("receipt", headers(2)).has("gap_cancelled"))
            assertEquals(3, r.copies.get())
        }
    }

    @Test(timeout = 20000) fun brokenMarkerBlocksAndNeverClaimsCancellation() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            val item = LanReceiveItem.parse(config, first, false)!!
            val marker = File(r.store().directory, "cancel-${item.batchCancellation.key}")
            check(marker.createNewFile()) // incomplete write, including across reopen
            r.control(poll(state = "cancelled"), 500)
            r.restart()
            LanReceiveGaps.next(r.store().directory, Long.MAX_VALUE)
            val answer = r.call("receipt", first - "x-airclip-gap-id")
            assertEquals("delivered", answer.getString("state"))
            assertFalse(answer.has("gap_cancelled"))
            assertEquals(true, answer.get("gap_cancel_unconfirmed"))
            assertEquals("CANCEL_UNCONFIRMED", r.call("push", headers(1), bytes, 500).getString("code"))
            assertEquals(1, r.copies.get())
        }
    }

    @Test(timeout = 20000) fun cancellationAndNextAdmissionHaveOneWinner() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            r.control()
            val pool = Executors.newFixedThreadPool(2)
            val start = java.util.concurrent.CountDownLatch(1)
            try {
                val cancellation = pool.submit<Boolean> {
                    start.await()
                    TransferTasks.action(listOf("gap:$gap"), "cancelled", true)
                }
                val candidate = LanReceiveItem.parse(config, second, false)!!
                val admission = pool.submit<Boolean> {
                    start.await()
                    // Use the same serialization and durable gate as the network path.
                    try { LanReceiveGaps.admit(r.store(), candidate, config, LanExplicitControl.now()) }
                    catch (e: LanReceiveGaps.Rejected) { assertEquals("BATCH_CANCELLED", e.code); false }
                }
                start.countDown()
                val saved = cancellation.get()
                assertNotEquals(saved, admission.get())
                assertEquals(saved, r.call("receipt", first - "x-airclip-gap-id").optBoolean("gap_cancelled"))
                LanReceiveGaps.abort(r.store().directory, candidate)
            } finally { pool.shutdownNow() }
        }
    }

    @Test(timeout = 20000) fun remoteCancellationAndRevocationAreTerminal() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            assertEquals("cancelled", r.control(poll(state = "cancelled")).getString("state"))
            assertNull(r.lease())
            assertEquals(true, r.call("receipt", first - "x-airclip-gap-id").get("gap_cancelled"))
            r.call("push", second, bytes, 409)
            r.removed = true
            r.control(status = 409)
            r.removed = false
            r.control(status = 409)
            assertEquals(1, r.copies.get())
        }
    }

    @Test(timeout = 20000) fun changingEpochRevokesLiveGapWithoutRevivingOnReturn() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            r.control()
            r.current = config.copy(connectionEpoch = 1)
            r.control(status = 409)
            assertNull(r.lease())
            r.current = config
            r.control(status = 409)
            r.call("push", second, bytes, 409)
            assertNull(slot())
        }
    }

    @Test(timeout = 25000) fun restartRequiresCurrentProofOfExactPredecessorAndNeverDowngrades() {
        Receiver().use { r ->
            val query = first - "x-airclip-gap-id"
            val follow = second - "x-airclip-previous-gap"
            val restart = "x-airclip-restart-after"
            r.call("push", first, bytes)
            assertFalse(r.call("receipt", query).has("restart_id"))
            TransferTasks.pauseForRemoval()
            fun token() = r.call("receipt", query).getString("restart_id")
            val before = token()
            TransferTasks.pauseForRemoval()
            assertNotEquals(before, token())
            val stale = token()
            r.restart()
            r.call("push", follow + (restart to stale), bytes, 409)
            r.call("push", headers(1), bytes, 409)
            r.call("push", headers(1) - "x-airclip-sha256" - "x-airclip-receipt", bytes, 409)
            r.call("push", second, bytes, 409)
            val revoked = token()
            r.removed = true
            r.revoke()
            r.removed = false
            r.call("push", follow + (restart to revoked), bytes, 409)
            val id = token()
            assertTrue(Regex("[a-f0-9]{32}").matches(id))
            r.call("push", follow + (restart to "bad"), bytes, 400)
            r.call("push", second + (restart to id), bytes, 400)
            r.call("push", follow + (restart to id) + ("x-airclip-batch-total" to "4"), bytes, 409)
            r.call("push", last - "x-airclip-previous-gap" + (restart to id), bytes, 409)
            r.call("push", follow + (restart to id), bytes)
            r.call("push", follow + (restart to id), bytes, 409)
            r.control(poll(next) + ("x-airclip-gap-end" to "1"))
            assertFalse(r.call("receipt", query).has("restart_id"))
            val finalId = r.call("receipt", follow - "x-airclip-gap-id").getString("restart_id")
            val init = r.call("multipart/init", last - "x-airclip-previous-gap" + (restart to finalId), byteArrayOf())
            val transfer = init.getString("transfer_id")
            r.call("multipart/$transfer/0", body = bytes)
            r.call("multipart/$transfer/complete", body = byteArrayOf())
            assertFalse(r.call("receipt", last - "x-airclip-previous-gap").has("restart_id"))
            assertEquals(3, r.copies.get())
            assertEquals(0, r.oldPush.get())
        }
    }

    @Test(timeout = 20000) fun interruptedPublicationNeverGrantsRestartAndOldReceiptBatchIsUnchanged() {
        Receiver().use { r ->
            r.failAfterPublish = true
            r.call("push", first, bytes, 409)
            r.restart()
            assertFalse(r.call("receipt", first - "x-airclip-gap-id").has("restart_id"))
            r.call("push", headers(1), bytes, 409)
        }
        Receiver().use { r ->
            r.call("push", headers(0), bytes)
            r.restart()
            assertFalse(r.call("receipt", headers(0)).has("restart_id"))
            r.call("push", headers(1), bytes)
        }
    }

    @Test(timeout = 20000) fun swipeInvalidatesOldControlAndAuthorization() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            r.control()
            TransferTasks.pauseForRemoval()
            assertNull(r.lease())
            assertNull(slot())
            r.control(status = 409)
            r.call("push", second, bytes, 409)
        }
    }

    @Test(timeout = 20000) fun endReleasesWithoutConfirmingOrReplaying() {
        Receiver().use { r ->
            r.call("push", first, bytes)
            val end = "x-airclip-gap-end" to "1"
            r.control(poll(state = "paused") + ("x-airclip-pause-id" to next) + end, 409)
            assertNotNull(r.lease())
            r.control(poll() + end)
            assertNull(r.lease())
            r.control(status = 409)
            r.call("push", second, bytes, 409)
            assertEquals("unknown", r.call("receipt", headers(1)).getString("state"))
            assertFalse(r.call("receipt", first - "x-airclip-gap-id").has("gap_cancelled"))
            assertEquals(1, r.copies.get())
        }
    }

    @Test(timeout = 30000) fun pinnedLoopbackReopenFindsSevenAndNeverReplaysOrLeaksAcrossGroups() {
        Receiver().use { r ->
            assertEquals(1, r.call("ping").getInt("receipt_version"))
            repeat(6) { r.call("push", headers(it), bytes) }
            r.dropAck = true
            try {
                r.call("push", headers(), bytes)
                fail("seventh ack must not reach caller")
            } catch (_: IOException) { assertFalse(r.dropAck) }
            r.restart()
            repeat(10) {
                val reply = r.call("receipt", headers(it))
                assertEquals(if (it < 7) "delivered" else "unknown", reply.getString("state"))
                if (it < 7) {
                    assertEquals(it, reply.getInt("batch_index"))
                    assertEquals(batch, reply.getString("batch_id"))
                    assertEquals(10, reply.getInt("batch_total"))
                    assertEquals(config.deviceId, reply.getString("to_id"))
                    assertEquals("windows-full-id-01", reply.getString("from_id"))
                    assertEquals(bytes.size, reply.getInt("bytes"))
                    assertEquals(AirClipNet.sha256Hex(bytes), reply.getString("sha256"))
                }
            }
            r.call("push", headers(), bytes, 409)
            r.call("multipart/init", headers(), byteArrayOf(), 409)
            for (change in listOf("size" to "286", "sha256" to "f".repeat(64), "batch-total" to "11")) {
                val conflict = headers() + ("x-airclip-${change.first}" to change.second)
                assertEquals("RECEIPT_CONFLICT", r.call("receipt", conflict, status = 409).getString("code"))
            }
            r.call("receipt", headers(), status = 401, token = config.token.lowercase())
            r.call("receipt", headers() + ("x-airclip-to-id" to "android"), status = 400)
            assertEquals("unknown", r.call("receipt", headers() + ("x-airclip-from-id" to "windows-full-id-02")).getString("state"))
            r.removed = true
            r.call("receipt", headers(), status = 409)
            r.removed = false
            for (cfg in listOf(config.copy(connectionEpoch = 1), config.copy(token = "Another"), config.copy(serverUrl = "https://example.invalid"))) {
                r.current = cfg
                assertEquals("unknown", r.call("receipt", headers(), token = cfg.token).getString("state"))
            }
            assertEquals(7, r.copies.get())
        }
    }

    @Test(timeout = 20000) fun dev18PublishedSingleAndFailedSiblingKeepIndependentReceipts() {
        Receiver().use { r ->
            val data = mutableMapOf<String, String>()
            val history = LocalHistory(historyStore(data))
            r.recordPublication = true
            val single = headers(0) + ("x-airclip-batch-total" to "1")
            r.call("push", single, bytes)
            assertEquals("delivered", r.call("receipt", single).getString("state"))
            assertTrue(r.history(history).isEmpty())
            val interrupted = single + ("x-airclip-batch-id" to "b_${AirClipNet.randomHex(16)}")
            r.failAfterPublish = true
            r.call("push", interrupted, bytes, 409)
            r.restart()
            assertEquals("unknown", r.call("receipt", interrupted).getString("state"))
            assertTrue(r.history(history).isEmpty())
            val failed = single + ("x-airclip-batch-id" to "b_${AirClipNet.randomHex(16)}")
            r.call("push", failed, ByteArray(bytes.size), 409)
            val slots = mutableMapOf<String, Int>()
            val row = r.history(history, slots).single()
            assertEquals(1, row["failed"])
            assertEquals(0, row["pending"])
            assertTrue(history.remove(true, emptySet(), setOf(row["history_id"] as String)) { slots })
            r.restart()
            assertTrue(r.history(LocalHistory(historyStore(data.toMutableMap()))).isEmpty())
            assertArrayEquals(bytes, r.publishedFile.readBytes())
            assertEquals("delivered", r.call("receipt", single).getString("state"))
            for (h in listOf(interrupted, failed)) {
                assertEquals("unknown", r.call("receipt", h).getString("state"))
                r.call("push", h, bytes, 409)
            }
            assertEquals(2, r.copies.get())
        }
    }

    @Test(timeout = 20000) fun pushRejectsBadClaimsAndDoesNotTreatPublicationGapAsProof() {
        Receiver().use { r ->
            r.call("push", headers() - "x-airclip-sha256", bytes, 400)
            r.call("push", headers() + ("x-airclip-kind" to "text"), bytes, 400)
            r.call("push", headers(), bytes.copyOf(55), 400)
            r.call("push", headers(), ByteArray(bytes.size), 409)
            assertEquals("unknown", r.call("receipt", headers()).getString("state"))
            assertEquals(0, r.copies.get())
            r.failAfterPublish = true
            r.call("push", headers(7), bytes, 409)
            r.restart()
            assertEquals("unknown", r.call("receipt", headers(7)).getString("state"))
            r.call("push", headers(7), bytes, 409)
            assertEquals(1, r.copies.get())
            assertEquals(0, r.oldPush.get())
            r.call("push", headers(8) - "x-airclip-receipt" - "x-airclip-sha256", bytes)
            assertEquals(1, r.oldPush.get())
            assertEquals("unknown", r.call("receipt", headers(8)).getString("state"))
        }
    }

    @Test(timeout = 20000) fun multipartVerifiesWholeFileBeforeCommitAndRechecksRevocation() {
        Receiver().use { r ->
            fun upload(i: Int, payload: ByteArray): String {
                val id = r.call("multipart/init", headers(i), byteArrayOf()).getString("transfer_id")
                r.call("multipart/$id/0", body = payload)
                return "multipart/$id/complete"
            }
            val wrong = upload(4, ByteArray(bytes.size))
            r.call(wrong, body = byteArrayOf(), status = 409)
            val ok = upload(5, bytes)
            r.call(ok, body = byteArrayOf())
            val revoked = upload(6, bytes)
            r.current = config.copy(routes = mapOf("windows-full-id-01" to PairRoute(mask = DIRECT)))
            r.call(revoked, body = byteArrayOf(), status = 409)
            r.call("receipt", headers(5), status = 409)
            r.current = config
            r.restart()
            for (i in 4..6) {
                assertEquals(if (i == 5) "delivered" else "unknown", r.call("receipt", headers(i)).getString("state"))
                r.call("push", headers(i), bytes, 409)
            }
            assertEquals(1, r.copies.get())
        }
    }
}
