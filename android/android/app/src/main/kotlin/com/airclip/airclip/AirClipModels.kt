package com.airclip.airclip

import org.json.JSONArray
import org.json.JSONObject
import java.net.URLDecoder
import java.net.URI
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

// Use URI for strict syntax (OkHttp repairs e.g. a missing //), then verify
// that the same address can be used by the HTTP and WebSocket clients.
internal fun validServerBase(value: String): Boolean {
    val raw = value.trim()
    if (raw.isEmpty()) return false
    val uri = runCatching { URI(raw) }.getOrNull() ?: return false
    if (!uri.scheme.equals("http", true) && !uri.scheme.equals("https", true)) return false
    val authority = uri.rawAuthority ?: return false
    if (authority.isEmpty() || '@' in authority || '%' in authority ||
        uri.rawQuery != null || uri.rawFragment != null) return false
    val colon = authority.indexOf(':', authority.lastIndexOf(']') + 1)
    if (colon >= 0) {
        val port = authority.substring(colon + 1)
        if (port.isEmpty() || port.any { it !in '0'..'9' } || (port.toIntOrNull() ?: 0) !in 1..65535) return false
    }
    return raw.toHttpUrlOrNull() != null
}

// Keep malformed values editable, including the trailing slashes in "https://".
internal fun storedServerUrl(raw: String?): String {
    val value = raw.orEmpty().trim()
    return if (value.endsWith('/') && validServerBase(value)) value.trimEnd('/') else value
}

data class DeviceInfo(
    val deviceId: String,
    val name: String,
    val platform: String,
    val online: Boolean,
    val lanAddrs: List<String>,
    val lanCertFp: String,
    val lastSeen: Long,
    val lanReachable: Boolean = false,
    val lanLatencyMs: Long = -1L,
    val bestLanAddr: String = "",
    val clipboardPullSupported: Boolean? = null,
    val lanProbeFailed: Boolean = false,
    // Display only. `online` can also be set by local discovery or a successful LAN probe.
    val publicOnline: Boolean? = null
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("device_id", deviceId)
        put("name", name)
        put("platform", platform)
        put("online", online)
        put("public_online", publicOnline)
        put("lan_addrs", JSONArray(lanAddrs))
        put("lan_cert_fp", lanCertFp)
        put("last_seen", lastSeen)
        put("lan_reachable", lanReachable)
        put("lan_latency_ms", lanLatencyMs)
        put("best_lan_addr", bestLanAddr)
        put("clipboard_pull_supported", clipboardPullSupported)
        put("lan_probe_failed", lanProbeFailed)
    }

    fun toMap(): Map<String, Any?> = mapOf(
        "device_id" to deviceId,
        "name" to name,
        "platform" to platform,
        "online" to online,
        "public_online" to publicOnline,
        "lan_addrs" to lanAddrs,
        "lan_cert_fp" to lanCertFp,
        "last_seen" to lastSeen,
        "lan_reachable" to lanReachable,
        "lan_latency_ms" to lanLatencyMs,
        "best_lan_addr" to bestLanAddr,
        "clipboard_pull_supported" to clipboardPullSupported,
        "lan_probe_failed" to lanProbeFailed
    )

    internal fun mergeUdp(previous: DeviceInfo?): DeviceInfo {
        val resolved = resolvePlatform(platform, previous)
        if (previous == null) return copy(platform = resolved)
        return previous.copy(
            name = name.ifBlank { previous.name },
            platform = resolved,
            online = true,
            lanAddrs = (lanAddrs + previous.lanAddrs).distinct(),
            lanCertFp = lanCertFp.ifBlank { previous.lanCertFp },
            lastSeen = lastSeen
        )
    }

    companion object {
        // Discovery must distinguish a missing platform from an explicit Windows update.
        fun advertisedPlatform(obj: JSONObject): String =
            (obj.opt("platform") as? String).orEmpty().trim().lowercase()

        fun resolvePlatform(platform: String, previous: DeviceInfo?): String =
            platform.trim().lowercase().ifBlank { previous?.platform.orEmpty().ifBlank { "windows" } }

        // Only a unique row with an explicit boolean can establish presence. Ignore
        // local-only keys in a server response and never infer offline from omission.
        internal fun serverDevices(rows: JSONArray): List<DeviceInfo> {
            val objects = (0 until rows.length()).mapNotNull { rows.optJSONObject(it) }
            val counts = objects.groupingBy { it.optString("device_id").trim() }.eachCount()
            return objects.mapNotNull { row ->
                val device = fromJson(row, fallbackPlatform = "")
                val id = device.deviceId
                if (id.isBlank()) return@mapNotNull null
                val presence = if (counts[id] == 1 && row.opt("device_id") == id) row.opt("online") as? Boolean else null
                device.copy(publicOnline = presence, lanReachable = false, lanLatencyMs = -1L)
            }
        }

        fun fromJson(obj: JSONObject, fallbackPlatform: String = "windows"): DeviceInfo {
            val addrsArr = obj.optJSONArray("lan_addrs")
            val addrs = mutableListOf<String>()
            if (addrsArr != null) {
                for (i in 0 until addrsArr.length()) {
                    val v = addrsArr.optString(i, "").trim()
                    if (v.isNotEmpty()) addrs.add(v)
                }
            }
            return DeviceInfo(
                deviceId = obj.optString("device_id", "").trim(),
                name = obj.optString("name", "未命名设备").ifBlank { "未命名设备" },
                platform = advertisedPlatform(obj).ifBlank { fallbackPlatform },
                online = obj.optBoolean("online", false),
                publicOnline = obj.opt("public_online") as? Boolean,
                lanAddrs = addrs,
                lanCertFp = obj.optString("lan_cert_fp", "").trim().lowercase(),
                lastSeen = when (val value = obj.opt("last_seen")) {
                    is Long -> value
                    is Int -> value.toLong()
                    else -> 0L
                },
                lanReachable = obj.optBoolean("lan_reachable", false),
                lanLatencyMs = obj.optLong("lan_latency_ms", -1L),
                bestLanAddr = obj.optString("best_lan_addr", "").trim(),
                clipboardPullSupported = obj.opt("clipboard_pull_supported") as? Boolean,
                lanProbeFailed = obj.opt("lan_probe_failed") == true
            )
        }
    }
}

