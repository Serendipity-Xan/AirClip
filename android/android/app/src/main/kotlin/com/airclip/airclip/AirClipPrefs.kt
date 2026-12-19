package com.airclip.airclip

import android.app.ActivityManager
import android.content.Context
import android.content.SharedPreferences
import android.os.Build
import org.json.JSONArray
import java.security.SecureRandom

class AirClipPrefs internal constructor(
    private val prefs: SharedPreferences,
    private val nowMs: () -> Long = System::currentTimeMillis
) {
    constructor(context: Context) : this(
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    )

    // Route updates hold this same monitor across loadConfig() and saveRoutes().
    fun loadConfig(): AirClipConfig = synchronized(Routes) {
        val deviceId = prefs.getString(KEY_DEVICE_ID, "")?.trim().orEmpty().ifEmpty {
            generateAndroidDeviceId().also { prefs.edit().putString(KEY_DEVICE_ID, it).apply() }
        }
        val defaultName = buildDefaultDeviceName()
        val deviceName = prefs.getString(KEY_DEVICE_NAME, defaultName)?.ifBlank { defaultName } ?: defaultName

        val rawAllowLan = prefs.getBoolean(KEY_ALLOW_LAN, true)
        val rawAllowVps = prefs.getBoolean(KEY_ALLOW_VPS, true)
        val safeAllowLan = if (!rawAllowLan && !rawAllowVps) true else rawAllowLan

        AirClipConfig(
            deviceId = deviceId,
            deviceName = deviceName,
            serverUrl = prefs.getString(KEY_SERVER_URL, "")?.trim()?.trimEnd('/').orEmpty(),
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
            allowLan = safeAllowLan,
            allowVps = rawAllowVps,
            routes = Routes.decode(prefs.getString("pair_routes", null), deviceId),
            disconnected = prefs.getBoolean("disconnected",false),
            connectionEpoch = prefs.getLong(KEY_EPOCH, 0L),
            deviceRevision = prefs.getLong(KEY_DEVICE_REVISION, 0L),
            needsTargetSelection = prefs.getBoolean(KEY_NEEDS_TARGET, false)
        )
    }

    private fun encodeRoutes(routes: Map<String, PairRoute>): String {
        val data = org.json.JSONObject()
        routes.forEach { (id, row) -> data.put(id, row.json()) }
        return data.toString()
    }

    fun saveRoutes(routes: Map<String, PairRoute>) {
        check(prefs.edit().putString("pair_routes", encodeRoutes(routes)).commit())
    }

    internal fun isRemoved(id: String) = prefs.getBoolean(REMOVED_PREFIX + id, false)

    private val pullSources = PullSources(prefs)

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
            if (key.startsWith("alias_") || key.startsWith("keep_") || key.startsWith(REMOVED_PREFIX)) editor.remove(key)
        }
    }

    fun saveConfig(updates: Map<String, Any?>): AirClipConfig = synchronized(Routes) {
        val current = loadConfig()
        val editor = prefs.edit()
        val disconnected = updates["disconnected"] as? Boolean ?: current.disconnected
        editor.putBoolean("disconnected", disconnected)
        val tokenChanged = updates.containsKey("token") && (updates["token"] as? String)?.trim().orEmpty() != current.token
        if (tokenChanged) clearGroup(editor)
        val changed = disconnected != current.disconnected || tokenChanged ||
            (updates.containsKey("server_url") && (updates["server_url"] as? String)?.trim()?.trimEnd('/').orEmpty() != current.serverUrl)
        if (changed) editor.putLong(KEY_EPOCH, current.connectionEpoch + 1)
        if (updates.containsKey("device_name")) {
            val v = (updates["device_name"] as? String)?.trim().orEmpty()
            editor.putString(KEY_DEVICE_NAME, v.ifEmpty { current.deviceName })
        }
        if (updates.containsKey("server_url")) {
            val v = (updates["server_url"] as? String)?.trim()?.trimEnd('/').orEmpty()
            editor.putString(KEY_SERVER_URL, v)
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
            val v = (updates["default_target_id"] as? String)?.trim().orEmpty()
            if (!tokenChanged && !isRemoved(v)) {
                editor.putString(KEY_DEFAULT_TARGET_ID, v)
                if (v.isNotBlank() && v != current.deviceId) editor.remove(KEY_NEEDS_TARGET)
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
            var nextAllowLan = (updates["allow_lan"] as? Boolean) ?: current.allowLan
            val nextAllowVps = (updates["allow_vps"] as? Boolean) ?: current.allowVps
            if (!nextAllowLan && !nextAllowVps) {
                nextAllowLan = true
            }
            editor.putBoolean(KEY_ALLOW_LAN, nextAllowLan)
            editor.putBoolean(KEY_ALLOW_VPS, nextAllowVps)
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
        val normalizedUrl = payload.serverUrl.trim().trimEnd('/')
        editor.putString(KEY_SERVER_URL, normalizedUrl)
        if (normalizedUrl.isEmpty()) {
            // Pure-LAN QR pairing must guarantee LAN channel is enabled.
            editor.putBoolean(KEY_ALLOW_LAN, true)
        }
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
            editor.remove(REMOVED_PREFIX + targetId)
            if (tokenChanged || isRemoved(targetId)) editor.putBoolean("keep_$targetId", true)
            val existing = if (tokenChanged) mutableListOf() else currentDevices(before).toMutableList()
            val idx = existing.indexOfFirst { it.deviceId == targetId }
            val trimmedLan = payload.lanAddr.trim()
            val addrs = if (trimmedLan.isNotEmpty()) listOf(trimmedLan) else emptyList()
            val resolvedName = payload.targetName.trim().ifBlank {
                if (idx >= 0) existing[idx].name else "My-PC"
            }
            val paired = DeviceInfo(
                deviceId = targetId,
                name = resolvedName,
                platform = DeviceInfo.resolvePlatform(payload.platform, existing.getOrNull(idx)),
                online = false,
                lanAddrs = if (idx >= 0) (addrs + existing[idx].lanAddrs).distinct() else addrs,
                lanCertFp = payload.certFp.trim().lowercase().ifBlank {
                    if (idx >= 0) existing[idx].lanCertFp else ""
                },
                lastSeen = System.currentTimeMillis() / 1000L,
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

    fun getCachedDevices(): List<DeviceInfo> = synchronized(Routes) { readCachedDevices() }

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
            lanReachable = true, lanLatencyMs = result.latencyMs, lanProbeFailed = false,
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
            val snapshot = if (recent) d else d.copy(online = false, lanReachable = renewed,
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
        if (cfg.connectionEpoch != prefs.getLong(KEY_EPOCH, 0L)) return emptyList()
        // Losing reachability is not a choice. Only an explicit offline hide can narrow the list.
        devices.distinctBy { it.deviceId }.filter {
            it.deviceId.isNotBlank() && it.deviceId != cfg.deviceId && !isRemoved(it.deviceId) &&
                (it.online || it.lanReachable || it.deviceId == cfg.defaultTargetId ||
                    prefs.getBoolean("keep_" + it.deviceId, true))
        }.map { d -> d.copy(name = prefs.getString("alias_" + d.deviceId, null)?.takeIf { it.isNotBlank() } ?: d.name) }
    }

    fun managedDevices(): List<Map<String, Any?>> = synchronized(Routes) {
        val cfg = loadConfig()
        currentDevices(cfg).filter { it.deviceId != cfg.deviceId }.distinctBy { it.deviceId }.map { d ->
            d.toMap() + pullSources.fields(cfg, d) + mapOf(
                "pull_visible" to (candidates(listOf(d), cfg).isNotEmpty()),
                "alias" to prefs.getString("alias_" + d.deviceId, ""),
                "keep" to (prefs.getBoolean("keep_" + d.deviceId, true) || cfg.defaultTargetId == d.deviceId),
                "epoch" to cfg.connectionEpoch,
                "revision" to cfg.deviceRevision
            )
        }
    }

    fun editDevice(id:String, alias:String, keep:Boolean) = synchronized(Routes) {
        val cfg=loadConfig()
        if (id.isBlank() || id == cfg.deviceId || isRemoved(id)) return@synchronized
        val edit=prefs.edit().putString("alias_"+id,alias.trim().take(48)).putBoolean("keep_"+id,keep)
        if (!keep) pullSources.clear(edit, id)
        if (!keep && cfg.defaultTargetId == id) {
            edit.remove(KEY_DEFAULT_TARGET_ID).putBoolean(KEY_NEEDS_TARGET, true)
        }
        edit.apply()
    }

    fun removeOfflineDevice(id: String, epoch: Long, revision: Long): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (cfg.connectionEpoch != epoch || cfg.deviceRevision != revision || id.isBlank() || id == cfg.deviceId) return false
        val current = currentDevices(cfg)
        val peer = current.singleOrNull { it.deviceId == id } ?: return false
        if (peer.online || peer.lanReachable) return false

        // Do not refresh the timestamp or invalidate other devices' verified LAN checks.
        val remaining = JSONArray()
        readCachedDevices().filterNot { it.deviceId == id }.forEach { remaining.put(it.toJson()) }
        val editor = prefs.edit().putString(KEY_CACHED_DEVICES, remaining.toString())
            .putBoolean(REMOVED_PREFIX + id, true).putLong(KEY_DEVICE_REVISION, revision + 1)
            .remove("alias_$id").remove("keep_$id")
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
                          expectedRevision: Long = loadConfig().deviceRevision): Boolean = synchronized(Routes) {
        val cfg = loadConfig()
        if (expectedEpoch != cfg.connectionEpoch || expectedRevision != cfg.deviceRevision) return false
        val editor = prefs.edit()
        val visible = devices.filter { d ->
            if (!isRemoved(d.deviceId)) true
            else if (d.online || d.lanReachable) {
                editor.remove(REMOVED_PREFIX + d.deviceId)
                true
            } else false
        }
        writeDevices(editor, cfg.deviceId, visible, readCachedDevices())
        editor.apply()
        true
    }

    private fun writeDevices(editor: SharedPreferences.Editor, self: String, devices: List<DeviceInfo>, previous: List<DeviceInfo>) {
        val arr = JSONArray()
        val seen = mutableSetOf(self)
        val cached = previous.associateBy { it.deviceId }
        for (d in devices) {
            if (d.deviceId.isBlank() || !seen.add(d.deviceId)) continue
            pullSources.invalidateChanged(editor, self, d)
            val platform = DeviceInfo.resolvePlatform(d.platform, cached[d.deviceId])
            arr.put(if (platform == d.platform) d.toJson() else d.copy(platform = platform).toJson())
        }
        for(d in cached.values) if(seen.add(d.deviceId)) arr.put(d.copy(online=false,lanReachable=false,lanProbeFailed=false,clipboardPullSupported=null).toJson())
        lanChecks = null
        editor.putLong("peers_updated", nowMs()).putString(KEY_CACHED_DEVICES, arr.toString())
    }

    internal val localHistory = LocalHistory(prefs)

    fun getHistory(): List<TransferHistoryEntry> = localHistory.read()

    fun appendHistory(entry: TransferHistoryEntry) = localHistory.append(entry)

    companion object {
        private const val PEER_TTL_MS = 60_000L
        private var unsupported: Unsupported? = null // guarded by Routes
        private var lanChecks: LanChecks? = null // guarded by Routes
        private const val PREFS_NAME = "airclip_prefs"
        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_DEVICE_NAME = "device_name"
        private const val KEY_EPOCH = "connection_epoch"
        private const val KEY_DEVICE_REVISION = "device_revision"
        private const val KEY_NEEDS_TARGET = "needs_target_selection"
        private const val REMOVED_PREFIX = "removed_device_"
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

        private fun buildDefaultDeviceName(): String {
            val model = Build.MODEL?.trim().orEmpty()
            val brand = Build.BRAND?.trim().orEmpty()
            return when {
                model.isBlank() -> "Android Device"
                brand.isNotBlank() && !model.startsWith(brand, ignoreCase = true) -> {
                    val capBrand = brand.replaceFirstChar { it.uppercase() }
                    "$capBrand $model"
                }
                else -> model
            }
        }
    }
}
