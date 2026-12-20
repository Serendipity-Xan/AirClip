package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class DeviceForgetTest {
    private val store = DeviceTestStore.create()
    private var now = 1_790_000_000_000L
    private val prefs = AirClipPrefs(store) { now }
    private val peer = DeviceInfo("old-123456", "Xiaomi 24129PN74C", "android", false, emptyList(), "aa", 0L)
    private val other = peer.copy(deviceId = "new-123456", lanCertFp = "bb")

    private fun pair(query: String) = prefs.applyPairing(
        requireNotNull(PairingPayload.parse("airclip://pair?token=$query"))
    )

    private fun row(id: String = peer.deviceId) = prefs.managedDevices().single { it["device_id"] == id }
    private fun forget(d: Map<String, Any?>) = prefs.forgetOtherDevice(
        d["device_id"] as String, d["epoch"] as Long, d["revision"] as Long,
        d["snapshot"] as Long, d["lan_cert_fp"] as String, d["removed"] as Boolean
    )

    @Test fun forgetOnlySelectedIdUntilExplicitPairingEvenAfterReplayAndGroupSwitch() {
        val original = pair("one&target_id=pc")
        val peers = listOf(peer, other)
        prefs.saveCachedDevices(peers, original.connectionEpoch)
        val old = row()
        assertFalse(forget(old + ("device_id" to "123456")))
        assertFalse(forget(old + ("lan_cert_fp" to "bb")))
        assertFalse(forget(old + ("removed" to true)))
        assertTrue(forget(old))
        assertFalse(forget(old))
        val fresh = AirClipPrefs(store) { now }
        val cfg = fresh.loadConfig()
        assertFalse(fresh.saveCachedDevices(peers, original.connectionEpoch, original.deviceRevision))
        repeat(2) {
            assertTrue(fresh.saveCachedDevices(listOf(peer.copy(online = true, lanReachable = true)),
                cfg.connectionEpoch, cfg.deviceRevision, setOf(peer.deviceId)))
            assertEquals(setOf("pc", other.deviceId), fresh.managedDevices().map { it["device_id"] }.toSet())
            assertFalse(fresh.getCachedDevices().any { it.deviceId == peer.deviceId })
            assertEquals("pc", fresh.getRemoteDevices().single().deviceId)
        }
        assertFalse(fresh.addDevice(peer.deviceId, cfg.connectionEpoch, cfg.deviceRevision, "", true))
        assertFalse(fresh.addDevice(peer.deviceId, cfg.connectionEpoch, cfg.deviceRevision, "aa", false))
        val group = pair("two")
        prefs.saveCachedDevices(peers, group.connectionEpoch)
        assertFalse(forget(old))
        assertEquals(false, row()["visible"])
        val back = pair("one&target_id=pc")
        prefs.saveCachedDevices(peers, back.connectionEpoch)
        assertFalse(prefs.managedDevices().any { it["device_id"] == peer.deviceId })
        pair("one&target_id=${peer.deviceId}&fp=cc")
        assertEquals(true, row()["visible"])
        assertEquals("cc", row()["lan_cert_fp"])
    }

    @Test fun removedAndDev19PlaceholderCanBeForgottenWhileOnlineOrStaleRowsCannot() {
        store.edit().putString("token", "one").putBoolean("removed_device_legacy", true).apply()
        val missing = row("legacy")
        assertEquals(0L, missing["last_seen"])
        assertTrue(forget(missing))
        assertTrue(prefs.managedDevices().isEmpty())
        val cfg = pair("one&target_id=${peer.deviceId}&fp=aa")
        assertFalse(forget(row()))
        assertTrue(prefs.removeOfflineDevice(peer.deviceId, cfg.connectionEpoch, cfg.deviceRevision))
        val removed = row()
        assertTrue(removed["removed"] == true)
        for (active in listOf(peer.copy(online = true), peer.copy(lanReachable = true))) {
            prefs.saveCachedDevices(listOf(active), cfg.connectionEpoch)
            assertFalse(forget(row()))
        }
        prefs.saveCachedDevices(listOf(peer.copy(lanCertFp = "cc")), cfg.connectionEpoch)
        assertFalse(forget(row() + ("lan_cert_fp" to "aa")))
        prefs.saveCachedDevices(listOf(peer), cfg.connectionEpoch)
        assertFalse(forget(removed))
        val before = row()
        prefs.saveCachedDevices(listOf(peer, other), cfg.connectionEpoch)
        assertFalse(forget(before))
        val task = TransferTasks.add(TransferTasks.Job("forget-fixture", 0, 1, "file", peer.name, 2L, true))
        try {
            assertFalse(forget(row()))
            assertTrue(task.active)
        } finally {
            task.finish(true)
        }
        assertTrue(forget(row()))
        assertEquals(other.deviceId, prefs.managedDevices().single()["device_id"])
    }

    @Test fun unrelatedPingsDoNotInvalidateConfirmationButTargetPresenceChangesDo() {
        val cfg = pair("one")
        val online = other.copy(online = true, lanReachable = true)
        fun save(candidate: DeviceInfo, latency: Long) {
            val watching = online.copy(lanLatencyMs = latency, lastSeen = now / 1000L)
            assertTrue(prefs.saveCachedDevices(listOf(watching, candidate), cfg.connectionEpoch))
        }
        save(peer, 9L)
        val original = row()
        repeat(3) {
            now += 3000L
            save(peer, it.toLong())
        }
        assertEquals(original["snapshot"], row()["snapshot"])
        save(peer.copy(lastSeen = now / 1000L), 15L)
        assertFalse(forget(original))
        val afterChange = row()
        now += 3000L
        save(peer, 5L)
        assertTrue(forget(afterChange))
        assertEquals(other.deviceId, prefs.getRemoteDevices().single().deviceId)
    }

    @Test fun lastSeenSurvivesOlderResponsesAndCacheReadsButNotReplacement() {
        val cfg = pair("one&target_id=${peer.deviceId}&fp=aa")
        assertEquals(0L, row()["last_seen"])
        val probe = LanProbeResult("lan", 1L, peer.deviceId, peer.name)
        assertTrue(prefs.noteSendProbe(cfg, peer, probe))
        val seen = now / 1000L
        now += 90_000L
        assertEquals(false, row()["lan_reachable"])
        for (seconds in listOf(0L, seen - 700L, now, -1L, Long.MAX_VALUE)) {
            prefs.saveCachedDevices(listOf(peer.copy(lastSeen = seconds)), cfg.connectionEpoch)
            assertEquals(seen, row()["last_seen"])
        }
        prefs.saveCachedDevices(listOf(peer.copy(lastSeen = seen + 10)), cfg.connectionEpoch)
        assertEquals(seen + 10, row()["last_seen"])
        prefs.saveCachedDevices(listOf(peer.copy(lanCertFp = "replacement")), cfg.connectionEpoch)
        assertEquals(0L, row()["last_seen"])
    }
}
