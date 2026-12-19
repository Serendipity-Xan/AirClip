package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class BackgroundOnlineTest {
    private val state = BackgroundOnlineState()
    private val life = ReceiverLifetime()

    @Test fun preferenceAndPromotionAreSeparate() {
        assertEquals(mapOf("enabled" to false, "active" to false, "message" to ""), state.snapshot(false))
        assertTrue(state.request(true, true, true))
        assertFalse(state.request(true, true, true))
        assertFalse(state.active)
        state.promoted()
        assertEquals(mapOf("enabled" to true, "active" to true, "message" to ""), state.snapshot(true))
        state.stop("系统已停止")
        assertFalse(state.request(false, true, true))
        assertEquals("系统已停止", state.snapshot(true)["message"])
        assertFalse(state.active)
    }

    @Test fun notificationFailureUnpairedAndBackgroundCannotStart() {
        assertFalse(state.request(true, false, true))
        assertTrue(state.message.contains("通知"))
        assertFalse(state.request(true, true, false))
        assertTrue(state.message.contains("配对"))
        assertFalse(state.request(false, true, true))
        assertFalse(state.pending)
        assertTrue(state.request(true, true, true))
        state.promoted()
        assertFalse(state.request(true, false, true))
        assertFalse(state.active)
        assertTrue(state.message.contains("通知"))
    }

    @Test fun removalInvalidatesPendingStartUntilMainReturns() {
        assertTrue(state.request(true, true, true))
        repeat(2) { state.taskRemoved() }
        assertFalse(state.pending)
        assertFalse(state.request(true, true, true))
        assertEquals(true, state.snapshot(true)["enabled"])
        assertFalse(state.active)
        state.mainEntered()
        assertTrue(state.request(true, true, true))
        assertFalse(state.active)
    }

    @Test fun residentSurvivesLockScreenAndBatchGapsWithoutPretendingUiIsActive() {
        life.enterForeground()
        life.residentChanged(true)
        life.leaveForeground(100)
        assertFalse(life.foreground)
        assertTrue(life.listening)
        assertNull(life.idleDelay(600_000))
        life.startReceive()
        life.finishReceive(700_000)
        assertNull(life.idleDelay(900_000))
        life.startSend()
        life.residentChanged(false)
        assertNull(life.idleDelay(1_000_000))
        life.finishSend(1_000_000)
        assertEquals(0L, life.idleDelay(1_003_000))
    }

    @Test fun removalBeatsActiveWorkAndLateCallbacksButDoesNotConsumeCounts() {
        life.enterForeground()
        life.residentChanged(true)
        life.startReceive()
        life.startSend()
        repeat(2) { life.taskRemoved() }
        life.residentChanged(true)
        life.receivedItem(5, 0, 10)
        life.lanRequest(6)
        life.finishSend(7)
        assertFalse(life.listening)
        assertEquals(0L, life.idleDelay(8))
        life.enterForeground()
        assertEquals(1, life.active)
        assertFalse(life.resident)
        life.residentChanged(true)
        life.finishReceive(9)
        assertEquals(0, life.active)
        assertNull(life.idleDelay(10))
    }
}
