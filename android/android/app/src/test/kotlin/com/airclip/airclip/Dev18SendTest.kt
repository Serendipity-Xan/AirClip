package com.airclip.airclip

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/** Pure synthetic payloads and metadata. No Activity, preferences, network or clipboard. */
class Dev18SendTest {
    private val peer = DeviceInfo("peer-A", "Same Name", "windows", false, emptyList(), "ab".repeat(32), 0L)
    private val lan = LanProbeResult("192.168.1.2:18443", 4, peer.deviceId, peer.name, receiptVersion = 1)
    private val storage = SendGate.Offer(SendOption.STORAGE, LAN or RELAY)
    private val direct = SendGate.Offer(SendOption.ONLINE, LAN or DIRECT)
    private val both = SendGate.Offer(SendOption.ONLINE, LAN or DIRECT or RELAY)
    private fun foreground() = SendGate().apply { foreground(true) }
    private fun SendGate.offer(value: SendGate.Offer): SendGate.View {
        assertEquals(SendGate.Result.WAIT, resolve(check()!!, false, value, ""))
        return view()!!
    }

    @Test fun unknownAbsentDuplicateAndMistypedStatusNeverAuthorizeStorage() {
        fun row() = JSONObject().put("device_id", peer.deviceId).put("online", false)
        fun roster(vararg rows: JSONObject) = JSONObject().put("ok", true).put("devices", JSONArray(rows.toList()))
        for (json in listOf(null, JSONObject(), roster(), roster(row().put("online", "false")),
                roster(row().put("online", JSONObject.NULL)), roster(row(), row()),
                roster(row().put("device_id", "peer-B")), roster(row()).put("ok", false))) {
            assertNull(SendRouteCheck.presence(json, peer))
        }
        assertEquals(false, SendRouteCheck.presence(roster(row()), peer))
        assertEquals(true, SendRouteCheck.presence(roster(row().put("online", true)), peer))
        assertTrue(runCatching {
            SendRouteCheck.presence(roster(row().put("lan_cert_fp", "cd".repeat(32))), peer)
        }.isFailure)
    }

    @Test fun storageRequiresKnownSizeAndActualPerItemAndTotalLimits() {
        val limits = JSONObject().put("ok", true).put("max_offline_file_bytes", 8L)
            .put("max_offline_total_bytes", 12L).put("offline_ttl_seconds", 1800L)
        assertTrue(SendRouteCheck.allowsStorage(limits, listOf(8L, 4L)))
        for (sizes in listOf(emptyList(), listOf(-1L), listOf(9L), listOf(8L, 5L))) {
            assertFalse(SendRouteCheck.allowsStorage(limits, sizes))
        }
        assertFalse(SendRouteCheck.allowsStorage(null, listOf(3L)))
        assertFalse(SendRouteCheck.allowsStorage(limits.put("offline_ttl_seconds", 0), listOf(3L)))
        limits.put("offline_ttl_seconds", 10).put("max_offline_file_bytes", Long.MAX_VALUE)
            .put("max_offline_total_bytes", Long.MAX_VALUE)
        assertFalse(SendRouteCheck.allowsStorage(limits, listOf(Long.MAX_VALUE, 1L)))
    }

    @Test fun matrixOfRealRoutesAndFirstFailureIsTerminal() {
        for (mask in 0..7) {
            fun decide(server: Boolean, live: Boolean?, fits: Boolean = true, probe: LanProbeResult? = null) =
                SendRouteCheck.decide(peer, mask, server, live, fits, probe)
            assertNull(decide(false, true).offer)
            assertNull(decide(false, false).offer)
            assertNull(decide(true, false, false).offer)
            assertNull(decide(true, true, probe = lan.copy(deviceId = "peer-B")).probe)
            if (mask and LAN != 0) {
                val local = decide(false, null, probe = lan)
                assertNull(local.offer)
                assertEquals(lan, local.probe)
            }
            val online = decide(true, true)
            val expected = if (mask and (DIRECT or RELAY) == 0) null else SendGate.Offer(SendOption.ONLINE, mask)
            assertEquals(expected, online.offer)
            assertEquals(if (mask and RELAY == 0) null else SendOption.STORAGE, decide(true, false).offer?.option)
            val unknown = decide(true, null)
            assertNull(unknown.offer)
            val gate = foreground()
            val initial = gate.check()!!
            assertEquals(SendGate.Result.STOP, gate.resolve(initial, false, unknown.offer, unknown.reason))
            assertNull(gate.check())
            assertEquals(SendGate.Result.STALE, gate.resolve(initial, true, null, ""))
            assertFalse(gate.start())
        }
    }

    @Test fun noCountdownBackgroundOrLateTapAndReturnToSameLanOnlyOnce() {
        for (action in listOf(storage, both)) {
            val gate = foreground()
            val button = gate.offer(action)
            repeat(50) { assertEquals(button, gate.offer(action)) } // many successive refreshes
            val outstanding = gate.check()!!
            gate.foreground(false)
            assertFalse(gate.choose(button))
            assertNull(gate.check())
            assertEquals(SendGate.Result.STALE, gate.resolve(outstanding, true, null, ""))
            assertFalse(gate.start())
            gate.foreground(true)
            assertFalse(gate.choose(button))
            assertEquals(SendGate.Result.LOCAL, gate.resolve(gate.check()!!, true, null, ""))
            assertTrue(gate.admit())
            assertTrue(gate.start())
            gate.foreground(false)
            gate.foreground(true)
            assertFalse(gate.cancel())
            assertFalse(gate.start())
            assertNull(gate.check())
        }
    }

