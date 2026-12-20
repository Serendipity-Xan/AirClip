package com.airclip.airclip

import com.sun.net.httpserver.HttpServer
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.net.InetSocketAddress
import java.net.URLDecoder
import java.util.concurrent.CopyOnWriteArrayList

class Dev21PullConsentTest {
    private val peer = DeviceInfo("desk", "电脑", "windows", true, emptyList(), "cert", 0)
    private val config = AirClipConfig("phone", "手机", "http://127.0.0.1", "synthetic-group-only",
        "", "", false, 300, false, "system", 0)
    private val relay = ClipboardPull("desk", "phone", "cp_original", extendedConsent = true)
    private val headers = mapOf("x-airclip-from-id" to "desk", "x-airclip-to-id" to "phone",
        "x-airclip-pull-id" to "a".repeat(32), "x-airclip-accept-file" to "1",
        "x-airclip-pull-timeout-ms" to "14000", "x-airclip-consent-ms" to "30000")

    @Test fun lanExtendsOnlyAnExistingBoundTicketAndReportsOnlyToNewClients() {
        val new = requireNotNull(ClipboardPull.lan(headers, "phone"))
        val old = requireNotNull(ClipboardPull.lan(headers - "x-airclip-consent-ms", "phone"))
        assertEquals(14000, old.totalMs)
        assertEquals(40000, new.totalMs)
        assertEquals(21_000_000_000L, new.decisionDeadline(0, 40_000_000_000L, 1_000_000_000L))
        assertEquals(39_500_000_000L, new.decisionDeadline(0, 40_000_000_000L, 22_000_000_000L))
        for (key in headers.keys - "x-airclip-consent-ms") assertNull(ClipboardPull.lan(headers - key, "phone"))
        for (value in listOf("", "030000", "30001", "-1")) {
            assertNull(ClipboardPull.lan(headers + ("x-airclip-consent-ms" to value), "phone"))
        }
        val wire = ByteArrayOutputStream()
        old.reportPending(wire, PullHint.OPEN)
        relay.reportPending(wire, PullHint.OPEN)
        assertEquals(0, wire.size())
        new.reportPending(wire, PullHint.CONFIRM)
        assertEquals("HTTP/1.1 102 Processing\r\nX-AirClip-Pull-State: pending\r\nX-AirClip-Pull-Hint: confirm\r\n" +
            "X-AirClip-From-Id: phone\r\nX-AirClip-To-Id: desk\r\n\r\n", wire.toString("US-ASCII"))
    }

    @Test fun relayConsentNeedsNumericDurationAndExplicitDestination() {
        val frame = JSONObject().put("type", "clipboard_pull_request").put("request_id", "cp_original")
            .put("from_device_id", "desk")
        val old = requireNotNull(ClipboardPull.ws(frame, "phone"))
        assertEquals(10000, old.totalMs)
        assertEquals(6_000_000_000L, old.decisionDeadline(0, 10_000_000_000L, 5_000_000_000L))
        assertNull(ClipboardPull.ws(frame.put("consent_ms", 30000), "phone"))
        assertEquals(relay, ClipboardPull.ws(frame.put("to_device_id", "phone"), "phone"))
        for (bad in listOf("30000", 30000.1, 30001, false, JSONObject.NULL)) {
            assertNull(ClipboardPull.ws(frame.put("consent_ms", bad), "phone"))
        }
    }

    @Test fun originalMemberCannotReviveOnRosterRestorationOrRequestReplay() {
        val row = JSONObject().put("device_id", "desk").put("platform", "windows").put("name", "电脑")
            .put("lan_cert_fp", "cert").put("online", true)
        val rows = JSONArray().put(row)
        val roster = RelayPullRequesters()
        roster.update(rows)
        assertNull(roster.admit(relay, peer.copy(lanCertFp = "other")))
        val stillPresent = requireNotNull(roster.admit(relay, peer))
        roster.update(rows)
        assertTrue(stillPresent())
        assertNull(roster.admit(relay, peer))
        roster.update(JSONArray().put(row).put(row))
        assertFalse(stillPresent())
        roster.update(rows)
        assertFalse(stillPresent())
        val other = requireNotNull(roster.admit(relay.copy(requestId = "cp_next"), peer))
        row.put("online", false)
        roster.update(rows)
        assertFalse(other())
    }

