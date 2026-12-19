package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.*
import org.junit.Test
import java.io.IOException

/** Synthetic control frames only. The interop fixture separately exercises pinned TLS. */
class LanGapSenderTest {
    private val addr = "127.0.0.1:1234"
    private val gap = "a".repeat(32)
    private val task = "gap:$gap"
    private val req = PushItemRequest("from", "name", "to", "b_${AirClipNet.randomHex(16)}", 1, 4,
        "file", "sample", "application/octet-stream", 1L, receiptSha256 = "b".repeat(64),
        gapId = "c".repeat(32), previousGap = gap)
    private val jobs = (1..3).map { TransferTasks.add(TransferTasks.Job(req.batchId, it, 4, "sample", "to", 1L, true)) }
    private val job = jobs.first()
    private var valid = true
    private var count = 0
    private fun frame(state: String = "running", pause: String = "", resume: String = "", key: String = task) =
        LanExplicitControl.Frame(state, pause, resume).response(key, "").toString()
    private fun client(code: Int = 200, answer: (Request) -> String) = OkHttpClient.Builder().addInterceptor { chain ->
        val request = chain.request()
        assertEquals("POST", request.method)
        assertEquals("/api/v1/lan/control", request.url.encodedPath)
        assertEquals("from", request.header("X-AirClip-From-Id"))
        assertEquals("to", request.header("X-AirClip-To-Id"))
        assertEquals(task, request.header("X-AirClip-Task"))
        assertEquals("1", request.header("X-AirClip-Control-Version"))
        assertEquals("send", request.header("X-AirClip-Side"))
        count++
        Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(code).message("test")
            .body(answer(request).toResponseBody()).build()
    }.build()
    private fun sender(code: Int = 200, answer: (Request) -> String) =
        LanGapSender(job, req, client(code, answer), "test") { valid }
    @After fun cleanup() = jobs.forEach { it.finish(true) }

    @Test(timeout = 5000) fun heartbeatAndStaleEchoDoNotUnlockAndNewEchoOnlyResumesSameWholePause() {
        val ids = jobs.map { it.id }
        TransferTasks.action(ids, "paused", whole = true)
        jobs.last().action("paused")
        var first = ""
        sender { r ->
            val local = r.header("X-AirClip-Pause-Id").orEmpty()
            when (count) {
                1 -> { first = local; assertEquals(32, first.length); frame() }
                2 -> {
                    assertEquals(first, local)
                    TransferTasks.action(ids, "paused", whole = true)
                    frame(resume = first)
                }
                3 -> { assertNotEquals(first, local); assertEquals(32, local.length); frame(resume = local) }
                else -> { assertEquals("running", r.header("X-AirClip-State")); frame() }
            }
        }.use {
            assertTrue(it.awaitRunning(addr))
            it.ready()
            assertEquals(4, count)
            assertEquals(listOf("running", "running", "paused"), jobs.map { j -> j.state })
        }
    }

    @Test(timeout = 5000) fun clickOnlyEchoesLatestPeerPauseAndIsNotReplayedAfterNetworkLoss() {
        val pause = "d".repeat(32)
        sender { r ->
            when (count) {
                1 -> frame("paused", pause)
                2 -> { job.action("running"); frame("paused", pause) }
                3 -> { assertEquals(pause, r.header("X-AirClip-Resume-Id")); throw IOException("synthetic disconnect") }
                4 -> { assertNull(r.header("X-AirClip-Resume-Id")); frame("paused", pause) }
                5 -> { job.action("running"); frame("paused", pause) }
                6 -> { assertEquals(pause, r.header("X-AirClip-Resume-Id")); frame() }
                else -> { assertNull(r.header("X-AirClip-Resume-Id")); frame() }
            }
        }.use {
            assertFalse(it.awaitRunning(addr))
            assertEquals(false, job.map()["canResumePeer"])
            job.action("running")
            assertTrue(it.awaitRunning("127.0.0.1:1235"))
            assertEquals(7, count)
        }
    }

    @Test fun offlineContinueCannotReleaseAnyWholePause() {
        val ids = jobs.map { it.id }
        sender { throw IOException("offline") }.use {
            TransferTasks.action(ids, "paused", whole = true)
            assertFalse(it.awaitRunning(addr))
            assertEquals(true, job.map()["sendGap"])
            assertEquals(false, job.map()["gapOnline"])
            TransferTasks.action(ids, "running", whole = true)
            assertTrue(jobs.all { j -> j.state == "paused" })
        }
    }

    @Test fun wrongTaskLegacyAndRejectionsAreTerminal() {
        listOf(200 to frame(key = job.id), 200 to "{\"state\":\"running\"}", 409 to frame(), 404 to frame()).forEach { (code, body) ->
            sender(code) { body }.use {
                assertThrows(IllegalStateException::class.java) { it.awaitRunning(addr) }
                assertThrows(IllegalStateException::class.java) { it.ready() }
            }
        }
    }

    @Test fun revokedInFlightCannotReleasePause() {
        job.action("paused")
        sender { r -> valid = false; frame(resume = r.header("X-AirClip-Pause-Id")!!) }.use {
            assertThrows(IllegalStateException::class.java) { it.awaitRunning(addr) }
            assertEquals("paused", job.state)
        }
    }

    @Test fun cancellationIsTerminalEvenIfResponseCarriesResume() {
        var cancelled = false
        job.bindLanCancellation { cancelled = true }
        job.action("paused")
        sender { r -> frame("cancelled", resume = r.header("X-AirClip-Pause-Id")!!) }.use {
            assertThrows(IllegalStateException::class.java) { it.awaitRunning(addr) }
            assertTrue(cancelled)
            assertEquals("cancelled", job.state)
        }
    }

    @Test fun endOnlySendsControlAndNeverConsumesAReplyAsDelivery() {
        for (cancelled in listOf(true, false)) {
            val client = client { r ->
                assertEquals("1", r.header("X-AirClip-Gap-End"))
                assertEquals(if (cancelled) "cancelled" else "running", r.header("X-AirClip-State"))
                assertNull(r.header("X-AirClip-Resume-Id"))
                frame("cancelled")
            }
            LanGapSender.end(client, addr, "test", req, gap, cancelled)
            assertEquals("running", job.state)
            assertEquals(0L, job.bytes)
        }
    }

    @Test fun onlyNegotiatedMultiItemRequestsCarryGapHeaders() {
        fun headers(item: PushItemRequest) = Request.Builder().url("https://$addr/api/v1/lan/push").also {
            LanGapSender.headers(it, item)
        }.build().headers
        assertNull(headers(req.copy(gapId = "", previousGap = ""))["X-AirClip-Gap-Id"])
        assertNull(headers(req.copy(batchIndex = 0, previousGap = ""))["X-AirClip-Previous-Gap"])
        assertNull(headers(req.copy(batchIndex = 3, gapId = ""))["X-AirClip-Gap-Id"])
        assertEquals(gap, headers(req)["X-AirClip-Previous-Gap"])
        assertEquals(req.gapId, headers(req)["X-AirClip-Gap-Id"])
        for (bad in listOf(req.copy(previousGap = ""), req.copy(gapId = gap), req.copy(receiptSha256 = ""),
            req.copy(batchIndex = 3), req.copy(batchIndex = 0), req.copy(previousGap = gap.uppercase()))) {
            assertThrows(IllegalArgumentException::class.java) { headers(bad) }
        }
    }
}