    @Test fun changingFromOfflineToPublicOrAddingRelayRequiresAnotherClick() {
        val gate = foreground()
        val first = gate.offer(storage)
        val beforeTap = gate.check()!!
        assertTrue(gate.choose(first))
        assertEquals(SendGate.Result.STALE, gate.resolve(beforeTap, false, storage, ""))
        val second = gate.offer(direct)
        assertFalse(gate.choose(first))
        assertFalse(gate.start())
        assertTrue(gate.choose(second))
        val third = gate.offer(both)
        assertFalse(gate.choose(second))
        assertTrue(gate.choose(third))
        assertFalse(gate.choose(third))
        assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(gate.check()!!, false, both, ""))
        assertTrue(gate.admit())
        assertFalse(gate.admit())
        assertTrue(gate.start())
        assertFalse(gate.start())
    }

    @Test fun lostServerWhileWaitingCannotGrantOrCloseAndCancelStopsSetup() {
        val gate = foreground()
        val old = gate.offer(storage)
        assertTrue(gate.choose(old))
        assertEquals(SendGate.Result.WAIT, gate.resolve(gate.check()!!, false, null, "unknown"))
        assertNull(gate.view()!!.offer)
        assertFalse(gate.choose(old))
        val next = gate.offer(storage)
        assertTrue(gate.choose(next))
        assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(gate.check()!!, false, storage, ""))
        assertTrue(gate.cancel())
        assertFalse(gate.start())
    }

    @Test fun tapCancelAndRecoveredLanHaveAtMostOneWinner() {
        val pool = Executors.newFixedThreadPool(3)
        try {
            repeat(100) {
                val gate = foreground()
                val button = gate.offer(storage)
                val pending = gate.check()!!
                val ready = CountDownLatch(1)
                val tap = pool.submit<Boolean> { ready.await(); gate.choose(button) }
                val direct = pool.submit<Boolean> {
                    ready.await()
                    gate.resolve(pending, true, null, "") == SendGate.Result.LOCAL && gate.admit() && gate.start()
                }
                val cancel = pool.submit<Boolean> { ready.await(); gate.cancel() }
                ready.countDown()
                val started = direct.get(2, TimeUnit.SECONDS)
                assertNotEquals(started, cancel.get(2, TimeUnit.SECONDS))
                if (tap.get(2, TimeUnit.SECONDS)) assertFalse(started)
                assertNull(gate.check())
                assertFalse(gate.start())
            }
        } finally { pool.shutdownNow() }
    }

    @Test fun pauseDuringFinalPreflightDiscardsTheApproval() {
        val gate = foreground()
        assertTrue(gate.choose(gate.offer(storage)))
        assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(gate.check()!!, false, storage, ""))
        gate.foreground(false)
        assertFalse(gate.admit())
        gate.foreground(true)
        assertFalse(gate.admit())
        assertNull(gate.check()!!.requested)
        gate.offer(storage)
        assertFalse(gate.start())
    }

    @Test fun selectionBindingRejectsAnotherGroupReusedIdAndRevision() {
        val cfg = AirClipConfig("phone", "Test", "", "synthetic", "", "", true, 300, false, "system", 0)
        val args = mapOf("target_device_id" to peer.deviceId, "send_fp" to peer.lanCertFp,
            "send_epoch" to cfg.connectionEpoch, "send_revision" to cfg.deviceRevision)
        val other = peer.copy(deviceId = "peer-B")
        fun choices(config: AirClipConfig, selected: DeviceInfo = peer) = TargetChoices(config, listOf(other, selected))
        val selected = choices(cfg).boundSend(args)!!
        assertNull(choices(cfg).resolve())
        assertEquals(peer.deviceId, selected.id)
        assertNull(choices(cfg.copy(connectionEpoch = 1)).boundSend(args))
        assertNull(choices(cfg.copy(deviceRevision = 2)).boundSend(args))
        assertNull(choices(cfg, peer.copy(lanCertFp = "cd".repeat(32))).boundSend(args))
        assertNull(TargetChoices(cfg, listOf(other)).boundSend(args))
    }

    @Test fun singleMultipleAndTextUseOneGateAndOneClaimPerOriginalItem() {
        for (count in listOf(1, 3, 100)) {
            val items = List(count) { i -> PushItemRequest("phone", "Phone", peer.deviceId, "batch", i, count,
                if (count == 1) "text" else "file", "$i", "application/octet-stream", 3L) }
            val decision = SendRouteCheck.decide(peer, LAN or RELAY, true, false, true, null)
            val gate = foreground()
            val offer = decision.offer!!
            assertTrue(gate.choose(gate.offer(offer)))
            assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(gate.check()!!, false, offer, ""))
            assertTrue(gate.admit())
            val window = SendWindow(items, offer.option) { !gate.cancelled() }
            assertTrue(window.choose(offer.option))
            assertTrue(gate.start())
            gate.foreground(false)
            assertTrue(window.permitsBatch(items))
            for (item in items) {
                assertTrue(window.claim(item))
                assertFalse(window.claim(item))
                assertFalse(window.claim(item.copy(toDeviceId = "peer-B")))
            }
            assertFalse(window.permitsBatch(items))
        }
    }

    @Test fun replacementWithSameSizeAndRevokedReadCannotReuseContentGrant() {
        val identity = SendContentIdentity()
        fun verify(text: String, size: Long, allowed: Boolean = true) = runCatching {
            identity.verify(text.byteInputStream(), size) { allowed }
        }.isSuccess
        assertTrue(verify("abc", 3))
        assertFalse(verify("abd", 3))
        assertFalse(verify("abc", 4))
        assertFalse(verify("abc", 3, false))
        assertTrue(verify("abc", 3))
    }
}
