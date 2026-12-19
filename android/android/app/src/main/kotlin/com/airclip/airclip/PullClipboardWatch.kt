package com.airclip.airclip

import android.app.Activity
import android.content.ClipboardManager
import android.os.Build
import java.io.Closeable
import java.util.concurrent.atomic.AtomicBoolean

/** Main-thread owner of a single action, including any WAN confirmation dialog. */
internal class PullConsent {
    class Action(val source: TargetChoice, val config: AirClipConfig, val request: LivePullRequest,
                 val close: () -> Unit)
    private var active: Action? = null
    private var awaiting = false

    fun start(action: Action) {
        cancel()
        active = action
    }

    fun offer(action: Action): Boolean {
        if (active !== action || action.request.refusal() != null) return false
        awaiting = true
        return true
    }

    fun confirm(choice: TargetChoice): Action? {
        val action = active
        if (!awaiting || action == null || action.source != choice || action.request.refusal() != null) {
            cancel()
            return null
        }
        awaiting = false
        return action
    }

    fun finish(action: Action) { if (active === action) cancel() }
    fun dismiss() { if (awaiting) cancel() }
    fun cancel() {
        awaiting = false
        active?.close?.invoke()
        active = null
    }
}

/** Observe metadata only. Neither the baseline nor later clipboard contents leave this process. */
internal class PullClipboardWatch private constructor(
    private val manager: ClipboardManager, private val focused: () -> Boolean
) : Closeable {
    private val changed = AtomicBoolean()
    private val listener = ClipboardManager.OnPrimaryClipChangedListener { changed.set(true) }
    private fun stamp(): Long? = if (Build.VERSION.SDK_INT >= 26) manager.primaryClipDescription?.timestamp else null
    private val original: Long?
    val request: LivePullRequest

    init {
        manager.addPrimaryClipChangedListener(listener)
        try {
            original = stamp()
            request = LivePullRequest { !changed.get() && focused() && runCatching { stamp() == original }.getOrDefault(false) }
        } catch (e: Exception) {
            close()
            throw e
        }
    }

    override fun close() {
        changed.set(true)
        runCatching { manager.removePrimaryClipChangedListener(listener) }
    }

    companion object {
        fun begin(activity: Activity, focused: () -> Boolean): PullClipboardWatch? = runCatching {
            if (!activity.hasWindowFocus() || !focused()) return null
            PullClipboardWatch(activity.getSystemService(ClipboardManager::class.java) ?: return null, focused)
        }.getOrNull()
    }
}
