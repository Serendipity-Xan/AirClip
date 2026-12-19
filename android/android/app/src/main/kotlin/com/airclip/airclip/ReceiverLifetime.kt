package com.airclip.airclip

/** Process-local only. The manager serializes these transitions AND the actual stop under one lock. */
internal class ReceiverLifetime {
    private var receivers = 0
    private var senders = 0
    private var untilMs = 0L

    // A receipt batch is a bounded listener lease, never an additional active job.
    data class Batch(val epoch: Long, val from: String, val to: String, val id: String)
    private class Gap(val total: Int) {
        val delivered = mutableSetOf<Int>()
        var until = 0L
    }
    private val gaps = mutableMapOf<Batch, Gap>()

    fun confirmed(now: Long, batch: Batch, index: Int, total: Int) {
        if (removed || total < 2 || index !in 0 until total) return
        val gap = gaps.getOrPut(batch) { Gap(total) }
        if (gap.total != total || !gap.delivered.add(index)) return
        if (gap.delivered.size == total) gaps.remove(batch) else gap.until = now + 120_000L
    }

    fun discard(batch: Batch) { gaps.remove(batch) }
    fun discardUnless(allowed: (Batch) -> Boolean) { gaps.keys.removeAll { !allowed(it) } }
    fun forgetBatches() { gaps.clear() }

    // While a long file is active retain earlier ordinals for completion accounting,
    // but never count an expired lease as foreground-service work.
    fun nextGap(now: Long): Long? {
        if (receivers == 0) gaps.entries.removeAll { it.value.until <= now }
        return gaps.values.filter { it.until > now }.minOfOrNull { it.until - now }
    }

    fun ordinary(now: Long): Boolean = !removed && (listening || active != 0 || now < untilMs)
    @Volatile var foreground = false
        private set
    val active: Int get() = receivers + senders

    @Volatile var resident = false
        private set
    @Volatile var removed = false
        private set
    val listening: Boolean get() = foreground || resident

    fun enterForeground() {
        removed = false
        foreground = true
    }

    fun residentChanged(running: Boolean) { resident = running && !removed }

    fun taskRemoved() {
        removed = true
        foreground = false
        resident = false
        untilMs = 0L
        forgetBatches()
        // Paused work still owns its counters. Only its matching finish releases them.
    }

    fun leaveForeground(now: Long) {
        if (!foreground) return
        foreground = false
        extend(now, 3_000L) // system picker / camera
    }

    fun startReceive() { receivers++ }
    fun startSend() { senders++ }

    fun finishReceive(now: Long) {
        if (receivers == 0) return
        receivers--
        // Some peers send separate requests with no useful batch metadata.
        extend(now, 5_000L)
    }

    fun finishSend(now: Long) {
        if (senders == 0) return
        senders--
        extend(now, 3_000L)
    }

    fun receivedItem(now: Long, index: Int, total: Int) {
        // Ordinals can arrive out of order. Neither the last index nor a missing
        // item is proof of batch completion. Never wait indefinitely for a peer.
        if (total > 1 && index in 0 until total) extend(now, 15_000L)
    }

    fun lanRequest(now: Long) {
        // Multipart init arrives before the LAN server registers the session.
        extend(now, 3_000L)
    }

    private fun extend(now: Long, grace: Long) {
        if (!removed) untilMs = maxOf(untilMs, now + grace)
    }

    /** null: no timer while occupied; zero: stop now; positive: recheck after this delay. */
    fun idleDelay(now: Long): Long? = when {
        removed -> 0L
        listening || active != 0 -> null
        else -> (maxOf(untilMs, gaps.values.maxOfOrNull { it.until } ?: 0L) - now).coerceAtLeast(0L)
    }
}
