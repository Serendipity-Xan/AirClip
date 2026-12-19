package com.airclip.airclip

import android.content.SharedPreferences
import java.lang.reflect.Proxy
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test

class DevicePlatformTest {
    private fun scan(query: String, previous: DeviceInfo? = null): DeviceInfo {
        val payload = requireNotNull(PairingPayload.parse("airclip://pair?token=synthetic&target_id=peer$query"))
        return DeviceInfo(
            deviceId = payload.targetId, name = "Peer",
            platform = DeviceInfo.resolvePlatform(payload.platform, previous),
            online = false, lanAddrs = listOf("old"), lanCertFp = "fixture", lastSeen = 1L
        )
    }

    private fun reload(peer: DeviceInfo) = DeviceInfo.fromJson(JSONObject(peer.toJson().toString()))

    // Exercise the production pairing and cache paths without Android storage or a device.
    private fun memoryStore(): SharedPreferences {
        val data = mutableMapOf<String, Any?>("device_id" to "phone")
        val loader = javaClass.classLoader
        return Proxy.newProxyInstance(loader, arrayOf(SharedPreferences::class.java)) { _, method, args ->
            when (method.name) {
                "getAll" -> data.toMap()
                "getString", "getBoolean", "getInt", "getLong" -> data[args[0]] ?: args[1]
                "edit" -> {
                    val changes = mutableMapOf<String, Any?>()
                    Proxy.newProxyInstance(loader, arrayOf(SharedPreferences.Editor::class.java)) { editor, op, values ->
                        when (op.name) {
                            "putString", "putBoolean", "putInt", "putLong", "remove" -> {
                                changes[values[0] as String] = values.getOrNull(1)
                                editor
                            }
                            "apply", "commit" -> {
                                changes.forEach { (key, value) -> if (value == null) data.remove(key) else data[key] = value }
                                true
                            }
                            else -> error(op.name)
                        }
                    }
                }
                else -> error(method.name)
            }
        } as SharedPreferences
    }

    private fun AirClipPrefs.pair(query: String) = applyPairing(
        requireNotNull(PairingPayload.parse("airclip://pair?token=$query"))
    )

    private fun paired(store: SharedPreferences = memoryStore()) = AirClipPrefs(store).apply {
        pair("one&target_id=other")
        pair("one&target_id=peer&target_name=Old&platform=macos&lan=old&fp=abcd")
        saveConfig(mapOf("default_target_id" to "peer")) // Explicit pin, not a side effect of pairing.
        editDevice("peer", "old alias", true)
        Routes.update(this, "peer", LAN, "old-route")
    }

    @Test fun sameGroupRescanPreservesDeviceAndRoute() {
        val prefs = paired()
        val cfg = prefs.pair("%20one%20&target_id=peer&lan=new")
        val peer = prefs.getCachedDevices().single { it.deviceId == "peer" }
        assertEquals("macos", peer.platform)
        assertEquals(listOf("new", "old"), peer.lanAddrs)
        assertEquals("abcd", peer.lanCertFp)
        assertEquals("old-route", cfg.manual("peer"))
        assertEquals("old alias", prefs.getRemoteDevices().single { it.deviceId == "peer" }.name)
        assertEquals("peer", cfg.defaultTargetId)
        assertEquals(2, prefs.managedDevices().size)
    }

    @Test fun differentGroupSameIdDoesNotInheritDevice() {
        val prefs = paired()
        val cfg = prefs.pair("two&target_id=peer")
        val peer = prefs.getCachedDevices().single { it.deviceId == "peer" }
        assertEquals(listOf("windows", emptyList<String>(), "", "", "My-PC"),
            listOf(peer.platform, peer.lanAddrs, peer.lanCertFp, peer.bestLanAddr, peer.name))
        assertEquals("", cfg.manualLanAddr)
        assertEquals("", cfg.manual("peer"))
        assertEquals("My-PC", prefs.getRemoteDevices().single().name)
        assertEquals(1, prefs.managedDevices().size)
    }

    @Test fun switchingWithoutTargetClearsGroupEvenThroughSettings() {
        for (qr in listOf(true, false)) {
            val prefs = paired()
            val cfg = if (qr) prefs.pair("two") else prefs.saveConfig(mapOf("token" to "two", "manual_lan_addr" to "old"))
            assertEquals("", cfg.defaultTargetId)
            assertEquals("", cfg.manualLanAddr)
            assertEquals(emptySet<String>(), cfg.routes.keys)
            assertEquals(emptyList<DeviceInfo>(), prefs.getCachedDevices())
        }
    }

