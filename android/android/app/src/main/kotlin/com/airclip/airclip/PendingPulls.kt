package com.airclip.airclip

import android.app.Activity
import android.content.Context
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import java.lang.ref.WeakReference

/** Memory only. The LAN worker owns both the wait and the lifetime of the selected window. */
internal object PendingPulls {
    private val main = Handler(Looper.getMainLooper())
    private val queue = PendingPullQueue(SystemClock::elapsedRealtimeNanos)
    private var screen = WeakReference<PendingPullActivity>(null)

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

    fun await(context: Context, pull: ClipboardPull, peer: DeviceInfo, expiresNanos: Long,
              initialFocus: (() -> Boolean)?, valid: () -> Boolean): Grant? {
        if (pull.confirmId.isNullOrBlank() || pull.requestId != null || peer.deviceId != pull.desktop || !valid()) return null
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
        val suffix = peer.deviceId.takeLast(minOf(6, peer.deviceId.length / 2))
        val label = "$platform …$suffix · $name"
        // Losing focus during the reverse checks cannot transfer permission to another window.
        if (initialFocus != null && !initialFocus()) return null
        val entry = queue.offer(peer.deviceId, label, deadline, initialFocus) ?: return null
        val grant = Grant(pull, entry) { main.post { screen.get()?.refresh() } }
        var accepted = false
        try {
            main.post {
                if (entry in queue.pending()) PendingPullNotification.show(app, entry)
            }
            if (!queue.await(entry, valid) || !grant.valid()) return null
            accepted = true
            return grant
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            return null
        } finally {
            if (!accepted) grant.close()
            main.post { PendingPullNotification.hide(app, entry.key) }
        }
    }

    fun opened(activity: Activity, trustedLauncher: Boolean) {
        val foreground = LiveClipboardReader.foreground(activity.applicationContext) ?: return
        if (!LiveClipboardReader.currentWindow(activity)()) return
        val choices = if (trustedLauncher) queue.opened(foreground) else queue.pending()
        if (choices.isNotEmpty()) PendingPullActivity.choose(activity, choices)
    }

    fun observe(activity: PendingPullActivity) { screen = WeakReference(activity) }
    fun pending() = queue.pending()
    fun sending(key: String) = queue.sending(key)
    fun reject(key: String) = queue.reject(key)
    fun select(key: String, focused: () -> Boolean) = focused() && queue.choose(key, focused)
}
