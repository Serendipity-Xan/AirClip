package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test

class ReceiverLifetimeTest {
    private val life = ReceiverLifetime()

    @Test fun idleBackgroundIsBoundedEvenWithRepeatedLifecycleEvents() {
        assertEquals(0L, life.idleDelay(0))
        life.enterForeground()
        life.leaveForeground(100)
        life.leaveForeground(2_000)
        assertEquals(1L, life.idleDelay(3_099))
        assertEquals(0L, life.idleDelay(3_100))
    }

    @Test fun nativeShareWithoutUiCanAcceptIncomingAndFinishFirst() {
        life.startSend()
        assertFalse(life.foreground)
        assertNull(life.idleDelay(600_000))
        life.startReceive()
        assertEquals(2, life.active)
        life.finishSend(601_000)
        life.finishSend(601_001)
        assertEquals(1, life.active)
        assertNull(life.idleDelay(900_000))
        life.finishReceive(900_000)
        assertEquals(0L, life.idleDelay(905_000))
    }

    @Test fun receiversFinishingCannotStopLongRunningSend() {
        life.enterForeground()
        life.startSend()
        life.startReceive()
        life.startReceive()
        life.leaveForeground(10)
        life.finishReceive(20)
        life.finishReceive(30)
        life.finishReceive(40)
        assertNull(life.idleDelay(500_000))
        life.finishSend(500_000)
        assertEquals(3_000L, life.idleDelay(500_000))
        assertEquals(0L, life.idleDelay(503_000))
    }

    @Test fun dequeuedStopRechecksNewWorkAndNewGapAndForeground() {
        life.enterForeground()
        life.leaveForeground(0)
        life.startReceive()
        assertNull(life.idleDelay(3_000))
        life.finishReceive(3_001)
        life.startReceive()
        life.finishReceive(7_000)
        assertEquals(3_999L, life.idleDelay(8_001))
        life.enterForeground()
        assertNull(life.idleDelay(12_000))
    }

    @Test fun outOfOrderLastIndexAndMissingPeerNeverPinReceiver() {
        life.enterForeground()
        life.startReceive()
        life.receivedItem(10, 9, 10)
        life.finishReceive(20)
        life.leaveForeground(30)
        assertEquals(1L, life.idleDelay(15_009))
        life.startReceive()
        life.receivedItem(15_011, 3, 10)
        life.finishReceive(15_012)
        assertEquals(14_998L, life.idleDelay(15_013))
        assertEquals(0L, life.idleDelay(30_011))
    }

    @Test fun multipartInitProtectsRegistrationAndInvalidMetadataCannotExtendGap() {
        life.enterForeground()
        life.leaveForeground(0)
        life.lanRequest(2_999)
        assertEquals(2_999L, life.idleDelay(3_000))
        life.startReceive()
        life.receivedItem(4_000, -1, 10)
        life.receivedItem(4_000, 2, 2)
        life.receivedItem(4_000, 0, 1)
        life.finishReceive(4_000)
        assertEquals(0L, life.idleDelay(9_000))
    }
}