data class AirClipConfig(
    val deviceId: String,
    val deviceName: String,
    val serverUrl: String,
    val token: String,
    val manualLanAddr: String,
    val defaultTargetId: String,
    val askWhenMultiple: Boolean,
    val lanProbeTimeoutMs: Int,
    val excludeFromRecents: Boolean,
    val themeMode: String, // "system" | "light" | "dark"
    val seedColor: Int,
    val autoSyncClipboardOnResume: Boolean = true,
    val receiverAutoSleepMinutes: Int = 0,
    val clipboardSyncEnabled: Boolean = false,
    val relayMaxThreads: Int = AirClipNet.MULTIPART_DEFAULT_WORKERS,
    val allowLan: Boolean = true,
    val allowVps: Boolean = true,
    val routes: Map<String,PairRoute> = emptyMap(),
    val disconnected: Boolean = false,
    // Local only. Returning to the same credentials cannot revive old work.
    val connectionEpoch: Long = 0,
    // Device-list changes must not restart sockets or unrelated transfers.
    val deviceRevision: Long = 0,
    val needsTargetSelection: Boolean = false
) {
    val isConfigured: Boolean
        get() = token.trim().isNotEmpty()

    val effectiveLanEnabled: Boolean
        get() = isConfigured // LAN discovery and policy exchange are independent of data channels.

    val hasServerUrl = validServerBase(serverUrl)

    val effectiveVpsEnabled: Boolean
        get() = hasServerUrl && !disconnected

    fun configuredMask(id: String): Int {
        val row = routes[id]
        return row?.edit?.takeIf { it in 1..7 } ?: row?.mask?.takeIf { it in 1..7 }
            // Legacy defaults are preferences too. Losing the server never grants LAN.
            ?: ((if (allowLan) LAN else 0) or (if (allowVps) DIRECT or RELAY else 0))
    }

    fun allowed(id: String): Int = configuredMask(id) and (if (effectiveVpsEnabled) 7 else LAN)
    fun manual(id:String)=routes[id]?.address ?: if(id==defaultTargetId || defaultTargetId.isBlank()) manualLanAddr else ""

    fun normalizedServerUrl(): String = if (effectiveVpsEnabled) serverUrl.trim().trimEnd('/') else ""

    fun toMap(): Map<String, Any?> = mapOf(
        "device_id" to deviceId,
        "device_name" to deviceName,
        "server_url" to serverUrl,
        "server_url_valid" to hasServerUrl,
        "connection_epoch" to connectionEpoch,
        "token" to token,
        "manual_lan_addr" to manualLanAddr,
        "default_target_id" to defaultTargetId,
        "needs_target_selection" to needsTargetSelection,
        "ask_when_multiple" to askWhenMultiple,
        "lan_probe_timeout_ms" to lanProbeTimeoutMs,
        "exclude_from_recents" to excludeFromRecents,
        "theme_mode" to themeMode,
        "seed_color" to seedColor,
        "auto_sync_clipboard_on_resume" to autoSyncClipboardOnResume,
        "receiver_auto_sleep_minutes" to receiverAutoSleepMinutes,
        "clipboard_sync_enabled" to clipboardSyncEnabled,
        "relay_max_threads" to relayMaxThreads,
        "allow_lan" to allowLan,
        "allow_vps" to allowVps
    )
}

