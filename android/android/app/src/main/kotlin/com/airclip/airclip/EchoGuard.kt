package com.airclip.airclip

import java.security.MessageDigest

/**
 * Thread-safe echo prevention & incremental sync cursor for bidirectional clipboard sync.
 *
 * Industry-standard incremental clipboard semantics:
 *  1. Normalizes CRLF -> LF before SHA-256 hashing so Windows <-> Android line endings match.
 *  2. Persists the last synced clipboard hash in [AirClipPrefs] across process restarts.
 *  3. Suppresses remote-originated writes within [DEFAULT_ECHO_WINDOW_MS] (6 seconds).
 *  4. Pushes ONLY genuine incremental changes (content hash != lastSyncedClipHash).
 */
object EchoGuard {
    const val DEFAULT_ECHO_WINDOW_MS = 6_000L

    private val lock = Any()
    private var hydrated: Boolean = false
    private var lastRemoteClipHash: String = ""
    private var lastRemoteClipTimestampMs: Long = 0L
    private var lastSyncedClipHash: String = ""

    fun sha256Text(text: String): String {
        val normalized = text.replace("\r\n", "\n")
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(normalized.toByteArray(Charsets.UTF_8))
        val sb = StringBuilder(digest.size * 2)
        for (b in digest) {
            sb.append(String.format("%02x", b))
        }
        return sb.toString()
    }

    /**
     * Hydrate in-memory cursor from [AirClipPrefs] once after process start.
     */
    fun ensureHydrated(prefs: AirClipPrefs?) {
        if (prefs == null) return
        synchronized(lock) {
            if (hydrated) return
            val storedSynced = prefs.getLastSyncedClipHash()
            val storedRemote = prefs.getLastRemoteClipHash()
            val storedTs = prefs.getLastRemoteClipTimestampMs()
            if (lastSyncedClipHash.isEmpty() && storedSynced.isNotEmpty()) {
                lastSyncedClipHash = storedSynced
            }
            if (lastRemoteClipHash.isEmpty() && storedRemote.isNotEmpty()) {
                lastRemoteClipHash = storedRemote
                lastRemoteClipTimestampMs = storedTs
            }
            hydrated = true
        }
    }

    /**
     * Record existing clipboard text as baseline when the user newly enables clipboard sync,
     * so pre-existing stale clipboard text is not unexpectedly blasted to remote devices.
     */
    fun markBaseline(text: String?, prefs: AirClipPrefs? = null) {
        if (text.isNullOrEmpty()) return
        val hash = sha256Text(text)
        synchronized(lock) {
            lastSyncedClipHash = hash
            hydrated = true
        }
        prefs?.setLastSyncedClipHash(hash)
    }

    // Only automatic clipboard deliveries may skip the write. A failed write throws
    // before changing either the in-memory cursor or its persisted counterpart.
    internal fun applyRemoteText(
        text: String,
        prefs: AirClipPrefs?,
        syncSource: String,
        explicitPull: Boolean,
        write: () -> Unit
    ): Boolean {
        val duplicate = !explicitPull && syncSource == "clipboard" && isAlreadySynced(text, prefs)
        if (!duplicate) write()
        recordRemoteClipboard(text, prefs = prefs)
        return !duplicate
    }

    /** Record a successful clipboard write or refresh the echo window of a duplicate. */
    fun recordRemoteClipboard(
        text: String,
        nowMs: Long = System.currentTimeMillis(),
        prefs: AirClipPrefs? = null
    ) {
        if (text.isEmpty()) return
        val hash = sha256Text(text)
        synchronized(lock) {
            lastRemoteClipHash = hash
            lastRemoteClipTimestampMs = nowMs
            lastSyncedClipHash = hash
            hydrated = true
        }
        prefs?.setLastRemoteClipState(hash, nowMs)
    }

    /**
     * Record text that was just pushed from Android to a remote device.
     */
    fun recordLocalPushedClipboard(text: String, prefs: AirClipPrefs? = null) {
        if (text.isEmpty()) return
        val hash = sha256Text(text)
        synchronized(lock) {
            lastSyncedClipHash = hash
            hydrated = true
        }
        prefs?.setLastSyncedClipHash(hash)
    }

    /**
     * Returns true if [text] is identical to the last synced clipboard state (no incremental diff).
     */
    fun isAlreadySynced(text: String, prefs: AirClipPrefs? = null): Boolean {
        if (text.isEmpty()) return false
        ensureHydrated(prefs)
        val hash = sha256Text(text)
        synchronized(lock) {
            return lastSyncedClipHash.isNotEmpty() && hash == lastSyncedClipHash
        }
    }

    /**
     * Returns true if [text] matches the most recently received remote clipboard text
     * within [windowMs] (default 6 seconds).
     */
    fun isRemoteEcho(
        text: String,
        windowMs: Long = DEFAULT_ECHO_WINDOW_MS,
        nowMs: Long = System.currentTimeMillis(),
        prefs: AirClipPrefs? = null
    ): Boolean {
        if (text.isEmpty()) return false
        ensureHydrated(prefs)
        val hash = sha256Text(text)
        synchronized(lock) {
            if (lastRemoteClipHash.isEmpty()) return false
            val elapsed = nowMs - lastRemoteClipTimestampMs
            return elapsed in 0..windowMs && hash == lastRemoteClipHash
        }
    }

    /**
     * Returns true if incremental sync should push [text]:
     * non-blank, not a remote echo, and different from the last synced clipboard content.
     */
    fun shouldPushIncremental(
        text: String,
        windowMs: Long = DEFAULT_ECHO_WINDOW_MS,
        nowMs: Long = System.currentTimeMillis(),
        prefs: AirClipPrefs? = null
    ): Boolean {
        if (text.isBlank()) return false
        ensureHydrated(prefs)
        val hash = sha256Text(text)
        synchronized(lock) {
            if (lastRemoteClipHash.isNotEmpty()) {
                val elapsed = nowMs - lastRemoteClipTimestampMs
                if (elapsed in 0..windowMs && hash == lastRemoteClipHash) {
                    return false
                }
            }
            return hash != lastSyncedClipHash
        }
    }

    /**
     * Backwards-compatible alias for [shouldPushIncremental].
     */
    fun shouldAutoPushOnResume(
        text: String,
        windowMs: Long = DEFAULT_ECHO_WINDOW_MS,
        nowMs: Long = System.currentTimeMillis(),
        prefs: AirClipPrefs? = null
    ): Boolean = shouldPushIncremental(text, windowMs, nowMs, prefs)

    fun resetForTest() {
        synchronized(lock) {
            hydrated = false
            lastRemoteClipHash = ""
            lastRemoteClipTimestampMs = 0L
            lastSyncedClipHash = ""
        }
    }
}
