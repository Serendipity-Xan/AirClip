package com.airclip.airclip

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.Executors
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Opt-in Live Receiver & Incremental Clipboard Sync Foreground Service
 * (strictly OFF by default -> 0% idle battery!).
 *
 * Power-optimized architecture when enabled by the user:
 *  1. Zero-polling LAN HTTPS + blocking UDP 18444 responder (0 periodic wakeups)
 *  2. Dynamic Wi-Fi MulticastLock: held ONLY while screen is ON + Wi-Fi connected;
 *     released immediately on SCREEN_OFF or cellular so Wi-Fi hardware filters broadcasts
 *  3. Network-aware WebSocket: pauses reconnects when offline (0 wakeups in airplane/no-signal)
 *     and recovers immediately on network/Wi-Fi IP change
 *  4. Reduced client ping interval (50s; server already pings every 25s) & idle thread scale-to-0
 *  5. Incremental clipboard sync: coalesces offline clipboard backlog to latest item only
 */
class ReceiverForegroundService : Service() {

    private lateinit var prefs: AirClipPrefs
    private lateinit var notificationManager: NotificationManager
    private val mainHandler = Handler(Looper.getMainLooper())
    private val transferExecutor = ThreadPoolExecutor(
        3,
        3,
        30L,
        TimeUnit.SECONDS,
        LinkedBlockingQueue()
    ).apply {
        allowCoreThreadTimeOut(true)
    }
    private val p2pExecutor = Executors.newCachedThreadPool()
    private val isActive = AtomicBoolean(false)

    private var lanServer: LanHttpsReceiverServer? = null
    private var udpDiscoveryResponder: LanUdpDiscoveryResponder? = null
    private var okHttpClient: OkHttpClient? = null
    private var webSocket: WebSocket? = null
    private var certFp: String = ""
    @Volatile
    private var lanAddrs: List<String> = emptyList()
    private var reconnectBackoffMs: Long = 2_000L

    @Volatile
    private var isScreenOn: Boolean = true
    @Volatile
    private var isOnWifi: Boolean = false
    @Volatile
    private var hasNetwork: Boolean = true

    private var screenReceiver: BroadcastReceiver? = null
    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    private val autoSleepRunnable = Runnable {
        if (!isActive.get()) return@Runnable
        prefs.setClipboardSyncEnabled(false)
        postSleepNotification()
        stopReceiverInternal()
    }

    private val reconnectRunnable = Runnable {
        if (isActive.get() && hasNetwork) {
            connectWebSocket()
        }
    }