data class TransferMeta(
    val transferId: String,
    val batchId: String,
    val batchIndex: Int,
    val batchTotal: Int,
    val fromDeviceId: String,
    val fromDeviceName: String,
    val toDeviceId: String,
    val kind: String, // "image" | "video" | "file" | "text"
    val filename: String,
    val mimeType: String,
    val size: Long,
    val mode: String, // "lan" | "stream" | "offline"
    val syncSource: String = "share", // "share" | "clipboard"
    val createdAt: Long = 0L,
    val relayVersion: Int = 1,
    val chunkSize: Int = 0
) {
    companion object {
        fun fromJson(obj: JSONObject): TransferMeta = TransferMeta(
            transferId = obj.optString("transfer_id", "").trim(),
            batchId = obj.optString("batch_id", "").trim(),
            batchIndex = obj.optInt("batch_index", 0),
            batchTotal = obj.optInt("batch_total", 1).coerceAtLeast(1),
            fromDeviceId = obj.optString("from_device_id", "").trim(),
            fromDeviceName = obj.optString("from_device_name", "远端设备").ifBlank { "远端设备" },
            toDeviceId = obj.optString("to_device_id", "").trim(),
            kind = obj.optString("kind", "file").ifBlank { "file" },
            filename = obj.optString("filename", "file").ifBlank { "file" },
            mimeType = obj.optString("mime_type", "application/octet-stream").ifBlank { "application/octet-stream" },
            size = obj.optLong("size", -1L),
            mode = obj.optString("mode", "offline").ifBlank { "offline" },
            syncSource = obj.optString("sync_source", "share").ifBlank { "share" },
            createdAt = obj.optLong("created_at", 0L),
            relayVersion = obj.optInt("relay_v", 1),
            chunkSize = obj.optInt("chunk_size", 0)
        )
    }
}

