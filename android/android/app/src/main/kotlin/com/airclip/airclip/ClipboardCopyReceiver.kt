package com.airclip.airclip

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.widget.Toast

/**
 * Handles the quick "复制" notification action for received text items.
 */
class ClipboardCopyReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        if (intent?.action != ACTION_COPY_TEXT) return
        val text = intent.getStringExtra(EXTRA_TEXT).orEmpty()
        val copied = AirClipReceiverSink.copyText(context, AirClipPrefs(context), text)
        val message = when {
            !copied -> "写入剪贴板失败"
            intent.getBooleanExtra(EXTRA_TRUNCATED, false) -> "仅复制了预览，文本已截断"
            else -> "已复制到剪贴板"
        }
        Toast.makeText(context, message, Toast.LENGTH_SHORT).show()
    }

    companion object {
        const val ACTION_COPY_TEXT = "com.airclip.ACTION_COPY_TEXT"
        const val EXTRA_TEXT = "extra_text"
        const val EXTRA_TRUNCATED = "extra_truncated"
    }
}
