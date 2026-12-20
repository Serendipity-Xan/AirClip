package com.airclip.airclip

import java.io.ByteArrayOutputStream
import java.io.IOException
import javax.net.ssl.SSLHandshakeException
import org.junit.Assert.*
import org.junit.Test

class Dev20PullResponseTest {
    private val cfg = AirClipConfig("phone", "手机", "", "synthetic-group-only", "", "", false, 300, false, "system", 0)
    private val pull = ClipboardPull("desk", "phone", confirmId = "a".repeat(32), acceptsFile = true)
    private val peer = DeviceInfo("desk", "private-name", "windows", true,
        listOf("127.0.0.2:18443", "127.0.0.1:18443"), "b".repeat(64), 0, bestLanAddr = "127.0.0.1:18222")
    private val lines = mutableListOf<String>()
    private val trace = PullTrace(pull) { lines.add(it) }

    @Test fun focusGainedDuringVerificationOnlyOffersExplicitChoice() {
        val queue = PendingPullQueue { 150L }
        val entry = requireNotNull(queue.offer("desk", "synthetic", 500L, null))
        for (focused in listOf(true, false, true)) {
            entry.hint = pullHint(true, focused)
            assertFalse(queue.idle())
            assertNull(entry.focus)
            assertEquals(1L, entry.decision.count)
        }
        val next = requireNotNull(queue.offer("other", "synthetic", 500L, { true }))
        assertNull(next.focus)
        assertEquals(1L, next.decision.count)
    }

    @Test fun compareNumericIpv6WithoutTrustingAnotherHost() {
        assertNotNull(LanClipboardResponse.endpoint("[fd00::1]:18443", "fd00:0:0:0:0:0:0:1"))
        assertNull(LanClipboardResponse.endpoint("[fd00::1]:18443", "fd00:0:0:0:0:0:0:2"))
        assertNull(LanClipboardResponse.endpoint("[fd00::1]:18443", "example.invalid"))
    }

    @Test fun stalePortCanRecoverOnlyOnSameSocketPeer() {
        val visited = mutableListOf<String>()
        val result = PullReverse.resolve(cfg, peer, "127.0.0.1", System.nanoTime() + 5_000_000_000L,
            { true }, trace, { _, _ -> error("unexpected discovery") }) { _, bound, _, timeout ->
            assertTrue(timeout in 1..1500)
            visited.add(bound.bestLanAddr)
            if (visited.size == 1) throw IOException("private-transport-detail")
            true
        }
        assertEquals(listOf(peer.bestLanAddr, peer.lanAddrs.last()), visited)
        assertEquals(peer.lanAddrs.last(), result?.bestLanAddr)
        assertTrue(lines.last().contains("first=reverse/transport"))
        assertTrue(lines.last().contains("result=verified"))
    }

    @Test fun rediscoveryNeedsSameIdentityAndFingerprint() {
        val missing = peer.copy(bestLanAddr = "", lanAddrs = emptyList())
        val current = peer.copy(lanAddrs = listOf("127.0.0.1:18666"))
        for (candidate in listOf(current, current.copy(deviceId = "other"), current.copy(platform = "android"),
                current.copy(lanCertFp = "c".repeat(64)), current.copy(lanAddrs = listOf("127.0.0.2:18666")))) {
            var probes = 0
            val result = PullReverse.resolve(cfg, missing, "127.0.0.1", System.nanoTime() + 5_000_000_000L,
                { true }, trace, { _, _ -> listOf(candidate) }) { _, _, _, _ -> probes++; true }
            assertEquals(candidate == current, result != null)
            assertEquals(if (candidate == current) 1 else 0, probes)
        }
    }

    @Test fun failedIdentityExpiredOrCancelledNeverFallsThrough() {
        for (mode in listOf("pin", "denied", "expired", "cancelled")) {
            var probes = 0
            val expires = System.nanoTime() + if (mode == "expired") -1L else 5_000_000_000L
            val result = PullReverse.resolve(cfg, peer, "127.0.0.1", expires, { mode != "cancelled" }, trace,
                { _, _ -> error("unexpected discovery") }) { _, _, _, _ ->
                probes++
                if (mode == "pin") throw SSLHandshakeException("private-failure")
                false
            }
            assertNull(result)
            assertEquals(if (mode == "pin" || mode == "denied") 1 else 0, probes)
        }
    }

    @Test fun diagnosticsNeverIncludeNetworkOrClipboardMaterial() {
        val bytes = ByteArrayOutputStream()
        PullResponder(pull, cfg, { true }, { true }, trace = trace) { PullReply.text("private-content", cfg.token) }.lan(bytes)
        val log = lines.joinToString()
        assertTrue(log.contains("request=3ba3f5f43b92"))
        assertTrue(log.contains("stage=headers result=sent"))
        for (value in listOf(pull.confirmId!!, peer.deviceId, cfg.deviceId, cfg.token, "private-content", peer.lanCertFp, peer.name)) {
            assertFalse(log.contains(value))
        }
    }
}