    @Test fun lateRefreshCannotRestoreOldDevicesAfterSwitchAndReturn() {
        val store = memoryStore()
        val prefs = paired(store)
        val worker = AirClipPrefs(store)
        val original = worker.loadConfig()
        val delayed = worker.getCachedDevices().map { it.copy(online = true) }
        prefs.pair("two&target_id=peer")
        prefs.pair("one&target_id=peer&platform=windows&lan=new&fp=beef")
        assertEquals(false, worker.saveCachedDevices(delayed, original.connectionEpoch))
        val peer = prefs.getCachedDevices().single { it.deviceId == "peer" }
        assertEquals(listOf("windows", listOf("new"), "beef"), listOf(peer.platform, peer.lanAddrs, peer.lanCertFp))
        assertEquals(emptyList<DeviceInfo>(), worker.candidates(delayed, original))
    }

    @Test fun refreshOnSharedPrefsRejectsOldWorkerButAcceptsNewWorker() {
        val prefs = paired()
        val old = prefs.loadConfig()
        val delayed = prefs.getRemoteDevices()
        val switch = java.util.concurrent.FutureTask {
            val current = prefs.pair("two&target_id=peer&lan=new&fp=beef")
            val fresh = prefs.getCachedDevices().single().copy(platform = "macos", online = true)
            assertEquals(false, prefs.saveCachedDevices(delayed, old.connectionEpoch))
            prefs.saveCachedDevices(listOf(fresh), current.connectionEpoch)
        }
        Thread(switch).start()
        assertEquals(true, switch.get())
        assertEquals(false, prefs.saveCachedDevices(delayed, old.connectionEpoch))
        val peer = prefs.getRemoteDevices().single()
        assertEquals(listOf("macos", listOf("new"), "beef", true),
            listOf(peer.platform, peer.lanAddrs, peer.lanCertFp, peer.online))
    }

    @Test fun foregroundSyncRenewsOnlyTheVerifiedPeerWithoutWritingToDisk() {
        val store = memoryStore()
        var now = 100_000L
        val prefs = AirClipPrefs(store) { now }
        val reader = AirClipPrefs(store) { now }
        val cfg = prefs.pair("one&target_id=peer")
        val peer = prefs.getCachedDevices().single().copy(online = true, lanReachable = true,
            bestLanAddr = "first", lanCertFp = "a".repeat(64))
        val other = peer.copy(deviceId = "other", bestLanAddr = "second")
        prefs.editDevice("other", "", true)
        prefs.saveCachedDevices(listOf(peer, other), cfg.connectionEpoch)
        val snapshot = store.all
        repeat(11) {
            now += 6_000L
            assertEquals(true, prefs.syncForegroundPeers { d, addr, epoch ->
                assertEquals(cfg.connectionEpoch, epoch)
                assertEquals(d.bestLanAddr, addr)
                d.deviceId == "peer"
            })
        }
        assertEquals(snapshot, store.all)
        assertEquals(listOf(true, false), reader.getRemoteDevices().map { it.lanReachable })
        // Successful LAN exchanges do not validate server presence.
        assertEquals(listOf(false, false), reader.getRemoteDevices().map { it.online })
        now += 60_000L
        assertEquals(true, reader.getRemoteDevices().first().lanReachable)
        assertEquals(false, prefs.syncForegroundPeers { _, _, _ -> false })
        now++
        assertEquals(false, reader.getRemoteDevices().any { it.lanReachable || it.online })
    }

