package com.airclip.airclip

import android.app.ActivityManager
import android.content.Context
import android.content.SharedPreferences
import android.os.Build
import org.json.JSONArray
import java.security.SecureRandom

class AirClipPrefs internal constructor(private val prefs: SharedPreferences) {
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
            askWhenMultiple = prefs.getBoolean(KEY_ASK_WHEN_MULTIPLE, true),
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
            connectionEpoch = prefs.getLong(KEY_EPOCH, 0L)
        )
    }

    fun saveRoutes(routes:Map<String,PairRoute>) {
        val data=org.json.JSONObject()
        routes.forEach { (id,row)->data.put(id,row.json()) }
        check(prefs.edit().putString("pair_routes",data.toString()).commit())
    }

    private fun clearGroup(editor: SharedPreferences.Editor) {
        editor.remove(KEY_CACHED_DEVICES).remove("peers_updated").remove("pair_routes")
            .remove(KEY_MANUAL_LAN_ADDR).remove(KEY_DEFAULT_TARGET_ID)
        for (key in prefs.all.keys) {
            if (key.startsWith("alias_") || key.startsWith("keep_")) editor.remove(key)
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
            if (!tokenChanged || v != current.manualLanAddr) editor.putString(KEY_MANUAL_LAN_ADDR, v)
        }
        if (updates.containsKey("default_target_id")) {
            val v = (updates["default_target_id"] as? String)?.trim().orEmpty()
            if (!tokenChanged || v != current.defaultTargetId) editor.putString(KEY_DEFAULT_TARGET_ID, v)
        }
        if (updates.containsKey("ask_when_multiple")) {
            (updates["ask_when_multiple"] as? Boolean)?.let {
                editor.putBoolean(KEY_ASK_WHEN_MULTIPLE, it)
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
        if (payload.lanAddr.isNotBlank()) {
            editor.putString(KEY_MANUAL_LAN_ADDR, payload.lanAddr.trim())
        }
        if (payload.targetId.isNotBlank()) {
            editor.putString(KEY_DEFAULT_TARGET_ID, payload.targetId.trim())
            val existing = if (tokenChanged) mutableListOf() else readCachedDevices().toMutableList()
            val targetId = payload.targetId.trim()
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

    fun getRemoteDevices(): List<DeviceInfo> = synchronized(Routes) {
        val cfg = loadConfig()
        val recent = System.currentTimeMillis()-prefs.getLong("peers_updated",0L) in 0..60000L
        val devices = getCachedDevices().map { if(recent) it else it.copy(online=false,lanReachable=false) }
        candidates(devices,cfg)
    }

    fun candidates(devices: List<DeviceInfo>, cfg: AirClipConfig): List<DeviceInfo> = synchronized(Routes) {
        if (cfg.connectionEpoch != prefs.getLong(KEY_EPOCH, 0L)) return emptyList()
        devices.distinctBy { it.deviceId }.filter {
            it.deviceId.isNotBlank() && it.deviceId != cfg.deviceId && (it.online || it.lanReachable ||
                cfg.routes[it.deviceId]?.address?.isNotBlank() == true || it.deviceId == cfg.defaultTargetId ||
                prefs.getBoolean("keep_" + it.deviceId, false))
        }.map { d -> d.copy(name = prefs.getString("alias_" + d.deviceId, null)?.takeIf { it.isNotBlank() } ?: d.name) }
    }

    fun managedDevices():List<Map<String,Any?>> = synchronized(Routes) {
        val cfg=loadConfig()
        readCachedDevices().filter {it.deviceId != cfg.deviceId}.distinctBy{it.deviceId}.map {d -> d.toMap()+mapOf("alias" to prefs.getString("alias_"+d.deviceId,""), "keep" to (prefs.getBoolean("keep_"+d.deviceId,false) || cfg.defaultTargetId==d.deviceId))}
    }

    fun editDevice(id:String, alias:String, keep:Boolean) = synchronized(Routes) {
        val cfg=loadConfig()
        if(id.isBlank() || id==cfg.deviceId) return@synchronized
        val edit=prefs.edit().putString("alias_"+id,alias.trim().take(48)).putBoolean("keep_"+id,keep)
        if(!keep && cfg.defaultTargetId==id) edit.remove(KEY_DEFAULT_TARGET_ID)
        edit.apply()
    }

    // Bind the refresh to its original configuration, even across worker threads or a switch back.
    fun saveCachedDevices(devices: List<DeviceInfo>, expectedEpoch: Long): Boolean = synchronized(Routes) {
        if (expectedEpoch != prefs.getLong(KEY_EPOCH, 0L)) return false
        val editor = prefs.edit()
        writeDevices(editor, loadConfig().deviceId, devices, readCachedDevices())
        editor.apply()
        true
    }

    private fun writeDevices(editor: SharedPreferences.Editor, self: String, devices: List<DeviceInfo>, previous: List<DeviceInfo>) {
        val arr = JSONArray()
        val seen = mutableSetOf(self)
        val cached = previous.associateBy { it.deviceId }
        for (d in devices) {
            if (d.deviceId.isBlank() || !seen.add(d.deviceId)) continue
            val platform = DeviceInfo.resolvePlatform(d.platform, cached[d.deviceId])
            arr.put(if (platform == d.platform) d.toJson() else d.copy(platform = platform).toJson())
        }
        for(d in cached.values) if(seen.add(d.deviceId)) arr.put(d.copy(online=false,lanReachable=false).toJson())
        editor.putLong("peers_updated", System.currentTimeMillis()).putString(KEY_CACHED_DEVICES, arr.toString())
    }

    fun getHistory(): List<TransferHistoryEntry> {
        val raw = prefs.getString(KEY_HISTORY, "[]") ?: "[]"
        return try {
            val arr = JSONArray(raw)
            val list = mutableListOf<TransferHistoryEntry>()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                list.add(TransferHistoryEntry.fromJson(obj))
            }
            list
        } catch (_: Exception) {
            emptyList()
        }
    }

    @Synchronized
    fun appendHistory(entry: TransferHistoryEntry) {
        val list = getHistory().toMutableList()
        list.add(0, entry)
        val trimmed = if (list.size > MAX_HISTORY_ITEMS) list.subList(0, MAX_HISTORY_ITEMS) else list
        val arr = JSONArray()
        for (item in trimmed) arr.put(item.toJson())
        prefs.edit().putString(KEY_HISTORY, arr.toString()).apply()
    }

    @Synchronized
    fun clearHistory() {
        prefs.edit().putString(KEY_HISTORY, "[]").apply()
    }

    companion object {
        private const val PREFS_NAME = "airclip_prefs"
        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_DEVICE_NAME = "device_name"
        private const val KEY_EPOCH = "connection_epoch"
        private const val KEY_SERVER_URL = "server_url"
        private const val KEY_TOKEN = "token"
        private const val KEY_MANUAL_LAN_ADDR = "manual_lan_addr"
        private const val KEY_DEFAULT_TARGET_ID = "default_target_id"
        private const val KEY_ASK_WHEN_MULTIPLE = "ask_when_multiple"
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
        private const val KEY_HISTORY = "history_json"
        private const val MAX_HISTORY_ITEMS = 120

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
