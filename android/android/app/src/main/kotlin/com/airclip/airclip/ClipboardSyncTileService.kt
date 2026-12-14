package com.airclip.airclip

import android.app.PendingIntent
import android.content.Intent
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import androidx.annotation.RequiresApi

/**
 * Zero-power Quick Settings Tile ("AirClip 剪贴板").
 *
 * Tapping from any app collapses the shade into the 1-frame translucent
 * `ClipboardQuickSyncActivity`, reads clipboard legally on Android 10+, pushes
 * changed text to PC, pulls pending PC items, and exits with zero Flutter wakeup.
 */
@RequiresApi(Build.VERSION_CODES.N)
class ClipboardSyncTileService : TileService() {

    override fun onStartListening() {
        super.onStartListening()
        val tile = qsTile ?: return
        val enabled = runCatching { AirClipPrefs(this).isClipboardSyncEnabled() }.getOrDefault(false)
        val running = ReceiverForegroundService.currentState.running
        tile.label = "AirClip 剪贴板"
        tile.state = if (enabled || running) Tile.STATE_ACTIVE else Tile.STATE_INACTIVE
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            tile.subtitle = if (enabled || running) "增量同步" else "未开启"
        }
        tile.updateTile()
    }

    override fun onClick() {
        super.onClick()
        val launchAction = Runnable {
            val intent = Intent(this, ClipboardQuickSyncActivity::class.java).apply {
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_NO_ANIMATION)
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                val pi = PendingIntent.getActivity(
                    this,
                    7101,
                    intent,
                    PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
                )
                startActivityAndCollapse(pi)
            } else {
                @Suppress("DEPRECATION")
                startActivityAndCollapse(intent)
            }
        }

        if (isLocked) {
            unlockAndRun(launchAction)
        } else {
            launchAction.run()
        }
    }
}
