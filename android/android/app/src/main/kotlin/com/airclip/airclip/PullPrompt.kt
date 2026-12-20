package com.airclip.airclip

import android.app.Activity
import android.app.Dialog
import android.content.Context
import android.hardware.display.DisplayManager
import android.os.Build
import android.os.Handler
import android.os.SystemClock
import android.provider.Settings
import android.view.Display
import android.view.View
import android.view.WindowManager.LayoutParams
import android.widget.LinearLayout

/** Main-thread only, except for the worker's read-only check of the selected window.
 * No Activity launches, PendingIntents, clipboard queries or persisted requests. */
internal class PullPrompt(
    private val app: Context, private val theme: String, private val main: Handler,
    private val queue: PendingPullQueue, private val finished: () -> Unit
) {
    private val pulse = Runnable { refresh() }
    private var session: Session? = null
    private var overlayFailed = false
    private var done = false

    fun paused(host: Activity) {
        session?.takeIf { it.host === host }?.let { close(it) }
    }

    fun refresh() {
        if (done) return
        main.removeCallbacks(pulse)
        val entries = queue.pending()
        val current = session
        val unlocked = LiveClipboardReader.unlocked(app)
        if (!unlocked) overlayFailed = false
        if (current != null) {
            val selected = current.selected
            val live = unlocked && current.available()
            if (selected != null) {
                if (live && current.valid() && queue.sending(selected.key)) {
                    main.postDelayed(pulse, 100)
                    return
                }
                close(current)
            } else if (!live || current.entries != entries) {
                if (unlocked && !live && current.host == null) overlayFailed = true
                close(current)
            }
        }
        if (entries.isEmpty()) {
            done = true
            finished()
            return
        }
        if (session == null && unlocked) {
            val host = LiveClipboardReader.focusedHost()
            if (host != null || !overlayFailed && canOverlay(app)) {
                val next = Session(host, entries)
                session = next
                try {
                    next.show()
                } catch (_: RuntimeException) {
                    if (host == null) overlayFailed = true
                    close(next)
                }
            }
        }
        val visible = session?.takeIf { it.valid() }
        // While Android attaches a window there is no evidence of either failure
        // or focus. In particular an older peer only sees our first 102 response.
        if (unlocked && session != null && visible == null) {
            main.postDelayed(pulse, 100)
            return
        }
        val now = SystemClock.elapsedRealtimeNanos()
        for (entry in entries) {
            val hint = pullHint(unlocked, visible != null)
            if (entry.hint != hint) entry.trace?.step("prompt", hint.wire)
            entry.hint = hint
            visible?.update(entry, now)
        }
        main.postDelayed(pulse, 100)
    }

    private fun close(old: Session) {
        old.revoked = true
        old.selected?.let { queue.reject(it.key) }
        session = null
        old.dialog?.let { runCatching { it.dismiss() } }
    }

    private inner class Session(val host: Activity?, val entries: List<PendingPullQueue.Entry>) {
        private val started = SystemClock.elapsedRealtime()
        private val cards = linkedMapOf<PendingPullQueue.Entry, ConfirmationCard>()
        var dialog: Dialog? = null
        var selected: PendingPullQueue.Entry? = null
        @Volatile var revoked = false
        @Volatile private var focused = false

        fun valid() = focused && !revoked && LiveClipboardReader.unlocked(app) &&
            (host != null || canOverlay(app))

        fun available() = !revoked && dialog?.isShowing == true &&
            (host == null && canOverlay(app) || host != null && !host.isFinishing && !host.isDestroyed) &&
            (focused || SystemClock.elapsedRealtime() - started < 900)

        private fun message(entry: PendingPullQueue.Entry, at: Long): String {
            val choice = if (entries.size > 1) "\n同意后将拒绝其他请求。" else ""
            return "请求拉取当前剪贴板\n${entry.channel} · 剩余 ${entry.secondsLeft(at)} 秒$choice"
        }

        fun update(entry: PendingPullQueue.Entry, at: Long) {
            val details = cards[entry]?.details ?: return
            val value = message(entry, at)
            if (details.text != value) details.text = value
        }

        @Suppress("DEPRECATION")
        fun show() {
            val type = if (Build.VERSION.SDK_INT >= 26) LayoutParams.TYPE_APPLICATION_OVERLAY else LayoutParams.TYPE_PHONE
            val context = host ?: if (Build.VERSION.SDK_INT >= 30) {
                val display = requireNotNull(app.getSystemService(DisplayManager::class.java)?.getDisplay(Display.DEFAULT_DISPLAY))
                app.createDisplayContext(display).createWindowContext(type, null)
            } else app
            for (entry in entries) {
                cards[entry] = ConfirmationCard(entry.mobile, entry.name, entry.summary,
                    message(entry, SystemClock.elapsedRealtimeNanos()), "同意",
                    { decide(entry, false) }, { decide(entry, true) })
            }
            val box = confirmationDialog(context, theme, cards.values.toList())
            dialog = box
            val window = requireNotNull(box.window)
            if (host == null) window.setType(type)
            window.addFlags(LayoutParams.FLAG_SECURE)
            val decor = window.decorView
            decor.viewTreeObserver.addOnWindowFocusChangeListener { hasFocus ->
                if (!hasFocus && focused) revoked = true
                focused = hasFocus && !revoked && decor.isShown
                if (session === this) main.post(pulse)
            }
            box.setOnDismissListener {
                revoked = true
                if (session === this) main.post(pulse)
            }
            box.setCancelable(true)
            box.setOnCancelListener {
                revoked = true
                if (session === this) entries.forEach { queue.reject(it.key) }
            }
            if (!LiveClipboardReader.unlocked(app) || entries != queue.pending()) return
            box.show()
            // Register the focus listener before show(), and also catch a window
            // that already received focus synchronously during addView().
            focused = !revoked && decor.isShown && decor.hasWindowFocus()
        }

        private fun decide(entry: PendingPullQueue.Entry, approve: Boolean) {
            if (session !== this || selected != null || !valid() ||
                dialog?.window?.decorView?.hasWindowFocus() != true) return
            if (!approve) queue.reject(entry.key)
            else if (queue.choose(entry.key, ::valid)) {
                selected = entry
                for ((item, card) in cards) {
                    if (item === entry) {
                        card.details.text = "正在核实原请求…"
                        card.buttons.visibility = View.GONE
                    } else (card.buttons.parent as LinearLayout).visibility = View.GONE
                }
            }
            refresh()
        }
    }

    companion object {
        fun canOverlay(context: Context): Boolean = runCatching { Settings.canDrawOverlays(context) }.getOrDefault(false)
    }
}
