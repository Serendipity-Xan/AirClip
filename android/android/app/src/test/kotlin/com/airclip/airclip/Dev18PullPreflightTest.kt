package com.airclip.airclip

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class Dev18PullPreflightTest {
    private val cfg = AirClipConfig("self", "Same", "https://fixture.invalid", "synthetic", "", "other",
        true, 3000, false, "system", 0)
    private val peer = DeviceInfo("full-id-A", "Same", "windows", false, emptyList(), "a".repeat(64), 1L)
    private val hit = LanProbeResult("192.168.0.1:18443", 5L, peer.deviceId, "Same")

    @Test fun deadlineOnlyAppliesToPreflight() {
        var now = 5L
        val check = PullPreflight.Budget { now }
        val request = LivePullRequest({ now })
        assertEquals(1000, check.timeout(3000))
        now += 999_000_000L
        assertEquals(1, check.timeout(3000))
        now += 1_000_000L
        assertEquals(0L, check.left())
        assertEquals(14_000L, request.remainingMs())
        assertNull(request.refusal())
        now += 14_000_000_000L
        assertEquals(PullReply.EXPIRED, request.refusal())
    }

    @Test fun unknownOfflineRestrictedAndDirectAreDifferent() {
        val direct = PullPreflight.classify(peer, hit, null)
        assertTrue(direct.reachable)
        assertNull(PullPreflight.message(cfg, direct, false))
        val missing = PullPreflight.classify(peer, null, listOf(peer.copy(deviceId = "other")))
        assertEquals(PullPreflight.UNKNOWN, PullPreflight.message(cfg, missing, false))
        val offline = PullPreflight.classify(peer, null, listOf(peer))
        assertEquals(PullPreflight.NONE, PullPreflight.message(cfg, offline, false))
        assertNotEquals(PullPreflight.NONE, PullPreflight.message(cfg, offline, true))
        val online = PullPreflight.classify(peer, null, listOf(peer.copy(online = true)))
        assertNull(PullPreflight.message(cfg, online, false))
        assertNotNull(PullPreflight.message(cfg.copy(disconnected = true), online, false))
        assertNotNull(PullPreflight.message(cfg.copy(allowVps = false), online, false))
        assertNotNull(cfg.copy(routes = mapOf(peer.deviceId to PairRoute(mask = DIRECT))).pullRestriction(peer))
        assertNotNull(cfg.pullRestriction(peer.copy(clipboardPullSupported = false)))
        assertNotNull(cfg.copy(routes = mapOf(peer.deviceId to PairRoute(conflict =
            RoutePolicy(LAN, 1L, 0L, 1L, peer.deviceId)))).pullRestriction(peer))
    }

    @Test fun rosterDoesNotInventAnOfflineDeviceOrTrustDuplicateOrChangedIdentity() {
        val row = JSONObject().put("device_id", peer.deviceId)
        val ok = JSONObject().put("ok", true).put("devices", JSONArray().put(row))
        for (state in listOf(null, 1, "false")) {
            row.put("online", state)
            assertNull(PullPreflight.classify(peer, null, PullPreflight.readRoster(ok)).online)
        }
        row.put("online", false)
        assertEquals(false, PullPreflight.classify(peer, null, PullPreflight.readRoster(ok)).online)
        val changed = peer.copy(online = true, lanCertFp = "b".repeat(64))
        assertNotNull(PullPreflight.classify(peer, null, listOf(changed)).error)
        assertNotNull(PullPreflight.classify(peer, null, listOf(peer, peer)).error)
        assertNotNull(PullPreflight.classify(peer, hit.copy(deviceId = "other"), null).error)
    }

    @Test fun onlyTheSameUnexpiredPeerCanReuseAnObservation() {
        val target = TargetChoice(peer.deviceId, cfg.connectionEpoch, cfg.deviceRevision, peer.lanCertFp, true)
        val observation = PullObservation(target, "", hit, null, 7L)
        assertTrue(observation.applyTo(peer, cfg, 7L).lanReachable)
        assertSame(peer, observation.applyTo(peer, cfg, 15_008L))
        assertSame(peer, observation.applyTo(peer, cfg.copy(connectionEpoch = 3L), 7L))
        assertSame(peer, observation.applyTo(peer, cfg.copy(deviceRevision = 1L), 7L))
        val changed = peer.copy(lanCertFp = "changed")
        assertSame(changed, observation.applyTo(changed, cfg, 7L))
    }
}
