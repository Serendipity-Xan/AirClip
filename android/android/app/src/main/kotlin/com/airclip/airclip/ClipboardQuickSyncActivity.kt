package com.airclip.airclip

import android.app.Activity
import android.content.ClipboardManager
import android.content.Context
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Invisible 1-frame translucent Activity launched by Quick Settings Tile ("AirClip 剪贴板").
 *
 * Waits for `onWindowFocusChanged(true)` (required on Android 10+ to legally read clipboard),
 * immediately delegates push + pending pull to `UploadForegroundService`, and finishes with
 * zero animation and zero Flutter engine wakeup!
 */
class ClipboardQuickSyncActivity : Activity() {

    private val dispatched = AtomicBoolean(false)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val fallbackRunnable = Runnable {
        dispatchNow()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // Safety fallback in case focus callback is delayed on some OEM ROMs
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
        if (!config.clipboardSyncEnabled) {
            Toast.makeText(this, "请先在 AirClip 开启「实时接收与剪贴板同步」", Toast.LENGTH_LONG).show()
            finishSilently()
            return
        }

        val clipText = readClipboardTextSafely()
        UploadForegroundService.startForClipboardSync(this, clipText, null)
        finishSilently()
    }

    private fun readClipboardTextSafely(): String? {
        return try {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return null
            val clip = cm.primaryClip ?: return null
            if (clip.itemCount <= 0) return null
            clip.getItemAt(0)?.coerceToText(this)?.toString()
        } catch (_: Exception) {
            null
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
}
