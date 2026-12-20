package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ClipboardShortcutsTest {
    private val request = PinAttempt(ClipShortcut.PULL, "this_request", 1_000, false, false)
    private val pinned = setOf("pin_pull_pc_clipboard")

    @Test fun directionsRetainIdsActionsAndSeparateIcons() {
        val push = ClipShortcut.PUSH
        val pull = ClipShortcut.PULL
        assertEquals("com.airclip.ACTION_SHORTCUT_PUSH_CLIPBOARD", push.action)
        assertEquals("com.airclip.ACTION_SHORTCUT_PULL_CLIPBOARD", pull.action)
        assertEquals("pin_push_phone_clipboard", push.id)
        assertEquals("pin_pull_pc_clipboard", pull.id)
        assertEquals(R.drawable.ic_shortcut_push_clip, push.icon)
        assertEquals(R.drawable.ic_shortcut_pull_clip, pull.icon)
        assertTrue(push.exists(setOf("push_phone_clipboard")))
        assertTrue(pull.exists(pinned))
        assertFalse(push.exists(pinned))
        assertFalse(pull.exists(emptySet()))
    }

    @Test fun acceptanceOrSilenceIsNeverProofOfSuccessOrRejection() {
        assertEquals("requested", request.status(emptySet(), 8_999))
        assertEquals("unconfirmed", request.status(emptySet(), 9_000))
        assertEquals("unconfirmed", request.status(null, 9_000))
        assertEquals("unconfirmed", request.status(setOf(ClipShortcut.PUSH.id), 9_000))
        assertEquals("pinned", request.status(pinned, 10_000))
    }

    @Test fun staleCallbacksAndExistingLauncherRecordsCannotConfirmRetries() {
        val retry = request.copy(alreadyPinned = true)
        assertFalse(retry.accepts("old_request"))
        assertFalse(retry.accepts(null))
        assertTrue(retry.accepts("this_request"))
        assertEquals("unconfirmed", retry.status(pinned, 9_000))
        val acknowledged = retry.copy(callback = true)
        assertEquals("requested", acknowledged.status(emptySet(), 2_000))
        assertEquals("callback_only", acknowledged.status(emptySet(), 9_000))
        assertEquals("callback_only", acknowledged.status(null, 9_000))
        assertEquals("pinned", acknowledged.status(pinned, 9_000))
    }
}
