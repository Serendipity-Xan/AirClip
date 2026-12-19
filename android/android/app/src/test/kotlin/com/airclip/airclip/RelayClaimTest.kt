package com.airclip.airclip

import com.airclip.airclip.AirClipReceiverSink.ReceiveOutcome
import com.sun.net.httpserver.HttpExchange
import com.sun.net.httpserver.HttpServer
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.IOException
import java.net.InetSocketAddress
import java.net.Proxy
import java.util.concurrent.CopyOnWriteArrayList

/** Synthetic loopback only. No Android context, preferences, clipboard or paired device. */
class RelayClaimTest {
    @get:Rule val temp = TemporaryFolder(java.io.File("."))
    private val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
    private val base = "http://127.0.0.1:${server.address.port}"
    private val client = OkHttpClient.Builder().proxy(Proxy.NO_PROXY).build()
    private val cfg = AirClipConfig("phone", "Phone", base, "synthetic", "", "pc", false, 300, false, "system", 0)
    private val meta = TransferMeta("tr_test", "group", 1, 3, "pc", "PC", "phone", "file", "test.bin",
        "application/octet-stream", 3, "offline")
    private val calls = CopyOnWriteArrayList<String>()
    private val headers = CopyOnWriteArrayList<com.sun.net.httpserver.Headers>()
    private val bodies = CopyOnWriteArrayList<String>()
    @Volatile private var respond: (HttpExchange) -> Unit = { it.reply(500, "unexpected request") }

    init {
        server.createContext("/") { ex ->
            try {
                calls.add("${ex.requestMethod} ${ex.requestURI}")
                headers.add(ex.requestHeaders)
                bodies.add(ex.requestBody.bufferedReader().readText())
                respond(ex)
            } finally {
                ex.close()
            }
        }
        server.start()
    }

    @After fun stop() {
        server.stop(0)
        client.connectionPool.evictAll()
        client.dispatcher.executorService.shutdownNow()
    }

    private fun HttpExchange.reply(code: Int, data: String) {
        sendResponseHeaders(code, 0) // Chunked, including malformed-length cases.
        responseBody.use { it.write(data.toByteArray()) }
    }

    @Test fun missingOfflineOrWrongComputerNeverDrainsInboxOrSwitchesPeer() {
        val pc = DeviceInfo("pc", "PC", "windows", true, emptyList(), "", 0)
        val target = AirClipClipboardSync.ResolvedTarget(pc, null, true)
        fun live(peer: AirClipClipboardSync.ResolvedTarget?, id: String?) =
            AirClipClipboardSync.pullLive(cfg, peer, id, allowWan = true) { cfg }
        assertFalse(AirClipClipboardSync.pullLive(cfg, target, "pc") { cfg }.ok)
        assertFalse(live(null, "pc").ok)
        assertFalse(live(target, "other").ok)
        assertFalse(live(target.copy(device = pc.copy(deviceId = "other")), null).ok)
        assertFalse(live(target.copy(device = pc.copy(platform = "macos")), "pc").ok)
        assertTrue(calls.isEmpty())
        respond = { it.reply(409, """{"code":"TARGET_OFFLINE"}""") }
        assertTrue(live(target, "pc").targetOffline)
        assertEquals("pc", org.json.JSONObject(bodies.single()).getString("to_device_id"))
        respond = {
            it.responseHeaders.set("X-AirClip-From-Id", "other")
            it.responseHeaders.set("X-AirClip-Kind", "text")
            it.reply(200, "wrong")
        }
        assertFalse(live(target, "pc").ok)
        assertEquals(List(2) { "POST /api/v1/clipboard/pull" }, calls)
    }

    @Test fun wrongGroupOrMissingSourceRejectsLiveResponse() {
        val pc = DeviceInfo("pc", "PC", "windows", true, emptyList(), "", 0)
        val target = AirClipClipboardSync.ResolvedTarget(pc, null, true)
        fun live(current: () -> AirClipConfig) = AirClipClipboardSync.pullLive(cfg, target, "pc", true, current)
        assertFalse(live { cfg.copy(token = "changed") }.ok)
        assertFalse(live { cfg.copy(connectionEpoch = cfg.connectionEpoch + 2) }.ok)
        assertTrue(calls.isEmpty())
        respond = {
            it.responseHeaders.set("X-AirClip-Kind", "text")
            it.reply(200, "missing")
        }
        assertFalse(live { cfg }.ok)
        respond = {
            it.responseHeaders.set("X-AirClip-Kind", "text")
            it.responseHeaders.set("X-AirClip-From-Id", "pc")
            it.reply(200, "ok")
        }
        assertTrue(live { cfg }.ok)
        assertFalse(live { if (calls.size > 2) cfg.copy(disconnected = true) else cfg }.ok)
        assertEquals(List(3) { "POST /api/v1/clipboard/pull" }, calls)
    }

