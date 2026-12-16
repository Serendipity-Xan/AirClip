package com.airclip.airclip

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test

class RoutePolicyTest {

    private fun cfg(id: String = "phone", routes: Map<String, PairRoute> = emptyMap()) = AirClipConfig(
        deviceId = id,
        deviceName = "Phone",
        serverUrl = "https://example.invalid",
        token = "secret",
        manualLanAddr = "",
        defaultTargetId = "",
        askWhenMultiple = false,
        lanProbeTimeoutMs = 300,
        excludeFromRecents = false,
        themeMode = "system",
        seedColor = 0,
        routes = routes
    )

    @Test
    fun lanOnlyDataStillSyncsUnlessDisconnected() {
        val row = PairRoute().changed("phone", "pc", LAN, 100).copy(address = "10.0.0.2:18443")
        val c = cfg(routes = mapOf("pc" to row)).copy(allowVps = false)
        assertEquals(LAN, c.allowed("pc"))
        assertEquals(true, Routes.canSyncServer(c))
        assertEquals(false, Routes.canSyncServer(c.copy(disconnected = true)))
        assertEquals(false, Routes.canSyncServer(c.copy(serverUrl = "")))
        assertEquals(false, Routes.canSyncServer(c.copy(token = "")))
        val request = Routes.request(c)
        assertEquals(false, request.toString().contains(row.address))
        val meta = JSONObject().put("a", "pc").put("b", "phone").put("rev", 1).put("mask", LAN).put("waiting", "pc")
        val reply = JSONObject().put("version", 2).put("routes", JSONObject().put("pc", meta))
            .put("policies", request.getJSONObject("policies"))
        val waiting = Routes.mergeServer(c, reply).getValue("pc")
        assertEquals(0, waiting.edit)
        assertEquals("pc", waiting.waiting)
        assertEquals(waiting, PairRoute.read(waiting.json(), "phone", "pc"))
        meta.put("waiting", "")
        val ack = Routes.mergeServer(c.copy(routes = mapOf("pc" to waiting)), reply).getValue("pc")
        assertEquals("", ack.waiting)
        assertEquals(row.address, ack.address)
    }

    @Test
    fun inFlightPollCannotUndoLocalEditOrBlockAnotherPeer() {
        val sent = cfg()
        val saved = PairRoute().changed("phone", "pc", DIRECT, 200)
        val c = sent.copy(routes = mapOf("pc" to saved))
        val reply = JSONObject("""{"version":2,"routes":{"pc":{"rev":1,"mask":4},"other":{"rev":2,"mask":1}},
            "policies":{"pc":{"a":1,"b":0,"mask":4,"source":"pc","at":100},
                        "other":{"a":1,"b":0,"mask":1,"source":"other","at":100}}}""")
        val rows = Routes.mergeServer(c, reply, sent)
        assertEquals(saved, rows["pc"])
        assertEquals(LAN, rows["other"]?.mask)
    }

    @Test
    fun legacyResetRequeuesExistingPolicy() {
        val row = PairRoute().changed("phone", "pc", LAN, 100).copy(rev = 5, edit = 0)
        val c = cfg(routes = mapOf("pc" to row))
        val reset = Routes.mergeServer(c, JSONObject().put("routes", JSONObject())).getValue("pc")
        assertEquals(0L, reset.rev)
        assertEquals(LAN, reset.edit)
        assertEquals(row.policy, reset.policy)
    }

    @Test
    fun adoptsPcDefaultAndPreservesExistingConfig() {
        val pcDefault = RoutePolicy(mask = LAN, a = 0, b = 0, at = 0, source = "pc")
        val fresh = PairRoute().merge(pcDefault, 1_800_000_000_000L)
        assertEquals(LAN, fresh.mask)
        assertEquals(pcDefault, fresh.policy)
        assertNull(fresh.conflict)

        val existing = PairRoute.read(JSONObject().put("mask", RELAY), "phone", "pc")
        val kept = existing.merge(pcDefault, 1_800_000_000_000L)
        assertEquals(RELAY, kept.mask)
        assertNull(kept.conflict)
    }

    @Test
    fun concurrentEditsUseLastWriteWinsAndDetectUnreliableClockConflict() {
        val now = 1_800_000_000_000L
        val phoneRow = PairRoute().changed("phone", "pc", LAN, now - 10_000L)
        val pcLater = RoutePolicy(mask = RELAY, a = 1, b = 0, at = now, source = "pc")

        val lww = phoneRow.merge(pcLater, now)
        assertEquals(RELAY, lww.mask)
        assertEquals("pc", lww.policy?.source)
        assertNull(lww.conflict)

        // Causal edit wins even if wall clock is behind
        val causal = RoutePolicy(mask = DIRECT, a = 1, b = 1, at = now - 60_000L, source = "pc")
        val dominated = phoneRow.merge(causal, now)
        assertEquals(DIRECT, dominated.mask)
        assertNull(dominated.conflict)

        // Unreliable clock or near-simultaneous concurrent edit records conflict without blocking
        for (badAt in listOf(0L, now - 9_500L, now + 300_001L)) {
            val conflicting = phoneRow.merge(pcLater.copy(at = badAt), now)
            assertEquals(LAN, conflicting.mask)
            assertNotNull(conflicting.conflict)
            assertEquals(RELAY, conflicting.conflict?.mask)
            val c = cfg(routes = mapOf("pc" to conflicting))
            assertEquals(LAN, c.allowed("pc"))

            val resolved = conflicting.changed("phone", "pc", LAN, now + 5_000L)
            assertNull(resolved.conflict)
            assertEquals(1L, resolved.policy?.a)
            assertEquals(2L, resolved.policy?.b)
            assertEquals(resolved, resolved.merge(pcLater.copy(at = badAt), now + 5_000L))
        }
    }

    @Test
    fun serverV2AndLegacyMergeRespectDirectSyncedEdits() {
        val now = 1_800_000_000_000L
        val local = PairRoute().changed("phone", "pc", LAN, now).copy(rev = 5)
        val c = cfg(routes = mapOf("pc" to local))

        val req = Routes.request(c)
        assertEquals(2, req.getInt("version"))
        assertEquals(LAN, req.getJSONObject("policies").getJSONObject("pc").getInt("mask"))

        // Legacy v1 server returning stale mask at same revision must not undo local direct-synced edit
        val legacyReply = JSONObject().put("routes", JSONObject().put("pc", JSONObject().put("rev", 5).put("mask", RELAY)))
        val afterLegacy = Routes.mergeServer(c, legacyReply)
        assertEquals(LAN, afterLegacy["pc"]?.mask)

        // V2 server returning causal newer edit updates policy and clears edit
        val v2Reply = JSONObject()
            .put("version", 2)
            .put("routes", JSONObject().put("pc", JSONObject().put("rev", 6).put("mask", DIRECT)))
            .put("policies", JSONObject().put("pc", RoutePolicy(DIRECT, a = 1, b = 1, at = now + 5_000L, source = "pc").json()))
        val afterV2 = Routes.mergeServer(c, v2Reply)
        assertEquals(DIRECT, afterV2["pc"]?.mask)
        assertEquals(0, afterV2["pc"]?.edit)
        assertEquals("pc", afterV2["pc"]?.policy?.source)
    }
}
