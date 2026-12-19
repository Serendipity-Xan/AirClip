package com.airclip.airclip

import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.io.Closeable
import java.io.File
import java.nio.file.Files
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

class LanReceiveResumeTest {
    private val chunk = 256 * 1024
    private val payload = ByteArray(chunk * 4 + 11) { (it * 31).toByte() }
    private val batch = "b_${AirClipNet.randomHex(16)}"
    private val cfg = AirClipConfig("phone", "same", "", "Synthetic-Lan-Resume", "", "", true, 300, false, "system", 0)
    private val fields = mapOf(
        "X-AirClip-From-Id" to "desk", "X-AirClip-To-Id" to cfg.deviceId,
        "X-AirClip-Batch-Id" to batch, "X-AirClip-Batch-Index" to "0", "X-AirClip-Batch-Total" to "1",
        "X-AirClip-Size" to "${payload.size}", "X-AirClip-SHA256" to AirClipNet.sha256Hex(payload), "X-AirClip-Receipt" to "1"
    )
    private val multi = fields + ("X-AirClip-Batch-Total" to "2")
    private val gap = AirClipNet.randomHex(16)
    private val first = multi + ("X-AirClip-Gap-Id" to gap)
    private val tail = multi + ("X-AirClip-Batch-Index" to "1")
    private val cancel = mapOf("X-AirClip-Control-Version" to "1", "X-AirClip-From-Id" to "desk",
        "X-AirClip-To-Id" to cfg.deviceId, "X-AirClip-Task" to "$batch:0", "X-AirClip-Side" to "send",
        "X-AirClip-State" to "cancelled", "X-AirClip-Cancel-Batch" to "1")
    private val empty = byteArrayOf().toRequestBody()
    private fun part(i: Int) = payload.copyOfRange(i * chunk, minOf(payload.size, (i + 1) * chunk))

