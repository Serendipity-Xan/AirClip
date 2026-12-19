package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Test
import java.util.concurrent.TimeUnit

class ConsentLifetimeTest {
    @Test(timeout = 25000) fun bothOffersRemainPendingPastFifteenSeconds() {
        val offers = listOf(SendOption.STORAGE, SendOption.ONLINE).map { option ->
            val gate = SendGate().apply { foreground(true) }
            val offer = SendGate.Offer(option, LAN or RELAY)
            assertEquals(SendGate.Result.WAIT, gate.resolve(gate.check()!!, false, offer, ""))
            gate to gate.view()!!
        }
        val start = System.nanoTime()
        do {
            Thread.sleep(500)
            for ((gate, button) in offers) {
                assertEquals(button, gate.view())
                assertEquals(SendGate.Result.WAIT, gate.resolve(gate.check()!!, false, button.offer, ""))
                assertFalse(gate.admit())
                assertFalse(gate.start())
            }
        } while (System.nanoTime() - start < TimeUnit.MILLISECONDS.toNanos(15500))
        for ((gate, button) in offers) {
            assertTrue(gate.cancel(user = true))
            assertFalse(gate.choose(button))
            assertFalse(gate.start())
        }
    }
}
