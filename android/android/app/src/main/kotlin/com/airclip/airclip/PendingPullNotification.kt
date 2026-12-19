package com.airclip.airclip

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.SystemClock
import androidx.core.app.NotificationCompat

internal object PendingPullNotification {
    private const val CHANNEL = "airclip_pull_request"
    private const val ID = 8020
    const val SEND = "com.airclip.PULL_SEND"
    const val DETAILS = "com.airclip.PULL_DETAILS"

    fun hide(context: Context, key: String) {
        runCatching { context.getSystemService(NotificationManager::class.java)?.cancel(key, ID) }
    }

    // Failure to post must leave the request available for an explicit app open.
    fun show(context: Context, entry: PendingPullQueue.Entry) {
        val manager = context.getSystemService(NotificationManager::class.java) ?: return
        if (Build.VERSION.SDK_INT >= 33 && context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS)
            != PackageManager.PERMISSION_GRANTED) return
        try {
            if (!manager.areNotificationsEnabled()) return
            if (Build.VERSION.SDK_INT >= 26) manager.createNotificationChannel(
                NotificationChannel(CHANNEL, "剪贴板拉取请求", NotificationManager.IMPORTANCE_HIGH))
            val token = Uri.parse("airclip-pull://local/${entry.key}")
            fun open(action: String): PendingIntent {
                val intent = Intent(context, PendingPullActivity::class.java).setAction(action).setData(token)
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_MULTIPLE_TASK or
                        Intent.FLAG_ACTIVITY_NO_ANIMATION)
                return PendingIntent.getActivity(context, 0, intent, PendingIntent.FLAG_IMMUTABLE)
            }
            val refuse = PendingIntent.getBroadcast(context, 0,
                Intent(context, PendingPullRejectReceiver::class.java).setData(token), PendingIntent.FLAG_IMMUTABLE)
            val remaining = (entry.deadline - SystemClock.elapsedRealtimeNanos()) / 1_000_000L
            if (remaining < 1) return
            val notification = NotificationCompat.Builder(context, CHANNEL)
                .setSmallIcon(R.drawable.ic_qs_clipboard_sync)
                .setContentTitle("${entry.label} 请求拉取剪贴板")
                .setVisibility(NotificationCompat.VISIBILITY_SECRET)
                .setPriority(NotificationCompat.PRIORITY_HIGH)
                .setDefaults(NotificationCompat.DEFAULT_SOUND)
                .setTimeoutAfter(remaining)
                .setContentIntent(open(DETAILS))
                .setDeleteIntent(refuse)
                .addAction(NotificationCompat.Action.Builder(0, "发送", open(SEND))
                    .setAuthenticationRequired(true).build())
                .addAction(0, "拒绝", refuse)
                .build()
            manager.notify(entry.key, ID, notification)
        } catch (_: RuntimeException) {
            // Permission or channel state can change between the check and notify().
        }
    }
}

class PendingPullRejectReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val key = intent.data?.lastPathSegment ?: return
        PendingPulls.reject(key)
        PendingPullNotification.hide(context, key)
    }
}
