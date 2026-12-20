package com.airclip.airclip

import android.content.SharedPreferences

/** Local membership is independent of discovery freshness. All calls hold the Routes lock. */
internal class LocalDeviceList(private val store: SharedPreferences) {
    private var lastToken: String? = null
    private var prefix = ""

    // A group follows the pairing token even when the server is disconnected or the QR is LAN only.
    private fun prefix(token: String): String {
        if (lastToken != token) {
            prefix = "local_device_v1_" + AirClipNet.sha256Hex(token.toByteArray()) + "_"
            lastToken = token
        }
        return prefix
    }

    private fun state(token: String, id: String) = store.getInt(prefix(token) + id, UNKNOWN)
    // Both states suppress automatic discovery. Only REMOVED offers one-tap restoration.
    fun removed(token: String, id: String) = when (state(token, id)) {
        REMOVED, FORGOTTEN -> true
        else -> false
    }
    fun forgotten(token: String, id: String) = state(token, id) == FORGOTTEN

    fun forget(editor: SharedPreferences.Editor, token: String, id: String) {
        editor.putInt(prefix(token) + id, FORGOTTEN)
    }
    fun keep(token: String, id: String) = state(token, id) == ADDED

    fun visible(cfg: AirClipConfig, d: DeviceInfo): Boolean {
        if (!cfg.isConfigured || d.deviceId == cfg.deviceId || !validId(d.deviceId)) return false
        return when (state(cfg.token, d.deviceId)) {
            ADDED -> true
            ONLINE_ONLY -> d.online || d.lanReachable
            else -> false
        }
    }

    fun add(editor: SharedPreferences.Editor, token: String, id: String, keep: Boolean = true) {
        editor.putInt(prefix(token) + id, if (keep) ADDED else ONLINE_ONLY)
    }

    fun remove(editor: SharedPreferences.Editor, token: String, id: String) {
        editor.putInt(prefix(token) + id, REMOVED)
    }

    fun observe(editor: SharedPreferences.Editor, cfg: AirClipConfig, d: DeviceInfo, discovered: Boolean) {
        if (cfg.isConfigured && d.deviceId != cfg.deviceId && validId(d.deviceId) &&
            (discovered || d.online || d.lanReachable) && state(cfg.token, d.deviceId) == UNKNOWN) {
            add(editor, cfg.token, d.deviceId)
        }
    }

    // Dev19 actually deleted the cached row on removal. Preserve a way to restore by full ID.
    fun missingRemoved(cfg: AirClipConfig, cached: Set<String>): List<DeviceInfo> {
        val group = prefix(cfg.token)
        return store.all.mapNotNull { (key, value) ->
            if (!key.startsWith(group) || value != REMOVED) return@mapNotNull null
            val id = key.removePrefix(group)
            if (id in cached || !validId(id) || id == cfg.deviceId) return@mapNotNull null
            DeviceInfo(id, "已移除的设备", "未知平台", false, emptyList(), "", 0L)
        }
    }

    val migrated get() = store.getBoolean(MIGRATED, false)

    /** Import before the first refresh or group switch can overwrite the old evidence. */
    fun migrate(cfg: AirClipConfig, cached: () -> List<DeviceInfo>, sources: PullSources) {
        if (migrated) return
        val editor = store.edit().putBoolean(MIGRATED, true)
        val legacy = store.all
        if (cfg.isConfigured) {
            for (peer in cached()) {
                val id = peer.deviceId
                if (id == cfg.deviceId || !validId(id)) continue
                // last_seen, addresses, model and server policy alone do not prove local contact.
                if (peer.online || peer.lanReachable || id == cfg.defaultTargetId || sources.matches(cfg.deviceId, peer) ||
                    "keep_$id" in legacy || "alias_$id" in legacy) {
                    add(editor, cfg.token, id, legacy["keep_$id"] != false || id == cfg.defaultTargetId)
                }
            }
        }
        for ((key, value) in legacy) {
            if (key.startsWith("keep_")) editor.remove(key)
            if (!key.startsWith("removed_device_")) continue
            editor.remove(key)
            val id = key.removePrefix("removed_device_")
            if (!cfg.isConfigured || value != true || !validId(id) || id == cfg.deviceId) continue
            remove(editor, cfg.token, id)
            editor.remove("alias_$id")
            sources.clear(editor, id)
            if (id == cfg.defaultTargetId) editor.remove("default_target_id").remove("manual_lan_addr")
                .putBoolean("needs_target_selection", true)
        }
        editor.apply()
    }

    companion object {
        private const val MIGRATED = "local_device_list_v1_migrated"
        private const val UNKNOWN = 0
        private const val ADDED = 1
        private const val ONLINE_ONLY = 2
        private const val REMOVED = 3
        private const val FORGOTTEN = 4

        fun validId(id: String) = id.isNotBlank() && id == id.trim() && '\u0000' !in id && id.toByteArray().size <= 160
    }
}
