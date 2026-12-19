package com.airclip.airclip

import java.io.IOException
import org.junit.Assert.*
import org.junit.Test

class LanBatchLifetimeTest {
    private val life = ReceiverLifetime()
    private val batch = ReceiverLifetime.Batch(5L, "desk-01", "phone", "b_" + "1".repeat(32))

    @Test fun sixOfTenStayAvailableThroughNinetySecondReconnectWithoutExtendingOldAccess() {
        life.enterForeground()
        repeat(6) { i ->
            life.startReceive()
            life.receivedItem(i * 1000L, i, 10)
            life.confirmed(i * 1000L, batch, i, 10)
            life.finishReceive(i * 1000L)
        }
        life.leaveForeground(5000)
        assertEquals(0, life.active)
        assertEquals(120000L, life.nextGap(5000))
        repeat(90) { s -> assertEquals(120000L - 1000L * s, life.idleDelay(5000L + 1000L * s)) }
        assertFalse(life.ordinary(95000))
        assertEquals(30000L, life.idleDelay(95000))
        life.confirmed(95000, batch, 5, 10) // duplicate
        life.confirmed(95000, batch, 6, 11) // conflicting total
        assertEquals(30000L, life.nextGap(95000))
        life.startReceive()
        assertNull(life.idleDelay(125000))
        assertNull(life.nextGap(125000)) // seventh transfer alone now protects listener
        for (i in listOf(6, 9, 8, 7)) life.confirmed(130000L + i, batch, i, 10)
        assertNull(life.nextGap(130010))
        life.finishReceive(130010)
        assertEquals(0L, life.idleDelay(135010))
    }

    @Test fun lateFirstOrdinalDoesNotPinAndExpirationIsIndependentOfForeground() {
        life.enterForeground()
        life.confirmed(0, batch, 3, 4)
        assertEquals(1L, life.nextGap(119999))
        assertNull(life.nextGap(120000))
        assertNull(life.idleDelay(120000))
        life.leaveForeground(120001)
        assertEquals(0L, life.idleDelay(123001))
        life.confirmed(124000, batch, 0, 1)
        life.confirmed(124000, batch, 2, 2)
        assertNull(life.nextGap(124000))
    }

    @Test fun concurrentLeasesAreIsolatedByFullIdentityAndCancelRevokeOrSwipeOnlyReleaseTheirOwnWork() {
        val second = batch.copy(from = "desk-02")
        val third = batch.copy(epoch = 6)
        life.confirmed(0, batch, 0, 2)
        life.confirmed(100, second, 1, 2)
        life.confirmed(200, third, 0, 2)
        assertEquals(119800L, life.nextGap(200))
        life.discard(batch)
        assertEquals(119900L, life.nextGap(200))
        life.discardUnless { it.epoch == 6L }
        assertEquals(120000L, life.nextGap(200))
        life.taskRemoved()
        life.confirmed(300, third, 1, 3)
        assertNull(life.nextGap(300))
        assertEquals(0L, life.idleDelay(300))
        life.enterForeground()
        life.leaveForeground(400)
        assertEquals(0L, life.idleDelay(3400))
    }

    @Test fun gapProtectsServiceWithoutCreatingAJobOrKeepingItAfterCancellation() {
        TransferTasks.receiptGapChanged(true)
        try {
            assertTrue(TransferTasks.needsReceiverService())
            val id = "b_${AirClipNet.randomHex(16)}"
            val next = TransferTasks.add(TransferTasks.Job(id, 6, 10, "item", "peer", 1, true))
            try {
                TransferTasks.action(listOf(next.id), "paused", whole = true)
                assertEquals("paused", next.state)
                TransferTasks.action(listOf(next.id), "cancelled", whole = true)
                assertTrue(runCatching { next.await() }.exceptionOrNull() is IOException)
            } finally { next.finish(false) }
        } finally { TransferTasks.receiptGapChanged(false) }
        assertEquals(TransferTasks.hasActiveReceiver(), TransferTasks.needsReceiverService())
    }
}
