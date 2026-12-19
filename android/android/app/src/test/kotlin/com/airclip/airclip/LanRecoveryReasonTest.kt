package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Test

class LanRecoveryReasonTest {
    @Test fun stopAndUnconfirmedAreNeverASuggestionToResume() {
        for (uncertain in listOf(true, false)) {
            val reason = LanOutbox.recoveryHint(true, uncertain, false, true, true, false)
            assertTrue(reason.contains(if (uncertain) "未确认" else "已取消"))
            assertFalse(reason.contains("继续"))
        }
    }

    @Test fun missingPermissionAndMissingReceiptNeedDifferentActions() {
        val changed = LanOutbox.recoveryHint(false, false, false, false, true, false)
        val unknown = LanOutbox.recoveryHint(false, false, true, false, true, false)
        assertTrue(changed.contains("权限"))
        assertTrue(unknown.contains("只核对"))
        assertTrue(unknown.contains("不会重发"))
        assertEquals("", LanOutbox.recoveryHint(false, false, true, true, false, false))
    }

    @Test fun noBrokenCheckpointIsPresentedAsComplete() {
        assertTrue(LanOutbox.recoveryHint(false, false, true, false, false, true).contains("已送达"))
        assertFalse(LanOutbox.recoveryHint(false, false, true, false, false, false).contains("已送达"))
    }
}
