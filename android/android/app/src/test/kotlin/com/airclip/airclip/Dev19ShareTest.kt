package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Test
import java.io.ByteArrayInputStream

/** Isolated share lifecycle tests. No Android host, real URI, server or clipboard. */
class Dev19ShareTest {
    private val storage = SendGate.Offer(SendOption.STORAGE, LAN or RELAY)
    private fun waiting() = SendGate().apply {
        foreground(true)
        assertEquals(SendGate.Result.WAIT, resolve(check()!!, false, storage, ""))
    }

    @Test fun recoveredLanCannotStillAdvertiseServerStorage() {
        val gate = waiting()
        val button = gate.view()!!
        assertTrue(gate.choose(button))
        assertEquals(SendGate.Result.LOCAL, gate.resolve(gate.check()!!, true, null, ""))
        val view = gate.view()!!
        assertTrue(view.busy)
        assertNull(view.offer)
        assertFalse(gate.choose(button))
    }

    @Test fun recoveredLanCannotOpenItsFirstBodyInBackground() {
        val gate = waiting()
        val old = gate.view()!!
        assertEquals(SendGate.Result.LOCAL, gate.resolve(gate.check()!!, true, null, ""))
        assertTrue(gate.admit())
        gate.foreground(false) // e.g. hashing a large file before opening the first request
        assertFalse(gate.start())
        assertNull(gate.check())
        gate.foreground(true)
        assertFalse(gate.choose(old))
        assertFalse(gate.start())
        val fresh = requireNotNull(gate.check())
        assertNull(fresh.requested)
        assertEquals(SendGate.Result.LOCAL, gate.resolve(fresh, true, null, ""))
        assertTrue(gate.admit())
        assertTrue(gate.start())
        gate.foreground(false)
        assertTrue(gate.activeAdmission())
        assertFalse(gate.cancel())
        assertFalse(gate.start())
    }

    @Test fun pauseAndResumeBeforeFirstBodyCannotReuseStorageApproval() {
        val gate = waiting()
        val old = gate.view()!!
        assertTrue(gate.choose(old))
        assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(gate.check()!!, false, storage, ""))
        assertTrue(gate.admit())
        gate.foreground(false)
        gate.foreground(true)
        assertFalse(gate.start())
        val fresh = requireNotNull(gate.check())
        assertNull(fresh.requested)
        assertEquals(SendGate.Result.WAIT, gate.resolve(fresh, false, storage, ""))
        assertFalse(gate.choose(old))
        assertTrue(gate.choose(gate.view()!!))
        assertTrue(gate.cancel(user = true))
        assertFalse(gate.start())
    }

    @Test fun identicalOfferFromAnotherShareCannotGrantThisBatch() {
        val previous = waiting()
        val current = waiting()
        val button = previous.view()!!
        previous.cancel(user = true)
        assertFalse(current.choose(button))
        assertTrue(current.choose(current.view()!!))
    }

    @Test fun previousShareProbeCannotAdmitTheNextShare() {
        val previous = waiting()
        val current = waiting()
        val probe = previous.check()!!
        previous.cancel(user = true)
        assertEquals(SendGate.Result.STALE, current.resolve(probe, true, null, ""))
        assertFalse(current.admit())
    }

    @Test fun sensitiveShareDoesNotReadEitherTextSource() {
        var reads = 0
        fun source(): String { reads++; return "example" }
        assertNull(shareText(true, "synthetic", ::source, ::source))
        assertEquals(0, reads)
        val text = "  首行\n第二行  "
        assertEquals(text, shareText(false, "synthetic", { text }, ::source))
        assertEquals(0, reads)
        assertEquals(text, shareText(false, "synthetic", { null }, { text }))
        assertNull(shareText(false, "synthetic", { "airclip://pair?token=other" }, ::source))
        assertNull(shareText(false, "synthetic", { null }, { "private synthetic" }))
        assertEquals(0, reads)
    }

    @Test fun grantUrisCannotExpandOrReorderTheSelectedBatch() {
        val selected = listOf("content://test/b", "content://test/a")
        val mirrored = selected.reversed() + selected
        assertEquals(selected, shareStreams(selected, mirrored, single = false))
        assertEquals(selected, shareStreams(null, selected + selected, single = false))
        assertEquals(selected.take(1), shareStreams(null, selected.take(1), single = true))
        assertTrue(runCatching { shareStreams(selected, mirrored + "content://test/c", single = false) }.isFailure)
        assertTrue(runCatching { shareStreams(null, selected, single = true) }.isFailure)
        assertTrue(runCatching { shareStreams(emptyList(), selected, single = false) }.isFailure)
        assertTrue(runCatching { shareStreams(null, selected, single = false, explicit = true) }.isFailure)
        assertTrue(runCatching { shareStreams(listOf(null), selected.take(1), single = true) }.isFailure)
        assertTrue(runCatching { shareStreams(selected + listOf(null), selected, single = false) }.isFailure)
        assertEquals(selected, shareStreams(selected + selected, emptyList(), single = false))
        assertTrue(shareStreams<String>(null, emptyList(), single = true).isEmpty()) // text fallback
    }

    @Test fun revokedWhileReadingEndOfUriCannotEstablishContentIdentity() {
        var valid = true
        val identity = SendContentIdentity()
        val source = object : ByteArrayInputStream(byteArrayOf(1, 2, 3)) {
            override fun read(b: ByteArray, off: Int, len: Int): Int = super.read(b, off, len).also {
                if (it == -1) valid = false
            }
        }
        assertTrue(runCatching { identity.verify(source, 3) { valid } }.isFailure)
        assertNull(identity.hash)
    }
}