    @Test fun revokeOnlyOnceFromCurrentNonBusyList() {
        val list = OutgoingSelection()
        val rows = listOf("open", "busy", "expired").map {
            mapOf("id" to it, "in_flight" to (it == "busy"), "expires" to if (it == "expired") 1L else 4102444800L)
        }
        var deleted = 0
        fun invoke(id: String?, auth: AirClipConfig = cfg) = list.run(auth, id, { auth }) { _, key ->
            if (key == null) rows else { deleted++; emptyList() }
        }
        invoke(null)
        for (id in listOf("busy", "expired", "other")) assertThrows(Exception::class.java) { invoke(id) }
        assertThrows(Exception::class.java) { invoke("open", cfg.copy(connectionEpoch = 2)) }
        invoke("open")
        assertThrows(Exception::class.java) { invoke("open") }
        assertEquals(1, deleted)
    }

    @Test fun inboxExcludesOtherRecipientsBeforeCoalescing() {
        val mine = meta.copy(kind = "text", syncSource = "clipboard", createdAt = 1)
        val others = mine.copy(toDeviceId = "other", transferId = "tr_other", createdAt = 2)
        val pending = listOf(mine, others, meta.copy(mode = "stream"), meta.copy(fromDeviceId = "phone"))
            .filter { AirClipNet.canReceivePending(cfg, it) }
        assertEquals(listOf(mine), AirClipNet.coalescePendingItems(pending).first)
        assertFalse(AirClipNet.canReceivePending(cfg.copy(disconnected = true), mine))
        assertTrue(calls.isEmpty())
    }

    private fun serveV1(m: TransferMeta = meta, negotiated: Boolean = true, data: String = "abc",
                        commit: Int = 200, change: (HttpExchange) -> Unit = {}) {
        respond = { ex ->
            if (ex.requestMethod == "GET") {
                with(ex.responseHeaders) {
                    set("X-AirClip-Transfer-Id", m.transferId)
                    set("X-AirClip-From-Id", m.fromDeviceId)
                    set("X-AirClip-From-Name", m.fromDeviceName)
                    set("X-AirClip-To-Id", m.toDeviceId)
                    set("X-AirClip-Mode", m.mode)
                    set("X-AirClip-Batch-Id", m.batchId)
                    set("X-AirClip-Batch-Index", m.batchIndex.toString())
                    set("X-AirClip-Batch-Total", m.batchTotal.toString())
                    set("X-AirClip-Size", m.size.toString())
                    set("X-AirClip-Kind", m.kind)
                    set("X-AirClip-Filename", m.filename)
                    set("X-AirClip-Mime", m.mimeType)
                    set("X-AirClip-Sync-Source", m.syncSource)
                    if (negotiated) {
                        set("X-AirClip-Receipt", "commit-v1")
                        if (m.mode == "offline") set("X-AirClip-Receipt-Id", "rc_unique")
                    }
                }
                change(ex)
                ex.reply(200, data)
            } else ex.reply(commit, """{"ok":true}""")
        }
    }

    private fun receiver(m: TransferMeta = meta) = RelayReadV1(client, base, cfg.token, m)
    private fun saved(stream: java.io.InputStream) = ReceiveOutcome(true, stream.readBytes().size.toLong(), "file")

    @Test fun negotiatedCommitFollowsSaveAndBindsClaimAndActualLength() {
        for (m in listOf(meta, meta.copy(mode = "stream", size = -1))) {
            serveV1(m)
            val before = calls.size
            receiver(m).receive({}, { assertEquals(before + 1, calls.size) }, ::saved)
            assertEquals(listOf("GET /api/v1/relay/pull/tr_test", "POST /api/v1/relay/commit/tr_test"), calls.takeLast(2))
            assertEquals("commit-v1", headers[before].getFirst("X-AirClip-Receipt"))
            val h = headers.last()
            assertEquals("Bearer synthetic", h.getFirst("Authorization"))
            assertEquals(if (m.mode == "offline") "rc_unique" else null, h.getFirst("X-AirClip-Receipt-Id"))
            assertEquals("phone", h.getFirst("X-AirClip-From-Id"))
            assertEquals("pc", h.getFirst("X-AirClip-To-Id"))
            assertEquals("group", h.getFirst("X-AirClip-Batch-Id"))
            assertEquals("1", h.getFirst("X-AirClip-Batch-Index"))
            assertEquals("3", h.getFirst("X-AirClip-Batch-Total"))
            assertEquals("3", h.getFirst("X-AirClip-Size"))
            assertEquals("", bodies.last())
        }
    }

