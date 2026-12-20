package com.airclip.airclip

import android.content.SharedPreferences
import java.lang.reflect.Proxy
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test

// Exercise the production pairing and cache paths without Android storage or a device.
internal object DeviceTestStore {
    fun create(): SharedPreferences {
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
}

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

    private fun memoryStore() = DeviceTestStore.create()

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

    @Test fun dev22NameMigrationOnlyChangesExactLegacyOrBlankValues() {
        val phone = PhoneName("xiaomi", "24129PN74C")
        val legacy = "Xiaomi 24129PN74C"
        for (name in listOf(null, "  ", legacy, "小王的手机", "$legacy ", "xiaomi 24129PN74C")) {
            val store = memoryStore()
            val prefs = paired(store)
            val before = prefs.loadConfig()
            if (name != null) store.edit().putString("device_name", name).apply()
            val expected = if (name.isNullOrBlank() || name == legacy) "小米 15" else name
            assertEquals(expected, phone.read(store))
            assertEquals(expected, PhoneName("xiaomi", "24129PN74C").read(store))
            assertEquals(before, prefs.loadConfig().copy(deviceName = before.deviceName))
            assertEquals("old alias", prefs.getRemoteDevices().single { it.deviceId == "peer" }.name)
            prefs.saveConfig(mapOf("device_name" to legacy))
            assertEquals(legacy, phone.read(store))
            assertEquals(legacy, AirClipPrefs(store).loadConfig().deviceName)
        }
    }

    @Test fun dev22MarketNamesAreLocalAndConservative() {
        fun product(brand: String, model: String) = PhoneName(brand, model).read(memoryStore())
        assertEquals("小米 15", product("Xiaomi", "24129PN74C"))
        assertEquals("小米 15 Pro", product("Xiaomi", "Xiaomi 15 Pro"))
        assertEquals("小米 15", product("Xiaomi", "Xiaomi 24129PN74C"))
        assertEquals("小米手机", product("Xiaomi", "Xiaomi 24129PN74X"))
        assertEquals("小米手机", product("Xiaomi", "24129PN74X"))
        assertEquals("三星手机", product("samsung", "SM-S9210"))
        assertEquals("Pixel 9 Pro", product("google", "Pixel 9 Pro"))
        assertEquals("Android手机", product("unknown", "24129PN74C"))
        assertEquals("Android手机", product("", ""))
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
            assertEquals("other", worker.managedDevices().single { it["visible"] == true }["device_id"])
            assertEquals("peer", worker.managedDevices().single { it["removed"] == true }["device_id"])
            assertEquals("preserved", worker.getRemoteDevices().single().name)
        }
        assertEquals("", worker.saveConfig(mapOf("default_target_id" to "peer")).defaultTargetId)
        assertEquals(false, worker.removeOfflineDevice("other", before.connectionEpoch, before.deviceRevision))
        val online = snapshot.single { it.deviceId == "peer" }.copy(online = true)
        worker.saveCachedDevices(listOf(online), cfg.connectionEpoch)
        assertEquals(true, worker.isRemoved("peer"))
        assertEquals(null, worker.targetChoices().resolve("peer"))
        assertEquals(false, worker.addDevice("peer", cfg.connectionEpoch, cfg.deviceRevision, online.lanCertFp, false))
        assertEquals(true, worker.addDevice("peer", cfg.connectionEpoch, cfg.deviceRevision, online.lanCertFp, true))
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

