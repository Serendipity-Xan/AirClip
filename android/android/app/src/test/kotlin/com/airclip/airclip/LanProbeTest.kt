package com.airclip.airclip

import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class LanProbeTest {
    @Test fun firstSuccessCancelsSlowerProbeRegardlessOfAddressOrder() {
        val started = CountDownLatch(1)
        val stopped = CountDownLatch(1)
        val slow = CountDownLatch(1)
        val result = AirClipNet.firstSuccessfulLanProbe(listOf("slow", "fast"), 2000) { address ->
            if (address == "slow") {
                started.countDown()
                try {
                    slow.await(5, TimeUnit.SECONDS)
                } catch (_: InterruptedException) {
                    stopped.countDown()
                }
            } else if (!started.await(1, TimeUnit.SECONDS)) {
                return@firstSuccessfulLanProbe null
            }
            LanProbeResult(address, 1L, "pc", "PC")
        }
        assertEquals("fast", result?.addr)
        assertTrue(stopped.await(1, TimeUnit.SECONDS))
    }

    @Test fun failedProbesDoNotPreventTryingTheRemainingAddresses() {
        val addresses = List(10) { "candidate$it" }
        val result = AirClipNet.firstSuccessfulLanProbe(addresses, 2000) { address ->
            when (address) {
                addresses.first() -> error("unreachable")
                addresses.last() -> LanProbeResult(address, 1L, "pc", "PC")
                else -> null
            }
        }
        assertEquals(addresses.last(), result?.addr)
        assertNull(AirClipNet.firstSuccessfulLanProbe(addresses, 2000) { null })
    }
}
