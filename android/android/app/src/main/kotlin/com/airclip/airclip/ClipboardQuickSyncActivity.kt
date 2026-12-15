package com.airclip.airclip

import android.app.Activity
import android.content.ClipboardManager
import android.content.Context
import android.net.Uri
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Invisible 1-frame translucent Activity launched by Home Screen pinned shortcuts
 * or launcher App Shortcuts:
 *  - ACTION_SHORTCUT_PULL_CLIPBOARD: pull latest text or screenshot from PC
 *  - ACTION_SHORTCUT_PUSH_CLIPBOARD: push current phone clipboard (text or image URI) to PC
 *
 * Waits for `onWindowFocusChanged(true)` (required on Android 10+ to access clipboard),
 * immediately delegates to UploadForegroundService (which stops itself as soon as done),
 * and finishes with zero animation and zero Flutter wakeup!
 */
class ClipboardQuickSyncActivity : Activity() {

    private val dispatched = AtomicBoolean(false)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val fallbackRunnable = Runnable {
        dispatchNow()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        mainHandler.postDelayed(fallbackRunnable, 450L)
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) {
            mainHandler.removeCallbacks(fallbackRunnable)
            dispatchNow()
        }
    }

    private fun dispatchNow() {
        if (!dispatched.compareAndSet(false, true)) return
        mainHandler.removeCallbacks(fallbackRunnable)

        val prefs = AirClipPrefs(this)
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            Toast.makeText(this, "请先打开 AirClip 完成配对配置", Toast.LENGTH_LONG).show()
            finishSilently()
            return
        }

        val action = intent?.action ?: ACTION_SHORTCUT_PULL_CLIPBOARD
        if (action == ACTION_SHORTCUT_PUSH_CLIPBOARD) {
            val (clipText, clipUri) = readClipboardSafely()
            if (clipText.isNullOrBlank() && clipUri == null) {
                Toast.makeText(this, "手机剪贴板为空", Toast.LENGTH_SHORT).show()
                finishSilently()
                return
            }
            Toast.makeText(this, "正在发送手机剪贴板...", Toast.LENGTH_SHORT).show()
            UploadForegroundService.startForClipboardPush(this, clipText, clipUri, null)
        } else {
            Toast.makeText(this, "正在获取电脑剪贴板...", Toast.LENGTH_SHORT).show()
            UploadForegroundService.startForClipboardPull(this, null)
        }
        finishSilently()
    }

    private fun readClipboardSafely(): Pair<String?, Uri?> {
        return try {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return Pair(null, null)
            val clip = cm.primaryClip ?: return Pair(null, null)
            if (clip.itemCount <= 0) return Pair(null, null)
            val item = clip.getItemAt(0) ?: return Pair(null, null)
            val uri = item.uri
            val text = item.coerceToText(this)?.toString()
            Pair(text, uri)
        } catch (_: Exception) {
            Pair(null, null)
        }
    }

    override fun onDestroy() {
        mainHandler.removeCallbacks(fallbackRunnable)
        super.onDestroy()
    }

    private fun finishSilently() {
        finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }

    companion object {
        const val ACTION_SHORTCUT_PULL_CLIPBOARD = "com.airclip.ACTION_SHORTCUT_PULL_CLIPBOARD"
        const val ACTION_SHORTCUT_PUSH_CLIPBOARD = "com.airclip.ACTION_SHORTCUT_PUSH_CLIPBOARD"
    }
}