    @Test fun dev20LanCannotRestoreButPairingCanAndSwitchIsolatesRemoval() {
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
            assertEquals(mode == "lan", prefs.isRemoved("peer"))
            assertEquals(mode == "pair", prefs.getRemoteDevices().any { it.deviceId == "peer" })
            assertEquals(1, prefs.managedDevices().count { it["device_id"] == "peer" })
            assertEquals(mode == "lan" || mode == "pair", prefs.loadConfig().needsTargetSelection)
            if (mode == "pair") assertEquals(listOf("new"), prefs.getRemoteDevices().single { it.deviceId == "peer" }.lanAddrs)
        }
    }

    @Test fun dev20UpgradeImportsEvidenceBeforeRefreshAndPreservesDeletedLegacyIds() {
        val store = memoryStore()
        val offline = scan("").copy(deviceId = "old", lastSeen = 987654321L, bestLanAddr = "cached")
        val data = org.json.JSONArray()
        for (id in listOf("old", "paired", "online", "lan", "removed", "hidden")) {
            data.put(offline.copy(deviceId = id, online = id == "online" || id == "removed",
                lanReachable = id == "lan").toJson())
        }
        store.edit().putString("token", "one").putString("cached_devices_json", data.toString())
            .putBoolean("keep_paired", true).putBoolean("keep_hidden", false)
            .putBoolean("removed_device_removed", true).putBoolean("removed_device_gone", true)
            .putString("default_target_id", "removed").putString("pull_source_id", "removed")
            .putString("pull_source_self", "phone").putString("pull_source_fp", offline.lanCertFp).apply()
        val prefs = AirClipPrefs(store)
        assertEquals(true, prefs.saveCachedDevices(emptyList(), 0L, 0L))
        val reopened = AirClipPrefs(store)
        assertEquals(setOf("paired", "online", "lan"), reopened.targetChoices().devices.map { it.deviceId }.toSet())
        assertEquals(setOf("removed", "gone"), reopened.managedDevices().filter { it["removed"] == true }
            .map { it["device_id"] }.toSet())
        assertEquals("", reopened.loadConfig().defaultTargetId)
        assertEquals(true, reopened.loadConfig().needsTargetSelection)
        assertEquals("", reopened.targetChoices().defaultPullSourceId)
        assertEquals(true, reopened.addDevice("gone", 0L, 0L, "", true))
        val restored = reopened.getRemoteDevices().single { it.deviceId == "gone" }
        assertEquals(0L, restored.lastSeen)
        assertEquals(false, restored.online || restored.lanReachable)
        assertEquals(false, store.all.keys.any { it.startsWith("removed_device_") || it.startsWith("keep_") })
    }

    @Test fun dev20PairPlusFourOldOfflineIdsAndSignedDiscovery() {
        val store = memoryStore()
        val prefs = AirClipPrefs(store)
        val cfg = prefs.pair("one&target_id=pc&target_name=Same")
        val old = (1..4).map { DeviceInfo("and-$it-123456", "Same", "android", false, emptyList(), "fp$it", 500L) }
        fun ids() = prefs.pullRows().map { it["device_id"] }
        assertEquals(true, prefs.saveCachedDevices(old, cfg.connectionEpoch))
        assertEquals(listOf("pc"), ids())
        assertEquals("pc", prefs.targetChoices().resolve()?.id)
        assertEquals("pc", prefs.targetChoices().pullSource()?.deviceId)
        assertEquals(4, prefs.managedDevices().count { it["visible"] == false })
        val first = old.first().deviceId
        assertEquals("", prefs.saveConfig(mapOf("default_target_id" to first)).defaultTargetId)
        assertEquals(false, prefs.addDevice("123456", cfg.connectionEpoch, cfg.deviceRevision, "fp1", false))
        assertEquals(false, prefs.addDevice(first, cfg.connectionEpoch, cfg.deviceRevision, "fp2", false))
        assertEquals(true, prefs.addDevice(first, cfg.connectionEpoch, cfg.deviceRevision, "fp1", false))
        assertEquals(false, prefs.addDevice(old[1].deviceId, cfg.connectionEpoch, cfg.deviceRevision, "fp2", false))
        assertEquals(null, prefs.targetChoices().resolve())
        assertEquals(null, prefs.targetChoices().pullSource())
        val next = prefs.loadConfig()
        val update = listOf(old[1].copy(online = true), old[2].copy(lanReachable = true), old[3])
        prefs.saveCachedDevices(update, next.connectionEpoch, next.deviceRevision, setOf(old[3].deviceId))
        prefs.saveCachedDevices(emptyList(), next.connectionEpoch)
        val reopened = AirClipPrefs(store)
        assertEquals(old.map { it.deviceId }.toSet() + "pc", reopened.getRemoteDevices().map { it.deviceId }.toSet())
        assertEquals(false, reopened.getRemoteDevices().any { it.online || it.lanReachable })
    }

    @Test fun dev20ReturnToGroupKeepsRemovalAndRejectsStaleMutations() {
        val store = memoryStore()
        val prefs = paired(store)
        val old = prefs.loadConfig()
        val peer = prefs.getRemoteDevices().single { it.deviceId == "peer" }
        assertEquals(true, prefs.savePullSource(requireNotNull(prefs.targetChoices().resolve("peer")), true))
        assertEquals(true, prefs.removeOfflineDevice("peer", old.connectionEpoch, old.deviceRevision))
        val removed = prefs.loadConfig()
        prefs.pair("two&target_id=peer")
        assertEquals("peer", prefs.targetChoices().resolve()?.id)
        assertEquals(false, prefs.editDevice("peer", "stale", true, old.connectionEpoch, old.deviceRevision))
        assertEquals("", prefs.saveConfig(mapOf("default_target_id" to "peer", "epoch" to old.connectionEpoch,
            "revision" to old.deviceRevision, "lan_cert_fp" to "")).defaultTargetId)
        prefs.saveConfig(mapOf("token" to "one"))
        prefs.saveConfig(mapOf("disconnected" to true))
        val cfg = prefs.saveConfig(mapOf("disconnected" to false))
        val worker = AirClipPrefs(store)
        worker.saveCachedDevices(listOf(peer.copy(online = true)), cfg.connectionEpoch)
        assertEquals(true, worker.isRemoved("peer"))
        assertEquals(emptyList<Any>(), worker.pullRows())
        assertEquals(false, worker.addDevice("peer", removed.connectionEpoch, removed.deviceRevision, "abcd", true))
        assertEquals(true, worker.addDevice("peer", cfg.connectionEpoch, cfg.deviceRevision, "abcd", true))
        assertEquals("", worker.targetChoices().defaultPullSourceId)
        assertEquals("", worker.loadConfig().defaultTargetId)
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

    @Test fun dev21PublicPresenceRequiresAnExplicitUniqueBoolean() {
        val rows = DeviceInfo.serverDevices(JSONArray("""[
            {"device_id":"a","online":false,"public_online":true,"lan_latency_ms":86,"lan_reachable":true},
            {"device_id":"b","online":true}, {"device_id":"c","public_online":true},
            {"device_id":"d","online":"false"}, {"device_id":"e","online":true},
            {"device_id":"e","online":false}
        ]"""))
        assertEquals(listOf(false, true, null, null, null, null), rows.map { reload(it).toMap()["public_online"] })
        assertEquals(-1L, rows.first().lanLatencyMs)
        assertEquals(false, rows.first().lanReachable)
        val udp = rows.first().copy(online = true).mergeUdp(rows.first())
        assertEquals(true, udp.online)
        assertEquals(false, udp.publicOnline)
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
