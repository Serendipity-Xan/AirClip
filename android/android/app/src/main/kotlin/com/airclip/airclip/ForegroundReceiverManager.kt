package com.airclip.airclip

import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Handler
import android.os.Looper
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
import java.util.concurrent.atomic.AtomicInteger

/**
 * Zero-background Foreground-Only Auto-Receiver Manager (v1.3).
 *
 * Automatically starts LAN HTTPS + UDP 18444 discovery responder + optional VPS WebSocket
 * ONLY while the user has the AirClip app open in the foreground — zero buttons needed!
 *
 * When the user leaves the app, all sockets & locks shut down automatically after a brief
 * grace period (or immediately once any in-flight incoming file transfer completes), guaranteeing
 * 0% idle background battery usage.
 */
object ForegroundReceiverManager {

    const val ACTION_RECEIVER_STATE_CHANGED = "com.airclip.ACTION_RECEIVER_STATE_CHANGED"

    data class ForegroundState(
        val running: Boolean = false,
        val wsConnected: Boolean = false,
        val lanAddr: String = "",
        val lanPort: Int = 0,
        val activeTransfers: Int = 0,
        val lastError: String? = null
    ) {
        fun toMap(): Map<String, Any?> = mapOf(
            "running" to running,
            "ws_connected" to wsConnected,
            "lan_addr" to lanAddr,
            "lan_port" to lanPort,
            "active_transfers" to activeTransfers,
            "auto_sleep_minutes" to 0,
            "last_error" to lastError
        )
    }

    @Volatile
    var currentState: ForegroundState = ForegroundState()
        private set

    private val mainHandler = Handler(Looper.getMainLooper())
    private val lifecycleLock = Any()
    private val isForeground = AtomicBoolean(false)
    private val isStarted = AtomicBoolean(false)
    private val configUpdateDirty = AtomicBoolean(false)
    private val configUpdateRunning = AtomicBoolean(false)
    private val activeTransfers = AtomicInteger(0)
    @Volatile
    private var lastForegroundRefreshMs: Long = 0L

    private var appContext: Context? = null
    private var prefs: AirClipPrefs? = null
    private var lanServer: LanHttpsReceiverServer? = null
    private var udpResponder: LanUdpDiscoveryResponder? = null
    private var okHttpClient: OkHttpClient? = null
    @Volatile private var webSocket: WebSocket? = null
    private var certFp: String = ""
    private var activeLanToken: String = ""
    private var activeLanDeviceName: String = ""
    private var activeWsUrl: String = ""
    private var activeWsToken: String = ""
    private var activeWsEpoch: Long = -1
    @Volatile
    private var lanAddrs: List<String> = emptyList()
    private var reconnectBackoffMs: Long = 2_000L

    private val transferExecutor = ThreadPoolExecutor(
        3,
        3,
        20L,
        TimeUnit.SECONDS,
        LinkedBlockingQueue()
    ).apply { allowCoreThreadTimeOut(true) }
    private val p2pExecutor = Executors.newCachedThreadPool()

    private val stopIfIdleRunnable = Runnable {
        if (!isForeground.get() && activeTransfers.get() <= 0) {
            stopInternal()
        }
    }

    private val reconnectRunnable = Runnable {
        if (isForeground.get() && isStarted.get()) {
            connectWebSocket()
        }
    }

    fun onAppForeground(context: Context) {
        appContext = context.applicationContext
        val p = prefs ?: AirClipPrefs(context.applicationContext).also { prefs = it }
        isForeground.set(true)
        mainHandler.removeCallbacks(stopIfIdleRunnable)

        val now = System.currentTimeMillis()
        if (isStarted.compareAndSet(false, true)) {
            lastForegroundRefreshMs = now
            transferExecutor.execute {
                val config = p.loadConfig()
                if (!config.isConfigured) {
                    stopInternal()
                } else {
                    startInternal()
                }
            }
        } else if (now - lastForegroundRefreshMs >= 400L) {
            lastForegroundRefreshMs = now
            // Refresh LAN IPs and reconnect WS if needed
            transferExecutor.execute { refreshNetworkWhileForeground() }
        }
    }