data class TransferHistoryEntry(
    val id: String,
    val timestamp: Long,
    val targetId: String,
    val targetName: String,
    val route: String, // "lan" | "p2p" | "stream" | "offline" | "failed"
    val fileCount: Int,
    val totalBytes: Long,
    val primaryKind: String, // "image" | "video" | "file" | "text"
    val summary: String,
    val error: String?,
    val durationMs: Long,
    val direction: String = "sent", // "sent" | "received"
    val syncSource: String = "share", // "share" | "clipboard"
    val textPreview: String? = null,
    val savedUri: String? = null,
    val fallback: String? = null,
    val historyId: String = "",
    // Input only. Never serialize full bodies into list responses or preferences.
    val textBody: String? = null,
    val hasFullText: Boolean = false
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("id", id)
        put("history_id", historyId)
        put("timestamp", timestamp)
        put("target_id", targetId)
        put("target_name", targetName)
        put("route", route)
        put("file_count", fileCount)
        put("total_bytes", totalBytes)
        put("primary_kind", primaryKind)
        put("summary", summary)
        if (error != null) put("error", error)
        put("duration_ms", durationMs)
        put("direction", direction)
        put("sync_source", syncSource)
        if (textPreview != null) put("text_preview", textPreview)
        if (hasFullText) put("has_full_text", true)
        if (savedUri != null) put("saved_uri", savedUri)
        if (!fallback.isNullOrBlank()) put("fallback", fallback)
    }

    fun toMap(): Map<String, Any?> = mapOf(
        "id" to id,
        "history_id" to historyId,
        "timestamp" to timestamp,
        "target_id" to targetId,
        "target_name" to targetName,
        "route" to route,
        "file_count" to fileCount,
        "total_bytes" to totalBytes,
        "primary_kind" to primaryKind,
        "summary" to summary,
        "error" to error,
        "duration_ms" to durationMs,
        "direction" to direction,
        "sync_source" to syncSource,
        "text_preview" to textPreview,
        "has_full_text" to hasFullText,
        "saved_uri" to savedUri,
        "fallback" to fallback
    )

    companion object {
        fun fromJson(obj: JSONObject): TransferHistoryEntry = TransferHistoryEntry(
            id = obj.optString("id", ""),
            historyId = obj.optString("history_id", ""),
            timestamp = obj.optLong("timestamp", 0L),
            targetId = obj.optString("target_id", ""),
            targetName = obj.optString("target_name", "目标设备"),
            route = obj.optString("route", "failed"),
            fileCount = obj.optInt("file_count", 1),
            totalBytes = obj.optLong("total_bytes", 0L),
            primaryKind = obj.optString("primary_kind", "file"),
            summary = obj.optString("summary", ""),
            error = obj.optString("error", "").ifBlank { null },
            durationMs = obj.optLong("duration_ms", 0L),
            direction = obj.optString("direction", "sent").ifBlank { "sent" },
            syncSource = obj.optString("sync_source", "share").ifBlank { "share" },
            textPreview = obj.optString("text_preview", "").ifEmpty { null },
            hasFullText = obj.optBoolean("has_full_text", false),
            savedUri = obj.optString("saved_uri", "").ifBlank { null },
            fallback = obj.optString("fallback", "").ifBlank { null }
        )
    }
}

data class PairingPayload(
    val serverUrl: String,
    val token: String,
    val targetId: String,
    val targetName: String,
    val lanAddr: String,
    val certFp: String,
    val platform: String = ""
) {
    companion object {
        fun parse(raw: String): PairingPayload? {
            val trimmed = raw.trim()
            if (!trimmed.startsWith("airclip://", ignoreCase = true)) return null
            val afterScheme = trimmed.substring("airclip://".length)
            val qIdx = afterScheme.indexOf('?')
            if (qIdx < 0) return null

            val hostAndPath = afterScheme.substring(0, qIdx).substringBefore('#')
            val host = hostAndPath.substringBefore('/').trim()
            if (!host.equals("pair", ignoreCase = true)) return null

            val rawQuery = afterScheme.substring(qIdx + 1).substringBefore('#')
            val params = LinkedHashMap<String, String>()
            if (rawQuery.isNotEmpty()) {
                for (segment in rawQuery.split('&')) {
                    if (segment.isEmpty()) continue
                    val eq = segment.indexOf('=')
                    val rawKey = if (eq >= 0) segment.substring(0, eq) else segment
                    val rawVal = if (eq >= 0) segment.substring(eq + 1) else ""
                    val key = decodeQueryComponent(rawKey)
                    val value = decodeQueryComponent(rawVal)
                    if (key.isNotEmpty() && !params.containsKey(key)) {
                        params[key] = value
                    }
                }
            }

            val url = storedServerUrl(params["url"])
            val token = params["token"]?.trim() ?: ""
            if (token.isBlank()) return null

            val targetId = params["target_id"]?.trim() ?: ""
            val targetName = params["target_name"]?.trim() ?: ""
            val lan = params["lan"]?.trim() ?: ""
            val fp = params["fp"]?.trim()?.lowercase() ?: ""

            return PairingPayload(
                serverUrl = url,
                token = token,
                targetId = targetId,
                targetName = targetName,
                lanAddr = lan,
                certFp = fp,
                platform = params["platform"].orEmpty().trim()
                    .ifBlank { params["target_platform"].orEmpty().trim() }.lowercase()
            )
        }

        private fun decodeQueryComponent(raw: String): String {
            if (raw.isEmpty()) return ""
            return try {
                URLDecoder.decode(raw, "UTF-8")
            } catch (_: Exception) {
                raw
            }
        }
    }
}
