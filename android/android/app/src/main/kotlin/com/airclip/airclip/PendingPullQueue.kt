package com.airclip.airclip

import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/** No clipboard data or network IDs enter an Intent. Each local action addresses one live entry. */
internal class PendingPullQueue(private val now: () -> Long) {
    class Entry(val deviceId: String, val label: String, val deadline: Long) {
        val key = UUID.randomUUID().toString()
        val decision = CountDownLatch(1)
        @Volatile var focus: (() -> Boolean)? = null
    }

    private val waiting = linkedMapOf<String, Entry>()
    private var active: Entry? = null

    @Synchronized fun offer(deviceId: String, label: String, deadline: Long, foreground: (() -> Boolean)?): Entry? {
        expire()
        if (active != null || deadline <= now() || waiting.values.any { it.deviceId == deviceId }) return null
        val direct = waiting.isEmpty() && foreground != null
        val entry = Entry(deviceId, label, deadline)
        waiting[entry.key] = entry
        if (direct && foreground != null) choose(entry.key, foreground)
        return entry
    }

    private fun expire() {
        val time = now()
        waiting.values.filter { it.deadline <= time }.forEach { reject(it.key) }
    }

    @Synchronized fun pending(): List<Entry> {
        expire()
        return waiting.values.toList()
    }

    // Called exactly once for an explicit app open. A collapsing chooser must never auto-send.
    @Synchronized fun opened(focus: () -> Boolean): List<Entry> {
        val choices = pending()
        if (choices.size != 1) return choices
        choose(choices.single().key, focus)
        return emptyList()
    }

    @Synchronized fun choose(key: String, focus: () -> Boolean): Boolean {
        expire()
        val selected = waiting[key] ?: return false
        active = selected
        selected.focus = focus
        val decided = waiting.values.toList()
        waiting.clear()
        decided.forEach { it.decision.countDown() }
        return true
    }

    @Synchronized fun reject(key: String) {
        waiting.remove(key)?.decision?.countDown()
    }

    @Synchronized fun release(entry: Entry) {
        reject(entry.key)
        if (active === entry) active = null
        entry.focus = null
    }

    @Synchronized fun sending(key: String) = active?.key == key

    // Only LAN workers wait. Never run peer validation while holding the queue lock.
    fun await(entry: Entry, valid: () -> Boolean): Boolean {
        while (true) {
            val left = entry.deadline - now()
            if (left <= 0 || !valid()) return false
            if (entry.decision.await(minOf(left, 150_000_000L), TimeUnit.NANOSECONDS)) {
                return entry.focus?.invoke() == true && valid() && now() < entry.deadline
            }
        }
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