    private inner class Site(val timeout: Long = 120_000) : Closeable {
        val dir = Files.createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "resume-rx").toFile()
        private val identity = SelfSignedTlsIdentity.generateNew("Synthetic receiver resume")
        private val client = AirClipNet.getLanHttp1Client(identity.certFingerprintHex).newBuilder()
            .followRedirects(false).retryOnConnectionFailure(false).build()
        @Volatile var online = true
        @Volatile var current = cfg
        @Volatile var publishing: () -> Unit = {}
        val commits = AtomicInteger()
        @Volatile var chunkRead: (Int, Int) -> Unit = { _, _ -> }
        val pool = Executors.newFixedThreadPool(4)
        private fun start() = LanHttpsReceiverServer.createForTest(cfg, dir, identity,
            streamReceiver = { _, _ -> error("unexpected push") },
            fileCommitter = { meta, file, _ ->
                check(file.readBytes().contentEquals(payload))
                publishing()
                commits.incrementAndGet()
                AirClipReceiverSink.ReceiveOutcome(true, file.length(), meta.kind)
            }, currentConfig = { current }, idleTimeoutMs = timeout, janitorIntervalMs = 60_000,
            available = { online }, onChunkRead = { index, count -> chunkRead(index, count) }
        ).also { it.start(0) }
        var server = start()
        fun restart() {
            server.stop()
            server = start()
        }
        override fun close() {
            pool.shutdownNow()
            server.stop()
            dir.deleteRecursively()
        }
        fun request(path: String, headers: Map<String, String> = emptyMap(), body: RequestBody? = null,
                    statuses: Set<Int> = setOf(200)): JSONObject {
            val req = Request.Builder().url("https://127.0.0.1:${server.boundPort}/api/v1/lan/$path")
                .header("Authorization", "Bearer ${current.token}").header("Connection", "close")
            headers.forEach { (k, v) -> req.header(k, v) }
            if (body != null) {
                if (path.last().isDigit()) req.put(body) else req.post(body)
            }
            return client.newCall(req.build()).execute().use {
                assertTrue("$path status ${it.code}", it.code in statuses)
                JSONObject(it.body!!.string())
            }
        }
        fun initSession(): String = request("multipart/init", fields + ("X-AirClip-Chunk-Size" to "$chunk"), empty)
            .getString("transfer_id")
        fun query() = request("receipt", fields)
        fun resume(id: String, vararg status: Int) = request("multipart/$id/resume", fields, empty,
            if (status.isEmpty()) setOf(200) else status.toSet())
        fun put(id: String, index: Int) = request("multipart/$id/$index", body = part(index).toRequestBody())
    }

    private fun Site.begin(headers: Map<String, String> = first) =
        request("multipart/init", headers + ("X-AirClip-Chunk-Size" to "$chunk"), empty).getString("transfer_id")

    private fun Site.checkCancelled(state: String) {
        val proof = request("receipt", multi)
        assertEquals(state, proof.getString("state"))
        assertTrue(proof.optBoolean("gap_cancelled"))
        assertFalse(proof.has("gap_id") || proof.has("transfer_id") || proof.has("gap_cancel_unconfirmed"))
        assertEquals(payload.size, proof.getInt("bytes"))
        assertEquals(batch, proof.getString("batch_id"))
        assertEquals(multi["X-AirClip-SHA256"], proof.getString("sha256"))
        assertFalse(request("receipt", tail).has("gap_cancelled")) // no claim
        request("receipt", multi + ("X-AirClip-SHA256" to "0".repeat(64)), statuses = setOf(409))
        assertEquals("BATCH_CANCELLED", request("multipart/init", tail, empty, setOf(409)).getString("code"))
    }

    @Test(timeout = 25000) fun swipePreservesPartsButRequiresOneExplicitResumeAfterReopen() {
        Site().use { s ->
            val id = s.begin()
            s.put(id, 0)
            val resume = "multipart/$id/resume"
            val header = "X-AirClip-Removal-Pause"
            val poll = cancel - "X-AirClip-Cancel-Batch" + ("X-AirClip-State" to "running")
            s.online = false
            TransferTasks.pauseForRemoval()
            s.request("ping", statuses = setOf(503))
            s.request("control", poll, empty, setOf(503))
            s.request("receipt", multi, statuses = setOf(503))
            s.online = true
            s.begin(fields + ("X-AirClip-Batch-Id" to "b_${AirClipNet.randomHex(16)}"))
            val proof = s.request("receipt", multi)
            assertEquals("01", proof.getString("received"))
            assertFalse(proof.has("gap_cancelled"))
            val stale = proof.getString("removal_pause_id")
            TransferTasks.pauseForRemoval()
            val pause = s.request("receipt", multi).getString("removal_pause_id")
            assertNotEquals(stale, pause)
            assertEquals("paused", s.request("control", poll, empty).getString("state"))
            s.request(resume, multi, empty, setOf(409))
            s.request(resume, multi + (header to stale), empty, setOf(409))
            s.request(resume, multi + (header to ""), empty, setOf(400))
            s.request("receipt", multi + (header to pause), statuses = setOf(400))
            // The paused server rejects before reading the body. Use the real 11-byte
            // tail so TLS does not reset a still-writing large PUT before we read 409.
            s.request("multipart/$id/4", body = part(4).toRequestBody(), statuses = setOf(409))
            val rotated = s.request(resume, multi + (header to pause), empty)
            assertEquals("01", rotated.getString("received"))
            assertFalse(rotated.has("removal_pause_id"))
            val newId = rotated.getString("transfer_id")
            assertNotEquals(id, newId)
            s.request(resume, multi + (header to pause), empty, setOf(409))
            for (i in 1..4) s.put(newId, i)
            s.request("multipart/$newId/complete", body = empty)
            assertEquals(gap, s.request("receipt", multi).getString("gap_id"))
            assertEquals(1, s.commits.get())
            TransferTasks.pauseForRemoval()
        }
    }

    @Test(timeout = 20000) fun swipeCanStillCancelPausedOwnerAfterReopening() {
        Site().use { s ->
            val id = s.begin()
            TransferTasks.pauseForRemoval()
            val pause = s.request("receipt", multi).getString("removal_pause_id")
            assertTrue(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            s.request("multipart/$id/resume", multi + ("X-AirClip-Removal-Pause" to pause), empty, setOf(409))
            s.checkCancelled("unknown")
        }
    }

    @Test(timeout = 20000) fun swipeNeverUnlocksIndependentPauseOrRevokedSession() {
        Site().use { s ->
            val id = s.begin()
            TransferTasks.action(listOf("$batch:0"), "paused")
            TransferTasks.pauseForRemoval()
            assertFalse(s.request("receipt", multi).has("removal_pause_id"))
            s.request("multipart/$id/resume", multi, empty, setOf(409))
            s.current = cfg.copy(connectionEpoch = 2)
            s.server.revokeGaps(s.current)
            s.current = cfg
            assertFalse(s.request("receipt", multi).has("transfer_id"))
        }
    }

    @Test(timeout = 20000) fun activeWholeLocalCancelFencesInFlightPutAndRestart() {
        Site().use { s ->
            val id = s.begin()
            val entered = CountDownLatch(1)
            val release = CountDownLatch(1)
            s.chunkRead = { _, _ -> entered.countDown(); check(release.await(8, TimeUnit.SECONDS)) }
            val put = s.pool.submit<JSONObject> {
                s.request("multipart/$id/0", body = part(0).toRequestBody(), statuses = setOf(404, 409))
            }
            try {
                assertTrue(entered.await(5, TimeUnit.SECONDS))
                assertTrue(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            } finally { release.countDown() }
            put.get()
            s.request("multipart/$id/resume", multi, empty, setOf(409))
            s.restart()
            s.checkCancelled("unknown")
            assertEquals(0, s.commits.get())
        }
    }

    @Test(timeout = 20000) fun activeRemoteCancelAfterPublicationDecisionKeepsProofButNeverOpensGap() {
        Site().use { s ->
            val entered = CountDownLatch(1)
            val release = CountDownLatch(1)
            s.publishing = { entered.countDown(); check(release.await(8, TimeUnit.SECONDS)) }
            val push = s.pool.submit<JSONObject> { s.request("push", first, payload.toRequestBody(), setOf(200, 409)) }
            try {
                assertTrue(entered.await(5, TimeUnit.SECONDS))
                assertEquals("cancelled", s.request("control", cancel, empty).getString("state"))
                s.checkCancelled("unknown")
            } finally { release.countDown() }
            push.get()
            assertEquals(1, s.commits.get())
            assertNull(s.server.nextGap())
            s.restart()
            s.checkCancelled("delivered")
        }
    }

    @Test(timeout = 20000) fun activeBatchCancelRequiresNegotiationIdentityAndExplicitBatchScope() {
        Site().use { s ->
            s.begin()
            s.request("control", cancel + ("X-AirClip-From-Id" to "other"), empty, setOf(409))
            s.request("control", cancel + ("X-AirClip-Cancel-Batch" to "0"), empty, setOf(400))
            s.request("control", cancel + ("X-AirClip-State" to "running"), empty, setOf(400))
            assertEquals("partial", s.request("receipt", multi).getString("state"))
            s.request("control", cancel - "X-AirClip-Cancel-Batch", empty)
            s.restart()
            assertFalse(s.request("receipt", multi).has("gap_cancelled"))
            // An unknown first claim cannot authorize a downgraded next file.
            s.request("multipart/init", tail, empty, setOf(409))
        }
    }

    @Test(timeout = 20000) fun activeOldProtocolAndSingleCancelNeverCreateBatchProof() {
        Site().use { s ->
            s.begin(multi)
            s.request("control", cancel, empty, setOf(409))
            assertTrue(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            s.restart()
            assertFalse(s.request("receipt", multi).has("gap_cancelled"))
            s.begin(tail)
        }
        Site().use { s ->
            s.begin()
            assertTrue(TransferTasks.action(listOf("$batch:0"), "cancelled"))
            s.restart()
            assertFalse(s.request("receipt", multi).has("gap_cancelled"))
        }
    }

    @Test(timeout = 20000) fun activeSwitchEpochOrRevocationRejectsBothCancelPaths() {
        Site().use { s ->
            s.begin()
            s.current = cfg.copy(connectionEpoch = 1)
            s.request("control", cancel, empty, setOf(409))
            assertFalse(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            s.server.revokeGaps(s.current)
            s.current = cfg
            s.request("control", cancel, empty, setOf(409))
            assertFalse(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            s.restart()
            assertFalse(s.request("receipt", multi).has("gap_cancelled"))
        }
    }

    @Test(timeout = 20000) fun activeStaleFileControlCannotCancelGapOrSuccessorButLastItemCanCancel() {
        Site().use { s ->
            s.request("push", first, payload.toRequestBody())
            s.request("control", cancel, empty, setOf(409))
            s.request("control", cancel - "X-AirClip-Cancel-Batch" + ("X-AirClip-Task" to "gap:$gap") +
                ("X-AirClip-State" to "running"), empty)
            s.begin(tail + ("X-AirClip-Previous-Gap" to gap))
            s.request("control", cancel, empty, setOf(409))
            assertFalse(s.request("receipt", multi).has("gap_cancelled"))
            s.request("control", cancel + ("X-AirClip-Task" to "$batch:1"), empty)
            s.restart()
            assertTrue(s.request("receipt", multi).getBoolean("gap_cancelled"))
            assertTrue(s.request("receipt", tail).getBoolean("gap_cancelled"))
        }
    }

    @Test(timeout = 20000) fun activeCancellationStorageFailureIsNotSuccess() {
        Site().use { s ->
            s.begin()
            val item = checkNotNull(LanReceiveItem.parse(cfg, first.mapKeys { it.key.lowercase() }, false))
            File(s.dir, "receipts/cancel-${item.batchCancellation.key}").writeText("torn")
            assertFalse(TransferTasks.action(listOf("$batch:0"), "cancelled", whole = true))
            assertEquals("cancelled", TransferTasks.get(batch, 0)?.state)
            val result = s.request("receipt", multi)
            assertTrue(result.optBoolean("gap_cancel_unconfirmed"))
            assertFalse(result.has("gap_cancelled"))
            assertEquals("CANCEL_UNCONFIRMED", s.request("multipart/init", tail, empty, setOf(500)).getString("code"))
        }
    }

    @Test fun bitmapUsesLowBitsFirstAndZeroesPadding() {
        val file = File.createTempFile("bitmap", ".part", File("build/tmp").apply { mkdirs() })
        try {
            java.io.RandomAccessFile(file, "rw").use { f ->
                val parts = LanMultipartParts(11)
                assertEquals("0000", parts.receivedHex())
                for (i in listOf(0, 7, 8, 10, 8)) parts.accept(f.channel, i, i.toLong(), byteArrayOf(7))
                assertEquals("8105", parts.receivedHex())
                assertEquals(4, parts.receivedCount)
            }
        } finally { file.delete() }
    }

    @Test(timeout = 30000) fun sparseResumeInvalidatesRacingOldPutAndCompletesOnce() {
        Site().use { s ->
            val ping = s.request("ping")
            assertEquals(1, ping.getInt("receipt_version"))
            assertEquals(1, ping.getInt("resume_version"))
            val original = s.initSession()
            listOf(0, 1, 3).forEach { s.put(original, it) }
            val snapshot = s.query()
            assertEquals("partial", snapshot.getString("state"))
            assertEquals("0b", snapshot.getString("received"))
            assertEquals(original, snapshot.getString("transfer_id"))
            assertEquals(payload.size, snapshot.getInt("bytes"))
            assertEquals(chunk, snapshot.getInt("chunk_size"))
            assertEquals(5, snapshot.getInt("chunk_count"))
            assertEquals(batch, snapshot.getString("batch_id"))
            assertEquals(fields["X-AirClip-SHA256"], snapshot.getString("sha256"))
            val started = CountDownLatch(1)
            val finish = CountDownLatch(1)
            s.chunkRead = { index, count ->
                if (index == 4) {
                    check(count == 11)
                    started.countDown()
                    check(finish.await(10, TimeUnit.SECONDS))
                }
            }
            val delayed = ByteArray(11).toRequestBody()
            val old = s.pool.submit<JSONObject> {
                s.request("multipart/$original/4", body = delayed, statuses = setOf(404, 409))
            }
            try {
                assertTrue(started.await(5, TimeUnit.SECONDS))
                s.put(original, 2)
                val racers = List(2) { s.pool.submit<JSONObject> { s.resume(original, 200, 409) } }
                val winner = racers.map { it.get() }.single { it.getBoolean("ok") }
                val next = winner.getString("transfer_id")
                assertNotEquals(original, next)
                assertEquals("0f", winner.getString("received"))
                assertEquals(next, s.query().getString("transfer_id"))
                assertEquals(1, s.server.activeMultipartSessionCount())
                finish.countDown()
                old.get()
                assertEquals("0f", s.query().getString("received"))
                s.resume(original, 409)
                s.request("multipart/$original/complete", body = empty, statuses = setOf(404, 409))
                s.put(next, 4)
                val full = s.resume(next)
                assertEquals("1f", full.getString("received"))
                val finalId = full.getString("transfer_id")
                val entered = CountDownLatch(1)
                val release = CountDownLatch(1)
                s.publishing = { entered.countDown(); check(release.await(8, TimeUnit.SECONDS)) }
                val complete = s.pool.submit<JSONObject> { s.request("multipart/$finalId/complete", body = empty) }
                try {
                    assertTrue(entered.await(5, TimeUnit.SECONDS))
                    assertEquals("unknown", s.query().getString("state"))
                    s.resume(finalId, 409)
                } finally { release.countDown() }
                complete.get()
                assertEquals(1, s.commits.get())
                assertEquals("delivered", s.query().getString("state"))
                s.resume(finalId, 409)
            } finally { finish.countDown() }
        }
    }

    @Test(timeout = 20000) fun noRotationOnMalformedIdentityChangedPolicyPauseOrCancellation() {
        Site().use { s ->
            val id = s.initSession()
            val resume = "multipart/$id/resume"
            s.request(resume, fields + ("X-AirClip-Filename" to "unexpected"), empty, setOf(400))
            s.request(resume, fields, byteArrayOf(1).toRequestBody(), setOf(400))
            s.request(resume, fields + ("X-AirClip-From-Id" to "desk2"), empty, setOf(409))
            s.request(resume, fields + ("X-AirClip-SHA256" to "a".repeat(64)), empty, setOf(409))
            s.current = cfg.copy(connectionEpoch = 1)
            s.resume(id, 409)
            assertEquals("unknown", s.query().getString("state"))
            s.current = cfg.copy(routes = mapOf("desk" to PairRoute(mask = DIRECT)))
            s.resume(id, 409)
            s.current = cfg
            val job = checkNotNull(TransferTasks.get(batch, 0))
            for (peer in listOf(false, true)) {
                job.action("paused", peer)
                assertEquals("unknown", s.query().getString("state"))
                s.resume(id, 409)
                assertEquals("paused", if (peer) job.remote else job.state)
                job.action("running", peer)
                assertEquals(id, s.query().getString("transfer_id"))
            }
            job.action("cancelled")
            s.resume(id, 409)
            assertEquals("unknown", s.query().getString("state"))
            assertEquals(0, s.commits.get())
        }
    }

    @Test(timeout = 15000) fun expiredEvenBeforeSweepAndNoReinitAfterRestart() {
        Site(timeout = 0).use { s ->
            val id = s.initSession()
            assertEquals("unknown", s.query().getString("state"))
            s.resume(id, 409)
            s.restart()
            assertEquals("unknown", s.query().getString("state"))
            s.resume(id, 409)
            s.request("multipart/init", fields, empty, setOf(409))
            assertEquals(0, s.server.activeMultipartSessionCount())
        }
    }
}