    override fun onCreate() {
        super.onCreate()
        prefs = AirClipPrefs(this)
        notificationManager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        ensureChannels()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            prefs.setClipboardSyncEnabled(false)
            stopReceiverInternal()
            return START_NOT_STICKY
        }

        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            prefs.setClipboardSyncEnabled(false)
            updatePublishedState(
                running = false,
                wsConnected = false,
                lanAddr = "",
                lanPort = 0,
                autoSleepMinutes = config.receiverAutoSleepMinutes,
                lastError = "请先完成配对配置"
            )
            stopSelf()
            return START_NOT_STICKY
        }

        // If Android restarted a sticky service after user already disabled bundled sync, exit cleanly.
        if (intent == null && !config.clipboardSyncEnabled) {
            stopSelf()
            return START_NOT_STICKY
        }

        prefs.setClipboardSyncEnabled(true)
        startForegroundSafe(buildOngoingNotification("正在启动实时接收与同步...", "初始化局域网通道与低功耗信令"))

        if (!isActive.compareAndSet(false, true)) {
            // Already running: refresh auto-sleep timer and notification
            resetIdleTimer()
            refreshOngoingNotification()
            return START_STICKY
        }

        transferExecutor.execute {
            startReceiverComponents()
        }
        return START_STICKY
    }

    private fun startReceiverComponents() {
        val config = prefs.loadConfig()
        try {
            EchoGuard.ensureHydrated(prefs)
            initPowerAndNetworkObservers()

            val identity = SelfSignedTlsIdentity.getOrCreate(this)
            certFp = identity.certFingerprintHex

            val server = LanHttpsReceiverServer(
                context = applicationContext,
                prefs = prefs,
                identity = identity,
                onActivity = { resetIdleTimer() }
            )
            val port = server.start(LanHttpsReceiverServer.DEFAULT_LAN_PORT)
            lanServer = server

            val udpResponder = LanUdpDiscoveryResponder(
                context = applicationContext,
                tokenProvider = { prefs.loadConfig().token },
                deviceIdProvider = { prefs.loadConfig().deviceId },
                deviceNameProvider = { prefs.loadConfig().deviceName },
                certFpProvider = { certFp },
                lanPortProvider = { lanServer?.boundPort ?: port }
            )
            // Only acquire MulticastLock initially if screen is ON and Wi-Fi is active
            udpResponder.start(
                port = AirClipNet.UDP_DISCOVERY_PORT,
                initialMulticastEnabled = isScreenOn && isOnWifi
            )
            udpDiscoveryResponder = udpResponder

            val localIps = AirClipNet.collectLocalLanIpv4Addresses()
            lanAddrs = localIps.map { "$it:$port" }
            val primaryLan = lanAddrs.firstOrNull().orEmpty()

            // Server already pings every 25s (pong timeout 60s). Using 50s client ping
            // cuts client-originated radio wakeups by 60% while still catching dead NAT links.
            okHttpClient = OkHttpClient.Builder()
                .connectTimeout(10, TimeUnit.SECONDS)
                .readTimeout(0, TimeUnit.MILLISECONDS) // Required for long-lived WebSockets
                .pingInterval(50, TimeUnit.SECONDS)
                .build()

            updatePublishedState(
                running = true,
                wsConnected = false,
                lanAddr = primaryLan,
                lanPort = port,
                autoSleepMinutes = config.receiverAutoSleepMinutes,
                lastError = null
            )
            resetIdleTimer()
            refreshOngoingNotification()

            if (config.normalizedServerUrl().isNotEmpty() && hasNetwork) {
                connectWebSocket()
            }
        } catch (e: Exception) {
            prefs.setClipboardSyncEnabled(false)
            updatePublishedState(
                running = false,
                wsConnected = false,
                lanAddr = "",
                lanPort = 0,
                autoSleepMinutes = config.receiverAutoSleepMinutes,
                lastError = e.message ?: "启动实时接收失败"
            )
            stopReceiverInternal()
        }
    }

    private fun initPowerAndNetworkObservers() {
        val pm = getSystemService(Context.POWER_SERVICE) as? PowerManager
        isScreenOn = pm?.isInteractive ?: true

        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
        if (cm != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val activeNet = cm.activeNetwork
            val caps = activeNet?.let { cm.getNetworkCapabilities(it) }
            hasNetwork = caps != null && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            isOnWifi = caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
        } else {
            hasNetwork = true
            isOnWifi = AirClipNet.collectLocalLanIpv4Addresses().isNotEmpty()
        }

        // Register screen ON/OFF observer to release MulticastLock during screen-off deep sleep
        if (screenReceiver == null) {
            val receiver = object : BroadcastReceiver() {
                override fun onReceive(context: Context?, intent: Intent?) {
                    when (intent?.action) {
                        Intent.ACTION_SCREEN_OFF -> {
                            isScreenOn = false
                            udpDiscoveryResponder?.setMulticastLockEnabled(false)
                        }
                        Intent.ACTION_SCREEN_ON -> {
                            isScreenOn = true
                            udpDiscoveryResponder?.setMulticastLockEnabled(isOnWifi)
                        }
                    }
                }
            }
            screenReceiver = receiver
            val filter = IntentFilter().apply {
                addAction(Intent.ACTION_SCREEN_ON)
                addAction(Intent.ACTION_SCREEN_OFF)
            }
            try {
                ContextCompat.registerReceiver(this, receiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
            } catch (_: Exception) {
                screenReceiver = null
            }
        }

        // Register network callback to pause WS reconnects while offline and refresh IP on Wi-Fi switch
        if (cm != null && networkCallback == null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            val cb = object : ConnectivityManager.NetworkCallback() {
                override fun onAvailable(network: Network) {
                    val caps = cm.getNetworkCapabilities(network)
                    hasNetwork = true
                    isOnWifi = caps?.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) == true
                    udpDiscoveryResponder?.setMulticastLockEnabled(isScreenOn && isOnWifi)
                    handleNetworkOrIpUpdated(triggerReconnectIfNeeded = true)
                }

                override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) {
                    hasNetwork = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    isOnWifi = caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
                    udpDiscoveryResponder?.setMulticastLockEnabled(isScreenOn && isOnWifi)
                }

                override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
                    handleNetworkOrIpUpdated(triggerReconnectIfNeeded = false)
                }

                override fun onLost(network: Network) {
                    val activeNet = cm.activeNetwork
                    val caps = activeNet?.let { cm.getNetworkCapabilities(it) }
                    hasNetwork = caps != null && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    isOnWifi = caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
                    udpDiscoveryResponder?.setMulticastLockEnabled(isScreenOn && isOnWifi)
                    if (!hasNetwork) {
                        // Zero wakeups while offline/airplane mode!
                        mainHandler.removeCallbacks(reconnectRunnable)
                    } else {
                        handleNetworkOrIpUpdated(triggerReconnectIfNeeded = true)
                    }
                }
            }
            try {
                cm.registerDefaultNetworkCallback(cb)
                networkCallback = cb
            } catch (_: Exception) {
                networkCallback = null
            }
        }
    }

    private fun teardownPowerAndNetworkObservers() {
        screenReceiver?.let {
            try {
                unregisterReceiver(it)
            } catch (_: Exception) {
            }
        }
        screenReceiver = null

        networkCallback?.let { cb ->
            try {
                val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                cm?.unregisterNetworkCallback(cb)
            } catch (_: Exception) {
            }
        }
        networkCallback = null
    }

    private fun handleNetworkOrIpUpdated(triggerReconnectIfNeeded: Boolean) {
        if (!isActive.get()) return
        val port = lanServer?.boundPort ?: 0
        if (port > 0) {
            val freshAddrs = AirClipNet.collectLocalLanIpv4Addresses().map { "$it:$port" }
            if (freshAddrs != lanAddrs) {
                lanAddrs = freshAddrs
                val cfg = prefs.loadConfig()
                updatePublishedState(
                    running = true,
                    wsConnected = currentState.wsConnected,
                    lanAddr = freshAddrs.firstOrNull().orEmpty(),
                    lanPort = port,
                    autoSleepMinutes = cfg.receiverAutoSleepMinutes,
                    lastError = currentState.lastError
                )
                refreshOngoingNotification()
                // Push updated LAN address to active WebSocket immediately
                if (currentState.wsConnected) {
                    sendHelloOverSocket(webSocket)
                }
            }
        }
        if (triggerReconnectIfNeeded && hasNetwork && !currentState.wsConnected) {
            val cfg = prefs.loadConfig()
            if (cfg.normalizedServerUrl().isNotEmpty()) {
                reconnectBackoffMs = 2_000L
                mainHandler.removeCallbacks(reconnectRunnable)
                mainHandler.postDelayed(reconnectRunnable, 400L)
            }
        }
    }

    private fun sendHelloOverSocket(ws: WebSocket?) {
        val socket = ws ?: return
        val freshCfg = prefs.loadConfig()
        val hello = JSONObject().apply {
            put("type", "hello")
            put("device_id", freshCfg.deviceId)
            put("name", freshCfg.deviceName)
            put("platform", "android")
            put("lan_addrs", JSONArray(lanAddrs))
            put("lan_cert_fp", certFp)
        }.toString()
        runCatching { socket.send(hello) }
    }

    private fun connectWebSocket() {
        if (!isActive.get()) return
        val config = prefs.loadConfig()
        val base = config.normalizedServerUrl()
        if (base.isEmpty() || config.token.isBlank()) return

        val wsUrl = when {
            base.startsWith("https://", ignoreCase = true) -> "wss://" + base.substring(8) + "/api/v1/ws"
            base.startsWith("http://", ignoreCase = true) -> "ws://" + base.substring(7) + "/api/v1/ws"
            else -> "wss://$base/api/v1/ws"
        }

        val request = Request.Builder()
            .url(wsUrl)
            .header("Authorization", "Bearer ${config.token}")
            .build()

        webSocket?.cancel()
        webSocket = okHttpClient?.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                reconnectBackoffMs = 2_000L
                val freshCfg = prefs.loadConfig()
                sendHelloOverSocket(webSocket)

                updatePublishedState(
                    running = true,
                    wsConnected = true,
                    lanAddr = lanAddrs.firstOrNull().orEmpty(),
                    lanPort = lanServer?.boundPort ?: 0,
                    autoSleepMinutes = freshCfg.receiverAutoSleepMinutes,
                    lastError = null
                )
                refreshOngoingNotification()
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                handleWsMessage(text)
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                webSocket.close(1000, null)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                onWsDisconnected(null)
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                onWsDisconnected(t.message)
            }
        })
    }

    private fun onWsDisconnected(errorMsg: String?) {
        if (!isActive.get()) return
        val cfg = prefs.loadConfig()
        updatePublishedState(
            running = true,
            wsConnected = false,
            lanAddr = lanAddrs.firstOrNull().orEmpty(),
            lanPort = lanServer?.boundPort ?: 0,
            autoSleepMinutes = cfg.receiverAutoSleepMinutes,
            lastError = errorMsg
        )
        refreshOngoingNotification()

        mainHandler.removeCallbacks(reconnectRunnable)
        if (!hasNetwork) {
            // Pause reconnect timer completely while offline; NetworkCallback will resume immediately.
            return
        }
        val delay = reconnectBackoffMs
        reconnectBackoffMs = (reconnectBackoffMs * 2L).coerceAtMost(60_000L)
        mainHandler.postDelayed(reconnectRunnable, delay)
    }

    private fun handleWsMessage(raw: String) {
        val json = runCatching { JSONObject(raw) }.getOrNull() ?: return
        when (json.optString("type", "")) {
            "welcome" -> {
                val devicesArr = json.optJSONArray("devices")
                if (devicesArr != null) {
                    mergeAndSaveDevices(devicesArr)
                }
                val pendingArr = json.optJSONArray("pending_items")
                if (pendingArr != null && pendingArr.length() > 0) {
                    val items = mutableListOf<TransferMeta>()
                    for (i in 0 until pendingArr.length()) {
                        val obj = pendingArr.optJSONObject(i) ?: continue
                        val meta = TransferMeta.fromJson(obj)
                        if (meta.transferId.isNotBlank()) items.add(meta)
                    }
                    if (items.isNotEmpty()) {
                        resetIdleTimer()
                        transferExecutor.execute {
                            val cfg = prefs.loadConfig()
                            val base = cfg.normalizedServerUrl()
                            // Incremental clipboard sync: keep all files/shares, coalesce backlog clipboard texts to latest only
                            val (toPull, staleClips) = AirClipNet.coalescePendingItems(items)
                            for (stale in staleClips) {
                                AirClipNet.ackRelayItem(base, cfg.token, stale.transferId)
                            }
                            for (item in toPull) {
                                val res = AirClipNet.pullRelayItem(
                                    context = applicationContext,
                                    prefs = prefs,
                                    serverUrl = base,
                                    token = cfg.token,
                                    meta = item.copy(mode = item.mode.ifBlank { "offline" }),
                                    postNotification = true
                                )
                                if (res.isSuccess) {
                                    AirClipNet.ackRelayItem(base, cfg.token, item.transferId)
                                }
                            }
                        }
                    }
                }
            }
            "devices_updated" -> {
                val devicesArr = json.optJSONArray("devices")
                if (devicesArr != null) {
                    mergeAndSaveDevices(devicesArr)
                }
            }
            "incoming_transfer" -> {
                val transferObj = json.optJSONObject("transfer") ?: return
                val meta = TransferMeta.fromJson(transferObj)
                if (meta.transferId.isBlank()) return
                resetIdleTimer()
                transferExecutor.execute {
                    val cfg = prefs.loadConfig()
                    val base = cfg.normalizedServerUrl()
                    val res = AirClipNet.pullRelayItem(
                        context = applicationContext,
                        prefs = prefs,
                        serverUrl = base,
                        token = cfg.token,
                        meta = meta,
                        postNotification = true
                    )
                    if (res.isSuccess && meta.mode == "offline") {
                        AirClipNet.ackRelayItem(base, cfg.token, meta.transferId)
                    }
                    resetIdleTimer()
                }
            }
            "p2p_offer" -> {
                val sessionId = json.optString("session_id", "").trim()
                if (sessionId.isEmpty()) return
                val candsArr = json.optJSONArray("candidates")
                val peerCandidates = mutableListOf<String>()
                if (candsArr != null) {
                    for (i in 0 until candsArr.length()) {
                        val c = candsArr.optString(i, "").trim()
                        if (c.isNotEmpty()) peerCandidates.add(c)
                    }
                }
                resetIdleTimer()
                p2pExecutor.execute {
                    val cfg = prefs.loadConfig()
                    if (cfg.token.isBlank()) return@execute
                    AirClipP2P.handleIncomingOffer(
                        token = cfg.token,
                        sessionId = sessionId,
                        peerCandidateStrings = peerCandidates,
                        sendAnswer = { localCandidates ->
                            val answerJson = JSONObject().apply {
                                put("type", "p2p_answer")
                                put("session_id", sessionId)
                                put("candidates", JSONArray(localCandidates))
                            }.toString()
                            runCatching { webSocket?.send(answerJson) }
                        },
                        onActivity = { resetIdleTimer() },
                        onReceiveFile = { meta, stream ->
                            val incoming = AirClipReceiverSink.IncomingMeta(
                                transferId = "p2p_${sessionId}_${meta.batchIndex}",
                                batchId = meta.batchId,
                                batchIndex = meta.batchIndex,
                                batchTotal = meta.batchTotal,
                                fromDeviceId = meta.fromDeviceId,
                                fromDeviceName = meta.fromDeviceName,
                                kind = meta.kind,
                                filename = meta.filename,
                                mimeType = meta.mimeType,
                                size = meta.size,
                                mode = "p2p",
                                syncSource = meta.syncSource
                            )
                            val outcome = AirClipReceiverSink.receiveStream(
                                context = applicationContext,
                                prefs = prefs,
                                meta = incoming,
                                inputStream = stream,
                                postNotification = true
                            )
                            resetIdleTimer()
                            outcome.ok
                        }
                    )
                }
            }
        }
    }

    private fun mergeAndSaveDevices(arr: JSONArray) {
        val cfg = prefs.loadConfig()
        val prevById = prefs.getCachedDevices().associateBy { it.deviceId }
        val updated = mutableListOf<DeviceInfo>()
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            val d = DeviceInfo.fromJson(obj)
            if (d.deviceId.isBlank() || d.deviceId == cfg.deviceId) continue
            val prev = prevById[d.deviceId]
            updated.add(
                d.copy(
                    lanAddrs = (d.lanAddrs + (prev?.lanAddrs ?: emptyList())).distinct(),
                    lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() },
                    lanReachable = prev?.lanReachable ?: false,
                    lanLatencyMs = prev?.lanLatencyMs ?: -1L,
                    bestLanAddr = prev?.bestLanAddr.orEmpty()
                )
            )
        }
        prefs.saveCachedDevices(updated)
        AirClipReceiverSink.broadcastHistoryUpdated(this)
    }

    private fun resetIdleTimer() {
        mainHandler.removeCallbacks(autoSleepRunnable)
        val mins = prefs.loadConfig().receiverAutoSleepMinutes
        if (mins > 0 && isActive.get()) {
            val delayMs = mins.toLong() * 60_000L
            mainHandler.postDelayed(autoSleepRunnable, delayMs)
        }
    }

    private fun stopReceiverInternal() {
        isActive.set(false)
        mainHandler.removeCallbacks(autoSleepRunnable)
        mainHandler.removeCallbacks(reconnectRunnable)
        teardownPowerAndNetworkObservers()

        try {
            webSocket?.close(1000, "user stopped")
        } catch (_: Exception) {
        }
        webSocket = null

        try {
            udpDiscoveryResponder?.stop()
        } catch (_: Exception) {
        }
        udpDiscoveryResponder = null

        try {
            lanServer?.stop()
        } catch (_: Exception) {
        }
        lanServer = null

        try {
            okHttpClient?.dispatcher?.executorService?.shutdown()
            okHttpClient?.connectionPool?.evictAll()
        } catch (_: Exception) {
        }
        okHttpClient = null

        val sleepMins = runCatching { prefs.loadConfig().receiverAutoSleepMinutes }.getOrDefault(0)
        updatePublishedState(
            running = false,
            wsConnected = false,
            lanAddr = "",
            lanPort = 0,
            autoSleepMinutes = sleepMins,
            lastError = null
        )

        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                stopForeground(STOP_FOREGROUND_REMOVE)
            } else {
                @Suppress("DEPRECATION")
                stopForeground(true)
            }
        } catch (_: Exception) {
        }
        stopSelf()
    }

    override fun onDestroy() {
        if (isActive.get()) {
            stopReceiverInternal()
        }
        transferExecutor.shutdownNow()
        p2pExecutor.shutdownNow()
        super.onDestroy()
    }

    private fun ensureChannels() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val liveCh = NotificationChannel(
                CHANNEL_LIVE_RECEIVER,
                "实时接收模式",
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = "手动开启实时接收时的常驻状态通知"
                setShowBadge(false)
            }
            val sleepCh = NotificationChannel(
                CHANNEL_RECEIVER_ALERT,
                "接收状态提醒",
                NotificationManager.IMPORTANCE_DEFAULT
            ).apply {
                description = "实时接收自动休眠省电提醒"
            }
            notificationManager.createNotificationChannel(liveCh)
            notificationManager.createNotificationChannel(sleepCh)
        }
    }

    private fun startForegroundSafe(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                ONGOING_NOTIF_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
            )
        } else {
            startForeground(ONGOING_NOTIF_ID, notification)
        }
    }

    private fun refreshOngoingNotification() {
        if (!isActive.get()) return
        val state = currentState
        val title = if (state.wsConnected) {
            "AirClip 实时接收与剪贴板同步中"
        } else {
            "AirClip 实时接收（局域网就绪）"
        }
        val subtitle = buildString {
            if (state.lanAddr.isNotEmpty()) {
                append("LAN ${state.lanAddr}")
            } else {
                append("等待局域网连接")
            }
            if (state.wsConnected) {
                append(" · 公网信令在线")
            }
            if (state.autoSleepMinutes > 0) {
                append(" · ${state.autoSleepMinutes}分钟无传输自动休眠")
            } else {
                append(" · 深度省电保活")
            }
        }
        notificationManager.notify(ONGOING_NOTIF_ID, buildOngoingNotification(title, subtitle))
    }

    private fun buildOngoingNotification(title: String, subtitle: String): Notification {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val openPi = PendingIntent.getActivity(
            this,
            5101,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val stopIntent = Intent(this, ReceiverForegroundService::class.java).apply {
            action = ACTION_STOP
        }
        val stopPi = PendingIntent.getService(
            this,
            5102,
            stopIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        return NotificationCompat.Builder(this, CHANNEL_LIVE_RECEIVER)
            .setSmallIcon(android.R.drawable.stat_sys_download)
            .setContentTitle(title)
            .setContentText(subtitle)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setContentIntent(openPi)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "停止同步", stopPi)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()
    }

    private fun postSleepNotification() {
        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val openPi = PendingIntent.getActivity(
            this,
            5103,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val n = NotificationCompat.Builder(this, CHANNEL_RECEIVER_ALERT)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle("实时接收已自动休眠省电")
            .setContentText("长时间无传输活动，已自动关闭后台监听以恢复零功耗模式")
            .setAutoCancel(true)
            .setContentIntent(openPi)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .build()
        try {
            notificationManager.notify(SLEEP_NOTIF_ID, n)
        } catch (_: Exception) {
        }
    }

    private fun updatePublishedState(
        running: Boolean,
        wsConnected: Boolean,
        lanAddr: String,
        lanPort: Int,
        autoSleepMinutes: Int,
        lastError: String?
    ) {
        currentState = ReceiverStateSnapshot(
            running = running,
            wsConnected = wsConnected,
            lanAddr = lanAddr,
            lanPort = lanPort,
            autoSleepMinutes = autoSleepMinutes,
            lastError = lastError
        )
        val intent = Intent(ACTION_RECEIVER_STATE_CHANGED).setPackage(packageName)
        sendBroadcast(intent)
    }

    data class ReceiverStateSnapshot(
        val running: Boolean = false,
        val wsConnected: Boolean = false,
        val lanAddr: String = "",
        val lanPort: Int = 0,
        val autoSleepMinutes: Int = 0,
        val lastError: String? = null
    ) {
        fun toMap(): Map<String, Any?> = mapOf(
            "running" to running,
            "ws_connected" to wsConnected,
            "lan_addr" to lanAddr,
            "lan_port" to lanPort,
            "auto_sleep_minutes" to autoSleepMinutes,
            "last_error" to lastError
        )
    }

    companion object {
        const val ACTION_START = "com.airclip.ACTION_RECEIVER_START"
        const val ACTION_STOP = "com.airclip.ACTION_RECEIVER_STOP"
        const val ACTION_RECEIVER_STATE_CHANGED = "com.airclip.ACTION_RECEIVER_STATE_CHANGED"

        private const val CHANNEL_LIVE_RECEIVER = "airclip_live_receiver"
        private const val CHANNEL_RECEIVER_ALERT = "airclip_receiver_alert"
        private const val ONGOING_NOTIF_ID = 4301
        private const val SLEEP_NOTIF_ID = 4302

        @Volatile
        var currentState: ReceiverStateSnapshot = ReceiverStateSnapshot()
            private set

        fun start(context: Context) {
            val intent = Intent(context, ReceiverForegroundService::class.java).apply {
                action = ACTION_START
            }
            ContextCompat.startForegroundService(context, intent)
        }

        fun stop(context: Context) {
            val intent = Intent(context, ReceiverForegroundService::class.java).apply {
                action = ACTION_STOP
            }
            try {
                context.startService(intent)
            } catch (_: Exception) {
                context.stopService(Intent(context, ReceiverForegroundService::class.java))
            }
        }
    }
}