    fun onConfigUpdated(context: Context) {
        appContext = context.applicationContext
        if (prefs == null) {
            prefs = AirClipPrefs(context.applicationContext)
        }
        if (!isForeground.get()) return
        configUpdateDirty.set(true)
        scheduleConfigReconcile()
    }

    private fun scheduleConfigReconcile() {
        if (!configUpdateRunning.compareAndSet(false, true)) return
        transferExecutor.execute {
            try {
                while (configUpdateDirty.getAndSet(false)) {
                    reconcileConfigWhileForeground()
                }
            } finally {
                configUpdateRunning.set(false)
                if (configUpdateDirty.get() && isForeground.get()) {
                    scheduleConfigReconcile()
                }
            }
        }
    }

    private fun reconcileConfigWhileForeground() {
        synchronized(lifecycleLock) {
            if (!isForeground.get()) return
            if (appContext == null) return
            val p = prefs ?: return
            val cfg = p.loadConfig()
            if (!cfg.isConfigured) {
                stopInternal()
                return
            }

            if (!isStarted.get()) {
                if (isStarted.compareAndSet(false, true)) {
                    startInternal()
                }
                return
            }

            val useVps = cfg.effectiveVpsEnabled
            val useLan = cfg.effectiveLanEnabled

            val lanRunning = lanServer != null
            val needLanRestart = (useLan != lanRunning) ||
                (useLan && (cfg.token != activeLanToken || cfg.deviceName != activeLanDeviceName))

            if (needLanRestart) {
                stopInternal()
                if (isForeground.get() && isStarted.compareAndSet(false, true)) {
                    startInternal()
                }
                return
            }

            // Incremental update: keep healthy LAN HTTPS + UDP servers running untouched
            // and only adjust the VPS WebSocket channel!
            if (!useVps) {
                mainHandler.removeCallbacks(reconnectRunnable)
                if (webSocket != null) {
                    runCatching { webSocket?.close(1000, "vps disabled") }
                    webSocket = null
                }
                activeWsUrl = ""
                activeWsToken = ""
                publishState(
                    currentState.copy(
                        running = useLan,
                        wsConnected = false,
                        lastError = null
                    )
                )
            } else {
                val wantUrl = cfg.normalizedServerUrl()
                val wsChanged = wantUrl != activeWsUrl || cfg.token != activeWsToken || cfg.connectionEpoch != activeWsEpoch
                if (wsChanged || webSocket == null || !currentState.wsConnected) {
                    if (wsChanged && webSocket != null) {
                        runCatching { webSocket?.close(1000, "config updated") }
                        webSocket = null
                    }
                    publishState(currentState.copy(running = true, lastError = null))
                    connectWebSocket()
                }
            }
        }
    }

    fun onAppBackground() {
        isForeground.set(false)
        mainHandler.removeCallbacks(reconnectRunnable)
        mainHandler.removeCallbacks(stopIfIdleRunnable)
        // Brief 3s grace delay so switching to system file picker / QR camera doesn't interrupt receiver
        mainHandler.postDelayed(stopIfIdleRunnable, 3_000L)
    }

    private fun onTransferStarted() {
        val n = activeTransfers.incrementAndGet()
        mainHandler.removeCallbacks(stopIfIdleRunnable)
        publishState(currentState.copy(activeTransfers = n))
    }

    private fun onTransferFinished() {
        val n = activeTransfers.decrementAndGet().coerceAtLeast(0)
        publishState(currentState.copy(activeTransfers = n))
        if (!isForeground.get() && n <= 0) {
            mainHandler.removeCallbacks(stopIfIdleRunnable)
            mainHandler.postDelayed(stopIfIdleRunnable, 1_000L)
        }
    }

