package com.airclip.airclip

import android.app.Activity
import android.content.Context
import android.os.Handler
import android.os.Looper
import android.os.SystemClock

/** Memory only. The transport worker owns both the wait and the lifetime of the selected window. */
internal object PendingPulls {
    private val main = Handler(Looper.getMainLooper())
    private val queue = PendingPullQueue(SystemClock::elapsedRealtimeNanos)
    private var prompt: PullPrompt? = null

    fun idle() = queue.idle()
    fun opened() { prompt?.refresh() }
    fun paused(host: Activity) { prompt?.paused(host) }

    class Grant internal constructor(
        request: ClipboardPull, private val entry: PendingPullQueue.Entry,
        private val done: () -> Unit
    ) : AutoCloseable {
        private val permit = PendingPullPermit(request) { entry.focus?.invoke() == true }
        fun valid() = permit.valid()
        fun claim(request: ClipboardPull) = permit.claim(request)
        override fun close() {
            permit.close()
            queue.release(entry)
            done()
        }
    }

    fun await(context: Context, pull: ClipboardPull, peer: DeviceInfo, theme: String, expiresNanos: Long,
              initialFocus: (() -> Boolean)?, trace: PullTrace, onFailure: (String) -> Unit,
              tick: (PullHint?) -> Boolean, remaining: (() -> Long)? = null, valid: () -> Boolean): Grant? {
        if ((pull.confirmId == null) == (pull.requestId == null) || peer.deviceId != pull.desktop || !valid()) return null
        // Convert the remaining nanoTime budget once so deep sleep also consumes the wait.
        val deadline = SystemClock.elapsedRealtimeNanos() + (expiresNanos - System.nanoTime())
        val app = context.applicationContext
        val name = peer.name.filterNot { it.isISOControl() || it.category == CharCategory.FORMAT }
            .trim().take(48).ifEmpty { peer.platform }
        val platform = when (peer.platform) {
            "windows" -> "Windows"
            "macos" -> "macOS"
            else -> "Android"
        }
        val suffix = peer.deviceId.takeLast(minOf(6, (peer.deviceId.length + 1) / 2))
        // Focus gained during reverse verification can offer a dialog, never a direct grant.
        val direct = initialFocus?.takeIf { it() }
        val channel = when {
            pull.legacyRelay -> "公网中转 · 旧版服务，短时有效"
            pull.requestId != null -> "公网中转"
            else -> "局域网"
        }
        val expired = if (pull.legacyRelay) PullReply.LEGACY_EXPIRED else PullReply.EXPIRED
        val entry = queue.offer(peer.deviceId, name, deadline, direct, channel, "$platform …$suffix",
            peer.platform == "android") ?: run {
            if (SystemClock.elapsedRealtimeNanos() >= deadline) onFailure(expired)
            trace.step("queue", "busy_or_expired", true)
            return null
        }
        entry.trace = trace
        trace.step("queue", if (entry.focus == null) "waiting" else "foreground")
        val grant = Grant(pull, entry) { main.post { prompt?.refresh() } }
        var accepted = false
        try {
            main.post {
                if (entry in queue.pending()) {
                    if (prompt == null) prompt = PullPrompt(app, theme, main, queue) { prompt = null }
                    prompt?.refresh()
                }
            }
            if (!queue.await(entry, { hint ->
                    val ok = tick(hint)
                    if (ok && remaining != null) {
                        val at = SystemClock.elapsedRealtimeNanos()
                        entry.shorten(at + remaining())
                    }
                    ok
                }, valid) || !grant.valid()) {
                val reason = when {
                    !valid() -> "revoked"
                    entry.failure == PullReply.CANCELLED -> "rejected"
                    entry.acceptedAt >= entry.deadline && SystemClock.elapsedRealtimeNanos() >= entry.deadline -> "timeout"
                    entry.focus != null -> "lost_focus"
                    else -> "rejected"
                }
                onFailure(when (reason) {
                    "timeout" -> expired
                    "rejected" -> entry.failure
                    else -> PullReply.NOT_SENT
                })
                trace.step("decision", reason, true)
                return null
            }
            trace.step("focus", "granted")
            accepted = true
            return grant
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            return null
        } finally {
            if (!accepted) grant.close()
        }
    }

    fun relay(context: Context, pull: ClipboardPull, cfg: AirClipConfig, peer: DeviceInfo, start: Long,
              initialFocus: (() -> Boolean)?, source: PullClipboardVersion, allowed: () -> Boolean) {
        val trace = PullTrace(pull, start)
        val lease = RelayPullLease(pull, cfg, PullResponder.client, allowed, start = start)
        trace.step("received", if (initialFocus == null) "background" else "foreground")
        if (!lease.pending()) {
            trace.step("pending", "denied", true)
            return
        }
        var refusal = PullReply.NOT_SENT
        val grant = await(context, pull, peer, cfg.themeMode, System.nanoTime() + lease.remainingConsent(),
            initialFocus, trace, onFailure = { refusal = it }, tick = lease::tick, remaining = lease::remainingConsent,
            valid = { source.valid() && lease.inTime() && allowed() })
        if (grant == null) {
            if (lease.inTime() && allowed()) {
                PullResponder(pull, cfg, allowed, { true }, lease::inTime, trace) { PullReply.error(refusal) }.relay(lease)
            }
            return
        }
        grant.use {
            // relay verifies the request both immediately before capture and again before POST.
            LiveClipboardReader.responder(context, pull, cfg, source, lease::inTime, it, trace, allowed).relay(lease)
        }
    }
}
