package com.airclip.airclip

import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

internal fun pullHint(unlocked: Boolean, focused: Boolean): PullHint = when {
    !unlocked -> PullHint.LOCKED
    focused -> PullHint.CONFIRM
    else -> PullHint.OPEN
}

/** No clipboard data or network IDs enter an Intent. Each local action addresses one live entry. */
internal class PendingPullQueue(private val now: () -> Long) {
    class Entry(val deviceId: String, val name: String, deadline: Long, val channel: String,
                val summary: String, val mobile: Boolean) {
        @Volatile var hint: PullHint? = null
        @Volatile var deadline = deadline
            private set
        @Volatile var acceptedAt = Long.MAX_VALUE
        fun shorten(until: Long) { deadline = minOf(deadline, until) }
        fun secondsLeft(at: Long) = ((deadline - at).coerceAtLeast(0) + 999_999_999L) / 1_000_000_000L
        @Volatile var failure = PullReply.NOT_SENT
        val key = UUID.randomUUID().toString()
        val decision = CountDownLatch(1)
        @Volatile var trace: PullTrace? = null
        @Volatile var focus: (() -> Boolean)? = null
    }

    private val waiting = linkedMapOf<String, Entry>()
    private var active: Entry? = null

    @Synchronized fun offer(deviceId: String, label: String, deadline: Long, foreground: (() -> Boolean)?,
                            channel: String = "局域网", summary: String = "", mobile: Boolean = false): Entry? {
        expire()
        if (active != null || deadline <= now() || waiting.values.any { it.deviceId == deviceId }) return null
        val direct = foreground?.takeIf { waiting.isEmpty() }
        val entry = Entry(deviceId, label, deadline, channel, summary, mobile)
        waiting[entry.key] = entry
        if (direct != null) choose(entry.key, direct)
        return entry
    }

    private fun expire() {
        val time = now()
        waiting.values.filter { it.deadline <= time }.forEach { reject(it.key, PullReply.EXPIRED) }
    }

    @Synchronized fun pending(): List<Entry> {
        expire()
        return waiting.values.toList()
    }

    @Synchronized fun choose(key: String, focus: () -> Boolean): Boolean {
        expire()
        val selected = waiting[key] ?: return false
        val at = now()
        if (at >= selected.deadline) {
            reject(key, PullReply.EXPIRED)
            return false
        }
        selected.acceptedAt = at
        active = selected
        selected.focus = focus
        val decided = waiting.values.toList()
        waiting.clear()
        decided.forEach { it.decision.countDown() }
        return true
    }

    @Synchronized fun reject(key: String, reason: String = PullReply.CANCELLED) {
        waiting.remove(key)?.let {
            it.failure = reason
            it.decision.countDown()
        }
        active?.takeIf { it.key == key }?.focus = null
    }

    @Synchronized fun release(entry: Entry) {
        reject(entry.key)
        if (active === entry) active = null
        entry.focus = null
    }

    @Synchronized fun sending(key: String) = active?.key == key
    @Synchronized fun idle() = active == null && waiting.isEmpty()

    // All network work stays on the transport worker, outside the queue lock.
    fun await(entry: Entry, tick: (PullHint?) -> Boolean = { true }, valid: () -> Boolean): Boolean {
        var reported: PullHint? = null
        while (valid()) {
            // A slow HEAD can finish after the click. Only the decision must fit the
            // consent window. The original request and focus must still be live.
            if (entry.decision.count == 0L) {
                return entry.acceptedAt < entry.deadline && entry.focus?.invoke() == true && valid()
            }
            if (entry.deadline <= now()) {
                synchronized(this) { expire() }
                continue
            }
            val hint = entry.hint?.takeIf { it != reported }
            if (!tick(hint)) return false
            if (hint != null) reported = hint
            val left = entry.deadline - now()
            if (left > 0) entry.decision.await(minOf(left, 150_000_000L), TimeUnit.NANOSECONDS)
        }
        return false
    }
}

/** Observed revocation (including screen lock) and close are terminal, even on refocus. */
internal class PendingPullPermit(private val owner: Any, private val focused: () -> Boolean) {
    private val closed = AtomicBoolean()
    private val used = AtomicBoolean()

    fun valid(): Boolean {
        if (!closed.get() && !focused()) closed.set(true)
        return !closed.get()
    }

    fun claim(request: Any) = request === owner && valid() && used.compareAndSet(false, true)
    fun close() = closed.compareAndSet(false, true)
}
