package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Test
import java.io.ByteArrayOutputStream

class Dev22PullPromptTest {
    private val headers = mapOf("x-airclip-from-id" to "desk", "x-airclip-to-id" to "phone",
        "x-airclip-pull-id" to "a".repeat(32), "x-airclip-accept-file" to "1",
        "x-airclip-pull-timeout-ms" to "14000", "x-airclip-consent-ms" to "30000")
    private val lan = requireNotNull(ClipboardPull.lan(headers, "phone"))
    private val old = ClipboardPull("desk", "phone", "cp_old")

    @Test fun stateChangesOnlyDescribeAFocusedAndUnlockedWindow() {
        assertEquals(PullHint.LOCKED, pullHint(false, true))
        assertEquals(PullHint.LOCKED, pullHint(false, false))
        assertEquals(PullHint.OPEN, pullHint(true, false))
        assertEquals(PullHint.CONFIRM, pullHint(true, true))
    }

    @Test fun repeatedHintsRequireExplicitLanSupportAndTheOriginalTicket() {
        assertFalse(lan.acceptsHints)
        assertNull(ClipboardPull.lan(headers + ("x-airclip-consent-ms" to "20000"), "phone"))
        for (flag in listOf("1", "0", "true", "01", "")) {
            val pull = requireNotNull(ClipboardPull.lan(headers + ("x-airclip-pull-hints" to flag), "phone"))
            assertEquals(flag == "1", pull.acceptsHints)
            if (pull.acceptsHints) {
                for (hint in PullHint.values()) {
                    val out = ByteArrayOutputStream()
                    pull.reportPending(out, hint)
                    val wire = out.toString("US-ASCII")
                    assertTrue(wire.contains("X-AirClip-Pull-State: pending\r\nX-AirClip-Pull-Hint: ${hint.wire}\r\n"))
                    assertTrue(wire.endsWith("X-AirClip-From-Id: phone\r\nX-AirClip-To-Id: desk\r\n\r\n"))
                }
            }
        }
    }

    @Test fun lockOpenAndFocusTransitionsNeverRestartOrChooseTheRequest() {
        var now = 0L
        val queue = PendingPullQueue { now }
        val end = lan.decisionDeadline(0L, 40_000_000_000L, now)
        val entry = requireNotNull(queue.offer("desk", "name", end, null))
        assertEquals(20L, entry.secondsLeft(now))
        for (hint in listOf(PullHint.LOCKED, PullHint.OPEN, PullHint.CONFIRM, PullHint.LOCKED, PullHint.CONFIRM)) {
            entry.hint = hint
            now += 3_000_000_000L
            assertSame(entry, queue.pending().single())
            assertEquals(1L, entry.decision.count)
            assertNull(entry.focus)
        }
        assertEquals(5L, entry.secondsLeft(now))
        entry.shorten(17_000_000_000L)
        entry.shorten(40_000_000_000L)
        assertEquals(2L, entry.secondsLeft(now))
        now = 17_000_000_000L
        assertEquals(0L, entry.secondsLeft(now))
        assertFalse(queue.choose(entry.key) { true })
        assertTrue(queue.idle())
    }

    @Test fun decisionBoundaryForLanExtendedRelayAndLegacyRelay() {
        for (pull in listOf(lan, old.copy(extendedConsent = true), old)) {
            val end = pull.decisionDeadline(0, pull.totalMs * 1_000_000L, 0)
            assertEquals(if (pull.legacyRelay) 6_000_000_000L else 20_000_000_000L, end)
            for (delta in listOf(-1L, 0L, 1L)) {
                var now = 0L
                val queue = PendingPullQueue { now }
                val entry = requireNotNull(queue.offer("desk", "name", end, null))
                var reads = 0
                val granted = queue.await(entry, {
                    now = end + delta
                    assertEquals(if (delta < 0) 1L else 0L, entry.secondsLeft(now))
                    assertEquals(delta < 0, queue.choose(entry.key) { true })
                    now = end + 100_000_000L // HEAD finishes later than the click
                    true
                }) { true }
                if (granted) {
                    val permit = PendingPullPermit(pull) { entry.focus?.invoke() == true }
                    repeat(2) { if (permit.claim(pull)) reads++ }
                }
                assertEquals(if (delta < 0) 1 else 0, reads)
                assertFalse(queue.choose(entry.key) { true })
            }
        }
    }
}