    private fun startInternal() {
        synchronized(lifecycleLock) {
            val ctx = appContext ?: return
            val p = prefs ?: return
            val config = p.loadConfig()
            if (!config.isConfigured) {
                isStarted.set(false)
                return
            }

            val useVps = config.effectiveVpsEnabled
            val useLan = config.effectiveLanEnabled

            try {
                var port = 0
                if (useLan) {
                    val identity = SelfSignedTlsIdentity.getOrCreate(ctx)
                    certFp = identity.certFingerprintHex

                    val server = LanHttpsReceiverServer(
                        context = ctx,
                        prefs = p,
                        identity = identity,
                        onActivity = {},
                        onTransferStateChange = { started ->
                            if (started) onTransferStarted() else onTransferFinished()
                        }
                    )
                    port = server.start(LanHttpsReceiverServer.DEFAULT_LAN_PORT)
                    lanServer = server

                    val udp = LanUdpDiscoveryResponder(
                        context = ctx,
                        tokenProvider = { p.loadConfig().token },
                        deviceIdProvider = { p.loadConfig().deviceId },
                        deviceNameProvider = { p.loadConfig().deviceName },
                        certFpProvider = { certFp },
                        lanPortProvider = { lanServer?.boundPort ?: port }
                    )
                    udp.start(
                        port = AirClipNet.UDP_DISCOVERY_PORT,
                        initialMulticastEnabled = isOnWifi(ctx)
                    )
                    udpResponder = udp

                    lanAddrs = AirClipNet.collectLocalLanIpv4Addresses().map { "$it:$port" }
                    activeLanToken = config.token
                    activeLanDeviceName = config.deviceName
                } else {
                    certFp = ""
                    lanServer = null
                    udpResponder = null
                    lanAddrs = emptyList()
                    activeLanToken = ""
                    activeLanDeviceName = ""
                }

                if (useVps) {
                    okHttpClient = OkHttpClient.Builder().proxy(java.net.Proxy.NO_PROXY)
                        .connectTimeout(10, TimeUnit.SECONDS)
                        .readTimeout(0, TimeUnit.MILLISECONDS)
                        .pingInterval(25, TimeUnit.SECONDS)
                        .build()
                }

                publishState(
                    ForegroundState(
                        running = useLan || useVps,
                        wsConnected = false,
                        lanAddr = lanAddrs.firstOrNull().orEmpty(),
                        lanPort = port,
                        activeTransfers = activeTransfers.get(),
                        lastError = null
                    )
                )

                if (useVps) {
                    connectWebSocket()
                }
            } catch (e: Exception) {
                publishState(
                    ForegroundState(
                        running = false,
                        wsConnected = false,
                        lanAddr = "",
                        lanPort = 0,
                        activeTransfers = 0,
                        lastError = e.message ?: "启动前台接收失败"
                    )
                )
                stopInternal()
            }
        }
    }

    private fun refreshNetworkWhileForeground() {
        synchronized(lifecycleLock) {
            val ctx = appContext ?: return
            val p = prefs ?: return
            val cfg = p.loadConfig()
            val useVps = cfg.effectiveVpsEnabled
            val useLan = cfg.effectiveLanEnabled

            // If LAN toggle changed while foreground and no active transfer is running, cleanly restart
            if (useLan != (lanServer != null) && activeTransfers.get() <= 0) {
                stopInternal()
                if (isForeground.get() && isStarted.compareAndSet(false, true)) {
                    startInternal()
                }
                return
            }

            val port = lanServer?.boundPort ?: 0
            if (useLan && port > 0) {
                val fresh = AirClipNet.collectLocalLanIpv4Addresses().map { "$it:$port" }
                udpResponder?.setMulticastLockEnabled(isOnWifi(ctx))
                if (fresh != lanAddrs) {
                    lanAddrs = fresh
                    publishState(currentState.copy(lanAddr = fresh.firstOrNull().orEmpty()))
                    if (currentState.wsConnected) {
                        sendUpdateLan(webSocket)
                    }
                }
            }

            if (!useVps) {
                mainHandler.removeCallbacks(reconnectRunnable)
                if (webSocket != null || currentState.wsConnected) {
                    runCatching { webSocket?.close(1000, "vps disabled") }
                    webSocket = null
                    publishState(currentState.copy(wsConnected = false, lastError = null))
                }
            } else if (!currentState.wsConnected) {
                connectWebSocket()
            }
        }
    }

