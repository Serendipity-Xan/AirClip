package com.airclip.airclip

import android.content.SharedPreferences
import java.lang.reflect.Proxy
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TargetChoicesTest {
    private val prefs = AirClipPrefs(store())
    private fun scan(id: String, group: String = "synthetic") = prefs.applyPairing(
        requireNotNull(PairingPayload.parse("airclip://pair?token=$group&target_id=$id&target_name=Same"))
    )

    @Test fun clipboardRejectsPairingMaterialAndEmptyText() {
        assertFalse(sendableClipText("airclip://pair?token=other", "synthetic"))
        assertFalse(sendableClipText("private synthetic", "synthetic"))
        assertFalse(sendableClipText("  ", "synthetic"))
        assertTrue(sendableClipText("  示例\n第二行", "synthetic"))
    }

    @Test fun noTargetOrUnknownExplicitIdNeverFallsBack() {
        assertNull(prefs.targetChoices().resolve())
        val cfg = scan("one")
        assertEquals("", cfg.defaultTargetId)
        val targets = prefs.targetChoices()
        assertEquals("one", targets.resolve()?.id)
        assertNull(targets.resolve("unknown"))
        assertNull(targets.resolve(cfg.deviceId))
    }

    @Test fun scanAndSingleUseChoiceDoNotMovePinEvenWithLegacyAskOff() {
        scan("one")
        prefs.saveConfig(mapOf("default_target_id" to "one", "ask_when_multiple" to false))
        scan("two")
        val cfg = scan("two")
        val devices = prefs.getCachedDevices().map { it.copy(online = it.deviceId == "two") }
        prefs.saveCachedDevices(devices, cfg.connectionEpoch)
        val targets = prefs.targetChoices()
        assertEquals(listOf("one", "two"), targets.devices.map { it.deviceId })
        assertNull(targets.resolve())
        assertTrue(prefs.confirmTarget(requireNotNull(targets.resolve("two"))))
        assertEquals("one", prefs.loadConfig().defaultTargetId)
        assertNull(prefs.targetChoices().resolve())
        assertEquals("one", targets.resolve("one")?.id)
    }

    @Test fun removalNeedsExactlyOneConfirmationAndRescanCannotConsumeIt() {
        scan("one")
        scan("two")
        val cfg = prefs.saveConfig(mapOf("default_target_id" to "one"))
        val stale = requireNotNull(prefs.targetChoices().resolve("one"))
        assertTrue(prefs.removeOfflineDevice("one", cfg.connectionEpoch, cfg.deviceRevision))
        assertFalse(prefs.confirmTarget(stale))
        scan("two")
        val after = prefs.targetChoices()
        assertNull(after.resolve())
        assertTrue(after.config.needsTargetSelection)
        assertTrue(prefs.confirmTarget(requireNotNull(after.resolve("two"))))
        assertEquals("two", prefs.targetChoices().resolve()?.id)
        assertEquals("", prefs.loadConfig().defaultTargetId)
    }

    @Test fun hiddenPeerAndSameIdInAnotherGroupInvalidateOldDialog() {
        scan("one")
        scan("two")
        val targets = prefs.targetChoices()
        val one = requireNotNull(targets.resolve("one"))
        val two = requireNotNull(targets.resolve("two"))
        prefs.editDevice("one", "", false)
        assertFalse(prefs.confirmTarget(one))
        scan("two", "different")
        assertFalse(prefs.confirmTarget(two))
    }

    @Test fun refreshMayChangePresenceAndOrderButNotIdentity() {
        scan("one")
        val cfg = scan("two")
        val target = requireNotNull(prefs.targetChoices().resolve("one"))
        val rows = prefs.getCachedDevices().reversed().map { it.copy(online = true) }
        prefs.saveCachedDevices(rows, cfg.connectionEpoch)
        assertTrue(prefs.confirmTarget(target))
        prefs.saveCachedDevices(rows.map { it.copy(lanCertFp = "new") }, cfg.connectionEpoch)
        assertFalse(prefs.confirmTarget(target))
    }

    @Test fun dev18PullDefaultIsLocalAndIndependentOfPinAndSendConfirmation() {
        val storage = store()
        val local = AirClipPrefs(storage)
        val cfg = local.saveConfig(mapOf("token" to "one", "default_target_id" to "old"))
        val a = DeviceInfo("A-000001", "Same", "windows", false, emptyList(), "a".repeat(64), 1L)
        val b = a.copy(deviceId = "B-000001", online = true)
        local.saveCachedDevices(listOf(a, b), cfg.connectionEpoch)
        assertNull(local.targetChoices().resolve(a.deviceId))
        assertTrue(local.addDevice(a.deviceId, cfg.connectionEpoch, cfg.deviceRevision, a.lanCertFp, false))
        local.saveConfig(mapOf("default_target_id" to b.deviceId))
        assertNull(local.targetChoices().pullSource())
        val chosen = requireNotNull(local.targetChoices().resolve(a.deviceId))
        assertTrue(local.savePullSource(chosen, true))
        val reopened = AirClipPrefs(storage)
        assertEquals(a.deviceId, reopened.targetChoices().pullSource()?.deviceId)
        assertEquals(b.deviceId, reopened.loadConfig().defaultTargetId)
        assertEquals(a.deviceId, reopened.pullRows().single { it["default_pull_source"] == true }["device_id"])
        assertEquals(b.deviceId, reopened.targetChoices().resolve(b.deviceId)?.id)
        assertEquals(a.deviceId, reopened.targetChoices().defaultPullSourceId)
        assertTrue(reopened.savePullSource(chosen, false))
        assertNull(reopened.targetChoices().pullSource())
        assertTrue(reopened.savePullSource(chosen, true))
        reopened.saveCachedDevices(listOf(a.copy(lanCertFp = "b".repeat(64)), b), cfg.connectionEpoch)
        assertFalse(reopened.savePullSource(chosen, true))
        reopened.saveCachedDevices(listOf(a, b), cfg.connectionEpoch)
        assertNull(reopened.targetChoices().pullSource())
    }

    @Test fun dev18HiddenRemovedOrRepairedSourceCannotReturnAsDefault() {
        for (hide in listOf(true, false)) {
            scan("one")
            scan("two")
            val cfg = prefs.saveConfig(mapOf("default_target_id" to "one"))
            val one = requireNotNull(prefs.targetChoices().resolve("one"))
            assertTrue(prefs.savePullSource(one, true))
            if (hide) prefs.editDevice("one", "", false)
            else assertTrue(prefs.removeOfflineDevice("one", cfg.connectionEpoch, cfg.deviceRevision))
            assertTrue(prefs.loadConfig().needsTargetSelection)
            assertEquals("two", prefs.targetChoices().pullSource()?.deviceId)
            assertEquals("", prefs.targetChoices().defaultPullSourceId)
            assertFalse(prefs.savePullSource(one, true))
            prefs.editDevice("one", "", true)
            scan("one")
            assertNull(prefs.targetChoices().pullSource())
            val newOne = requireNotNull(prefs.targetChoices().resolve("one"))
            assertTrue(prefs.savePullSource(newOne, true))
            scan("one", "different")
            assertFalse(prefs.savePullSource(newOne, true))
            assertEquals("", prefs.targetChoices().defaultPullSourceId)
        }
    }

    @Test fun dev20PresenceChangeCannotReplaceExplicitSelectionOrRestoreRemovedDefault() {
        scan("A-123456")
        val cfg = scan("B-123456")
        val choices = prefs.targetChoices()
        val a = requireNotNull(choices.resolve("A-123456"))
        val b = requireNotNull(choices.resolve("B-123456"))
        assertTrue(prefs.savePullSource(a, true))
        val rows = prefs.getCachedDevices().map { it.copy(online = it.deviceId == a.id) }
        prefs.saveCachedDevices(rows, cfg.connectionEpoch)
        assertTrue(prefs.targetChoices().accepts(b))
        assertEquals(a.id, prefs.targetChoices().defaultPullSourceId)
        prefs.saveCachedDevices(emptyList(), cfg.connectionEpoch)
        assertTrue(prefs.removeOfflineDevice(a.id, cfg.connectionEpoch, cfg.deviceRevision))
        val remaining = requireNotNull(prefs.targetChoices().resolve(b.id))
        prefs.saveCachedDevices(rows, cfg.connectionEpoch)
        assertTrue(prefs.targetChoices().accepts(remaining))
        assertEquals(b.id, prefs.targetChoices().pullSource()?.deviceId)
        assertEquals("", prefs.targetChoices().defaultPullSourceId)
        assertFalse(prefs.savePullSource(a, true))
        assertNull(prefs.targetChoices().resolve(a.id))
    }

    @Test fun dev18StaleBindingAndRevokedRouteAreRejected() {
        scan("one")
        scan("two")
        val c = prefs.saveConfig(mapOf("server_url" to "https://example.invalid"))
        val args = mapOf("target_device_id" to "one", "epoch" to c.connectionEpoch,
            "revision" to c.deviceRevision, "lan_cert_fp" to "")
        val choices = prefs.targetChoices()
        val one = requireNotNull(choices.boundPull(args))
        assertNull(choices.boundPull(args + ("automatic" to true)))
        assertNull(choices.boundPull(args + ("lan_cert_fp" to "other")))
        assertNull(choices.boundPull(args + ("revision" to 99)))
        assertNull(choices.boundPull(args + ("epoch" to 99)))
        assertNull(choices.boundPull(args + ("target_device_id" to " one")))
        Routes.update(prefs, "one", DIRECT, "")
        assertFalse(prefs.savePullSource(one, true))
        Routes.update(prefs, "one", LAN, "")
        prefs.noteUnsupportedPull(one)
        assertFalse(prefs.savePullSource(one, true))
    }

    @Test fun dev18RecheckOnlyTheSpecifiedDeviceAndDropLateResults() {
        scan("one")
        val cfg = scan("two")
        val rows = prefs.getCachedDevices().map { it.copy(lanCertFp = "a".repeat(64),
            lanAddrs = listOf("192.168.1.10:18443")) }
        prefs.saveCachedDevices(rows, cfg.connectionEpoch)
        val peer = rows.single { it.deviceId == "one" }
        val fresh = peer.copy(lanAddrs = listOf("192.168.1.20:18443"))
        val calls = mutableListOf<String>()
        val time = java.util.concurrent.atomic.AtomicLong()
        var late = true
        val fake = PullPreflight.Metadata(
            discover = { _, _ -> listOf(fresh, rows.single { it.deviceId == "two" }) },
            roster = { _, _ -> error("LAN only") },
            ping = { addresses, fp, _, id, _ ->
                calls.add("$id/${addresses.single()}")
                check(fp == peer.lanCertFp)
                if (addresses != fresh.lanAddrs) null else {
                    if (late) time.addAndGet(1_000_000_000L)
                    LanProbeResult(addresses.single(), 3, id, "Same")
                }
            }
        )
        fun runCheck() = PullPreflight.check(prefs, prefs.targetChoices(), listOf(peer),
            PullPreflight.Budget(time::get), false, fake)
        assertTrue(runCheck().isEmpty())
        assertFalse(prefs.getRemoteDevices().any { it.lanReachable })
        late = false
        assertEquals(fresh.lanAddrs.single(), runCheck().single().probe?.addr)
        assertEquals(listOf("one/192.168.1.10:18443", "one/192.168.1.20:18443").let { it + it }, calls)
        assertEquals("one", prefs.getRemoteDevices().single { it.lanReachable }.deviceId)
    }

    @Test fun dev24OnlyUsableHttpBasesCanEnablePublicRoutes() {
        scan("one")
        for (good in listOf("https://example.invalid", "http://127.0.0.1:8080/airclip/",
            "HTTPS://[::1]:65535/reverse/proxy", "https://example.invalid:1/path%20ok")) {
            val cfg = prefs.saveConfig(mapOf("server_url" to good))
            assertTrue(good, cfg.hasServerUrl)
            assertEquals(good.trimEnd('/'), cfg.normalizedServerUrl())
            Routes.update(prefs, "one", DIRECT, "")
        }
        for (bad in listOf("https://", "https:///missing", "example.invalid", "https:host", "ftp://host",
            "https://a:0", "https://a:65536", "https://a:+1", "https://a:", "https://user@host",
            "https://@host", "https://host/path?", "https://host/path#", "http://bad host")) {
            val cfg = prefs.saveConfig(mapOf("server_url" to bad))
            assertEquals(bad, cfg.serverUrl)
            assertFalse(bad, cfg.hasServerUrl)
            assertEquals(false, cfg.toMap()["server_url_valid"])
            assertEquals("", cfg.normalizedServerUrl())
            assertEquals(DIRECT, cfg.configuredMask("one"))
            assertEquals(0, cfg.allowed("one"))
            assertTrue(runCatching { Routes.update(prefs, "one", LAN or DIRECT, "") }.isFailure)
        }
        val payload = requireNotNull(PairingPayload.parse("airclip://pair?url=https%3A%2F%2F&token=synthetic&target_id=one"))
        val paired = prefs.applyPairing(payload)
        assertEquals("https://", paired.serverUrl)
        assertFalse(paired.effectiveVpsEnabled)
        assertEquals(0, paired.allowed("one"))
    }

    @Test fun dev24PublicMasksRequireServerAndNeverReviveAnActiveBatchWhenBlocked() {
        val noServer = scan("one")
        val url = "https://example.invalid"
        fun checkDenied() {
            val old = prefs.loadConfig().routes
            for (bits in 0..8) if (bits != LAN) {
                assertTrue(runCatching { Routes.update(prefs, "one", bits, "bad") }.isFailure)
                assertEquals(old, prefs.loadConfig().routes)
            }
        }
        assertEquals(LAN, noServer.allowed("one"))
        checkDenied()
        prefs.saveConfig(mapOf("server_url" to url))
        Routes.update(prefs, "one", DIRECT, "")
        val live = prefs.loadConfig()
        assertTrue(Routes.accept(live, "one", "dev24", 2, DIRECT))
        assertFalse(Routes.accept(live.copy(serverUrl = ""), "one", "dev24", 2, DIRECT))
        assertFalse(Routes.accept(live.copy(disconnected = true), "one", "dev24", 2, DIRECT))
        val off = prefs.saveConfig(mapOf("disconnected" to true))
        assertEquals(DIRECT, off.configuredMask("one"))
        assertEquals(0, off.allowed("one"))
        checkDenied()
        assertEquals(DIRECT, prefs.saveConfig(mapOf("disconnected" to false)).allowed("one"))
        assertEquals(0, prefs.saveConfig(mapOf("server_url" to "")).allowed("one"))
        checkDenied()
        assertEquals(DIRECT, prefs.saveConfig(mapOf("server_url" to url)).allowed("one"))
    }

    @Test fun dev24LegacyDefaultsAndPairMasksSurviveAddressAliasAndRestart() {
        val storage = store()
        val local = AirClipPrefs(storage)
        val payload = requireNotNull(PairingPayload.parse("airclip://pair?token=group&target_id=desk"))
        local.applyPairing(payload)
        local.saveConfig(mapOf("allow_lan" to false))
        assertEquals(0, local.applyPairing(payload).allowed("desk"))
        val legacy = """{"desk":{"mask":3,"edit":2}}"""
        storage.edit().putString("pair_routes", legacy).commit()
        val row = requireNotNull(local.loadConfig().routes["desk"])
        assertEquals(DIRECT, row.edit)
        val conflict = row.copy(conflict = RoutePolicy(7, 0, 1, 1, "desk"))
        local.saveRoutes(mapOf("desk" to conflict))
        assertTrue(local.editDevice("desk", "本机别名", true))
        val address = "10.0.0.2:18443"
        Routes.update(local, "desk", null, address)
        val reopened = AirClipPrefs(storage)
        assertEquals(conflict.copy(address = address), reopened.loadConfig().routes["desk"])
        assertEquals(0, reopened.loadConfig().allowed("desk"))
        assertEquals(DIRECT, reopened.saveConfig(mapOf("server_url" to "https://example.invalid")).allowed("desk"))
        assertEquals(DIRECT or RELAY, reopened.loadConfig().configuredMask("other"))
    }

    @Test fun dev24SaveBindsGroupPolicyAddressAndCertificateButNotPresence() {
        scan("one")
        val cfg = scan("two")
        fun binding(): String {
            val choices = prefs.targetChoices()
            return Routes.binding(choices.config, "one", requireNotNull(choices.resolve("one")).fingerprint)
        }
        fun reject(stale: String?) {
            val before = prefs.loadConfig().routes
            assertTrue(runCatching { Routes.updateBound(prefs, "one", stale, LAN, "bad") }.isFailure)
            assertEquals(before, prefs.loadConfig().routes)
        }
        val first = binding()
        val rows = prefs.getCachedDevices().reversed().map { it.copy(online = true) }
        prefs.saveCachedDevices(rows, cfg.connectionEpoch)
        Routes.updateBound(prefs, "one", first, null, "10.0.0.2:18443")
        assertNull(prefs.loadConfig().routes["one"]?.policy)
        reject(null)
        reject(first)
        val beforePolicy = binding()
        Routes.update(prefs, "one", LAN, "10.0.0.2:18443")
        reject(beforePolicy)
        val beforeCert = binding()
        prefs.saveCachedDevices(rows.map { it.copy(lanCertFp = "f".repeat(64)) }, cfg.connectionEpoch)
        reject(beforeCert)
        val beforeServer = binding()
        prefs.saveConfig(mapOf("server_url" to "https://example.invalid"))
        prefs.saveConfig(mapOf("server_url" to ""))
        reject(beforeServer)
        val beforeGroup = binding()
        scan("one", "other")
        reject(beforeGroup)
        assertTrue(prefs.loadConfig().routes.isEmpty())
    }

    // Self-contained synthetic SharedPreferences; no Android storage or clipboard.
    private fun store(): SharedPreferences {
        val data = mutableMapOf<String, Any?>("device_id" to "phone", "ask_when_multiple" to false)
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
