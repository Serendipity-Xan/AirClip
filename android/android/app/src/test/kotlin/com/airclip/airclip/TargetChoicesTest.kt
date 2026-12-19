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

    @Test fun dev18StaleBindingAndRevokedRouteAreRejected() {
        scan("one")
        val c = scan("two")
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