    private fun connectWebSocket() {
        val p = prefs ?: return
        if (!isStarted.get()) return
        val config = p.loadConfig()
        if (!config.effectiveVpsEnabled || config.token.isBlank()) return
        val base = config.normalizedServerUrl()
        if (base.isEmpty()) return

        if (okHttpClient == null) {
            okHttpClient = OkHttpClient.Builder().proxy(java.net.Proxy.NO_PROXY)
                .connectTimeout(10, TimeUnit.SECONDS)
                .readTimeout(0, TimeUnit.MILLISECONDS)
                .pingInterval(25, TimeUnit.SECONDS)
                .build()
        }

        val wsUrl = when {
            base.startsWith("https://", ignoreCase = true) -> "wss://" + base.substring(8) + "/api/v1/ws"
            base.startsWith("http://", ignoreCase = true) -> "ws://" + base.substring(7) + "/api/v1/ws"
            else -> "wss://$base/api/v1/ws"
        }

        val request = Request.Builder()
            .url(wsUrl)
            .header("Authorization", "Bearer ${config.token}")
            .header("X-AirClip-Relay", "2")
            .build()

        activeWsUrl = base
        activeWsToken = config.token
        activeWsEpoch = config.connectionEpoch

        webSocket?.cancel()
        webSocket = okHttpClient?.newWebSocket(request, object : WebSocketListener() {
            @Volatile private var desktops: Set<String> = emptySet()
            @Volatile private var closed = false

            override fun onOpen(webSocket: WebSocket, response: Response) {
                reconnectBackoffMs = 2_000L
                val freshCfg = p.loadConfig()
                if (freshCfg.normalizedServerUrl() != base || freshCfg.token != config.token || freshCfg.deviceId != config.deviceId) {
                    webSocket.cancel()
                    return
                }
                val advertiseLan = freshCfg.effectiveLanEnabled
                val hello = JSONObject().apply {
                    put("type", "hello")
                    put("device_id", freshCfg.deviceId)
                    put("name", freshCfg.deviceName)
                    put("platform", "android")
                    put("lan_addrs", JSONArray(if (advertiseLan) lanAddrs else emptyList<String>()))
                    put("lan_cert_fp", if (advertiseLan) certFp else "")
                }.toString()
                runCatching { webSocket.send(hello) }
                transferExecutor.execute { Routes.syncServer(p) }
                publishState(currentState.copy(running = true, wsConnected = true, lastError = null))
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                if (webSocket === this@ForegroundReceiverManager.webSocket) {
                    val json = runCatching { JSONObject(text) }.getOrNull() ?: return
                    when (json.optString("type")) {
                        "welcome", "devices_updated" -> desktops = ClipboardPull.desktops(json.optJSONArray("devices"))
                        "clipboard_pull_request" -> {
                            val ctx = appContext ?: return
                            val pull = ClipboardPull.ws(json, config.deviceId) ?: return
                            val initial = p.loadConfig()
                            if (initial.connectionEpoch != config.connectionEpoch || initial.token != config.token || initial.normalizedServerUrl() != base ||
                                initial.deviceId != config.deviceId || pull.desktop !in desktops) return
                            val responder = LiveClipboardReader.responder(ctx, pull, initial) {
                                !closed && isStarted.get() && webSocket === this@ForegroundReceiverManager.webSocket &&
                                    pull.desktop in desktops && pull.allowed(initial, p.loadConfig(),
                                        p.getRemoteDevices().singleOrNull { it.deviceId == pull.desktop })
                            }
                            // Never block the WS reader or queue behind incoming file downloads.
                            p2pExecutor.execute { runCatching { responder.relay() } }
                            return
                        }
                    }
                    handleWsMessage(json, base, config.token, config.connectionEpoch)
                }
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                closed = true
                webSocket.close(1000, null)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                closed = true
                if (webSocket === this@ForegroundReceiverManager.webSocket) onWsDisconnected(null)
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                closed = true
                if (webSocket === this@ForegroundReceiverManager.webSocket) onWsDisconnected(t.message)
            }
        })
    }