    @Test fun lateForegroundSuccessDoesNotUndoAProbeOrAddressOrEpochChange() {
        for (change in listOf("failed", "newAddress", "manual", "epoch")) {
            var now = 100_000L
            val prefs = AirClipPrefs(memoryStore()) { now }
            val cfg = prefs.pair("one&target_id=peer")
            val peer = prefs.getCachedDevices().single().copy(online = true, lanReachable = true,
                bestLanAddr = "first", lanCertFp = "a".repeat(64))
            prefs.saveCachedDevices(listOf(peer), cfg.connectionEpoch)
            now += 54_000L
            prefs.syncForegroundPeers { _, _, epoch ->
                when (change) {
                    "failed" -> prefs.saveCachedDevices(listOf(peer.copy(online = false, lanReachable = false,
                        bestLanAddr = "")), epoch)
                    "newAddress" -> prefs.saveCachedDevices(listOf(peer.copy(bestLanAddr = "new")), epoch)
                    "manual" -> Routes.update(prefs, "peer", LAN, "new")
                    "epoch" -> prefs.saveConfig(mapOf("disconnected" to true))
                }
                now += 500L
                true
            }
            if (change == "failed") {
                prefs.syncForegroundPeers { _, _, _ -> true }
                assertEquals(false, prefs.getRemoteDevices().single().lanReachable)
            }
            now += 59_501L
            val result = prefs.getRemoteDevices().single()
            assertEquals(change, false, result.lanReachable || result.online)
            if (change == "newAddress") assertEquals("new", result.bestLanAddr)
        }
    }

    @Test fun removeOnlyConfirmedIdAndRejectOfflineReplayAcrossReloads() {
        val store = memoryStore()
        val prefs = paired(store)
        val before = prefs.loadConfig()
        val snapshot = prefs.getCachedDevices().map { it.copy(name = "Same") }
        prefs.editDevice("other", "preserved", true)
        prefs.saveCachedDevices(snapshot, before.connectionEpoch)
        val row = prefs.managedDevices().single { it["device_id"] == "peer" }
        assertEquals(true, prefs.removeOfflineDevice("peer", row["epoch"] as Long, row["revision"] as Long))
        val worker = AirClipPrefs(store)
        val cfg = worker.loadConfig()
        assertEquals("", cfg.defaultTargetId)
        assertEquals(true, cfg.toMap()["needs_target_selection"])
        assertEquals("", cfg.manualLanAddr)
        assertEquals("", cfg.manual("peer"))
        assertEquals(before.routes["peer"]?.policy, cfg.routes["peer"]?.policy)
        assertEquals(false, worker.saveCachedDevices(snapshot.map { it.copy(online = true) },
            before.connectionEpoch, before.deviceRevision))
        repeat(3) {
            assertEquals(true, worker.saveCachedDevices(snapshot, cfg.connectionEpoch, cfg.deviceRevision))
            assertEquals("other", worker.managedDevices().single()["device_id"])
            assertEquals("preserved", worker.getRemoteDevices().single().name)
        }
        assertEquals("", worker.saveConfig(mapOf("default_target_id" to "peer")).defaultTargetId)
        assertEquals(false, worker.removeOfflineDevice("other", before.connectionEpoch, before.deviceRevision))
        val online = snapshot.single { it.deviceId == "peer" }.copy(online = true)
        worker.saveCachedDevices(listOf(online), cfg.connectionEpoch)
        val restored = worker.managedDevices().single { it["device_id"] == "peer" }
        assertEquals("", restored["alias"])
        assertEquals(true, restored["keep"]) // Offline candidates stay visible until explicitly hidden.
        assertEquals(true, worker.loadConfig().needsTargetSelection)
        val chosen = worker.saveConfig(mapOf("default_target_id" to "other"))
        assertEquals(false, chosen.needsTargetSelection)
        assertEquals("other", chosen.defaultTargetId)
    }

    @Test fun removeChecksLivePresenceAndDoesNotRenewOrExpireOtherDevices() {
        var now = 100_000L
        val prefs = AirClipPrefs(memoryStore()) { now }
        val cfg = prefs.pair("one&target_id=peer&lan=manual")
        val peer = prefs.getCachedDevices().single().copy(lanReachable = true, bestLanAddr = "manual")
        val other = peer.copy(deviceId = "other", online = true, lanReachable = false)
        prefs.saveCachedDevices(listOf(peer, other, other.copy(deviceId = "expired")), cfg.connectionEpoch)
        fun remove(id: String) = prefs.removeOfflineDevice(id, cfg.connectionEpoch, cfg.deviceRevision)
        for (id in listOf("", "phone", "unknown", "peer", "other")) assertEquals(false, remove(id))
        now += 55_000L
        prefs.syncForegroundPeers { d, _, _ -> d.deviceId == "peer" }
        now += 6_000L
        assertEquals(false, remove("peer"))
        assertEquals(true, remove("other"))
        assertEquals(true, prefs.managedDevices().single { it["device_id"] == "peer" }["lan_reachable"])
        assertEquals(false, prefs.managedDevices().single { it["device_id"] == "expired" }["online"])
        assertEquals("", prefs.loadConfig().manualLanAddr)
        assertEquals(listOf("manual"), prefs.getCachedDevices().single { it.deviceId == "peer" }.lanAddrs)
        assertEquals("", prefs.loadConfig().defaultTargetId)
        assertEquals(false, prefs.loadConfig().needsTargetSelection)
    }

