package com.airclip.airclip

import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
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
 * Keep LAN, discovery and optional relay available for UI or resident service, while sending
 * or receiving, and briefly between files. Never mark the UI foreground for a transfer.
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
    private val lifetime = ReceiverLifetime()
    private val isStarted = AtomicBoolean(false)
    private var generation = 0L
    private val configUpdateDirty = AtomicBoolean(false)
    private val configUpdateRunning = AtomicBoolean(false)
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

    // Three paused downloads must never starve discovery, config or reconnection work.
    private val lifecycleExecutor = Executors.newSingleThreadExecutor()
    private val transferExecutor = ThreadPoolExecutor(
        3,
        3,
        20L,
        TimeUnit.SECONDS,
        LinkedBlockingQueue()
    ).apply { allowCoreThreadTimeOut(true) }
    private val p2pExecutor = Executors.newCachedThreadPool()

    // A callback may already be dequeued. Recheck the current deadline under the
    // same lock used for admission and teardown.
    private val stopIfIdleRunnable = Runnable {
        synchronized(lifecycleLock) {
            if (isStarted.get() && !preservingLan) {
                val delay = lifetime.idleDelay(SystemClock.elapsedRealtime())
                if (delay == 0L && lanServer?.nextGap() == null) stopInternal() else scheduleIdleCheck()
            }
        }
    }

    private fun scheduleIdleCheck() {
        mainHandler.removeCallbacks(stopIfIdleRunnable)
        if (!isStarted.get() || preservingLan) return
        val now = SystemClock.elapsedRealtime()
        val gap = lifetime.nextGap(now)
        val control = lanServer?.nextGap()
        TransferTasks.receiptGapChanged(gap != null || control != null)
        // Do not extend ordinary access (clipboard, policy or relay) with a control lease.
        val idle = lifetime.idleDelay(now)?.takeUnless { it == 0L && control != null }
        val delay = listOfNotNull(gap, control, idle).minOrNull() ?: return
        mainHandler.postDelayed(stopIfIdleRunnable, delay)
    }

    private val reconnectRunnable = Runnable {
        synchronized(lifecycleLock) {
            if (isStarted.get() && webSocket == null && lifetime.ordinary(SystemClock.elapsedRealtime())) {
                connectWebSocket()
            }
        }
    }

    internal val removed: Boolean get() = lifetime.removed

    internal fun residentChanged(context: Context, running: Boolean) = synchronized(lifecycleLock) {
        lifetime.residentChanged(running)
        if (lifetime.resident) ensureStarted(context, refresh = false)
        scheduleIdleCheck()
    }

    internal fun networkChanged() {
        if (lifetime.resident) lifecycleExecutor.execute { refreshNetworkWhileForeground() }
    }

    private var lanTransfers = 0
    @Volatile private var removalEpoch = 0L
    private val preservingLan get() = lifetime.removed && lanTransfers > 0

    internal fun taskRemoved() = synchronized(lifecycleLock) {
        // Close admission before stamping the task registry. Otherwise an init
        // could register a running receive between the pause and listener closure.
        lifetime.taskRemoved()
        TransferTasks.pauseForRemoval()
        TransferTasks.receiptGapChanged(false)
        removalEpoch++
        if (!preservingLan) {
            stopInternal()
        } else {
            // stop() interrupts paused workers and deletes multipart temp files.
            // Keep only the workers and their checkpoints. Reject even control
            // requests until main returns, so no remote click can be queued.
            mainHandler.removeCallbacks(reconnectRunnable)
            webSocket?.cancel()
            webSocket = null
            runCatching { udpResponder?.stop() }
            publishState(ForegroundState(activeTransfers = lifetime.active))
        }
    }

    fun onAppForeground(context: Context) = synchronized(lifecycleLock) {
        val retained = lifetime.removed && isStarted.get()
        lifetime.enterForeground()
        if (retained) {
            lastForegroundRefreshMs = 0L
            val ctx = context.applicationContext
            val port = lanServer?.boundPort ?: 0
            publishState(ForegroundState(running = port > 0, lanPort = port, activeTransfers = lifetime.active))
            lifecycleExecutor.execute {
                synchronized(lifecycleLock) {
                    if (lifetime.listening && isStarted.get()) runCatching {
                        udpResponder?.start(AirClipNet.UDP_DISCOVERY_PORT, isOnWifi(ctx))
                    }
                }
                reconcileConfigWhileForeground()
            }
        }
        ensureStarted(context, refresh = true)
        scheduleIdleCheck()
    }

    private fun ensureStarted(context: Context, refresh: Boolean) {
        if (lifetime.removed) return
        appContext = context.applicationContext
        if (prefs == null) prefs = AirClipPrefs(context.applicationContext)
        val now = SystemClock.elapsedRealtime()
        if (isStarted.compareAndSet(false, true)) {
            lastForegroundRefreshMs = now
            val request = generation
            lifecycleExecutor.execute {
                synchronized(lifecycleLock) {
                    if (generation == request && isStarted.get()) startInternal()
                }
            }
        } else if (refresh && now - lastForegroundRefreshMs >= 400L) {
            lastForegroundRefreshMs = now
            // Refresh LAN IPs and reconnect WS if needed
            lifecycleExecutor.execute { refreshNetworkWhileForeground() }
        }
    }

    fun onConfigUpdated(context: Context) {
        appContext = context.applicationContext
        if (prefs == null) {
            prefs = AirClipPrefs(context.applicationContext)
        }
        synchronized(lifecycleLock) {
            val p = prefs ?: return
            val cfg = p.loadConfig()
            lanServer?.revokeGaps(cfg)
            lifetime.discardUnless { key ->
                cfg.token == activeLanToken && cfg.connectionEpoch == key.epoch && key.to == cfg.deviceId &&
                    !p.isRemoved(key.from) && cfg.allowed(key.from) and LAN != 0 && cfg.routes[key.from]?.conflict == null
            }
            scheduleIdleCheck()
        }
        if (!lifetime.listening) return
        configUpdateDirty.set(true)
        scheduleConfigReconcile()
    }

    private fun scheduleConfigReconcile() {
        if (!configUpdateRunning.compareAndSet(false, true)) return
        lifecycleExecutor.execute {
            try {
                while (configUpdateDirty.getAndSet(false)) {
                    reconcileConfigWhileForeground()
                }
            } finally {
                configUpdateRunning.set(false)
                if (configUpdateDirty.get() && lifetime.listening) {
                    scheduleConfigReconcile()
                }
            }
        }
    }

    private fun reconcileConfigWhileForeground() {
        synchronized(lifecycleLock) {
            if (!lifetime.listening) return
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
                if (lifetime.listening && isStarted.compareAndSet(false, true)) {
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

    fun onAppBackground() = synchronized(lifecycleLock) {
        lifetime.leaveForeground(SystemClock.elapsedRealtime())
        scheduleIdleCheck()
    }

    internal fun onSendStarted(context: Context) = synchronized(lifecycleLock) {
        // Shares can start without MainActivity ever having been opened.
        lifetime.startSend()
        ensureStarted(context, refresh = false)
        transfersChanged()
    }

    internal fun onSendFinished() = synchronized(lifecycleLock) {
        lifetime.finishSend(SystemClock.elapsedRealtime())
        transfersChanged()
    }

    private fun onTransferStarted() = synchronized(lifecycleLock) {
        lifetime.startReceive()
        if (!isStarted.get()) appContext?.let { ensureStarted(it, refresh = false) }
        transfersChanged()
    }

    private fun onTransferFinished() = synchronized(lifecycleLock) {
        lifetime.finishReceive(SystemClock.elapsedRealtime())
        transfersChanged()
    }

    private fun transfersChanged() {
        scheduleIdleCheck()
        publishState(currentState.copy(activeTransfers = lifetime.active))
    }

    internal fun receivedItem(index: Int, total: Int) = synchronized(lifecycleLock) {
        lifetime.receivedItem(SystemClock.elapsedRealtime(), index, total)
        scheduleIdleCheck()
    }

    // Called before the individual Job finishes, while its receive service is still alive.
    internal fun confirmedLan(server: LanHttpsReceiverServer, item: LanReceiveItem,
                              meta: AirClipReceiverSink.IncomingMeta, job: TransferTasks.Job) = synchronized(lifecycleLock) {
        if (server !== lanServer || lifetime.removed || !job.active || meta.batchTotal < 2) return@synchronized
        val p = prefs ?: return@synchronized
        val c = p.loadConfig()
        if (!item.authorized(c) || p.isRemoved(item.from) || c.routes[item.from]?.conflict != null) return@synchronized
        val batch = ReceiverLifetime.Batch(c.connectionEpoch, item.from, c.deviceId, meta.batchId)
        lifetime.confirmed(SystemClock.elapsedRealtime(), batch, meta.batchIndex, meta.batchTotal)
        scheduleIdleCheck()
    }

    internal fun refreshControlGap() = synchronized(lifecycleLock) { scheduleIdleCheck() }

    // Can be called under the Job or Routes monitor. Re-read live slots on main rather
    // than delivering stale add/remove events across fast consecutive files.
    internal fun controlGapChanged() { mainHandler.post { refreshControlGap() } }

    // Never enter lifecycleLock while holding a Job or Routes monitor.
    internal fun cancelLanBatch(server: LanHttpsReceiverServer, batch: ReceiverLifetime.Batch) {
        mainHandler.post {
            synchronized(lifecycleLock) {
                if (server === lanServer) {
                    lifetime.discard(batch)
                    scheduleIdleCheck()
                }
            }
        }
    }

    internal fun ordinaryListener() = synchronized(lifecycleLock) {
        lifetime.ordinary(SystemClock.elapsedRealtime())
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

                    val lanGeneration = generation
                    var registered = 0
                    val server = LanHttpsReceiverServer(
                        context = ctx,
                        prefs = p,
                        identity = identity,
                        onActivity = {
                            synchronized(lifecycleLock) {
                                // The server closes this client on rejection, not the paused session.
                                check(!lifetime.removed && generation == lanGeneration)
                                lifetime.lanRequest(SystemClock.elapsedRealtime())
                                scheduleIdleCheck()
                            }
                        },
                        onTransferStateChange = { started ->
                            synchronized(lifecycleLock) {
                                // An old server may still drain callbacks after stop. Never
                                // reopen it or let a late finish consume a new server's count.
                                if (started && generation == lanGeneration) {
                                    check(!lifetime.removed)
                                    lanTransfers++
                                    registered++
                                    onTransferStarted()
                                } else if (!started && registered > 0) {
                                    lanTransfers--
                                    registered--
                                    onTransferFinished()
                                }
                            }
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
                        activeTransfers = lifetime.active,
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
            if (!lifetime.listening || !isStarted.get()) return
            val ctx = appContext ?: return
            val p = prefs ?: return
            val cfg = p.loadConfig()
            val useVps = cfg.effectiveVpsEnabled
            val useLan = cfg.effectiveLanEnabled

            // If LAN toggle changed while foreground and no active transfer is running, cleanly restart
            if (useLan != (lanServer != null) && lifetime.active <= 0) {
                stopInternal()
                if (lifetime.listening && isStarted.compareAndSet(false, true)) {
                    startInternal()
                }
                return
            }

            val port = lanServer?.boundPort ?: 0
            if (useLan && port > 0) {
                val fresh = AirClipNet.collectLocalLanIpv4Addresses().map { "$it:$port" }
                udpResponder?.setMulticastLockEnabled(isOnWifi(ctx))
                if (fresh != lanAddrs || currentState.lanAddr != fresh.firstOrNull().orEmpty()) {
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
            } else if (!currentState.wsConnected && webSocket == null) {
                connectWebSocket()
            }
        }
    }

    private fun connectWebSocket() {
        val p = prefs ?: return
        if (!isStarted.get() || lifetime.removed) return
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

        mainHandler.removeCallbacks(reconnectRunnable)
        webSocket?.cancel()
        webSocket = okHttpClient?.newWebSocket(request, object : WebSocketListener() {
            private val requesters = RelayPullRequesters()
            @Volatile private var closed = false

            override fun onOpen(webSocket: WebSocket, response: Response) {
                synchronized(lifecycleLock) {
                    if (!isStarted.get() || webSocket !== this@ForegroundReceiverManager.webSocket) {
                        webSocket.cancel()
                        return
                    }
                    reconnectBackoffMs = 2_000L
                }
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
                if (!runCatching { webSocket.send(hello) }.getOrDefault(false)) {
                    webSocket.cancel()
                    onWsDisconnected(webSocket, "服务器连接登记未入队")
                    return
                }
                transferExecutor.execute {
                    if (webSocket === this@ForegroundReceiverManager.webSocket) Routes.syncServer(p)
                }
                synchronized(lifecycleLock) {
                    if (isStarted.get() && webSocket === this@ForegroundReceiverManager.webSocket) {
                        publishState(currentState.copy(running = true, wsConnected = true, lastError = null))
                    }
                }
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                if (webSocket === this@ForegroundReceiverManager.webSocket) {
                    val json = runCatching { JSONObject(text) }.getOrNull() ?: return
                    when (json.optString("type")) {
                        "welcome", "devices_updated" -> requesters.update(json.optJSONArray("devices"))
                        "clipboard_pull_request" -> {
                            if (!ordinaryListener()) return
                            val ctx = appContext ?: return
                            val pull = ClipboardPull.ws(json, config.deviceId) ?: return
                            // Bind focus to arrival, never to when a worker or HTTP response happens to run.
                            val start = System.nanoTime()
                            val source = PullClipboardVersion(ctx)
                            val focus = LiveClipboardReader.foreground(ctx)
                            val initial = p.loadConfig()
                            if (initial.connectionEpoch != config.connectionEpoch || initial.token != config.token ||
                                initial.normalizedServerUrl() != base || initial.deviceId != config.deviceId) return source.close()
                            fun peer() = p.getRemoteDevices().singleOrNull { it.deviceId == pull.desktop }
                            val original = peer() ?: return source.close()
                            val member = requesters.admit(pull, original) ?: return source.close()
                            fun allowed(): Boolean {
                                val current = peer() ?: return false
                                return !closed && isStarted.get() && ordinaryListener() && member() &&
                                    webSocket === this@ForegroundReceiverManager.webSocket &&
                                    current.platform == original.platform && current.name == original.name &&
                                    current.lanCertFp == original.lanCertFp && pull.allowed(initial, p.loadConfig(), current)
                            }
                            // No network access or consent wait on the WS reader or file queue.
                            p2pExecutor.execute {
                                runCatching {
                                    source.use {
                                        PendingPulls.relay(ctx, pull, initial, original, start, focus, it, ::allowed)
                                    }
                                }
                            }
                            return
                        }
                    }
                    handleWsMessage(webSocket, json, base, config.token, config.connectionEpoch)
                }
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                closed = true
                webSocket.close(1000, null)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                closed = true
                onWsDisconnected(webSocket, null)
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                closed = true
                onWsDisconnected(webSocket, t.message)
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

    private fun onWsDisconnected(socket: WebSocket, err: String?) = synchronized(lifecycleLock) {
        if (!isStarted.get() || socket !== webSocket) return@synchronized
        webSocket = null
        val vpsEnabled = prefs?.loadConfig()?.effectiveVpsEnabled == true
        publishState(currentState.copy(wsConnected = false, lastError = if (vpsEnabled) err else null))
        mainHandler.removeCallbacks(reconnectRunnable)
        if (!vpsEnabled || !lifetime.ordinary(SystemClock.elapsedRealtime())) return@synchronized
        val delay = reconnectBackoffMs
        reconnectBackoffMs = (reconnectBackoffMs * 2L).coerceAtMost(15_000L)
        mainHandler.postDelayed(reconnectRunnable, delay)
        Unit
    }

    // TransferTasks already invokes retry callbacks on its own worker.
    internal fun retryRelayReceive(retry: () -> Unit) {
        onTransferStarted()
        try { retry() } finally { onTransferFinished() }
    }

    private fun admitIncoming(socket: WebSocket): Long? = synchronized(lifecycleLock) {
        if (socket !== webSocket || !isStarted.get() || !lifetime.ordinary(SystemClock.elapsedRealtime())) return@synchronized null
        onTransferStarted()
        removalEpoch
    }

    private fun handleWsMessage(socket: WebSocket, json: JSONObject, wsBase: String, wsToken: String, epoch: Long) {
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
                        val admission = admitIncoming(socket) ?: return
                        transferExecutor.execute {
                            try {
                                if (admission != removalEpoch) return@execute
                                Routes.syncServer(p)
                                val cfg = p.loadConfig()
                                if (!cfg.effectiveVpsEnabled) return@execute
                                val base = cfg.normalizedServerUrl()
                                if (cfg.connectionEpoch != epoch || base != wsBase || cfg.token != wsToken) return@execute
                                val toPull = AirClipNet.coalescePendingItems(items.filter {
                                    AirClipNet.canReceivePending(cfg, it)
                                }).first
                                for (item in toPull) {
                                    if (admission != removalEpoch) break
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
                val admission = admitIncoming(socket) ?: return
                transferExecutor.execute {
                    try {
                        if (admission != removalEpoch) return@execute
                        if (!Routes.canPull(p.loadConfig(), meta)) Routes.syncServer(p)
                        val cfg = p.loadConfig()
                        if (cfg.connectionEpoch != epoch || cfg.normalizedServerUrl() != wsBase || cfg.token != wsToken) return@execute
                        val base = cfg.normalizedServerUrl()
                        if (admission != removalEpoch) return@execute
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
                val admission = admitIncoming(socket) ?: return
                p2pExecutor.execute {
                    try {
                        val cfg = p.loadConfig()
                        val expected = json.optString("from_device_id")
                        val trace = P2PTrace(sessionId = sessionId)
                        fun current(c: AirClipConfig) = admission == removalEpoch && c.connectionEpoch == epoch &&
                            c.deviceId == cfg.deviceId && c.token.isNotBlank() && c.token == wsToken &&
                            c.effectiveVpsEnabled && c.normalizedServerUrl() == wsBase &&
                            expected.isNotBlank() && expected != c.deviceId && c.allowed(expected) and DIRECT != 0
                        if (socket !== webSocket || !current(cfg)) {
                            trace.fail("ROUTE_DISABLED")
                            trace.finish(null, false)
                            return@execute
                        }
                        AirClipP2P.handleIncomingOffer(
                            token = cfg.token,
                            sessionId = sessionId,
                            peerCandidateStrings = peerCandidates,
                            trace = trace,
                            sendAnswer = { localCandidates ->
                                val answerJson = JSONObject().apply {
                                    put("type", "p2p_answer")
                                    put("session_id", sessionId)
                                    put("candidates", JSONArray(localCandidates))
                                }.toString()
                                socket === webSocket && current(p.loadConfig()) && socket.send(answerJson)
                            },
                            onActivity = {},
                            negotiate = { meta, policy ->
                                val peer = meta.fromDeviceId
                                if (!current(p.loadConfig()) || meta.toDeviceId != cfg.deviceId || expected != peer) false to null
                                else {
                                    val fresh = Routes.exchange(p, peer, policy, cfg.token)
                                    (current(fresh) && Routes.accept(fresh, peer, meta.batchId, meta.batchTotal, DIRECT)) to fresh.routes[peer]?.policy
                                }
                            },
                            onReceiveFile = receive@{ meta, stream ->
                                if (!current(p.loadConfig())) return@receive false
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
        val cachedById = p.getCachedDevices().associateBy { it.deviceId }
        val reachableIds = p.getRemoteDevices().filter { it.lanReachable }.map { it.deviceId }.toSet()
        val updated = mutableListOf<DeviceInfo>()
        for (d in DeviceInfo.serverDevices(arr)) {
            if (d.deviceId == cfg.deviceId) continue
            val prev = cachedById[d.deviceId]
            val reachable = cfg.effectiveLanEnabled && d.deviceId in reachableIds &&
                (d.lanCertFp.isBlank() || d.lanCertFp == prev?.lanCertFp)
            updated.add(
                d.copy(
                    lanAddrs = (d.lanAddrs + (prev?.lanAddrs ?: emptyList())).distinct(),
                    lanCertFp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() },
                    lanReachable = reachable,
                    lanLatencyMs = if (reachable) (prev?.lanLatencyMs ?: -1L) else -1L,
                    bestLanAddr = if (cfg.effectiveLanEnabled) prev?.bestLanAddr.orEmpty() else ""
                )
            )
        }
        if (p.saveCachedDevices(updated, epoch, cfg.deviceRevision)) AirClipReceiverSink.broadcastHistoryUpdated(ctx)
    }

    fun stopInternal() {
        synchronized(lifecycleLock) {
            generation++
            lifetime.forgetBatches()
            LanReceiveGaps.revokeAll()
            TransferTasks.receiptGapChanged(false)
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
            publishState(ForegroundState(activeTransfers = lifetime.active))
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