    @Test fun malformedOrFailedPullNeverAcknowledgesAnything() {
        for (change in listOf<(HttpExchange) -> Unit>(
            { it.responseHeaders.remove("X-AirClip-Receipt-Id") },
            { it.responseHeaders.add("X-AirClip-Receipt-Id", "rc_duplicate") },
            { it.responseHeaders.set("X-AirClip-Receipt", "unsupported") },
            { it.responseHeaders.set("X-AirClip-To-Id", "other") },
            { it.responseHeaders.set("X-AirClip-From-Id", "other") },
            { it.responseHeaders.set("X-AirClip-Batch-Index", "0") }
        )) {
            serveV1(change = change)
            assertThrows(Exception::class.java) { receiver().receive({}, {}, { throw AssertionError("saved") }) }
        }
        for (data in listOf("ab", "abcd")) {
            serveV1(data = data)
            assertThrows(Exception::class.java) { receiver().receive({}, {}, ::saved) }
        }
        serveV1()
        assertThrows(Exception::class.java) { receiver().receive({}, {}) { ReceiveOutcome(false, 0, "file") } }
        assertThrows(Exception::class.java) { receiver().receive({}, {}) { it.readBytes(); ReceiveOutcome(true, 2, "file") } }
        assertThrows(Exception::class.java) { receiver().receive({}, {}) { it.readBytes(); ReceiveOutcome(true, 3, "file", skipped = true) } }
        var allowed = true
        assertThrows(Exception::class.java) { receiver().receive({ check(allowed) }, { allowed = false }, ::saved) }
        assertTrue(calls.all { it.startsWith("GET ") })
    }

    @Test fun onlyLegacyOfflineSuccessUsesDelete() {
        serveV1(commit = 409)
        assertThrows(Exception::class.java) { receiver().receive({}, {}, ::saved) }
        assertEquals(listOf("GET /api/v1/relay/pull/tr_test", "POST /api/v1/relay/commit/tr_test"), calls)
        val stream = meta.copy(mode = "stream")
        serveV1(stream, negotiated = false)
        receiver(stream).receive({}, {}, ::saved)
        serveV1(negotiated = false)
        assertThrows(Exception::class.java) { receiver().receive({}, {}) { throw IOException("cancelled") } }
        assertFalse(calls.any { it.startsWith("DELETE ") })
        receiver().receive({}, {}, ::saved)
        assertEquals(listOf("DELETE /api/v1/relay/ack/tr_test"), calls.drop(2).filterNot { it.startsWith("GET ") })
    }

    @Test fun v2ReservationSurvivesReplayButDoesNotBlockAnotherServer() {
        var now = 100L
        val claims = RelayReceiverV2.Reservations { now }
        val item = meta.copy(mode = "stream", relayVersion = 2, chunkSize = RelayDownload.CHUNK)
        val other = "$base/other"
        fun reserve(url: String) = claims.reserve(url, cfg.token, item)
        assertTrue(reserve(base))
        assertFalse(reserve(base))
        claims.release(base, cfg.token, item)
        assertFalse(reserve(base))
        assertTrue("completed item on first server hid second server's transfer", reserve(other))
        assertFalse(reserve(other))
        assertFalse(reserve(base))
        assertTrue(claims.reserve(base, "other-group", item))
        assertTrue(claims.reserve(base, cfg.token, item.copy(toDeviceId = "other-phone")))
        assertTrue(claims.reserve(base, cfg.token, item.copy(fromDeviceId = "other-pc")))
        now += 600_000L
        assertTrue(reserve(base))
        assertFalse("active claim must survive receipt expiry", reserve(other))
    }

    @Test(timeout = 10000) fun oneChunkRetryKeepsClaimAndDoesNotRepublish() {
        val state = RelayDownload<String>(3, temp.newFile())
        val id = state.pullId
        assertTrue(id.matches(Regex("[0-9a-f]{32}")))
        assertNotEquals(id, RelayDownload<String>(3, temp.newFile()).pullId)
        fun http() = RelayReadHttp(client, base, cfg.token, meta.transferId, state.pullId) {}
        val status = """{"ok":true,"mode":"stream","transfer_id":"tr_test","chunk_size":524288,"next":0,"done":false}"""
        respond = { ex ->
            when {
                ex.requestURI.path.endsWith("/status") -> ex.reply(200, status)
                ex.requestURI.path.endsWith("/chunk/0") -> {
                    ex.responseHeaders.set("X-AirClip-SHA256", AirClipNet.sha256Hex("abc".toByteArray()))
                    ex.reply(200, "abc")
                }
                calls.size == 3 -> ex.reply(503, "retry")
                else -> ex.reply(200, org.json.JSONObject(status).put("next", 1).put("done", true).toString())
            }
        }
        assertThrows(RelayRetry::class.java) { state.attempt(http(), 1, {}, {}) { "saved" } }
        assertEquals("saved", state.attempt(http(), 1, {}, {}) { error("duplicate publication") })
        assertEquals(1, calls.count { it.endsWith("/chunk/0") })
        assertEquals(2, calls.count { it.endsWith("/ack?next=1") })
        calls.forEachIndexed { i, call ->
            if (!call.endsWith("/status")) assertEquals(id, headers[i].getFirst("X-AirClip-Pull-Id"))
        }
        respond = { it.reply(409, "other claim") }
        assertThrows(IllegalStateException::class.java) { http().get(0, 3) }
        assertFalse(calls.any { it.startsWith("DELETE") })
    }
}
