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
    private val isForeground = AtomicBoolean(false)
    private val isStarted = AtomicBoolean(false)
    private val activeTransfers = AtomicInteger(0)

    private var appContext: Context? = null
    private var prefs: AirClipPrefs? = null
    private var lanServer: LanHttpsReceiverServer? = null
    private var udpResponder: LanUdpDiscoveryResponder? = null
    private var okHttpClient: OkHttpClient? = null
    private var webSocket: WebSocket? = null
    private var certFp: String = ""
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

        val config = p.loadConfig()
        if (!config.isConfigured) {
            stopInternal()
            return
        }
        if (isStarted.compareAndSet(false, true)) {
            transferExecutor.execute { startInternal() }
        } else {
            // Refresh LAN IPs and reconnect WS if needed
            transferExecutor.execute { refreshNetworkWhileForeground() }
        }
    }

    fun onConfigUpdated(context: Context) {
        appContext = context.applicationContext
        val p = prefs ?: AirClipPrefs(context.applicationContext).also { prefs = it }
        if (!isForeground.get()) return
        val cfg = p.loadConfig()
        if (!cfg.isConfigured) {
            stopInternal()
            return
        }
        if (isStarted.get()) {
            transferExecutor.execute {
                stopInternal()
                if (isForeground.get() && isStarted.compareAndSet(false, true)) {
                    startInternal()
                }
            }
        } else if (isStarted.compareAndSet(false, true)) {
            transferExecutor.execute { startInternal() }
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
        val ctx = appContext ?: return
        val p = prefs ?: return
        val config = p.loadConfig()
        if (!config.isConfigured) {
            isStarted.set(false)
            return
        }
        try {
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
            val port = server.start(LanHttpsReceiverServer.DEFAULT_LAN_PORT)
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

            okHttpClient = OkHttpClient.Builder()
                .connectTimeout(10, TimeUnit.SECONDS)
                .readTimeout(0, TimeUnit.MILLISECONDS)
                .pingInterval(25, TimeUnit.SECONDS)
                .build()

            publishState(
                ForegroundState(
                    running = true,
                    wsConnected = false,
                    lanAddr = lanAddrs.firstOrNull().orEmpty(),
                    lanPort = port,
                    activeTransfers = activeTransfers.get(),
                    lastError = null
                )
            )

            if (config.normalizedServerUrl().isNotEmpty()) {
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

    private fun refreshNetworkWhileForeground() {
        val ctx = appContext ?: return
        val p = prefs ?: return
        val port = lanServer?.boundPort ?: 0
        if (port > 0) {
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
        val cfg = p.loadConfig()
        if (cfg.normalizedServerUrl().isNotEmpty() && !currentState.wsConnected) {
            connectWebSocket()
        }
    }

    private fun connectWebSocket() {
        val p = prefs ?: return
        if (!isStarted.get()) return
        val config = p.loadConfig()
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
                val freshCfg = p.loadConfig()
                val hello = JSONObject().apply {
                    put("type", "hello")
                    put("device_id", freshCfg.deviceId)
                    put("name", freshCfg.deviceName)
                    put("platform", "android")
                    put("lan_addrs", JSONArray(lanAddrs))
                    put("lan_cert_fp", certFp)
                }.toString()
                runCatching { webSocket.send(hello) }
                publishState(currentState.copy(running = true, wsConnected = true, lastError = null))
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
        publishState(currentState.copy(wsConnected = false, lastError = err))
        mainHandler.removeCallbacks(reconnectRunnable)
        if (!isForeground.get()) return
        val delay = reconnectBackoffMs
        reconnectBackoffMs = (reconnectBackoffMs * 2L).coerceAtMost(15_000L)
        mainHandler.postDelayed(reconnectRunnable, delay)
    }

    private fun handleWsMessage(raw: String) {
        val ctx = appContext ?: return
        val p = prefs ?: return
        val json = runCatching { JSONObject(raw) }.getOrNull() ?: return
        when (json.optString("type", "")) {
            "welcome" -> {
                json.optJSONArray("devices")?.let { mergeAndSaveDevices(ctx, p, it) }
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
                                val cfg = p.loadConfig()
                                val base = cfg.normalizedServerUrl()
                                val (toPull, staleClips) = AirClipNet.coalescePendingItems(items)
                                for (stale in staleClips) {
                                    AirClipNet.ackRelayItem(base, cfg.token, stale.transferId)
                                }
                                for (item in toPull) {
                                    val res = AirClipNet.pullRelayItem(
                                        context = ctx,
                                        prefs = p,
                                        serverUrl = base,
                                        token = cfg.token,
                                        meta = item.copy(mode = item.mode.ifBlank { "offline" }),
                                        postNotification = true
                                    )
                                    if (res.isSuccess) {
                                        AirClipNet.ackRelayItem(base, cfg.token, item.transferId)
                                    }
                                }
                            } finally {
                                onTransferFinished()
                            }
                        }
                    }
                }
            }
            "devices_updated" -> {
                json.optJSONArray("devices")?.let { mergeAndSaveDevices(ctx, p, it) }
            }
            "incoming_transfer" -> {
                val transferObj = json.optJSONObject("transfer") ?: return
                val meta = TransferMeta.fromJson(transferObj)
                if (meta.transferId.isBlank()) return
                onTransferStarted()
                transferExecutor.execute {
                    try {
                        val cfg = p.loadConfig()
                        val base = cfg.normalizedServerUrl()
                        val res = AirClipNet.pullRelayItem(
                            context = ctx,
                            prefs = p,
                            serverUrl = base,
                            token = cfg.token,
                            meta = meta,
                            postNotification = true
                        )
                        if (res.isSuccess && meta.mode == "offline") {
                            AirClipNet.ackRelayItem(base, cfg.token, meta.transferId)
                        }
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
                            onActivity = {},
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
                                    postNotification = true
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

    private fun mergeAndSaveDevices(ctx: Context, p: AirClipPrefs, arr: JSONArray) {
        val cfg = p.loadConfig()
        val prevById = p.getCachedDevices().associateBy { it.deviceId }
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
        p.saveCachedDevices(updated)
        AirClipReceiverSink.broadcastHistoryUpdated(ctx)
    }

    fun stopInternal() {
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
        publishState(ForegroundState())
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
        currentState = state
        val ctx = appContext ?: return
        val intent = Intent(ACTION_RECEIVER_STATE_CHANGED).setPackage(ctx.packageName)
        runCatching { ctx.sendBroadcast(intent) }
    }
}
