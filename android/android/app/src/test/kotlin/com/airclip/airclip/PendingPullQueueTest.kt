package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

class PendingPullQueueTest {
    private var now = 1L
    private val queue = PendingPullQueue { now }
    private val focused = { true }
    private fun offer(id: String, deadline: Long = 15_000_000_000L) =
        requireNotNull(queue.offer(id, "同名设备", deadline, null))

    @Test fun foregroundBypassesWaitOnlyWhenIdle() {
        val first = requireNotNull(queue.offer("A", "A", 20, focused))
        assertTrue(queue.pending().isEmpty())
        assertTrue(queue.await(first) { true })
        assertNull(queue.offer("B", "B", 20, focused))
        queue.release(first)
        val waiting = offer("C")
        val next = requireNotNull(queue.offer("B", "B", 20, focused))
        assertEquals(listOf(waiting, next), queue.pending())
    }

    @Test fun openingAppStillRequiresExplicitConsentEvenForSingleRequest() {
        val entry = offer("A")
        repeat(2) { assertSame(entry, queue.pending().single()) }
        assertEquals(1L, entry.decision.count)
        assertNull(entry.focus)
        assertEquals(listOf(entry), queue.pending())
        assertFalse(queue.sending(entry.key))
        assertTrue(queue.choose(entry.key, focused))
        assertTrue(queue.await(entry) { true })
        assertTrue(queue.sending(entry.key))
        queue.release(entry)
        assertFalse(queue.sending(entry.key))
        assertFalse(queue.choose(entry.key, focused))
    }

    @Test fun sameNameNeedsExplicitDeviceSelectionAndAllOtherWorkersStop() {
        val first = offer("A")
        val second = offer("B")
        val third = offer("C")
        assertEquals(listOf(first, second, third), queue.pending())
        assertTrue(queue.choose(second.key, focused))
        assertTrue(queue.await(second) { true })
        for (other in listOf(first, third)) {
            assertFalse(queue.await(other) { true })
            assertFalse(queue.choose(other.key, focused))
        }
    }

    @Test fun staleDialogAndLateCleanupCannotAffectAnotherRequestFromSamePeer() {
        val old = offer("A")
        assertNull(queue.offer("A", "重试", 30, null))
        queue.reject(old.key)
        assertFalse(queue.await(old) { true })
        val fresh = offer("A")
        assertNotEquals(old.key, fresh.key)
        assertFalse(queue.choose(old.key, focused))
        queue.reject(old.key)
        assertTrue(queue.choose(fresh.key, focused))
        queue.release(old)
        assertTrue(queue.sending(fresh.key))
    }

    @Test fun expiryDoesNotSelectRemainingChoiceOrExtendDeadline() {
        val first = offer("A", 42)
        val second = offer("B", 43)
        assertEquals(2, queue.pending().size)
        now = 42
        assertFalse(queue.choose(first.key, focused))
        assertFalse(queue.await(first) { true })
        assertNull(second.focus)
        assertEquals(1L, second.decision.count)
        assertTrue(queue.choose(second.key, focused))
        now = 43
        // The decision at 42 was in time. Worker scheduling does not undo it.
        assertTrue(queue.await(second) { true })
        queue.release(second)
        assertNull(queue.offer("C", "C", now, null))
    }

    @Test fun cancellationWhileWaitingOrAfterSelectionFailsClosed() {
        val first = offer("A")
        assertFalse(queue.await(first) { false })
        queue.release(first)
        assertFalse(queue.choose(first.key, focused))
        val second = offer("B")
        assertTrue(queue.choose(second.key, focused))
        var checks = 0
        assertFalse(queue.await(second) { ++checks == 1 })
        queue.release(second)
        assertFalse(queue.choose(second.key, focused))
    }

    @Test fun windowLossBeforeWorkerWakesStopsTransfer() {
        val entry = offer("A")
        var current = true
        assertTrue(queue.choose(entry.key) { current })
        current = false
        assertFalse(queue.await(entry) { true })
        queue.release(entry)
        current = true
        assertFalse(queue.choose(entry.key, focused))
    }

    @Test fun grantBoundToOriginalInstanceSingleUseAndNeverRevivedByUnlock() {
        var unlocked = true
        val owner = listOf(1)
        val permit = PendingPullPermit(owner) { unlocked }
        assertFalse(permit.claim(listOf(1)))
        assertTrue(permit.claim(owner))
        assertFalse(permit.claim(owner))
        unlocked = false
        assertFalse(permit.valid())
        unlocked = true
        assertFalse(permit.valid())
        val closed = PendingPullPermit(owner, focused)
        closed.close()
        assertFalse(closed.valid())
        assertFalse(closed.claim(owner))
    }

    @Test fun simultaneousDialogActionsChooseAtMostOne() {
        val workers = Executors.newFixedThreadPool(2)
        try {
            repeat(20) {
                val entries = listOf(offer("A"), offer("B"))
                val ready = CountDownLatch(2)
                val attempts = entries.map { entry ->
                    workers.submit<Boolean> {
                        ready.countDown()
                        check(ready.await(3, TimeUnit.SECONDS))
                        queue.choose(entry.key, focused)
                    }
                }
                assertEquals(1, attempts.count { it.get(5, TimeUnit.SECONDS) })
                assertEquals(1, entries.count { queue.await(it) { true } })
                entries.forEach(queue::release)
            }
        } finally {
            workers.shutdownNow()
        }
    }
}