    @Test fun noWaitingSignalOnDirectApprovalOrRevokedRequest() {
        val queue = PendingPullQueue { 0L }
        val first = requireNotNull(queue.offer("A", "A", 100, { true }))
        assertTrue(queue.await(first, { error("foreground signalled waiting") }) { true })
        queue.release(first)
        val second = requireNotNull(queue.offer("A", "A", 100, null))
        queue.reject(second.key, PullReply.NOT_SENT)
        assertFalse(queue.await(second, { error("revoked request signalled waiting") }) { true })
        assertEquals(PullReply.NOT_SENT, second.failure)
        val third = requireNotNull(queue.offer("A", "A", 100, null))
        queue.reject(third.key)
        assertEquals(PullReply.CANCELLED, third.failure)
        assertFalse(queue.choose(third.key) { true })
    }

    @Test(timeout = 3000) fun pendingEvidenceIsEmittedOnceAndCancelInvalidatesAnActiveGrant() {
        val queue = PendingPullQueue { 1L }
        val entry = requireNotNull(queue.offer("desk", "desk", 10_000L, null, "公网中转"))
        val signals = mutableListOf<PullHint?>()
        assertTrue(queue.await(entry, { signal ->
            signals.add(signal)
            if (signals.size == 1) entry.hint = PullHint.OPEN
            if (signals.size == 3) assertTrue(queue.choose(entry.key) { true })
            true
        }) { true })
        assertEquals(listOf(null, PullHint.OPEN, null), signals)
        queue.reject(entry.key)
        assertNull(entry.focus)
    }

    @Test fun missingAmbiguousAndNewCopiesFailClosedBeforeOrDuringCapture() {
        assertTrue(PullClipboardVersion.originalCopy(99, 100))
        for (stamp in listOf(-1L, 0L, 100L, 101L)) assertFalse(PullClipboardVersion.originalCopy(stamp, 100))
        for (initial in listOf(false, true)) {
            var unchanged = initial
            var reads = 0
            val out = ByteArrayOutputStream()
            PullResponder(requireNotNull(ClipboardPull.lan(headers, "phone")), config, { true }, { true },
                unchanged = { unchanged }) { guard ->
                reads++
                unchanged = false
                assertFalse(guard())
                PullReply.text("discard", config.token)
            }.lan(out)
            val wire = out.toString("US-ASCII")
            assertEquals(if (initial) 1 else 0, reads)
            assertFalse(wire.contains("discard"))
            val reason = wire.substringAfter("X-AirClip-Message: ").substringBefore("\r\n")
            assertEquals(PullReply.NOT_SENT, URLDecoder.decode(reason, "UTF-8"))
        }
    }

    private class Fixture {
        private val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        val url = "http://127.0.0.1:${server.address.port}"
        val events = CopyOnWriteArrayList<String>()
        @Volatile var remaining: String? = "39000"
        @Volatile var status = 204
        var nanos = 0L
        init {
            server.createContext("/api/v1/clipboard/pull/cp_original") { exchange ->
                val h = exchange.requestHeaders
                val from = h.getFirst("X-AirClip-From-Id")
                val to = h.getFirst("X-AirClip-To-Id")
                val state = h.getFirst("X-AirClip-Pull-State").orEmpty() + h.getFirst("X-AirClip-Pull-Hint").orEmpty()
                val message = URLDecoder.decode(h.getFirst("X-AirClip-Message").orEmpty(), "UTF-8")
                val body = exchange.requestBody.bufferedReader().readText()
                events.add("${exchange.requestMethod}:$from:$to:$state$message$body")
                remaining?.let { exchange.responseHeaders.add("X-AirClip-Pull-Remaining-Ms", it) }
                exchange.sendResponseHeaders(status, -1)
                exchange.close()
            }
            server.start()
        }
        fun stop() = server.stop(0)
    }