    @Test fun freshLanOrPairingCanRestoreAndSwitchIsolatesRemoval() {
        for (mode in listOf("lan", "pair", "group", "settings")) {
            val prefs = paired()
            val old = prefs.loadConfig()
            val peer = prefs.getCachedDevices().single { it.deviceId == "peer" }
            assertEquals(true, prefs.removeOfflineDevice("peer", old.connectionEpoch, old.deviceRevision))
            val removed = prefs.loadConfig()
            when (mode) {
                "lan" -> prefs.saveCachedDevices(listOf(peer.copy(lanReachable = true)), old.connectionEpoch)
                "pair" -> prefs.pair("one&target_id=peer&lan=new")
                else -> {
                    val next = if (mode == "group") prefs.pair("two") else prefs.saveConfig(mapOf("token" to "two"))
                    prefs.saveCachedDevices(listOf(peer), next.connectionEpoch)
                    assertEquals(false, prefs.removeOfflineDevice("peer", removed.connectionEpoch, removed.deviceRevision))
                }
            }
            assertEquals(false, prefs.isRemoved("peer"))
            assertEquals(1, prefs.managedDevices().count { it["device_id"] == "peer" })
            assertEquals(mode == "lan" || mode == "pair", prefs.loadConfig().needsTargetSelection)
            if (mode == "pair") assertEquals(listOf("new"), prefs.getRemoteDevices().single { it.deviceId == "peer" }.lanAddrs)
        }
    }

    @Test fun firstMacScanSurvivesCacheReloadAndFlutterMap() {
        val mac = scan("&platform=%20MacOS%20")
        assertEquals("macos", mac.toMap()["platform"])
        assertEquals("macos", reload(mac).platform)
        assertEquals("macos", scan("&target_platform=macos").platform)
    }

    @Test fun legacyScanDefaultsOnlyForNewDeviceAndExplicitRescanCorrectsCache() {
        val legacy = scan("")
        assertEquals("windows", legacy.platform)
        val mac = scan("&platform=macos", legacy)
        assertEquals("macos", mac.platform)
        assertEquals("macos", scan("", mac).platform)
        assertEquals("macos", scan("&platform=+", mac).platform)
        assertEquals("windows", scan("&platform=windows", mac).platform)
    }

    @Test fun udpRefreshCorrectsSameIdAndKeepsOtherMetadata() {
        val cached = reload(scan(""))
        val reply = cached.copy(platform = "macos", online = true, lanAddrs = listOf("new"),
            lanCertFp = "", lastSeen = 2L)
        val corrected = reply.mergeUdp(cached)
        assertEquals("macos", corrected.toMap()["platform"])
        assertEquals("macos", reload(corrected).platform)
        assertEquals(listOf("new", "old"), corrected.lanAddrs)
        assertEquals("fixture", corrected.lanCertFp)
        assertEquals(2L, corrected.lastSeen)
        assertEquals("windows", reply.copy(platform = "windows").mergeUdp(corrected).platform)
    }

    @Test fun missingDiscoveryPlatformDoesNotUndoMacCorrection() {
        val mac = scan("&platform=macos")
        for (value in listOf(null, JSONObject.NULL, "  ", 42)) {
            val row = JSONObject().put("device_id", "peer").put("platform", value)
            val udp = mac.copy(platform = DeviceInfo.advertisedPlatform(row), online = true)
            assertEquals("macos", udp.mergeUdp(mac).platform)
            assertEquals("windows", udp.mergeUdp(null).platform)
            val server = DeviceInfo.fromJson(row, fallbackPlatform = "")
            assertEquals("macos", DeviceInfo.resolvePlatform(server.platform, mac))
            assertEquals("windows", DeviceInfo.fromJson(row).platform)
        }
    }
}
