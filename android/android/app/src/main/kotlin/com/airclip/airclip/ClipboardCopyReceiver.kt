package com.airclip.airclip

import android.content.BroadcastReceiver
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.widget.Toast

/**
 * Handles the quick "复制" notification action for received text items.
 */
class ClipboardCopyReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        if (intent?.action != ACTION_COPY_TEXT) return
        val text = intent.getStringExtra(EXTRA_TEXT) ?: return
        if (text.isEmpty()) return

        EchoGuard.recordRemoteClipboard(text, prefs = AirClipPrefs(context))
        val cm = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
        cm?.setPrimaryClip(ClipData.newPlainText("AirClip", text))
        Toast.makeText(context, "已复制到剪贴板", Toast.LENGTH_SHORT).show()
    }

    companion object {
        const val ACTION_COPY_TEXT = "com.airclip.ACTION_COPY_TEXT"
        const val EXTRA_TEXT = "extra_text"
    }
}