    private fun loopback(pull: ClipboardPull = relay, run: Fixture.(AirClipConfig, RelayPullLease) -> Unit) {
        val f = Fixture()
        try {
            val cfg = config.copy(serverUrl = f.url)
            run.invoke(f, cfg, RelayPullLease(pull, cfg, PullResponder.client, { true }, { f.nanos }))
        } finally {
            f.stop()
        }
    }

    @Test(timeout = 10000) fun newServerGetsOneSignalThenSeparateVerificationBeforeReadAndPost() = loopback { cfg, lease ->
        assertTrue(lease.pending())
        assertEquals(20_000_000_000L, lease.remainingConsent())
        assertTrue(lease.tick(null))
        repeat(2) { assertTrue(lease.tick(PullHint.CONFIRM)) }
        nanos = 19_000_000_000L
        assertTrue(lease.tick(null))
        assertEquals(1_000_000_000L, lease.remainingConsent())
        PullResponder(relay.copy(), cfg, { true }, { true }) { error("borrowed lease") }.relay(lease)
        PullResponder(relay, cfg.copy(), { true }, { true }) { error("changed group") }.relay(lease)
        PullResponder(relay, cfg, { true }, { true }, lease::inTime) {
            events.add("read")
            PullReply.text("合成", cfg.token)
        }.relay(lease)
        val head = "HEAD:desk:phone:"
        assertEquals(listOf(head, head + "pendingconfirm", head, head, "read", head, "POST:phone:desk:合成"), events)
    }

    @Test(timeout = 10000) fun oldServerHasShortConsentNoPendingSignalAndNoRevivalAfterCancellation() {
        val old = relay.copy(extendedConsent = false)
        loopback(old) { cfg, lease ->
            remaining = null
            assertTrue(lease.pending())
            assertEquals(6_000_000_000L, lease.remainingConsent())
            assertTrue(lease.tick(PullHint.CONFIRM))
            nanos = 1_000_000_000L
            status = 404
            assertFalse(lease.tick(null))
            status = 204
            PullResponder(old, cfg, { true }, { true }) { error("revived request") }.relay(lease)
            assertEquals(listOf("HEAD:desk:phone:", "HEAD:desk:phone:"), events)
        }
    }

    @Test(timeout = 10000) fun invalidBudgetCannotBecomeLegacyAndLaterHeadCannotExtendTime() {
        for (bad in listOf(null, "0", "-1", "40001", "03000")) {
            loopback { _, lease ->
                remaining = bad
                assertFalse(lease.pending())
                assertFalse(lease.inTime())
            }
        }
        loopback { _, lease ->
            remaining = "2000"
            assertTrue(lease.pending())
            assertEquals(1_500_000_000L, lease.remainingConsent())
            remaining = "40000"
            assertTrue(lease.pending())
            nanos = 2_000_000_000L
            assertFalse(lease.inTime())
        }
    }

    @Test(timeout = 10000) fun changedHintReportsOnceAndShorterServerLeaseWins() = loopback { _, lease ->
        assertTrue(lease.pending())
        assertEquals(20_000_000_000L, lease.remainingConsent())
        for (hint in listOf(PullHint.LOCKED, PullHint.OPEN, PullHint.CONFIRM)) {
            repeat(2) { assertTrue(lease.tick(hint)) }
        }
        val head = "HEAD:desk:phone:"
        assertEquals(listOf(head, head + "pendinglocked", head + "pendingopen", head + "pendingconfirm"), events)
        nanos = 2_000_000_000L
        remaining = "1700"
        assertTrue(lease.tick(null))
        assertEquals(1_200_000_000L, lease.remainingConsent())
    }

    @Test(timeout = 10000) fun refusalGoesToTheSameRequesterWithoutAnyClipboardBytes() = loopback { cfg, lease ->
        assertTrue(lease.pending())
        PullResponder(relay, cfg, { true }, { true }, lease::inTime) { PullReply.error(PullReply.CANCELLED) }.relay(lease)
        assertEquals("POST:phone:desk:手机已取消本次拉取", events.last())
    }
}
