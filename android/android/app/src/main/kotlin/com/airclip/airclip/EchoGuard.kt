package com.airclip.airclip

import java.security.MessageDigest

/**
 * Thread-safe echo prevention guard for bidirectional clipboard sync.
 *
 * Ensures text received from a remote PC and written to the Android clipboard
 * is NEVER echoed back within the 6-second suppression window, and also tracks
 * the last synced clipboard hash so foreground auto-sync only pushes actual changes.
 */
object EchoGuard {
    const val DEFAULT_ECHO_WINDOW_MS = 6_000L

    private val lock = Any()
    private var lastRemoteClipHash: String = ""
    private var lastRemoteClipTimestampMs: Long = 0L
    private var lastSyncedClipHash: String = ""

    fun sha256Text(text: String): String {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(text.toByteArray(Charsets.UTF_8))
        val sb = StringBuilder(digest.size * 2)
        for (b in digest) {
            sb.append(String.format("%02x", b))
        }
        return sb.toString()
    }

    /**
     * Record text that originated from a remote device (or was copied from AirClip history)
     * right before writing it to Android's ClipboardManager.
     */
    fun recordRemoteClipboard(text: String, nowMs: Long = System.currentTimeMillis()) {
        if (text.isEmpty()) return
        val hash = sha256Text(text)
        synchronized(lock) {
            lastRemoteClipHash = hash
            lastRemoteClipTimestampMs = nowMs
            lastSyncedClipHash = hash
        }
    }

    /**
     * Record text that was just pushed from Android to a remote device.
     */
    fun recordLocalPushedClipboard(text: String) {
        if (text.isEmpty()) return
        val hash = sha256Text(text)
        synchronized(lock) {
            lastSyncedClipHash = hash
        }
    }

    /**
     * Returns true if [text] matches the most recently received remote clipboard text
     * within [windowMs] (default 6 seconds).
     */
    fun isRemoteEcho(
        text: String,
        windowMs: Long = DEFAULT_ECHO_WINDOW_MS,
        nowMs: Long = System.currentTimeMillis()
    ): Boolean {
        if (text.isEmpty()) return false
        val hash = sha256Text(text)
        synchronized(lock) {
            if (lastRemoteClipHash.isEmpty()) return false
            val elapsed = nowMs - lastRemoteClipTimestampMs
            return elapsed in 0..windowMs && hash == lastRemoteClipHash
        }
    }

    /**
     * Returns true if foreground resume auto-sync should push [text]:
     * non-blank, not a remote echo, and different from the last synced clipboard content.
     */
    fun shouldAutoPushOnResume(
        text: String,
        windowMs: Long = DEFAULT_ECHO_WINDOW_MS,
        nowMs: Long = System.currentTimeMillis()
    ): Boolean {
        if (text.isBlank()) return false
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

    fun resetForTest() {
        synchronized(lock) {
            lastRemoteClipHash = ""
            lastRemoteClipTimestampMs = 0L
            lastSyncedClipHash = ""
        }
    }
}
