package com.airclip.airclip

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.os.Build
import android.os.Handler
import android.os.Looper
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat

/** Only MainActivity requests a start. Service and bridge state transitions run on main. */
class BackgroundOnlineService : Service() {
    private val network = object : ConnectivityManager.NetworkCallback() {
        override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
            ForegroundReceiverManager.networkChanged()
        }
        override fun onLost(network: Network) { ForegroundReceiverManager.networkChanged() }
    }

    override fun onBind(intent: Intent?) = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (!state.pending || intent?.getLongExtra(REQUEST, -1L) != requestId) {
            if (!state.active) stopSelf(startId)
            return START_NOT_STICKY
        }
        try {
            if (!enabled(this) || !notificationsAllowed(this) || !paired(this)) {
                stop(this, "请检查后台接收通知权限及设备配对状态")
                stopSelf(startId)
                return START_NOT_STICKY
            }
            val open = PendingIntent.getActivity(this, ID,
                Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP),
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
            val notification = NotificationCompat.Builder(this, CHANNEL)
                .setSmallIcon(android.R.drawable.stat_sys_download_done)
                .setContentTitle("AirClip · 后台接收")
                .setContentText("等待已配对设备发送内容，点按打开 AirClip")
                .setContentIntent(open).setOngoing(true).setOnlyAlertOnce(true)
                .setPriority(NotificationCompat.PRIORITY_LOW).setCategory(NotificationCompat.CATEGORY_SERVICE)
                .build()
            if (Build.VERSION.SDK_INT >= 29) {
                startForeground(ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
            } else startForeground(ID, notification)
            owner = this
            state.promoted()
            ForegroundReceiverManager.residentChanged(this, true)
            runCatching { getSystemService(ConnectivityManager::class.java)?.registerDefaultNetworkCallback(network) }
            complete(this)
        } catch (_: RuntimeException) {
            stop(this, START_ERROR)
            stopSelf(startId)
        }
        return START_NOT_STICKY
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        taskRemoved(this)
        super.onTaskRemoved(rootIntent)
    }

    override fun onDestroy() {
        runCatching { getSystemService(ConnectivityManager::class.java)?.unregisterNetworkCallback(network) }
        if (owner === this) {
            owner = null
            state.stop("后台接收服务已停止，请重新打开主界面")
            ForegroundReceiverManager.residentChanged(this, false)
            complete(this)
        }
        super.onDestroy()
    }

    companion object {
        private const val CHANNEL = "airclip_paired_receiver"
        private const val ID = 8020
        private const val REQUEST = "request"
        private const val START_ERROR = "系统未允许启动后台接收，请在主界面检查通知和后台运行权限后重试"
        private val state = BackgroundOnlineState()
        private val replies = mutableListOf<(Map<String, Any>) -> Unit>()
        private var owner: BackgroundOnlineService? = null
        private var requestId = 0L

        private fun prefs(ctx: Context) = ctx.getSharedPreferences(CHANNEL, Context.MODE_PRIVATE)
        private fun enabled(ctx: Context) = prefs(ctx).getBoolean("enabled", false)
        private fun paired(ctx: Context): Boolean = synchronized(Routes) {
            val store = AirClipPrefs(ctx)
            val cfg = store.loadConfig()
            cfg.isConfigured && store.getCachedDevices().any {
                it.deviceId.isNotBlank() && it.deviceId != cfg.deviceId && !store.isRemoved(it.deviceId)
            }
        }

        private fun notificationsAllowed(ctx: Context): Boolean {
            if (Build.VERSION.SDK_INT >= 33 && ContextCompat.checkSelfPermission(ctx,
                    Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return false
            val manager = ctx.getSystemService(NotificationManager::class.java) ?: return false
            if (!manager.areNotificationsEnabled()) return false
            if (Build.VERSION.SDK_INT < 26) return true
            manager.createNotificationChannel(NotificationChannel(CHANNEL, "后台接收", NotificationManager.IMPORTANCE_LOW))
            val channel = manager.getNotificationChannel(CHANNEL) ?: return false
            return channel.importance != NotificationManager.IMPORTANCE_NONE
        }

        internal fun mainEntered(ctx: Context) {
            state.mainEntered()
            restore(ctx)
        }

        internal fun restore(ctx: Context) {
            if (enabled(ctx)) reconcile(ctx.applicationContext, true)
        }

        internal fun get(ctx: Context, reply: (Map<String, Any>) -> Unit) {
            replies.add(reply)
            reconcile(ctx.applicationContext, false)
        }

        internal fun set(ctx: Context, enabled: Boolean?, visible: Boolean, reply: (Map<String, Any>) -> Unit) {
            if (enabled == null) {
                reply(state.snapshot(this.enabled(ctx)) + ("message" to "enabled 必须为布尔值"))
                return
            }
            prefs(ctx).edit().putBoolean("enabled", enabled).apply()
            replies.add(reply)
            reconcile(ctx.applicationContext, visible)
        }

        private fun reconcile(ctx: Context, visible: Boolean) {
            if (!enabled(ctx)) return stop(ctx, "")
            try {
                val start = state.request(visible, notificationsAllowed(ctx), paired(ctx))
                if (start) {
                    val id = ++requestId
                    val intent = Intent(ctx, BackgroundOnlineService::class.java).putExtra(REQUEST, id)
                    // Only requested by a resumed Activity. A normal start followed by immediate
                    // promotion can safely be cancelled before delivery (disable/removal race).
                    checkNotNull(ctx.startService(intent))
                    Handler(Looper.getMainLooper()).postDelayed({
                        if (state.pending && requestId == id) stop(ctx, "后台接收启动超时，请重试")
                    }, 4500L)
                } else if (!state.pending) {
                    if (state.active) complete(ctx) else stop(ctx, state.message)
                }
            } catch (_: RuntimeException) {
                stop(ctx, START_ERROR)
            }
        }

        private fun complete(ctx: Context) {
            val result = state.snapshot(enabled(ctx))
            val callbacks = replies.toList()
            replies.clear()
            callbacks.forEach { it(result) }
        }

        private fun stop(ctx: Context, reason: String) {
            state.stop(reason)
            owner?.let {
                owner = null
                it.stopForeground(Service.STOP_FOREGROUND_REMOVE)
                it.stopSelf()
                ForegroundReceiverManager.residentChanged(ctx, false)
            }
            complete(ctx)
        }

        @JvmStatic fun taskRemoved(context: Context) {
            state.taskRemoved()
            // Close inbound admission before pausing jobs; the manager owns both steps.
            ForegroundReceiverManager.taskRemoved()
            stop(context, state.message)
        }
    }
}
