package com.airclip.airclip

/** A button represents exactly one revision of one offer. No network or UI calls under this lock. */
internal class SendGate {
    data class Offer(val option: SendOption, val routes: Int, val policy: RoutePolicy? = null) {
        fun covers(next: Offer) = next == this || (option == SendOption.STORAGE &&
            routes and RELAY != 0 && next == copy(option = SendOption.ONLINE))
    }
    data class Check(val revision: Long, val requested: Offer?, val resume: Long, private val owner: Any)
    data class View(val revision: Long, val offer: Offer?, val busy: Boolean, val message: String, private val owner: Any)
    enum class Result { STALE, STOP, WAIT, LOCAL, AUTHORIZED }

    // Two independent shares can have identical revisions, routes and button text.
    private val owner = Any()
    private var visible = false
    private var revision = 0L
    private var resume = 0L
    private var offered: Offer? = null
    private var requested: Offer? = null
    private var message = ""
    private var handedOff = false
    private var preparing = false
    private var admitted = false
    private var started = false
    private var closed = false
    private var cancelledByUser = false
    private var shown = false

    @Synchronized fun foreground(value: Boolean) {
        if (closed || started || handedOff || visible == value) return
        visible = value
        revision++
        if (value) resume++
        // A provisional LAN admission cannot survive a pause before the first body.
        admitted = false
        preparing = false
        requested = null
        offered = null
        message = ""
    }

    @Synchronized fun check(): Check? = if ((visible || handedOff) && !closed && !preparing)
        Check(revision, requested, resume, owner) else null

    @Synchronized fun view(): View? = if (!visible || closed || started) null
        else View(revision, offered, preparing || requested != null, message, owner)

    @Synchronized fun choose(button: View): Boolean {
        val action = offered ?: return false
        if (button != view() || button.busy || action.option == SendOption.NONE) return false
        requested = action
        message = ""
        revision++ // Discard even a concurrent check which began just before this tap.
        return true
    }

    // Only a claimed service may take ownership. Keep the choice and the change of
    // owner atomic with respect to pause, cancel, and an in-flight LAN result.
    @Synchronized fun handoff(button: View): Boolean {
        if (!choose(button)) return false
        handedOff = true
        visible = false
        return true
    }

    @Synchronized fun resolve(check: Check, local: Boolean, next: Offer?, reason: String): Result {
        if (check != this.check()) return Result.STALE
        val option = next?.takeUnless { it.option == SendOption.NONE }
        val accepted = requested
        val authorized = accepted != null && option != null &&
            (if (handedOff) accepted.covers(option) else option == accepted)
        if (local || authorized) {
            preparing = true
            if (local) {
                requested = null
                offered = null
            }
            message = ""
            revision++
            return if (local) Result.LOCAL else Result.AUTHORIZED
        }
        // Never reopen a dismissed prompt or widen an online-only grant.
        if (handedOff || (option == null && !shown)) {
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
    @Synchronized fun activeAdmission() = admitted && !closed

    // Reserve setup for one verified transport. start() arbitrates the first body with pause and cancel.
    @Synchronized fun admit(): Boolean {
        if (admitted || !preparing || !(visible || handedOff) || closed) return false
        admitted = true
        return true
    }
    @Synchronized fun cancel(user: Boolean = false): Boolean {
        if (closed || started || handedOff) return false
        cancelledByUser = user
        closed = true
        revision++
        return true
    }

    @Synchronized fun start(): Boolean {
        if (closed || started || !(visible || handedOff) || !admitted) return false
        started = true
        return true
    }
}