    private fun sendUpdateLan(ws: WebSocket?) {
        val socket = ws ?: return
        val update = JSONObject().apply {
            put("type", "update_lan")
            put("lan_addrs", JSONArray(lanAddrs))
            put("lan_cert_fp", certFp)
        }.toString()
        runCatching { socket.send(update) }
    }

    private fun onWsDisconnected(err: String?) {
        if (!isStarted.get()) return
        val vpsEnabled = prefs?.loadConfig()?.effectiveVpsEnabled == true
        publishState(currentState.copy(wsConnected = false, lastError = if (vpsEnabled) err else null))
        mainHandler.removeCallbacks(reconnectRunnable)
        if (!isForeground.get() || !vpsEnabled) return
        val delay = reconnectBackoffMs
        reconnectBackoffMs = (reconnectBackoffMs * 2L).coerceAtMost(15_000L)
        mainHandler.postDelayed(reconnectRunnable, delay)
    }

    // TransferTasks already invokes retry callbacks on its own worker.
    internal fun retryRelayReceive(retry: () -> Unit) {
        onTransferStarted()
        try { retry() } finally { onTransferFinished() }
    }

    private fun handleWsMessage(json: JSONObject, wsBase: String, wsToken: String, epoch: Long) {
        val ctx = appContext ?: return
        val p = prefs ?: return
        when (json.optString("type", "")) {
            "welcome" -> {
                json.optJSONArray("devices")?.let { mergeAndSaveDevices(ctx, p, it, epoch) }
                val pendingArr = json.optJSONArray("pending_items")
                if (pendingArr != null && pendingArr.length() > 0) {
                    val items = mutableListOf<TransferMeta>()
                    for (i in 0 until pendingArr.length()) {
                        val obj = pendingArr.optJSONObject(i) ?: continue
                        val meta = TransferMeta.fromJson(obj)
                        if (meta.transferId.isNotBlank()) items.add(meta)
                    }
                    if (items.isNotEmpty()) {
                        onTransferStarted()
                        transferExecutor.execute {
                            try {
                                Routes.syncServer(p)
                                val cfg = p.loadConfig()
                                if (!cfg.effectiveVpsEnabled) return@execute
                                val base = cfg.normalizedServerUrl()
                                if (cfg.connectionEpoch != epoch || base != wsBase || cfg.token != wsToken) return@execute
                                val toPull = AirClipNet.coalescePendingItems(items.filter {
                                    AirClipNet.canReceivePending(cfg, it)
                                }).first
                                for (item in toPull) {
                                    AirClipNet.pullRelayItem(
                                        context = ctx,
                                        prefs = p,
                                        serverUrl = base,
                                        token = cfg.token,
                                        meta = item,
                                        postNotification = true
                                    )
                                }
                            } finally {
                                onTransferFinished()
                            }
                        }
                    }
                }
            }
            "devices_updated" -> {
                json.optJSONArray("devices")?.let { mergeAndSaveDevices(ctx, p, it, epoch) }
            }
            "incoming_transfer" -> {
                val transferObj = json.optJSONObject("transfer") ?: return
                val meta = TransferMeta.fromJson(transferObj)
                if (meta.transferId.isBlank()) return
                onTransferStarted()
                transferExecutor.execute {
                    try {
                        if (!Routes.canPull(p.loadConfig(), meta)) Routes.syncServer(p)
                        val cfg = p.loadConfig()
                        if (cfg.connectionEpoch != epoch || cfg.normalizedServerUrl() != wsBase || cfg.token != wsToken) return@execute
                        val base = cfg.normalizedServerUrl()
                        AirClipNet.pullRelayItem(
                            context = ctx,
                            prefs = p,
                            serverUrl = base,
                            token = cfg.token,
                            meta = meta,
                            postNotification = true
                        )
                    } finally {
                        onTransferFinished()
                    }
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
                onTransferStarted()
                p2pExecutor.execute {
                    try {
                        val cfg = p.loadConfig()
                        if (cfg.token.isBlank() || !cfg.effectiveVpsEnabled) return@execute
                        val expected = json.optString("from_device_id")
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
                            onActivity = {},
                            negotiate = { meta, policy ->
                                val peer = meta.fromDeviceId
                                if (peer.isBlank() || peer == cfg.deviceId || meta.toDeviceId != cfg.deviceId ||
                                    (expected.isNotBlank() && expected != peer)) false to null
                                else {
                                    val fresh = Routes.exchange(p, peer, policy, cfg.token)
                                    Routes.accept(fresh, peer, meta.batchId, meta.batchTotal, DIRECT) to fresh.routes[peer]?.policy
                                }
                            },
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
                                    context = ctx,
                                    prefs = p,
                                    meta = incoming,
                                    inputStream = stream,
                                    postNotification = true,
                                    explicitPull = meta.explicitTextPull
                                )
                                outcome.ok
                            }
                        )
                    } finally {
                        onTransferFinished()
                    }
                }
            }
        }
    }

    private fun mergeAndSaveDevices(ctx: Context, p: AirClipPrefs, arr: JSONArray, epoch: Long) {
        val cfg = p.loadConfig()
        if (cfg.connectionEpoch != epoch) return
        val prevById = p.getCachedDevices().associateBy { it.deviceId }
        val updated = mutableListOf<DeviceInfo>()
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            val d = DeviceInfo.fromJson(obj, fallbackPlatform = "")
            if (d.deviceId.isBlank() || d.deviceId == cfg.deviceId) continue
            val prev = prevById[d.deviceId]
            updated.add(
                d.copy(
                    lanAddrs = (d.lanAddrs + (prev?.lanAddrs ?: emptyList())).distinct(),
                    lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() },
                    lanReachable = if (cfg.effectiveLanEnabled) (prev?.lanReachable ?: false) else false,
                    lanLatencyMs = if (cfg.effectiveLanEnabled) (prev?.lanLatencyMs ?: -1L) else -1L,
                    bestLanAddr = if (cfg.effectiveLanEnabled) prev?.bestLanAddr.orEmpty() else ""
                )
            )
        }
        if (p.saveCachedDevices(updated, epoch)) AirClipReceiverSink.broadcastHistoryUpdated(ctx)
    }

    fun stopInternal() {
        synchronized(lifecycleLock) {
            isStarted.set(false)
            mainHandler.removeCallbacks(stopIfIdleRunnable)
            mainHandler.removeCallbacks(reconnectRunnable)
            runCatching { webSocket?.close(1000, "foreground closed") }
            webSocket = null
            runCatching { udpResponder?.stop() }
            udpResponder = null
            runCatching { lanServer?.stop() }
            lanServer = null
            runCatching {
                okHttpClient?.dispatcher?.executorService?.shutdown()
                okHttpClient?.connectionPool?.evictAll()
            }
            okHttpClient = null
            activeLanToken = ""
            activeLanDeviceName = ""
            activeWsUrl = ""
            activeWsToken = ""
            publishState(ForegroundState())
        }
    }

    private fun isOnWifi(context: Context): Boolean {
        val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
        if (cm != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            val caps = cm.activeNetwork?.let { cm.getNetworkCapabilities(it) }
            return caps?.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) == true
        }
        return AirClipNet.collectLocalLanIpv4Addresses().isNotEmpty()
    }

    private fun publishState(state: ForegroundState) {
        if (state == currentState) return
        currentState = state
        val ctx = appContext ?: return
        val intent = Intent(ACTION_RECEIVER_STATE_CHANGED).setPackage(ctx.packageName)
        runCatching { ctx.sendBroadcast(intent) }
    }
}
