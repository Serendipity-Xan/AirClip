package com.airclip.airclip

/** A button represents exactly one revision of one offer. No network or UI calls under this lock. */
internal class SendGate {
    data class Offer(val option: SendOption, val routes: Int, val policy: RoutePolicy? = null)
    data class Check(val revision: Long, val requested: Offer?, val resume: Long)
    data class View(val revision: Long, val offer: Offer?, val busy: Boolean, val message: String)
    enum class Result { STALE, STOP, WAIT, LOCAL, AUTHORIZED }

    private var visible = false
    private var revision = 0L
    private var resume = 0L
    private var offered: Offer? = null
    private var requested: Offer? = null
    private var message = "正在连接…"
    private var preparing = false
    private var admitted = false
    private var started = false
    private var closed = false
    private var cancelledByUser = false
    private var shown = false

    @Synchronized fun foreground(value: Boolean) {
        if (closed || started || visible == value) return
        visible = value
        revision++
        if (value) resume++
        if (!admitted) {
            preparing = false
            requested = null
            offered = null
            message = "正在连接…"
        }
    }

    @Synchronized fun check(): Check? = if (visible && !closed && !preparing)
        Check(revision, requested, resume) else null

    @Synchronized fun view(): View? = if (!visible || closed || started) null
        else View(revision, offered, preparing || requested != null, message)

    @Synchronized fun choose(button: View): Boolean {
        val action = offered ?: return false
        if (button != view() || button.busy || action.option == SendOption.NONE) return false
        requested = action
        message = "正在重新核验通道…"
        revision++ // Discard even a concurrent check which began just before this tap.
        return true
    }

    @Synchronized fun resolve(check: Check, local: Boolean, next: Offer?, reason: String): Result {
        if (check != this.check()) return Result.STALE
        val option = next?.takeUnless { it.option == SendOption.NONE }
        if (local || (requested != null && option == requested)) {
            preparing = true
            message = if (local) "正在准备局域网直传…" else "正在连接…"
            revision++
            return if (local) Result.LOCAL else Result.AUTHORIZED
        }
        if (option == null && !shown) {
            closed = true
            return Result.STOP
        }
        if (requested != null || offered != option || message != reason) revision++
        requested = null
        offered = option
        message = reason
        shown = true
        return Result.WAIT
    }

    @Synchronized fun wasOffered() = shown
    @Synchronized fun cancelled() = closed
    @Synchronized fun userCancelled() = cancelledByUser
    // Linearization point shared by onPause, cancel and final preflight. From this point only
    // the verified transport may run, and it can still be cancelled before opening its body.
    @Synchronized fun admit(): Boolean {
        if (admitted || !preparing || !visible || closed) return false
        admitted = true
        return true
    }
    @Synchronized fun cancel(user: Boolean = false): Boolean {
        if (closed || started) return false
        cancelledByUser = user
        closed = true
        revision++
        return true
    }

    @Synchronized fun start(): Boolean {
        if (closed || started || !admitted) return false
        started = true
        return true
    }
}
