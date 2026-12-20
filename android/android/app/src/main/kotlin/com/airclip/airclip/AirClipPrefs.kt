package com.airclip.airclip

import android.app.ActivityManager
import android.content.Context
import android.content.SharedPreferences
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import java.io.File
import org.json.JSONArray
import java.security.SecureRandom

class AirClipPrefs private constructor(
    private val prefs: SharedPreferences,
    private val nowMs: () -> Long,
    private val app: Context?
) {
    internal constructor(prefs: SharedPreferences, nowMs: () -> Long = System::currentTimeMillis) :
        this(prefs, nowMs, null)

    constructor(context: Context) : this(
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
        System::currentTimeMillis, context.applicationContext
    )

    // Route updates hold this same monitor across loadConfig() and saveRoutes().
    fun loadConfig(): AirClipConfig = synchronized(Routes) {
        val deviceId = prefs.getString(KEY_DEVICE_ID, "")?.trim().orEmpty().ifEmpty {
            generateAndroidDeviceId().also { prefs.edit().putString(KEY_DEVICE_ID, it).apply() }
        }
        val deviceName = phoneName.read(prefs)

        val rawAllowLan = prefs.getBoolean(KEY_ALLOW_LAN, true)
        val rawAllowVps = prefs.getBoolean(KEY_ALLOW_VPS, true)

        val cfg = AirClipConfig(
            deviceId = deviceId,
            deviceName = deviceName,
            serverUrl = storedServerUrl(prefs.getString(KEY_SERVER_URL, "")),
            token = prefs.getString(KEY_TOKEN, "")?.trim().orEmpty(),
            manualLanAddr = prefs.getString(KEY_MANUAL_LAN_ADDR, "")?.trim().orEmpty(),
            defaultTargetId = prefs.getString(KEY_DEFAULT_TARGET_ID, "")?.trim().orEmpty().takeUnless { it == deviceId }.orEmpty(),
            askWhenMultiple = true, // Legacy bridge field; multiple targets always require a choice.
            lanProbeTimeoutMs = prefs.getInt(KEY_LAN_PROBE_TIMEOUT_MS, 300).coerceIn(100, 3000),
            excludeFromRecents = prefs.getBoolean(KEY_EXCLUDE_FROM_RECENTS, false),
            themeMode = prefs.getString(KEY_THEME_MODE, "system") ?: "system",
            seedColor = prefs.getInt(KEY_SEED_COLOR, DEFAULT_SEED_COLOR),
            autoSyncClipboardOnResume = prefs.getBoolean(KEY_AUTO_SYNC_CLIPBOARD_ON_RESUME, true),
            receiverAutoSleepMinutes = prefs.getInt(KEY_RECEIVER_AUTO_SLEEP_MINUTES, 0)
                .let { if (it in setOf(0, 15, 30)) it else 0 },
            clipboardSyncEnabled = prefs.getBoolean(KEY_CLIPBOARD_SYNC_ENABLED, false),
            relayMaxThreads = prefs.getInt(KEY_RELAY_MAX_THREADS, AirClipNet.MULTIPART_DEFAULT_WORKERS)
                .coerceIn(AirClipNet.MULTIPART_MIN_WORKERS, AirClipNet.MULTIPART_MAX_WORKERS),
            allowLan = rawAllowLan,
            allowVps = rawAllowVps,
            routes = Routes.decode(prefs.getString("pair_routes", null), deviceId),
            disconnected = prefs.getBoolean("disconnected",false),
            connectionEpoch = prefs.getLong(KEY_EPOCH, 0L),
            deviceRevision = prefs.getLong(KEY_DEVICE_REVISION, 0L),
            needsTargetSelection = prefs.getBoolean(KEY_NEEDS_TARGET, false)
        )
        local.migrate(cfg, ::readCachedDevices, pullSources)
        if (cfg.defaultTargetId.isNotEmpty() && local.removed(cfg.token, cfg.defaultTargetId)) {
            cfg.copy(defaultTargetId = "", manualLanAddr = "", needsTargetSelection = true)
        } else cfg
    }

    private fun encodeRoutes(routes: Map<String, PairRoute>): String {
        val data = org.json.JSONObject()
        routes.forEach { (id, row) -> data.put(id, row.json()) }
        return data.toString()
    }

    fun saveRoutes(routes: Map<String, PairRoute>) {
        check(prefs.edit().putString("pair_routes", encodeRoutes(routes)).commit())
    }

    private val local = LocalDeviceList(prefs)
    private val pullSources = PullSources(prefs, local)

    internal fun isRemoved(id: String) = synchronized(Routes) {
        val token = if (local.migrated) prefs.getString(KEY_TOKEN, "")?.trim().orEmpty() else loadConfig().token
        local.removed(token, id)
    }

    internal fun savePullSource(choice: TargetChoice, enabled: Boolean): Boolean = synchronized(Routes) {
        pullSources.save(targetChoices(), choice, enabled)
    }

    internal fun notePullProbe(choice: TargetChoice, manual: String, probe: LanProbeResult?, online: Boolean?) = synchronized(Routes) {
        val current = targetChoices()
        if (!current.accepts(choice) || current.config.manual(choice.id) != manual ||
            (probe != null && probe.deviceId != choice.id)) return@synchronized
        val checks = lanChecks?.takeIf { it.store === prefs && it.epoch == choice.epoch }
            ?: LanChecks(prefs, choice.epoch).also { lanChecks = it }
        checks.pulls[choice.id] = PullObservation(choice, manual, probe, online, nowMs())
    }

    internal fun pullRows() = synchronized(Routes) {
        val choices = targetChoices()
        choices.devices.map { it.toMap() + pullSources.fields(choices.config, it) }
    }

    private fun clearGroup(editor: SharedPreferences.Editor) {
        pullSources.clear(editor)
        editor.remove(KEY_CACHED_DEVICES).remove("peers_updated").remove("pair_routes")
            .remove(KEY_MANUAL_LAN_ADDR).remove(KEY_DEFAULT_TARGET_ID).remove(KEY_NEEDS_TARGET)
        for (key in prefs.all.keys) {
            if (key.startsWith("alias_") || key.startsWith(KEY_MANAGED_ROW)) editor.remove(key)
        }
    }

    fun saveConfig(updates: Map<String, Any?>): AirClipConfig = synchronized(Routes) {
        val current = loadConfig()
        val editor = prefs.edit()
        val disconnected = updates["disconnected"] as? Boolean ?: current.disconnected
        editor.putBoolean("disconnected", disconnected)
        val tokenChanged = updates.containsKey("token") && (updates["token"] as? String)?.trim().orEmpty() != current.token
        if (tokenChanged) clearGroup(editor)
        val nextUrl = if (updates.containsKey("server_url")) storedServerUrl(updates["server_url"] as? String) else current.serverUrl
        val changed = disconnected != current.disconnected || tokenChanged || nextUrl != current.serverUrl
        if (changed) editor.putLong(KEY_EPOCH, current.connectionEpoch + 1)
        if (updates.containsKey("device_name")) {
            val v = (updates["device_name"] as? String)?.trim().orEmpty()
            if (v.isNotEmpty()) phoneName.saveCustom(editor, v)
        }
        if (updates.containsKey("server_url")) {
            editor.putString(KEY_SERVER_URL, nextUrl)
        }
        if (updates.containsKey("token")) {
            val v = (updates["token"] as? String)?.trim().orEmpty()
            editor.putString(KEY_TOKEN, v)
        }
        if (updates.containsKey("manual_lan_addr")) {
            val v = (updates["manual_lan_addr"] as? String)?.trim().orEmpty()
            // The settings form also submits unchanged fields from the previous group.
            if (!tokenChanged) editor.putString(KEY_MANUAL_LAN_ADDR, v)
        }
        if (updates.containsKey("default_target_id")) {
            val v = updates["default_target_id"] as? String
            val bound = !updates.containsKey("epoch") ||
                (updates["epoch"] as? Number)?.toLong() == current.connectionEpoch &&
                (updates["revision"] as? Number)?.toLong() == current.deviceRevision
            val valid = v != null && (v.isEmpty() || getRemoteDevices().any { peer ->
                peer.deviceId == v && (!updates.containsKey("lan_cert_fp") || updates["lan_cert_fp"] == peer.lanCertFp)
            })
            if (!tokenChanged && bound && valid) {
                editor.putString(KEY_DEFAULT_TARGET_ID, v)
                if (v.isNotEmpty()) {
                    local.add(editor, current.token, v)
                    editor.remove(KEY_NEEDS_TARGET)
                }
            }
        }
        if (updates.containsKey("lan_probe_timeout_ms")) {
            val raw = updates["lan_probe_timeout_ms"]
            val v = when (raw) {
                is Number -> raw.toInt()
                is String -> raw.toIntOrNull()
                else -> null
            }
            if (v != null) {
                editor.putInt(KEY_LAN_PROBE_TIMEOUT_MS, v.coerceIn(100, 3000))
            }
        }
        if (updates.containsKey("exclude_from_recents")) {
            (updates["exclude_from_recents"] as? Boolean)?.let {
                editor.putBoolean(KEY_EXCLUDE_FROM_RECENTS, it)
            }
        }
        if (updates.containsKey("theme_mode")) {
            val v = (updates["theme_mode"] as? String)?.trim().orEmpty()
            if (v in setOf("system", "light", "dark")) {
                editor.putString(KEY_THEME_MODE, v)
            }
        }
        if (updates.containsKey("seed_color")) {
            val raw = updates["seed_color"]
            val v = when (raw) {
                is Number -> raw.toInt()
                else -> null
            }
            if (v != null) {
                editor.putInt(KEY_SEED_COLOR, v)
            }
        }
        if (updates.containsKey("auto_sync_clipboard_on_resume")) {
            (updates["auto_sync_clipboard_on_resume"] as? Boolean)?.let {
                editor.putBoolean(KEY_AUTO_SYNC_CLIPBOARD_ON_RESUME, it)
            }
        }
        if (updates.containsKey("receiver_auto_sleep_minutes")) {
            val raw = updates["receiver_auto_sleep_minutes"]
            val v = when (raw) {
                is Number -> raw.toInt()
                is String -> raw.toIntOrNull()
                else -> null
            }
            if (v != null && v in setOf(0, 15, 30)) {
                editor.putInt(KEY_RECEIVER_AUTO_SLEEP_MINUTES, v)
            }
        }
        if (updates.containsKey("clipboard_sync_enabled")) {
            (updates["clipboard_sync_enabled"] as? Boolean)?.let {
                editor.putBoolean(KEY_CLIPBOARD_SYNC_ENABLED, it)
            }
        }
        if (updates.containsKey("relay_max_threads")) {
            val raw = updates["relay_max_threads"]
            val v = when (raw) {
                is Number -> raw.toInt()
                is String -> raw.toIntOrNull()
                else -> null
            }
            if (v != null) {
                editor.putInt(
                    KEY_RELAY_MAX_THREADS,
                    v.coerceIn(AirClipNet.MULTIPART_MIN_WORKERS, AirClipNet.MULTIPART_MAX_WORKERS)
                )
            }
        }
        if (updates.containsKey("allow_lan") || updates.containsKey("allow_vps")) {
            val nextAllowLan = (updates["allow_lan"] as? Boolean) ?: current.allowLan
            val nextAllowVps = (updates["allow_vps"] as? Boolean) ?: current.allowVps
            // Legacy clients can only turn public defaults on with a usable server.
            val permitPublic = current.allowVps || (!disconnected && validServerBase(nextUrl))
            editor.putBoolean(KEY_ALLOW_LAN, nextAllowLan)
            editor.putBoolean(KEY_ALLOW_VPS, nextAllowVps && permitPublic)
        }
        editor.apply()
        loadConfig()
    }

    fun setClipboardSyncEnabled(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_CLIPBOARD_SYNC_ENABLED, enabled).apply()
    }

    fun isClipboardSyncEnabled(): Boolean = prefs.getBoolean(KEY_CLIPBOARD_SYNC_ENABLED, false)

    fun getLastSyncedClipHash(): String = prefs.getString(KEY_LAST_SYNCED_CLIP_HASH, "")?.trim().orEmpty()

    fun setLastSyncedClipHash(hash: String) {
        prefs.edit().putString(KEY_LAST_SYNCED_CLIP_HASH, hash).apply()
    }

    fun getLastRemoteClipHash(): String = prefs.getString(KEY_LAST_REMOTE_CLIP_HASH, "")?.trim().orEmpty()

    fun getLastRemoteClipTimestampMs(): Long = prefs.getLong(KEY_LAST_REMOTE_CLIP_TS, 0L)

    fun setLastRemoteClipState(hash: String, timestampMs: Long) {
        prefs.edit()
            .putString(KEY_LAST_REMOTE_CLIP_HASH, hash)
            .putLong(KEY_LAST_REMOTE_CLIP_TS, timestampMs)
            .putString(KEY_LAST_SYNCED_CLIP_HASH, hash)
            .apply()
    }

    fun setExcludeFromRecents(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_EXCLUDE_FROM_RECENTS, enabled).apply()
    }

    fun isExcludeFromRecents(): Boolean = prefs.getBoolean(KEY_EXCLUDE_FROM_RECENTS, false)

    fun applyPairing(payload: PairingPayload): AirClipConfig = synchronized(Routes) {
        val before = loadConfig()
        val selfId = before.deviceId
        require(payload.targetId.trim()!=selfId) {"不能与本机配对"}
        val editor = prefs.edit()
        val tokenChanged = payload.token.isNotBlank() && payload.token.trim() != before.token
        if (tokenChanged) clearGroup(editor)
        editor.putLong(KEY_EPOCH, before.connectionEpoch + 1)
        // Always write serverUrl (including empty string) so scanning a pure-LAN QR cleanly clears old serverUrl.
        editor.putString(KEY_SERVER_URL, storedServerUrl(payload.serverUrl))
        if (payload.token.isNotBlank()) {
            editor.putString(KEY_TOKEN, payload.token.trim())
        }
        // A named peer carries its own LAN addresses. Do not redirect the pinned peer's address.
        if (payload.targetId.isBlank() && payload.lanAddr.isNotBlank()) {
            editor.putString(KEY_MANUAL_LAN_ADDR, payload.lanAddr.trim())
        }
        if (payload.targetId.isNotBlank()) {
            val targetId = payload.targetId.trim()
            // Pairing makes the peer selectable, never pins it or confirms a pending choice.
            require(LocalDeviceList.validId(targetId)) { "无效设备 ID" }
            val token = payload.token.trim().ifBlank { before.token }
            local.add(editor, token, targetId)
            val existing = if (tokenChanged) mutableListOf() else currentDevices(before).toMutableList()
            if (local.removed(token, targetId)) existing.removeAll { it.deviceId == targetId }
            val idx = existing.indexOfFirst { it.deviceId == targetId }
            val trimmedLan = payload.lanAddr.trim()
            val addrs = if (trimmedLan.isNotEmpty()) listOf(trimmedLan) else emptyList()
            val resolvedName = payload.targetName.trim().ifBlank {
                if (idx >= 0) existing[idx].name else "My-PC"
            }
            val previous = existing.getOrNull(idx)
            val fingerprint = payload.certFp.trim().lowercase().ifBlank { previous?.lanCertFp.orEmpty() }
            val paired = DeviceInfo(
                deviceId = targetId,
                name = resolvedName,
                platform = DeviceInfo.resolvePlatform(payload.platform, existing.getOrNull(idx)),
                online = false,
                lanAddrs = if (idx >= 0) (addrs + existing[idx].lanAddrs).distinct() else addrs,
                lanCertFp = fingerprint,
                // Scanning a stored QR is not evidence that the peer was online.
                lastSeen = previous?.takeIf { it.lanCertFp == fingerprint }?.lastSeen ?: 0L,
                lanReachable = false,
                lanLatencyMs = -1L,
                bestLanAddr = trimmedLan
            )
            if (idx >= 0) existing[idx] = paired else existing.add(0, paired)
            writeDevices(editor, selfId, existing, emptyList())
        }
        editor.apply()
        loadConfig()
    }

    // Raw discovery metadata only. User-facing and transfer paths use getRemoteDevices / targetChoices.
    internal fun getCachedDevices(): List<DeviceInfo> = synchronized(Routes) { readCachedDevices() }

    private fun readCachedDevices(): List<DeviceInfo> {
        val raw = prefs.getString(KEY_CACHED_DEVICES, "[]") ?: "[]"
        return try {
            val arr = JSONArray(raw)
            val list = mutableListOf<DeviceInfo>()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val d = DeviceInfo.fromJson(obj)
                if (d.deviceId.isNotBlank()) list.add(d)
            }
            list
        } catch (_: Exception) {
            emptyList()
        }
    }

    // All wrappers for the same preferences share one in-memory generation. A new
    // device snapshot (including a failed probe) supersedes even in-flight checks.
    private class LanChecks(val store: SharedPreferences, val epoch: Long) {
        val verified = mutableMapOf<String, Pair<String, Long>>()
        val pulls = mutableMapOf<String, PullObservation>()
    }

    fun getRemoteDevices(): List<DeviceInfo> = synchronized(Routes) {
        val cfg = loadConfig()
        candidates(currentDevices(cfg), cfg)
    }

    internal fun targetChoices(): TargetChoices = synchronized(Routes) {
        val cfg = loadConfig()
        val peers = candidates(currentDevices(cfg), cfg)
        val source = peers.singleOrNull { pullSources.matches(cfg.deviceId, it) }
        TargetChoices(cfg, peers, source?.deviceId.orEmpty())
    }

    // A choice is for one operation. Only consume the old removal guard, never change the pin.
    internal fun confirmTarget(choice: TargetChoice): Boolean = synchronized(Routes) {
        val current = targetChoices()
        if (!current.accepts(choice)) return false
        if (current.config.needsTargetSelection) prefs.edit().remove(KEY_NEEDS_TARGET).apply()
        true
    }

    // Renew only the selected LAN endpoint. Never refresh unrelated timestamps or unhide a peer.
    internal fun noteSendProbe(original: AirClipConfig, peer: DeviceInfo, result: LanProbeResult): Boolean = synchronized(Routes) {
        val c = loadConfig()
        val id = peer.deviceId
        if (c.connectionEpoch != original.connectionEpoch || c.deviceRevision != original.deviceRevision ||
            c.deviceId != original.deviceId || c.token != original.token || c.manual(id) != original.manual(id) ||
            result.deviceId != id || c.allowed(id) and LAN == 0 || c.routes[id]?.conflict != null ||
            targetChoices().resolve(id)?.fingerprint != peer.lanCertFp || isRemoved(id)) return false
        val rows = JSONArray()
        for (d in readCachedDevices()) rows.put((if (d.deviceId == id) d.copy(bestLanAddr = result.addr,
            lanReachable = true, lanLatencyMs = result.latencyMs, lanProbeFailed = false, lastSeen = nowMs() / 1000L,
            clipboardPullSupported = result.clipboardPullSupported ?: d.clipboardPullSupported) else d).toJson())
        prefs.edit().putString(KEY_CACHED_DEVICES, rows.toString()).apply()
        val checks = lanChecks?.takeIf { it.store === prefs && it.epoch == c.connectionEpoch }
            ?: LanChecks(prefs, c.connectionEpoch).also { lanChecks = it }
        checks.pulls.remove(id)
        checks.verified[id] = c.manual(id) to nowMs()
        true
    }

    // A pinned 404/405 is short-lived evidence for this group/device/certificate only.
    internal fun noteUnsupportedPull(choice: TargetChoice) = synchronized(Routes) {
        val current = targetChoices()
        if (current.accepts(choice)) {
            unsupported = Unsupported(prefs, choice, nowMs())
        }
    }

    private class Unsupported(val store: SharedPreferences, val choice: TargetChoice, val at: Long)

    private fun currentDevices(cfg: AirClipConfig): List<DeviceInfo> {
        val now = nowMs()
        val recent = now - prefs.getLong("peers_updated", 0L) in 0..PEER_TTL_MS
        val checks = lanChecks?.takeIf { it.store === prefs && it.epoch == cfg.connectionEpoch }
        return readCachedDevices().map { d ->
            val check = checks?.verified?.get(d.deviceId)
            val renewed = d.lanReachable && check != null && check.first == cfg.manual(d.deviceId) &&
                now - check.second in 0..PEER_TTL_MS
            val rejected = unsupported?.takeIf { it.store === prefs && now - it.at in 0..PEER_TTL_MS &&
                it.choice.epoch == cfg.connectionEpoch && it.choice.revision == cfg.deviceRevision &&
                it.choice.id == d.deviceId && it.choice.fingerprint == d.lanCertFp }
            val snapshot = if (recent) d else d.copy(online = false, publicOnline = null, lanReachable = renewed,
                lanProbeFailed = false, clipboardPullSupported = null)
            val current = checks?.pulls?.get(d.deviceId)?.takeIf { check == null || check.second <= it.at }
                ?.applyTo(snapshot, cfg, now) ?: snapshot
            if (rejected == null || current.clipboardPullSupported == true) current
            else current.copy(clipboardPullSupported = false)
        }
    }

    internal fun syncForegroundPeers(syncLan: (DeviceInfo, String, Long) -> Boolean): Boolean {
        val (cfg, peers, checks) = synchronized(Routes) {
            val cfg = loadConfig()
            val checks = lanChecks?.takeIf { it.store === prefs && it.epoch == cfg.connectionEpoch }
                ?: LanChecks(prefs, cfg.connectionEpoch).also { lanChecks = it }
            Triple(cfg, getRemoteDevices(), checks)
        }
        var any = false
        for (device in peers) {
            val id = device.deviceId
            val manual = cfg.manual(id)
            val addr = device.bestLanAddr.ifBlank { manual }.ifBlank { device.lanAddrs.firstOrNull().orEmpty() }
            if (!syncLan(device, addr, cfg.connectionEpoch)) continue
            any = true
            // Policy exchange can renew a positive LAN probe, never replace a failed one.
            if (!device.lanReachable || device.bestLanAddr.isBlank()) continue
            synchronized(Routes) {
                if (lanChecks === checks && !isRemoved(id) && loadConfig().manual(id) == manual) {
                    checks.verified[id] = manual to nowMs()
                }
            }
        }
        return any
    }

    fun candidates(devices: List<DeviceInfo>, cfg: AirClipConfig): List<DeviceInfo> = synchronized(Routes) {
        if (cfg.connectionEpoch != prefs.getLong(KEY_EPOCH, 0L) ||
            cfg.deviceRevision != prefs.getLong(KEY_DEVICE_REVISION, 0L) ||
            cfg.token != prefs.getString(KEY_TOKEN, "")?.trim()) return emptyList()
        devices.distinctBy { it.deviceId }.filter { local.visible(cfg, it) }.map { d ->
            d.copy(name = prefs.getString("alias_" + d.deviceId, null)?.takeIf { it.isNotBlank() } ?: d.name)
        }
    }

    private fun managedSnapshot(id: String) = maxOf(
        prefs.getLong(KEY_MANAGED_SNAPSHOT, 0L), prefs.getLong(KEY_MANAGED_ROW + id, 0L)
    )

    fun managedDevices(): List<Map<String, Any?>> = synchronized(Routes) {
        val cfg = loadConfig()
        if (!cfg.isConfigured) return emptyList()
        val cached = currentDevices(cfg).filter {
            it.deviceId != cfg.deviceId && LocalDeviceList.validId(it.deviceId) && !local.forgotten(cfg.token, it.deviceId)
        }.distinctBy { it.deviceId }
        val missing = local.missingRemoved(cfg, cached.mapTo(mutableSetOf()) { it.deviceId })
        (cached + missing).map { d ->
            val visible = local.visible(cfg, d)
            d.toMap() + pullSources.fields(cfg, d) + mapOf(
                "snapshot" to managedSnapshot(d.deviceId),
                "visible" to visible,
                "removed" to local.removed(cfg.token, d.deviceId),
                "pull_visible" to visible,
                "alias" to prefs.getString("alias_" + d.deviceId, ""),
                "keep" to local.keep(cfg.token, d.deviceId)
            )
        }
    }

    internal fun addDevice(id: String, epoch: Long, revision: Long, fingerprint: String,
                           restore: Boolean): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (!cfg.isConfigured || cfg.connectionEpoch != epoch || cfg.deviceRevision != revision ||
            !LocalDeviceList.validId(id) || id == cfg.deviceId || local.forgotten(cfg.token, id) ||
            local.removed(cfg.token, id) != restore) return false
        val cached = currentDevices(cfg)
        val match = cached.filter { it.deviceId == id }
        val editor = prefs.edit()
        if (match.isEmpty() && restore) {
            // Old removals can lack metadata. Do not claim any reachability or renew other rows.
            if (fingerprint.isNotEmpty()) return false
            val rows = JSONArray()
            readCachedDevices().forEach { rows.put(it.toJson()) }
            rows.put(DeviceInfo(id, "设备 …${id.takeLast(6)}", "未知平台", false, emptyList(), "", 0L).toJson())
            editor.putString(KEY_CACHED_DEVICES, rows.toString())
        } else {
            val peer = match.singleOrNull() ?: return false
            if (peer.lanCertFp != fingerprint || local.visible(cfg, peer)) return false
        }
        local.add(editor, cfg.token, id)
        check(editor.putLong(KEY_DEVICE_REVISION, revision + 1).commit())
        true
    }

    fun editDevice(id: String, alias: String, keep: Boolean, epoch: Long = loadConfig().connectionEpoch,
                   revision: Long = loadConfig().deviceRevision, fingerprint: String? = null): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (cfg.connectionEpoch != epoch || cfg.deviceRevision != revision) return false
        val peer = currentDevices(cfg).singleOrNull { it.deviceId == id } ?: return false
        if (!local.visible(cfg, peer) || fingerprint != null && fingerprint != peer.lanCertFp) return false
        val edit = prefs.edit().putString("alias_$id", alias.trim().take(48))
        if (local.keep(cfg.token, id) != keep) {
            local.add(edit, cfg.token, id, keep)
            edit.putLong(KEY_DEVICE_REVISION, revision + 1)
        }
        if (!keep) pullSources.clear(edit, id)
        if (!keep && cfg.defaultTargetId == id) {
            edit.remove(KEY_DEFAULT_TARGET_ID).remove(KEY_MANUAL_LAN_ADDR).putBoolean(KEY_NEEDS_TARGET, true)
        }
        edit.apply()
        true
    }

    // Lock order matches LAN admission. The roster snapshot also changes on passive refresh,
    // independently of deviceRevision, so an old dialog cannot delete a replacement peer.
    internal fun forgetOtherDevice(id: String, epoch: Long, revision: Long, snapshot: Long,
                                   fingerprint: String, removed: Boolean): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (!cfg.isConfigured || cfg.connectionEpoch != epoch || cfg.deviceRevision != revision ||
            managedSnapshot(id) != snapshot || !LocalDeviceList.validId(id) ||
            id == cfg.deviceId || local.forgotten(cfg.token, id) || local.removed(cfg.token, id) != removed) return false
        val matches = currentDevices(cfg).filter { it.deviceId == id }
        if (matches.isEmpty()) {
            // Dev19 removed rows can have no cached metadata, including no certificate.
            if (!removed || fingerprint.isNotEmpty()) return false
        } else {
            val peer = matches.singleOrNull() ?: return false
            if (peer.lanCertFp != fingerprint || local.visible(cfg, peer) || peer.online ||
                peer.lanReachable || peer.publicOnline == true) return false
        }
        val retained = JSONArray()
        readCachedDevices().filterNot { it.deviceId == id }.forEach { retained.put(it.toJson()) }
        val editor = prefs.edit().putLong(KEY_DEVICE_REVISION, revision + 1)
            .putString(KEY_CACHED_DEVICES, retained.toString()).remove("alias_$id").remove(KEY_MANAGED_ROW + id)
        local.forget(editor, cfg.token, id)
        pullSources.clear(editor, id)
        if (cfg.defaultTargetId == id) {
            editor.remove(KEY_DEFAULT_TARGET_ID).remove(KEY_MANUAL_LAN_ADDR).putBoolean(KEY_NEEDS_TARGET, true)
        }
        synchronized(TransferTasks) {
            if (TransferTasks.blocksDeviceDeletion()) return false
            check(editor.commit())
        }
        lanChecks?.takeIf { it.store === prefs }?.let {
            it.pulls.remove(id)
            it.verified.remove(id)
        }
        true
    }

    fun removeOfflineDevice(id: String, epoch: Long, revision: Long): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (cfg.connectionEpoch != epoch || cfg.deviceRevision != revision || id.isBlank() || id == cfg.deviceId) return false
        val current = currentDevices(cfg)
        val peer = current.singleOrNull { it.deviceId == id } ?: return false
        if (!local.visible(cfg, peer) || peer.online || peer.lanReachable) return false

        // Retain raw metadata for manual recovery without renewing reachability or changing server policy.
        val editor = prefs.edit().putLong(KEY_DEVICE_REVISION, revision + 1).remove("alias_$id")
        local.remove(editor, cfg.token, id)
        pullSources.clear(editor, id)
        // A synced policy is not a local address book entry. Never relax its restrictions.
        cfg.routes[id]?.let { row ->
            editor.putString("pair_routes", encodeRoutes(cfg.routes + (id to row.copy(address = ""))))
        }
        if (cfg.defaultTargetId == id) {
            editor.remove(KEY_DEFAULT_TARGET_ID).remove(KEY_MANUAL_LAN_ADDR).putBoolean(KEY_NEEDS_TARGET, true)
        }
        lanChecks?.takeIf { it.store === prefs }?.pulls?.remove(id)
        lanChecks?.takeIf { it.store === prefs }?.verified?.remove(id)
        check(editor.commit())
        true
    }

    // Bind each network result to the group and device list that started the refresh.
    @JvmOverloads
    fun saveCachedDevices(devices: List<DeviceInfo>, expectedEpoch: Long,
                          expectedRevision: Long = loadConfig().deviceRevision,
                          discoveredIds: Set<String> = emptySet()): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (expectedEpoch != cfg.connectionEpoch || expectedRevision != cfg.deviceRevision) return false
        val editor = prefs.edit()
        val retained = devices.filterNot { local.forgotten(cfg.token, it.deviceId) }
        for (d in retained) local.observe(editor, cfg, d, d.deviceId in discoveredIds)
        writeDevices(editor, cfg.deviceId, retained, readCachedDevices().filterNot { local.forgotten(cfg.token, it.deviceId) })
        editor.apply()
        true
    }

    private fun writeDevices(editor: SharedPreferences.Editor, self: String, devices: List<DeviceInfo>, previous: List<DeviceInfo>) {
        val arr = JSONArray()
        val seen = mutableSetOf(self)
        val cached = previous.associateBy { it.deviceId }
        val now = nowMs()
        val generation = prefs.getLong(KEY_MANAGED_CLOCK, 0L) + 1L
        // New/replaced identities invalidate every open dialog. Presence and metadata
        // changes invalidate only that peer. Unrelated pings must not starve deletion.
        fun append(peer: DeviceInfo) {
            val old = cached[peer.deviceId]
            if (old == null || old.lanCertFp != peer.lanCertFp) {
                editor.putLong(KEY_MANAGED_SNAPSHOT, generation)
            } else if (old.name != peer.name || old.platform != peer.platform || old.online != peer.online ||
                old.lanReachable != peer.lanReachable || old.publicOnline != peer.publicOnline || old.lastSeen != peer.lastSeen) {
                editor.putLong(KEY_MANAGED_ROW + peer.deviceId, generation)
            }
            arr.put(peer.toJson())
        }
        fun validTime(seconds: Long) = seconds.takeIf { it in 946684800L..(now / 1000L) } ?: 0L
        for (d in devices) {
            if (d.deviceId.isBlank() || !seen.add(d.deviceId)) continue
            pullSources.invalidateChanged(editor, self, d)
            val prior = cached[d.deviceId]
            val platform = DeviceInfo.resolvePlatform(d.platform, prior)
            // An older server row cannot erase a signed LAN observation for the same identity.
            val lastSeen = maxOf(validTime(d.lastSeen),
                validTime(prior?.takeIf { it.lanCertFp == d.lanCertFp }?.lastSeen ?: 0L))
            append(d.copy(platform = platform, lastSeen = lastSeen))
        }
        for (d in cached.values) if (seen.add(d.deviceId)) {
            append(d.copy(online = false, publicOnline = null, lanReachable = false, lanLatencyMs = -1L,
                lanProbeFailed = false, clipboardPullSupported = null))
        }
        lanChecks = null
        editor.putLong(KEY_MANAGED_CLOCK, generation)
            .putLong("peers_updated", now).putString(KEY_CACHED_DEVICES, arr.toString())
    }

    internal val localHistory by lazy {
        LocalHistory(prefs, nowMs, app?.let { File(it.noBackupFilesDir, "history-text-v1") }) {
            if (app != null) Handler(Looper.getMainLooper()).post {
                Toast.makeText(app, "本机历史记录读写失败，请检查存储空间", Toast.LENGTH_LONG).show()
            }
        }
    }

    fun getHistory(): List<TransferHistoryEntry> = localHistory.read()

    fun appendHistory(entry: TransferHistoryEntry): Boolean {
        if (entry.primaryKind == "text") {
            // Explicit shares and incoming messages do not pass through captureSendClip.
            val token = prefs.getString(KEY_TOKEN, null)?.trim().orEmpty()
            val value = entry.textBody ?: entry.textPreview ?: entry.summary
            if (PullReply.containsPrivateMaterial(value, token)) return false
        }
        return localHistory.append(entry)
    }

    companion object {
        private const val PEER_TTL_MS = 60_000L
        private var unsupported: Unsupported? = null // guarded by Routes
        private var lanChecks: LanChecks? = null // guarded by Routes
        private const val PREFS_NAME = "airclip_prefs"
        private const val KEY_DEVICE_ID = "device_id"
        private val phoneName by lazy { PhoneName(Build.BRAND.orEmpty().trim(), Build.MODEL.orEmpty().trim()) }
        private const val KEY_EPOCH = "connection_epoch"
        private const val KEY_DEVICE_REVISION = "device_revision"
        private const val KEY_MANAGED_CLOCK = "managed_clock"
        private const val KEY_MANAGED_SNAPSHOT = "managed_snapshot"
        private const val KEY_MANAGED_ROW = "managed_row_"
        private const val KEY_NEEDS_TARGET = "needs_target_selection"
        private const val KEY_SERVER_URL = "server_url"
        private const val KEY_TOKEN = "token"
        private const val KEY_MANUAL_LAN_ADDR = "manual_lan_addr"
        private const val KEY_DEFAULT_TARGET_ID = "default_target_id"
        private const val KEY_LAN_PROBE_TIMEOUT_MS = "lan_probe_timeout_ms"
        private const val KEY_EXCLUDE_FROM_RECENTS = "exclude_from_recents"
        private const val KEY_THEME_MODE = "theme_mode"
        private const val KEY_SEED_COLOR = "seed_color"
        private const val KEY_AUTO_SYNC_CLIPBOARD_ON_RESUME = "auto_sync_clipboard_on_resume"
        private const val KEY_RECEIVER_AUTO_SLEEP_MINUTES = "receiver_auto_sleep_minutes"
        private const val KEY_CLIPBOARD_SYNC_ENABLED = "clipboard_sync_enabled"
        private const val KEY_RELAY_MAX_THREADS = "relay_max_threads"
        private const val KEY_ALLOW_LAN = "allow_lan"
        private const val KEY_ALLOW_VPS = "allow_vps"
        private const val KEY_LAST_SYNCED_CLIP_HASH = "last_synced_clip_hash"
        private const val KEY_LAST_REMOTE_CLIP_HASH = "last_remote_clip_hash"
        private const val KEY_LAST_REMOTE_CLIP_TS = "last_remote_clip_ts"
        private const val KEY_CACHED_DEVICES = "cached_devices_json"

        const val DEFAULT_SEED_COLOR = 0xFF4F6BED.toInt() // FlClash Indigo Blue

        fun applyExcludeFromRecents(context: Context, enabled: Boolean) {
            try {
                val am = context.getSystemService(Context.ACTIVITY_SERVICE) as? ActivityManager ?: return
                am.appTasks?.forEach { task ->
                    try {
                        task.setExcludeFromRecents(enabled)
                    } catch (_: Exception) {
                    }
                }
            } catch (_: Exception) {
            }
        }

        private fun generateAndroidDeviceId(): String {
            val bytes = ByteArray(4)
            SecureRandom().nextBytes(bytes)
            val hex = bytes.joinToString("") { "%02x".format(it) }
            return "and-$hex"
        }

    }
}
