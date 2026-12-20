package com.airclip.airclip

import android.content.Context
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.EOFException
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.io.RandomAccessFile
import java.net.InetSocketAddress
import java.net.SocketException
import java.net.SocketTimeoutException
import java.net.URLDecoder
import java.nio.channels.FileChannel
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.locks.ReentrantReadWriteLock
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket
import kotlin.concurrent.write

/**
 * Embedded LAN HTTPS server for Android on-demand Live Receiver Mode.
 *
 * Implements PROTOCOL.md §5.1 + LAN parallel multipart endpoints:
 *  - GET  /api/v1/lan/ping
 *  - GET  /api/v1/lan/receipt
 *  - GET  /api/v1/lan/clipboard
 *  - POST /api/v1/lan/push
 *  - POST /api/v1/lan/multipart/init
 *  - PUT  /api/v1/lan/multipart/{transfer_id}/{chunk_index}
 *  - POST /api/v1/lan/multipart/{transfer_id}/complete
 *  - POST /api/v1/lan/multipart/{transfer_id}/resume
 *
 * Features:
 *  - HTTP/1.1 Keep-Alive connection reuse across parallel workers & chunks
 *  - TCP_NODELAY + 2 MiB SO_RCVBUF/SO_SNDBUF + 256 KiB I/O buffering
 *  - Lock-free chunk TLS decryption + FileChannel pwrite to cacheDir temp file (bypassing FUSE lock contention)
 *  - Idle session janitor (2 min timeout) & clean shutdown resource release
 */
class LanHttpsReceiverServer private constructor(
    private val context: Context?,
    private val configProvider: () -> AirClipConfig,
    private val clipboard: LanClipboardHandler? = null,
    private val exchangePolicy: ((String, JSONObject?, String) -> AirClipConfig)? = null,
    private val tempDirProvider: () -> File,
    private val streamReceiver: (AirClipReceiverSink.IncomingMeta, InputStream) -> AirClipReceiverSink.ReceiveOutcome,
    private val fileCommitter: (AirClipReceiverSink.IncomingMeta, File, Long, (() -> Unit)?) -> AirClipReceiverSink.ReceiveOutcome,
    private val ledger: LanReceiveLedger,
    private val removedPeer: (String) -> Boolean = { false },
    private val identity: TlsServerIdentity,
    private val onActivity: () -> Unit,
    private val onTransferStateChange: ((Boolean) -> Unit)?,
    private val idleTimeoutMs: Long,
    private val janitorIntervalMs: Long,
    private val available: () -> Boolean = { true },
    private val onChunkRead: ((Int, Int) -> Unit)? = null,
    private val dropBeforeRequest: ((String) -> Boolean)? = null
) {
    constructor(
        context: Context,
        prefs: AirClipPrefs,
        identity: TlsServerIdentity,
        onActivity: () -> Unit,
        onTransferStateChange: ((Boolean) -> Unit)? = null
    ) : this(
        context = context.applicationContext,
        configProvider = { prefs.loadConfig() },
        available = { !ForegroundReceiverManager.removed },
        clipboard = { cfg, pull, remote, out, running ->
            LanClipboardResponse.serve(context.applicationContext, prefs, cfg, pull, remote, out, running)
        },
        exchangePolicy = { peer, policy, token -> Routes.exchange(prefs, peer, policy, token) },
        tempDirProvider = { File(context.applicationContext.cacheDir, "airclip_lan_mp") },
        streamReceiver = { meta, stream ->
            AirClipReceiverSink.receiveStream(
                context = context.applicationContext,
                prefs = prefs,
                meta = meta,
                inputStream = stream,
                postNotification = true
            )
        },
        ledger = LanReceiveLedger(File(context.applicationContext.noBackupFilesDir, "lan-receipts-v1"), syncDirectory = true),
        removedPeer = prefs::isRemoved,
        fileCommitter = { meta, file, startedAtMs, checkPublication ->
            AirClipReceiverSink.receivePreassembledFile(
                context = context.applicationContext,
                prefs = prefs,
                meta = meta,
                sourceFile = file,
                startedAtMs = startedAtMs,
                postNotification = true,
                lanBeforePublish = checkPublication
            )
        },
        identity = identity,
        onActivity = onActivity,
        onTransferStateChange = onTransferStateChange,
        idleTimeoutMs = DEFAULT_SESSION_IDLE_TIMEOUT_MS,
        janitorIntervalMs = DEFAULT_JANITOR_INTERVAL_MS
    )

    private class MultipartSession(
        val id: String,
        val receipt: LanReceiveItem?,
        val meta: AirClipReceiverSink.IncomingMeta,
        // A new route may already own this batch/index when a stale session expires.
        val job: TransferTasks.Job,
        val tempFile: File,
        val raf: RandomAccessFile,
        val channel: FileChannel,
        val totalSize: Long,
        val chunkSize: Int,
        val chunkCount: Int,
        val startedAtMs: Long
    ) {
        // Stable local key for progress, cleanup and the temp file. Only the wire handle rotates.
        @Volatile var wireId = id
        val parts = LanMultipartParts(chunkCount)
        val bytesReceived = AtomicLong(0L)
        val lastActivityMs = AtomicLong(startedAtMs)

        val fileLock = ReentrantReadWriteLock()
        val closed = AtomicBoolean(false)
        val stateReleased = AtomicBoolean(false)

        // Progress bus smoothing state (guarded by progressLock)
        val progressLock = Any()
        var lastBusTime = startedAtMs
        var lastSpeedTime = startedAtMs
        var lastSpeedBytes = 0L
        var smoothedBps = 0.0

        fun touch() {
            lastActivityMs.set(System.currentTimeMillis())
        }

        fun closeAndDeleteTemp() {
            val lock = fileLock.writeLock()
            lock.lock()
            try {
                if (closed.compareAndSet(false, true)) {
                    runCatching { channel.close() }
                    runCatching { raf.close() }
                }
            } finally {
                lock.unlock()
            }
            runCatching { tempFile.delete() }
        }
    }

    private val running = AtomicBoolean(false)
    private var serverSocket: SSLServerSocket? = null
    private var acceptThread: Thread? = null
    private val workerPool: ExecutorService = Executors.newCachedThreadPool()
    private val janitorExecutor: ScheduledExecutorService = Executors.newSingleThreadScheduledExecutor { r ->
        Thread(r, "AirClip-LanHttps-Janitor").apply { isDaemon = true }
    }
    private val sessions = ConcurrentHashMap<String, MultipartSession>()

    @Volatile
    var boundPort: Int = 0
        private set

    fun activeMultipartSessionCount(): Int = sessions.size

    private fun releaseReceipt(item: LanReceiveItem) {
        LanReceiveGaps.abort(ledger.directory, item)
        LanReceiveSummary.finished(item)
    }

    private fun gapNow() = if (context == null) LanExplicitControl.now() else android.os.SystemClock.elapsedRealtime()
    internal fun nextGap() = LanReceiveGaps.next(ledger.directory, gapNow())
    internal fun revokeGaps(config: AirClipConfig, invalidateRestarts: Boolean = true) {
        if (invalidateRestarts) ledger.invalidateRestarts()
        if (LanReceiveGaps.revokeUnless(ledger.directory, config) { !removedPeer(it) && config.routes[it]?.conflict == null }) {
            gapChanged()
        }
    }
    private fun gapChanged() {
        if (context != null) ForegroundReceiverManager.controlGapChanged()
    }

    // At most eight entries. A candidate is not a lease; recheck under fileLock.
    private fun findSession(id: String) = sessions.values.firstOrNull { it.wireId == id }

    private fun stale(sess: MultipartSession): Boolean = !sess.job.active ||
        TransferTasks.get(sess.meta) !== sess.job ||
        System.currentTimeMillis() - maxOf(sess.lastActivityMs.get(), sess.job.seen) >= idleTimeoutMs

    private fun owns(sess: MultipartSession, id: String): Boolean = running.get() &&
        sessions[sess.id] === sess && sess.wireId == id && !sess.closed.get() && !stale(sess)

    fun start(preferredPort: Int = DEFAULT_LAN_PORT): Int {
        if (!running.compareAndSet(false, true)) return boundPort
        cleanupStaleTempFiles()
        val factory = identity.sslContext.serverSocketFactory
        val bindHost = if (context == null) "127.0.0.1" else "0.0.0.0"
        val sock = try {
            (factory.createServerSocket() as SSLServerSocket).apply {
                reuseAddress = true
                bind(InetSocketAddress(bindHost, preferredPort), 32)
            }
        } catch (_: Exception) {
            (factory.createServerSocket() as SSLServerSocket).apply {
                reuseAddress = true
                bind(InetSocketAddress(bindHost, 0), 32)
            }
        }
        serverSocket = sock
        boundPort = sock.localPort

        janitorExecutor.scheduleWithFixedDelay(
            {
                sweepExpiredSessions()
                if (nextGap() != null) runCatching { synchronized(Routes) { revokeGaps(configProvider(), invalidateRestarts = false) } }
            },
            janitorIntervalMs,
            janitorIntervalMs,
            TimeUnit.MILLISECONDS
        )

        acceptThread = Thread({
            while (running.get()) {
                val client = try {
                    sock.accept() as SSLSocket
                } catch (_: SocketException) {
                    break
                } catch (_: Exception) {
                    if (!running.get()) break
                    continue
                }
                workerPool.execute { handleClient(client) }
            }
        }, "AirClip-LanHttps-Accept").apply {
            isDaemon = true
            start()
        }
        return boundPort
    }

    fun stop() {
        if (!running.compareAndSet(true, false)) return
        runCatching { serverSocket?.close() }
        serverSocket = null
        boundPort = 0
        runCatching { janitorExecutor.shutdownNow() }
        runCatching { workerPool.shutdownNow() }
        val remaining = ArrayList(sessions.values)
        sessions.clear()
        for (sess in remaining) {
            sess.closeAndDeleteTemp()
            releaseSessionTransferState(sess)
        }
    }

    private fun releaseSessionTransferState(sess: MultipartSession) {
        if (sess.stateReleased.compareAndSet(false, true)) {
            sess.receipt?.let(::releaseReceipt)
            if (sess.job.active) sess.job.fail(if (sess.receipt == null) "局域网接收中断，请让发送方重新发送" else "局域网接收中断，请核对接收结果", null)
            else if (sess.job.state == "cancelled") sess.job.finish(false)
            onTransferStateChange?.invoke(false)
        }
    }

    private fun cleanupStaleTempFiles() {
        runCatching {
            val dir = tempDirProvider()
            if (!dir.exists() || !dir.isDirectory) return
            val cutoff = System.currentTimeMillis() - 10L * 60L * 1000L
            dir.listFiles()?.forEach { f ->
                if (f.isFile && f.lastModified() < cutoff) {
                    runCatching { f.delete() }
                }
            }
        }
    }

    private fun sweepExpiredSessions() {
        val it = sessions.entries.iterator()
        while (it.hasNext()) {
            val entry = it.next()
            val sess = entry.value
            if (stale(sess) && sess.fileLock.write { stale(sess) && sessions.remove(entry.key, sess) }) {
                sess.closeAndDeleteTemp()
                releaseSessionTransferState(sess)
            }
        }
    }

    private fun handleClient(socket: SSLSocket) {
        socket.use { s ->
            try {
                runCatching { s.tcpNoDelay = true }
                runCatching { s.receiveBufferSize = SOCKET_BUFFER_BYTES }
                runCatching { s.sendBufferSize = SOCKET_BUFFER_BYTES }
                runCatching { s.keepAlive = true }
                s.soTimeout = 30_000
                s.startHandshake()

                val rawIn = BufferedInputStream(s.inputStream, IO_BUFFER_BYTES)
                val rawOut = s.outputStream

                // HTTP/1.1 Keep-Alive loop: reuse TLS socket across multiple chunks / requests
                while (running.get()) {
                    s.soTimeout = 30_000
                    val requestLine = try {
                        readNextRequestLine(rawIn)
                    } catch (_: SocketTimeoutException) {
                        break
                    } catch (_: EOFException) {
                        break
                    } ?: break

                    val requestEpoch = TransferTasks.removalEpoch
                    val parts = requestLine.split(' ')
                    if (parts.size < 2) {
                        sendJson(rawOut, 400, "Bad Request", """{"ok":false,"error":"bad request line"}""", keepAlive = false)
                        break
                    }
                    val method = parts[0].uppercase(Locale.ROOT)
                    val fullPath = parts[1]
                    val path = fullPath.substringBefore('?')
                    if (dropBeforeRequest?.invoke(path) == true) break
                    val httpVersion = if (parts.size >= 3) parts[2].uppercase(Locale.ROOT) else "HTTP/1.1"

                    val headers = LinkedHashMap<String, String>()
                    while (true) {
                        val line = readHttpLine(rawIn) ?: break
                        if (line.isEmpty()) break
                        val colon = line.indexOf(':')
                        if (colon > 0) {
                            val k = line.substring(0, colon).trim().lowercase(Locale.ROOT)
                            val v = line.substring(colon + 1).trim()
                            if (k in headers && (k == "authorization" || k == "content-length" ||
                                    k == "transfer-encoding" || k.startsWith("x-airclip-"))) {
                                reject(rawOut, "INVALID_HEADERS")
                                return
                            }
                            headers[k] = v
                        }
                    }

                    val clientWantsKeepAlive = httpVersion != "HTTP/1.0" &&
                        !headers["connection"].equals("close", ignoreCase = true)

                    val config = configProvider()
                    val auth = headers["authorization"].orEmpty()
                    val expectedAuth = "Bearer ${config.token}"
                    if (config.token.isBlank() || !MessageDigest.isEqual(auth.toByteArray(), expectedAuth.toByteArray())) {
                        sendJson(rawOut, 401, "Unauthorized", """{"ok":false,"code":"UNAUTHORIZED","error":"unauthorized"}""", keepAlive = false)
                        break
                    }

                    // Paused workers can outlive removal. The socket is not permission
                    // to accept even control requests until the next foreground entry.
                    if (!available() || requestEpoch != TransferTasks.removalEpoch) {
                        sendJson(rawOut, 503, "Service Unavailable", """{"ok":false,"code":"TARGET_OFFLINE"}""", keepAlive = false)
                        break
                    }
                    val query = method == "GET" && path == "/api/v1/lan/receipt"
                    val fileRequest = method == "POST" && (path == "/api/v1/lan/push" || path == "/api/v1/lan/multipart/init")
                    val resume = if (method == "POST") RESUME_PATH.matchEntire(path)?.groupValues?.get(1) else null
                    val control = query || resume != null
                    val removalPause = headers["x-airclip-removal-pause"]
                    if (removalPause != null && (resume == null || !PAUSE_ID.matches(removalPause))) {
                        reject(rawOut, "INVALID_HEADERS")
                        break
                    }
                    val gapHeaders = "x-airclip-gap-id" in headers || "x-airclip-previous-gap" in headers ||
                        "x-airclip-restart-after" in headers
                    val gapEnd = headers["x-airclip-gap-end"]
                    val gapTask = headers["x-airclip-task"]?.startsWith("gap:") == true
                    val cancelBatch = headers["x-airclip-cancel-batch"]
                    if ((cancelBatch != null && (cancelBatch != "1" || gapTask || method != "POST" ||
                            fullPath != "/api/v1/lan/control" || headers["x-airclip-control-version"] != "1" ||
                            headers["x-airclip-state"] != "cancelled" || "x-airclip-resume-id" in headers)) ||
                        (gapHeaders && (!fileRequest || fullPath != path || "x-airclip-receipt" !in headers)) ||
                        (gapTask && (method != "POST" || path != "/api/v1/lan/control")) ||
                        (gapEnd != null && (gapEnd != "1" || !gapTask))) {
                        reject(rawOut, "INVALID_HEADERS")
                        break
                    }
                    val receipt = if (control || (fileRequest && ("x-airclip-receipt" in headers || "x-airclip-sha256" in headers))) {
                        val item = LanReceiveItem.parse(config,
                            if (removalPause == null) headers else headers - "x-airclip-removal-pause", control)
                        if (item == null || (control && fullPath != path)) {
                            reject(rawOut, "INVALID_HEADERS")
                            break
                        }
                        if (!allowed(item)) {
                            reject(rawOut, "ROUTE_DISABLED")
                            break
                        }
                        item
                    } else null
                    if (fileRequest && receipt == null) {
                        val error = try {
                            synchronized(Routes) {
                                val fresh = configProvider()
                                val from = headers["x-airclip-from-id"].orEmpty()
                                val batch = headers["x-airclip-batch-id"].orEmpty()
                                if (fresh.token != config.token || fresh.connectionEpoch != config.connectionEpoch ||
                                    !LanReceiveGaps.permitsLegacy(ledger, fresh, from, batch, gapNow())) "ROUTE_DISABLED" else null
                            }
                        } catch (e: LanReceiveGaps.Rejected) { e.code }
                        if (error != null) {
                            reject(rawOut, error)
                            break
                        }
                    }
                    // The extra gap is for verified LAN files, not an extension of legacy,
                    // clipboard or policy access. Ping and GET never call onActivity().
                    if (context != null && receipt == null && path != "/api/v1/lan/ping" &&
                        path != "/api/v1/lan/control" && !ForegroundReceiverManager.ordinaryListener()) {
                        reject(rawOut, "ROUTE_DISABLED")
                        break
                    }
                    val keepAliveAfter = when {
                        method == "HEAD" && path in listOf(LivePullTicket.CONFIRM, LivePullTicket.PENDING) -> {
                            val accepted = running.get() && !removedPeer(headers["x-airclip-from-id"].orEmpty()) &&
                                LivePullTicket.accept(fullPath, config, s.inetAddress, headers)
                            val status = if (accepted) "204 No Content" else "403 Forbidden"
                            rawOut.write("HTTP/1.1 $status\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n".toByteArray())
                            rawOut.flush()
                            false
                        }
                        control -> handleReceipt(checkNotNull(receipt), rawOut, resume, removalPause)
                        method == "POST" && path == "/api/v1/routes/peer" -> {
                            val response = runCatching {
                                val length = headers["content-length"]?.toIntOrNull() ?: 0
                                require(length in 1..8192 && !headers.containsKey("transfer-encoding"))
                                val data = ByteArray(length)
                                java.io.DataInputStream(rawIn).readFully(data)
                                val request = JSONObject(String(data, Charsets.UTF_8))
                                val peer = request.getString("device")
                                require(peer.isNotBlank() && peer != config.deviceId && request.getString("target") == config.deviceId)
                                val fresh = synchronized(Routes) {
                                    (exchangePolicy?.invoke(peer, request.optJSONObject("policy"), config.token) ?: config)
                                        .also { revokeGaps(it, invalidateRestarts = config.routes[peer] != it.routes[peer]) }
                                }
                                JSONObject().put("device", fresh.deviceId).put("target", peer)
                                    .put("policy", fresh.routes[peer]?.policy?.json()).toString()
                            }.getOrNull()
                            if (response == null) sendJson(rawOut, 400, "Bad Request", "{}", keepAlive = false)
                            else sendJson(rawOut, 200, "OK", response, keepAlive = clientWantsKeepAlive)
                            response != null && clientWantsKeepAlive
                        }
                        method=="POST" && path=="/api/v1/lan/control" -> {
                            // A late heartbeat cannot renew a lease that has already expired.
                            sweepExpiredSessions()
                            val task = headers["x-airclip-task"].orEmpty()
                            var rejection = "ROUTE_DISABLED"
                            val result = if (gapTask || "x-airclip-control-version" in headers || "x-airclip-pause-id" in headers ||
                                "x-airclip-resume-id" in headers) {
                                val frame = LanExplicitControl.request(headers)
                                val from = headers["x-airclip-from-id"].orEmpty()
                                synchronized(Routes) {
                                    val fresh = configProvider()
                                    if (frame == null || path != fullPath || !running.get() || !available() ||
                                        requestEpoch != TransferTasks.removalEpoch || fresh.token != config.token ||
                                        fresh.connectionEpoch != config.connectionEpoch || fresh.deviceId != headers["x-airclip-to-id"]) null
                                    else {
                                        val authorized = !removedPeer(from) && fresh.routes[from]?.conflict == null && fresh.allowed(from) and LAN != 0
                                        if (cancelBatch != null) {
                                            if (!authorized || !available()) null
                                            else try { LanReceiveGaps.cancelActivePeer(ledger.directory, fresh, headers, frame) }
                                            catch (e: LanReceiveGaps.Rejected) { rejection = e.code; null }
                                        } else if (!gapTask) synchronized(TransferTasks) {
                                            TransferTasks.lanPeer(fresh, headers, frame, authorized)
                                        }
                                        else if (gapEnd != null && (frame.state == "paused" || "x-airclip-resume-id" in headers)) null
                                        else try { LanReceiveGaps.control(ledger, fresh, headers, frame, authorized && available(), gapNow()) }
                                        catch (e: LanReceiveGaps.Rejected) { rejection = e.code; null }
                                    }
                                }
                            } else {
                                val state = TransferTasks.peer(task, headers["x-airclip-state"].orEmpty())
                                JSONObject().put("state", state).put("group", TransferTasks.group(task))
                            }
                            if (gapTask) gapChanged()
                            if (result == null) reject(rawOut, rejection) else {
                                if (result.optString("state") == "cancelled") sweepExpiredSessions()
                                sendJson(rawOut, 200, "OK", result.toString(), keepAlive = clientWantsKeepAlive)
                                clientWantsKeepAlive
                            }
                        }
                        method == "GET" && path == "/api/v1/lan/clipboard" -> {
                            val pull = ClipboardPull.lan(headers, config.deviceId)
                            if (pull == null || clipboard == null || path != fullPath) {
                                sendJson(rawOut, 400, "Bad Request", """{"error":"请刷新设备并选择正确的手机后重试"}""", keepAlive = false)
                            } else {
                                // This GET is bodyless and closes after one response. EOF (or unexpected
                                // input) withdraws a pending prompt, including on requester cancellation.
                                val connected = java.util.concurrent.atomic.AtomicBoolean(true)
                                if (pull.extendedConsent) s.soTimeout = pull.totalMs + 1_000
                                if (pull.confirmId != null) workerPool.execute {
                                    try {
                                        rawIn.read()
                                        connected.set(false)
                                    } catch (_: SocketTimeoutException) {
                                        // The consent budget has ended. A slow file may still be streaming.
                                    } catch (_: java.io.IOException) {
                                        connected.set(false)
                                    }
                                }
                                clipboard.invoke(config, pull, s.inetAddress.hostAddress.orEmpty(), rawOut) {
                                    connected.get() && running.get() && available() && requestEpoch == TransferTasks.removalEpoch && !removedPeer(pull.desktop) &&
                                        (context == null || ForegroundReceiverManager.ordinaryListener())
                                }
                            }
                            false
                        }
                        method == "GET" && path == "/api/v1/lan/ping" -> {
                            val body = JSONObject().apply {
                                put("ok", true)
                                put("device_id", config.deviceId)
                                put("name", config.deviceName)
                                put("platform", "android")
                                if (clipboard != null) put("clipboard_pull_supported", true)
                                put("receipt_version", 1)
                                put("resume_version", 1)
                                put("gap_version", 1)
                            }.toString()
                            sendJson(rawOut, 200, "OK", body, keepAlive = clientWantsKeepAlive)
                            clientWantsKeepAlive
                        }

                        method == "POST" && path == "/api/v1/lan/push" -> {
                            s.soTimeout = 120_000
                            onActivity()
                            onTransferStateChange?.invoke(true)
                            try {
                                handleLanPush(headers, rawIn, rawOut, clientWantsKeepAlive, receipt, requestEpoch)
                            } finally {
                                onTransferStateChange?.invoke(false)
                                onActivity()
                            }
                        }

                        method == "POST" && path == "/api/v1/lan/multipart/init" -> {
                            val drained = drainEmptyOrSmallBody(headers, rawIn)
                            onActivity()
                            try {
                                handleMultipartInit(headers, rawOut, clientWantsKeepAlive && drained, receipt, requestEpoch)
                            } catch (e: Exception) {
                                if (receipt != null && sessions.values.none { it.receipt === receipt }) {
                                    releaseReceipt(receipt)
                                }
                                throw e
                            }
                        }

                        path.startsWith("/api/v1/lan/multipart/") -> {
                            s.soTimeout = 120_000
                            onActivity()
                            handleMultipartSubroute(method, path, headers, rawIn, rawOut, clientWantsKeepAlive, requestEpoch)
                        }

                        else -> {
                            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"NOT_FOUND","error":"not found"}""", keepAlive = false)
                            false
                        }
                    }

                    if (!keepAliveAfter) break
                }
            } catch (_: Exception) {
            }
        }
    }

    private fun drainEmptyOrSmallBody(headers: Map<String, String>, rawIn: BufferedInputStream): Boolean {
        val te = headers["transfer-encoding"].orEmpty().lowercase(Locale.ROOT)
        if (te.contains("chunked")) {
            val chunked = ChunkedInputStream(rawIn)
            val skipBuf = ByteArray(1024)
            var total = 0
            while (total <= 65536) {
                val n = chunked.read(skipBuf)
                if (n == -1) return true
                total += n
            }
            return false
        }
        val cl = headers["content-length"]?.toLongOrNull() ?: 0L
        if (cl <= 0L) return true
        if (cl > 65536L) return false
        var rem = cl
        val skipBuf = ByteArray(1024)
        while (rem > 0L) {
            val n = rawIn.read(skipBuf, 0, minOf(rem, skipBuf.size.toLong()).toInt())
            if (n == -1) return false
            rem -= n
        }
        return true
    }

    private fun allowed(item: LanReceiveItem): Boolean = synchronized(Routes) {
        running.get() && available() && !removedPeer(item.from) && item.authorized(configProvider())
    }

    private fun reject(out: OutputStream, code: String): Boolean {
        val (status, reason) = when (code) {
            "INVALID_HEADERS" -> 400 to "Bad Request"
            "RECORD_FAILED", "CANCEL_UNCONFIRMED" -> 500 to "Internal Server Error"
            else -> 409 to "Conflict"
        }
        sendJson(out, status, reason, JSONObject().put("ok", false).put("code", code).toString(), false)
        return false
    }

    private fun handleReceipt(item: LanReceiveItem, out: OutputStream, resume: String?, removalPause: String?): Boolean {
        val state = try { ledger.lookup(item) } catch (_: Exception) { return reject(out, "RECORD_FAILED") }
        if (!allowed(item)) return reject(out, "ROUTE_DISABLED")
        val body = when (state) {
            LanReceiveLedger.State.CONFLICT -> return reject(out, "RECEIPT_CONFLICT")
            LanReceiveLedger.State.UNKNOWN -> {
                val snapshot = try { partial(item, resume, removalPause) } catch (_: IOException) { return reject(out, "RECORD_FAILED") }
                if (snapshot == null && resume != null) return reject(out, "DELIVERY_UNCONFIRMED")
                if (snapshot != null) snapshot else try {
                    synchronized(Routes) {
                        if (!allowed(item)) null
                        else LanReceiveGaps.unknown(ledger, item, configProvider())
                            ?: JSONObject().put("ok", true).put("state", "unknown")
                    } ?: return reject(out, "ROUTE_DISABLED")
                } catch (_: IOException) { return reject(out, "RECORD_FAILED") }
            }
            LanReceiveLedger.State.DELIVERED -> {
                if (resume != null) return reject(out, "DELIVERY_UNCONFIRMED")
                synchronized(Routes) {
                    val fresh = configProvider()
                    if (!running.get() || !available() || removedPeer(item.from) || !item.authorized(fresh)) null
                    else LanReceiveGaps.delivered(ledger, item, fresh, gapNow())
                } ?: return reject(out, "ROUTE_DISABLED")
            }
        }
        sendJson(out, 200, "OK", body.toString(), false)
        return false
    }

    // GET observes only; POST changes the handle while excluding old writes, close and complete.
    private fun partial(item: LanReceiveItem, resume: String?, removalPause: String?): JSONObject? {
        val sess = sessions.values.firstOrNull { it.receipt?.claim == item.claim } ?: return null
        if (!ledger.isReserved(item)) return null
        return sess.fileLock.write {
            if (!owns(sess, resume ?: sess.wireId) || !sess.channel.isOpen || !sess.tempFile.isFile ||
                sess.tempFile.length() != item.size || !sess.tempFile.canWrite()) return@write null
            val bitmap = sess.parts.receivedHex()
            val next = if (resume == null) sess.wireId else "lanmp_${AirClipNet.randomHex(16)}"
            val result = item.partial(next, sess.chunkSize, sess.chunkCount, bitmap)
            // The exact claim identifies the same original session; no click can
            // unlock another pause or rotate an old handle after a later swipe.
            synchronized(Routes) {
                synchronized(TransferTasks) {
                    val original = sess.receipt ?: return@write null
                    if (!allowed(item) || configProvider().routes[item.from]?.conflict != null ||
                        !owns(sess, resume ?: sess.wireId) || !ledger.isReserved(item) ||
                        (original.controlled && !LanReceiveGaps.hasOwner(ledger.directory, original, sess.job)) ||
                        ledger.cancelled(item.batchCancellation) != LanReceiveLedger.CancelState.NONE) return@write null
                    if (removalPause != null) {
                        if (!sess.job.resumeRemoval(removalPause)) return@write null
                    } else if (!writable(sess)) {
                        val pause = sess.job.removalPauseId() ?: return@write null
                        if (resume != null) return@write null
                        return@write result.put("removal_pause_id", pause)
                    }
                    if (resume != null) {
                        sess.wireId = next
                        sess.touch()
                    }
                    result
                }
            }
        }
    }

    private fun writable(sess: MultipartSession): Boolean = sess.job.state == "running" &&
        sess.job.remote == "running" && !sess.job.heldForRemoval && (sess.receipt?.controlled != true ||
        LanReceiveGaps.hasOwner(ledger.directory, sess.receipt, sess.job))

    private fun reserve(item: LanReceiveItem, out: OutputStream, requestEpoch: String): Boolean {
        val admitted = try {
            synchronized(Routes) {
                synchronized(TransferTasks) {
                    requestEpoch == TransferTasks.removalEpoch && allowed(item) &&
                        LanReceiveGaps.admit(ledger, item, configProvider(), gapNow())
                }
            }
        } catch (e: LanReceiveGaps.Rejected) { return reject(out, e.code) }
        if (!admitted) return reject(out, "ROUTE_DISABLED")
        val code = try {
            if (ledger.reserve(item)) {
                LanReceiveSummary.reserved(ledger.directory, item)
                return true
            }
            if (ledger.lookup(item) == LanReceiveLedger.State.CONFLICT) "RECEIPT_CONFLICT" else "DELIVERY_UNCONFIRMED"
        } catch (_: Exception) { "RECORD_FAILED" }
        LanReceiveGaps.abort(ledger.directory, item)
        return reject(out, code)
    }

    private fun receiveVerifiedPush(
        item: LanReceiveItem, meta: AirClipReceiverSink.IncomingMeta, input: InputStream, requestEpoch: String
    ): AirClipReceiverSink.ReceiveOutcome {
        val started = System.currentTimeMillis()
        val file = try {
            File.createTempFile("lan-", ".part", tempDirProvider().apply { mkdirs() })
        } catch (_: IOException) {
            LanReceiveSummary.note(item, LanReceiveSummary.Outcome.TEMP)
            return AirClipReceiverSink.ReceiveOutcome(false, 0L, meta.kind, error = "无法创建接收文件")
        }
        try {
            val job = receiveVerifiedJob(item, meta, requestEpoch)
            val outcome = try {
                val source = job.wrap(input)
                file.outputStream().use { out ->
                    val buffer = ByteArray(IO_BUFFER_BYTES)
                    var remaining = item.size
                    while (remaining > 0) {
                        val n = source.read(buffer, 0, minOf(remaining, buffer.size.toLong()).toInt())
                        if (n < 0) throw EOFException()
                        out.write(buffer, 0, n)
                        remaining -= n
                    }
                    if (source.read() != -1) throw IOException("接收文件长度不符")
                }
                commitVerified(item, meta, file, started, job)
            } catch (_: Exception) {
                AirClipReceiverSink.ReceiveOutcome(false, 0L, meta.kind, error = "接收文件未确认")
            }
            if (outcome.ok) job.finish(true) else job.fail("接收文件未确认")
            return outcome
        } finally {
            file.delete()
        }
    }

    private fun receiveVerifiedJob(item: LanReceiveItem, meta: AirClipReceiverSink.IncomingMeta, requestEpoch: String): TransferTasks.Job =
        synchronized(Routes) {
            synchronized(TransferTasks) {
                check(requestEpoch == TransferTasks.removalEpoch)
                fun create(): TransferTasks.Job {
                    val job = TransferTasks.receive(context, meta)
                    job.bindLanReceiver(item.from, item.identity.to, item.controlled, item::authorized)
                    if (context != null && meta.batchTotal >= 2) {
                        job.bindLanCancellation { ForegroundReceiverManager.cancelLanBatch(this, item.identity) }
                    }
                    return job
                }
                if (item.controlled) LanReceiveGaps.bindActive(ledger.directory, item, ::create) {
                    val fresh = configProvider()
                    running.get() && available() && !removedPeer(item.from) && item.authorized(fresh) &&
                        fresh.routes[item.from]?.conflict == null
                } else {
                    check(allowed(item))
                    create()
                }
            }
        }

    private fun commitVerified(
        item: LanReceiveItem, meta: AirClipReceiverSink.IncomingMeta, file: File,
        started: Long, job: TransferTasks.Job
    ): AirClipReceiverSink.ReceiveOutcome {
        fun checkpoint() {
            job.await()
            check(TransferTasks.get(meta) === job && allowed(item)) { "接收许可已失效" }
        }
        val failed = AirClipReceiverSink.ReceiveOutcome(false, 0L, meta.kind, error = "接收文件未确认")
        return try {
            checkpoint()
            if (file.length() != item.size) {
                LanReceiveSummary.note(item, LanReceiveSummary.Outcome.LENGTH)
                return failed
            }
            val digest = MessageDigest.getInstance("SHA-256")
            file.inputStream().use { input ->
                val buffer = ByteArray(IO_BUFFER_BYTES)
                while (true) {
                    job.await()
                    val n = input.read(buffer)
                    if (n < 0) break
                    digest.update(buffer, 0, n)
                }
            }
            if (AirClipNet.bytesToHex(digest.digest()) != item.sha256) {
                LanReceiveSummary.note(item, LanReceiveSummary.Outcome.DIGEST)
                return failed
            }
            checkpoint()
            val historyMeta = meta.copy(onHistoryPublished = {
                LanReceiveSummary.note(item, LanReceiveSummary.Outcome.SAVED)
            })
            var reachedPublication = false
            val saved = fileCommitter(historyMeta, file, started) {
                reachedPublication = true
                checkpoint()
                if (item.controlled) synchronized(Routes) {
                    LanReceiveGaps.beforePublish(ledger.directory, item, job)
                }
            }
            // After the publish boundary an error cannot prove that the file is absent.
            if (!saved.ok && !saved.skipped && !reachedPublication) {
                LanReceiveSummary.note(item, LanReceiveSummary.Outcome.STORAGE)
            }
            if (!saved.ok || saved.skipped || saved.bytesReceived != item.size) return failed
            // This proof belongs to the authenticated original group even if settings now change.
            ledger.confirm(item)
            if (!allowed(item)) return failed
            if (item.controlled) {
                if (!LanReceiveGaps.confirmed(ledger.directory, item, job, gapNow(), ::gapNow,
                        { val fresh = configProvider()
                            available() && !removedPeer(item.from) && item.authorized(fresh) && fresh.routes[item.from]?.conflict == null
                        }, ::gapChanged)) return failed
                if (context != null) ForegroundReceiverManager.refreshControlGap()
            } else if (context != null) ForegroundReceiverManager.confirmedLan(this, item, meta, job)
            saved
        } catch (_: Exception) { failed }
    }

    private fun handleLanPush(
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream,
        clientWantsKeepAlive: Boolean,
        receipt: LanReceiveItem?,
        requestEpoch: String
    ): Boolean {
        val fromId = headers["x-airclip-from-id"].orEmpty()
        val fromName = AirClipNet.urlDecodeHeader(headers["x-airclip-from-name"].orEmpty())
            .ifBlank { "局域网设备" }
        val batchId = headers["x-airclip-batch-id"].orEmpty().ifBlank { "lan_${AirClipNet.randomHex(6)}" }
        val batchIndex = headers["x-airclip-batch-index"]?.toIntOrNull() ?: 0
        val batchTotal = (headers["x-airclip-batch-total"]?.toIntOrNull() ?: 1).coerceAtLeast(1)
        if (receipt == null && !Routes.accept(configProvider(), fromId, batchId, batchTotal, LAN)) {
            sendJson(rawOut,409,"Conflict","""{"ok":false,"code":"ROUTE_DISABLED","error":"该设备已关闭局域网传输"}""",keepAlive=false)
            return false
        }
        val kind = headers["x-airclip-kind"].orEmpty().ifBlank { "file" }
        val filename = AirClipNet.urlDecodeHeader(headers["x-airclip-filename"].orEmpty())
        val mime = headers["x-airclip-mime"].orEmpty()
            .ifBlank { headers["content-type"]?.substringBefore(';')?.trim().orEmpty() }
            .ifBlank { "application/octet-stream" }
        val declaredSize = headers["x-airclip-size"]?.toLongOrNull() ?: -1L
        val syncSource = headers["x-airclip-sync-source"].orEmpty().ifBlank { "share" }

        val transferEncoding = headers["transfer-encoding"].orEmpty().lowercase(Locale.ROOT)
        val contentLength = headers["content-length"]?.toLongOrNull()

        var framedForKeepAlive = false
        val bodyStream: InputStream = when {
            transferEncoding.contains("chunked") -> {
                framedForKeepAlive = true
                ChunkedInputStream(rawIn)
            }
            contentLength != null && contentLength >= 0L -> {
                framedForKeepAlive = true
                BoundedInputStream(rawIn, contentLength)
            }
            declaredSize >= 0L -> BoundedInputStream(rawIn, declaredSize)
            else -> rawIn
        }

        val incoming = AirClipReceiverSink.IncomingMeta(
            transferId = "lan_${AirClipNet.randomHex(6)}",
            batchId = batchId,
            batchIndex = batchIndex,
            batchTotal = batchTotal,
            fromDeviceId = fromId,
            fromDeviceName = fromName,
            kind = kind,
            filename = filename,
            mimeType = mime,
            size = contentLength ?: declaredSize,
            mode = "lan",
            syncSource = syncSource
        )

        val outcome = if (receipt == null) {
            val original = configProvider()
            if (headers["x-airclip-to-id"] == original.deviceId &&
                headers["authorization"] == "Bearer ${original.token}") {
                TransferTasks.withLanReceiver(incoming, original) { streamReceiver(incoming, bodyStream) }
            } else streamReceiver(incoming, bodyStream)
        } else {
            if ((transferEncoding.isEmpty() && contentLength != receipt.size) ||
                (transferEncoding.isNotEmpty() && (transferEncoding != "chunked" || "content-length" in headers))) {
                return reject(rawOut, "INVALID_HEADERS")
            }
            if (!reserve(receipt, rawOut, requestEpoch)) return false
            try { receiveVerifiedPush(receipt, incoming, bodyStream, requestEpoch) }
            finally { releaseReceipt(receipt) }
        }
        val canKeepAlive = clientWantsKeepAlive && framedForKeepAlive && outcome.ok &&
            (bodyStream !is BoundedInputStream || bodyStream.remainingBytes() == 0L)

        if (outcome.ok) {
            val resp = JSONObject().apply {
                put("ok", true)
                put("mode", "lan")
                put("bytes", outcome.bytesReceived)
            }.toString()
            sendJson(rawOut, 200, "OK", resp, keepAlive = canKeepAlive)
        } else {
            if (receipt != null) return reject(rawOut, "DELIVERY_UNCONFIRMED")
            val resp = JSONObject().apply {
                put("ok", false)
                put("error", outcome.error ?: "receive failed")
            }.toString()
            sendJson(rawOut, 500, "Internal Server Error", resp, keepAlive = false)
        }
        return canKeepAlive
    }

    private fun handleMultipartInit(
        headers: Map<String, String>,
        rawOut: OutputStream,
        canKeepAlive: Boolean,
        receipt: LanReceiveItem?,
        requestEpoch: String
    ): Boolean {
        val kind = headers["x-airclip-kind"].orEmpty().ifBlank { "file" }.lowercase(Locale.ROOT)
        if (kind == "text") {
            sendJson(
                rawOut,
                400,
                "Bad Request",
                """{"ok":false,"code":"INVALID_KIND","error":"multipart is not supported for text"}""",
                keepAlive = canKeepAlive
            )
            return canKeepAlive
        }
        val totalSize = headers["x-airclip-size"]?.toLongOrNull() ?: -1L
        if (totalSize <= 0L) {
            sendJson(
                rawOut,
                400,
                "Bad Request",
                """{"ok":false,"code":"INVALID_SIZE","error":"positive X-AirClip-Size is required"}""",
                keepAlive = canKeepAlive
            )
            return canKeepAlive
        }
        if (sessions.size >= MAX_MULTIPART_SESSIONS) {
            sendJson(
                rawOut,
                429,
                "Too Many Requests",
                """{"ok":false,"code":"TOO_MANY_SESSIONS","error":"too many active LAN multipart sessions"}""",
                keepAlive = canKeepAlive
            )
            return canKeepAlive
        }

        val proposedChunk = headers["x-airclip-chunk-size"]?.toIntOrNull() ?: DEFAULT_MULTIPART_CHUNK_SIZE
        val chunkSize = proposedChunk.coerceIn(MIN_MULTIPART_CHUNK_SIZE, MAX_MULTIPART_CHUNK_SIZE)
        val chunkCountLong = (totalSize + chunkSize.toLong() - 1L) / chunkSize.toLong()
        if (chunkCountLong < 1L || chunkCountLong > MAX_MULTIPART_CHUNKS) {
            sendJson(
                rawOut,
                400,
                "Bad Request",
                """{"ok":false,"code":"INVALID_CHUNK_COUNT","error":"chunk count out of bounds"}""",
                keepAlive = canKeepAlive
            )
            return canKeepAlive
        }
        val chunkCount = chunkCountLong.toInt()

        val fromId = headers["x-airclip-from-id"].orEmpty()
        val fromName = AirClipNet.urlDecodeHeader(headers["x-airclip-from-name"].orEmpty())
            .ifBlank { "局域网设备" }
        val batchId = headers["x-airclip-batch-id"].orEmpty().ifBlank { "lan_${AirClipNet.randomHex(6)}" }
        val batchIndex = headers["x-airclip-batch-index"]?.toIntOrNull() ?: 0
        val batchTotal = (headers["x-airclip-batch-total"]?.toIntOrNull() ?: 1).coerceAtLeast(1)
        if (receipt == null && !Routes.accept(configProvider(), fromId, batchId, batchTotal, LAN)) {
            sendJson(rawOut,409,"Conflict","""{"ok":false,"code":"ROUTE_DISABLED","error":"该设备已关闭局域网传输"}""",keepAlive=false)
            return false
        }
        val filename = AirClipNet.urlDecodeHeader(headers["x-airclip-filename"].orEmpty())
        val mime = headers["x-airclip-mime"].orEmpty()
            .ifBlank { headers["content-type"]?.substringBefore(';')?.trim().orEmpty() }
            .ifBlank { "application/octet-stream" }
        val syncSource = headers["x-airclip-sync-source"].orEmpty().ifBlank { "share" }

        val transferId = "lanmp_${AirClipNet.randomHex(8)}"
        val incoming = AirClipReceiverSink.IncomingMeta(
            transferId = transferId,
            batchId = batchId,
            batchIndex = batchIndex,
            batchTotal = batchTotal,
            fromDeviceId = fromId,
            fromDeviceName = fromName,
            kind = kind,
            filename = filename,
            mimeType = mime,
            size = totalSize,
            mode = "lan",
            syncSource = syncSource
        )

        if (receipt != null && !reserve(receipt, rawOut, requestEpoch)) return false
        val tempDir = tempDirProvider().apply { mkdirs() }
        val tempFile = File(tempDir, "$transferId.part")
        val raf: RandomAccessFile
        try {
            raf = RandomAccessFile(tempFile, "rw")
            raf.setLength(totalSize)
        } catch (e: Exception) {
            receipt?.let(::releaseReceipt)
            runCatching { tempFile.delete() }
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "PREALLOC_FAILED")
                put("error", e.message ?: "failed to preallocate temp file")
            }.toString()
            sendJson(rawOut, 500, "Internal Server Error", resp, keepAlive = canKeepAlive)
            return canKeepAlive
        }

        val now = System.currentTimeMillis()
        val receiver = try {
            if (receipt != null) receiveVerifiedJob(receipt, incoming, requestEpoch)
            else TransferTasks.receive(context, incoming).also { job ->
                val original = configProvider()
                if (headers["x-airclip-to-id"] == original.deviceId && headers["authorization"] == "Bearer ${original.token}") {
                    job.bindLanReceiver(fromId, original.deviceId) { fresh -> fresh.allowsTransfer(original, fromId, LAN) }
                }
            }
        } catch (e: Exception) {
            runCatching { raf.close() }
            runCatching { tempFile.delete() }
            throw e
        }
        val sess = MultipartSession(
            id = transferId,
            receipt = receipt,
            meta = incoming,
            job = receiver,
            tempFile = tempFile,
            raf = raf,
            channel = raf.channel,
            totalSize = totalSize,
            chunkSize = chunkSize,
            chunkCount = chunkCount,
            startedAtMs = now
        )
        sessions[transferId] = sess
        onTransferStateChange?.invoke(true)
        publishSessionProgress(sess, bytesDone = 0L, force = true)

        val resp = JSONObject().apply {
            put("ok", true)
            put("transfer_id", transferId)
            put("mode", "lan")
            put("chunk_size", chunkSize)
            put("chunk_count", chunkCount)
        }.toString()
        sendJson(rawOut, 200, "OK", resp, keepAlive = canKeepAlive)
        return canKeepAlive
    }

    private fun handleMultipartSubroute(
        method: String,
        path: String,
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream,
        clientWantsKeepAlive: Boolean,
        requestEpoch: String
    ): Boolean {
        val rest = path.removePrefix("/api/v1/lan/multipart/")
        val slash = rest.indexOf('/')
        if (slash <= 0 || slash >= rest.length - 1 || rest.indexOf('/', slash + 1) != -1) {
            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"NOT_FOUND","error":"invalid multipart path"}""", keepAlive = false)
            return false
        }
        val transferId = try {
            URLDecoder.decode(rest.substring(0, slash), "UTF-8")
        } catch (_: Exception) {
            rest.substring(0, slash)
        }
        val action = rest.substring(slash + 1)

        findSession(transferId)?.receipt?.let {
            if (!allowed(it)) return reject(rawOut, "ROUTE_DISABLED")
        }
        if (action == "complete") {
            if (method != "POST") {
                sendJson(rawOut, 405, "Method Not Allowed", """{"ok":false,"code":"METHOD_NOT_ALLOWED","error":"POST required"}""", keepAlive = false)
                return false
            }
            val drained = drainEmptyOrSmallBody(headers, rawIn)
            return handleMultipartComplete(transferId, rawOut, clientWantsKeepAlive && drained, requestEpoch)
        }

        val chunkIdx = action.toIntOrNull()
        if (chunkIdx == null || chunkIdx < 0) {
            sendJson(rawOut, 400, "Bad Request", """{"ok":false,"code":"INVALID_CHUNK_INDEX","error":"invalid chunk index"}""", keepAlive = false)
            return false
        }
        if (method != "PUT") {
            sendJson(rawOut, 405, "Method Not Allowed", """{"ok":false,"code":"METHOD_NOT_ALLOWED","error":"PUT required"}""", keepAlive = false)
            return false
        }
        return handleMultipartChunk(transferId, chunkIdx, headers, rawIn, rawOut, clientWantsKeepAlive, requestEpoch)
    }

    private fun handleMultipartChunk(
        transferId: String,
        chunkIdx: Int,
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream,
        clientWantsKeepAlive: Boolean,
        requestEpoch: String
    ): Boolean {
        val sess = findSession(transferId)
        if (sess == null) {
            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"SESSION_NOT_FOUND","error":"multipart session not found or expired"}""", keepAlive = false)
            return false
        }
        if (chunkIdx < 0 || chunkIdx >= sess.chunkCount) {
            sendJson(rawOut, 400, "Bad Request", """{"ok":false,"code":"INVALID_CHUNK_INDEX","error":"chunk index out of range"}""", keepAlive = false)
            return false
        }

        val offset = chunkIdx.toLong() * sess.chunkSize.toLong()
        val expectedLen = minOf(sess.chunkSize.toLong(), sess.totalSize - offset).toInt()
        if (!owns(sess, transferId) || (sess.receipt != null && !writable(sess))) {
            return reject(rawOut, "DELIVERY_UNCONFIRMED")
        }

        val transferEncoding = headers["transfer-encoding"].orEmpty().lowercase(Locale.ROOT)
        val contentLength = headers["content-length"]?.toLongOrNull()

        val bodyStream: InputStream = when {
            transferEncoding.contains("chunked") -> ChunkedInputStream(rawIn)
            contentLength != null -> {
                if (contentLength != expectedLen.toLong()) {
                    sendJson(
                        rawOut,
                        400,
                        "Bad Request",
                        """{"ok":false,"code":"CHUNK_SIZE_MISMATCH","error":"chunk $chunkIdx expected $expectedLen bytes, got Content-Length $contentLength"}""",
                        keepAlive = false
                    )
                    return false
                }
                BoundedInputStream(rawIn, contentLength)
            }
            else -> {
                sendJson(
                    rawOut,
                    411,
                    "Length Required",
                    """{"ok":false,"code":"LENGTH_REQUIRED","error":"Content-Length or chunked encoding required"}""",
                    keepAlive = false
                )
                return false
            }
        }

        // Lock-free full chunk read for multi-core parallel TLS decryption
        val buf = ByteArray(expectedLen)
        var readTotal = 0
        try {
            while (readTotal < expectedLen) {
                val n = bodyStream.read(buf, readTotal, expectedLen - readTotal)
                if (n == -1) break
                readTotal += n
            }
            if (readTotal != expectedLen || bodyStream.read() != -1) {
                sendJson(
                    rawOut,
                    400,
                    "Bad Request",
                    """{"ok":false,"code":"CHUNK_SIZE_MISMATCH","error":"chunk $chunkIdx body size mismatch (got $readTotal, expected $expectedLen)"}""",
                    keepAlive = false
                )
                return false
            }
        } catch (e: Exception) {
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "READ_FAILED")
                put("error", e.message ?: "chunk read failed")
            }.toString()
            sendJson(rawOut, 400, "Bad Request", resp, keepAlive = false)
            return false
        }

        onChunkRead?.invoke(chunkIdx, readTotal)
        var result: LanMultipartParts.Result? = null
        val rLock = sess.fileLock.readLock()
        rLock.lock()
        try {
            // A PUT can be stuck in TLS read while resume returns a new handle. Only
            // accept a complete body if its original handle still owns the session.
            if (owns(sess, transferId) && available() && requestEpoch == TransferTasks.removalEpoch &&
                !sess.job.heldForRemoval && (sess.receipt == null || (writable(sess) && allowed(sess.receipt)))) {
                result = sess.parts.accept(sess.channel, chunkIdx, offset, buf)
                if (result != LanMultipartParts.Result.CONFLICT) sess.touch()
            }
        } catch (e: Exception) {
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "WRITE_FAILED")
                put("error", e.message ?: "chunk write failed")
            }.toString()
            sendJson(rawOut, 500, "Internal Server Error", resp, keepAlive = false)
            return false
        } finally {
            rLock.unlock()
        }

        if (result == null) return reject(rawOut, "DELIVERY_UNCONFIRMED")
        if (result == LanMultipartParts.Result.CONFLICT) {
            sendJson(rawOut, 409, "Conflict", """{"ok":false,"code":"CHUNK_CONFLICT","error":"分片与已接收内容不一致"}""", keepAlive = false)
            return false
        }
        if (result == LanMultipartParts.Result.NEW) {
            val totalDone = sess.bytesReceived.addAndGet(expectedLen.toLong())
            sess.job.progress(totalDone)
            publishSessionProgress(sess, bytesDone = totalDone, force = false)
        }

        val resp = JSONObject().apply {
            put("ok", true)
            put("chunk_index", chunkIdx)
            put("bytes", expectedLen)
        }.toString()
        sendJson(rawOut, 200, "OK", resp, keepAlive = clientWantsKeepAlive)
        return clientWantsKeepAlive
    }

    private fun handleMultipartComplete(
        transferId: String,
        rawOut: OutputStream,
        canKeepAlive: Boolean,
        requestEpoch: String
    ): Boolean {
        val sess = findSession(transferId)
        if (sess == null) {
            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"SESSION_NOT_FOUND","error":"multipart session not found or expired"}""", keepAlive = canKeepAlive)
            return canKeepAlive
        }
        // Detach under the same exclusive lock as rotation. No commit is reachable via
        // GET or resume after this point, including while SHA or publication is running.
        val receivedCount = sess.fileLock.write {
            if (!owns(sess, transferId) || !available() || requestEpoch != TransferTasks.removalEpoch ||
                sess.job.heldForRemoval || (sess.receipt != null && (!writable(sess) || !allowed(sess.receipt)))) {
                return@write -1
            }
            val count = sess.parts.receivedCount
            if (count == sess.chunkCount && !sessions.remove(sess.id, sess)) return@write -1
            count
        }
        if (receivedCount < 0) return reject(rawOut, "DELIVERY_UNCONFIRMED")
        if (receivedCount < sess.chunkCount) {
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "INCOMPLETE_CHUNKS")
                put("error", "received $receivedCount of ${sess.chunkCount} chunks")
            }.toString()
            sendJson(rawOut, 400, "Bad Request", resp, keepAlive = canKeepAlive)
            return canKeepAlive
        }

        try {
            val wLock = sess.fileLock.writeLock()
            wLock.lock()
            try {
                if (sess.closed.compareAndSet(false, true)) {
                    sess.channel.force(false)
                    sess.channel.close()
                    sess.raf.close()
                }
            } finally {
                wLock.unlock()
            }

            val job = sess.job
            job.await()
            check(TransferTasks.get(sess.meta) === job) { "传输已切换到新连接" }
            val outcome = if (sess.receipt == null) fileCommitter(sess.meta, sess.tempFile, sess.startedAtMs, null)
                else commitVerified(sess.receipt, sess.meta, sess.tempFile, sess.startedAtMs, job)
            if (outcome.ok) job.finish(true) else job.fail(outcome.error ?: "接收文件保存失败", null)
            runCatching { sess.tempFile.delete() }
            releaseSessionTransferState(sess)
            onActivity()
            if (outcome.ok) {
                val resp = JSONObject().apply {
                    put("ok", true)
                    put("transfer_id", transferId)
                    put("mode", sess.meta.mode)
                    put("bytes", outcome.bytesReceived)
                }.toString()
                sendJson(rawOut, 200, "OK", resp, keepAlive = canKeepAlive)
                return canKeepAlive
            } else {
                if (sess.receipt != null) return reject(rawOut, "DELIVERY_UNCONFIRMED")
                val resp = JSONObject().apply {
                    put("ok", false)
                    put("code", "COMMIT_FAILED")
                    put("error", outcome.error ?: "failed to save received file")
                }.toString()
                sendJson(rawOut, 500, "Internal Server Error", resp, keepAlive = false)
                return false
            }
        } catch (e: Exception) {
            runCatching { sess.tempFile.delete() }
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "COMPLETE_FAILED")
                put("error", e.message ?: "multipart complete failed")
            }.toString()
            sendJson(rawOut, 500, "Internal Server Error", resp, keepAlive = false)
            return false
        } finally {
            runCatching { sess.tempFile.delete() }
            releaseSessionTransferState(sess)
        }
    }

    private fun publishSessionProgress(sess: MultipartSession, bytesDone: Long, force: Boolean) {
        val ctx = context ?: return
        val now = System.currentTimeMillis()
        var speedBps = 0L
        var shouldPublish = false
        synchronized(sess.progressLock) {
            if (!force && now - sess.lastBusTime < 120L) return
            val dtMs = now - sess.lastSpeedTime
            val deltaBytes = (bytesDone - sess.lastSpeedBytes).coerceAtLeast(0L)
            if (dtMs >= 200L) {
                val instantBps = (deltaBytes * 1000.0) / dtMs.toDouble()
                sess.smoothedBps = if (sess.smoothedBps <= 0.0) {
                    instantBps
                } else {
                    sess.smoothedBps * 0.4 + instantBps * 0.6
                }
                sess.lastSpeedTime = now
                sess.lastSpeedBytes = bytesDone
            } else if (sess.smoothedBps <= 0.0 && bytesDone > 0L) {
                val elapsedMs = (now - sess.startedAtMs).coerceAtLeast(1L)
                sess.smoothedBps = (bytesDone * 1000.0) / elapsedMs.toDouble()
            }
            speedBps = sess.smoothedBps.toLong().coerceAtLeast(0L)
            sess.lastBusTime = now
            shouldPublish = true
        }
        if (shouldPublish) {
            val fileIndex = (sess.meta.batchIndex + 1).coerceAtLeast(1)
            val fileTotal = sess.meta.batchTotal.coerceAtLeast(fileIndex)
            TransferProgressBus.publishProgress(
                context = ctx,
                transferId = sess.id,
                direction = "receiving",
                filename = sess.meta.filename.ifBlank { "file.bin" },
                fileIndex = fileIndex,
                fileTotal = fileTotal,
                bytesDone = bytesDone,
                bytesTotal = sess.totalSize,
                speedBps = speedBps,
                route = sess.meta.mode,
                peerName = sess.meta.fromDeviceName.ifBlank { "电脑" },
                force = force
            )
        }
    }

    private fun sendJson(
        out: OutputStream,
        statusCode: Int,
        reason: String,
        jsonBody: String,
        keepAlive: Boolean
    ) {
        val bodyBytes = jsonBody.toByteArray(Charsets.UTF_8)
        val header = buildString {
            append("HTTP/1.1 ").append(statusCode).append(' ').append(reason).append("\r\n")
            append("Content-Type: application/json; charset=utf-8\r\n")
            append("Content-Length: ").append(bodyBytes.size).append("\r\n")
            append("Connection: ").append(if (keepAlive) "keep-alive" else "close").append("\r\n")
            append("\r\n")
        }.toByteArray(Charsets.US_ASCII)
        out.write(header)
        out.write(bodyBytes)
        out.flush()
    }

    private fun readNextRequestLine(input: InputStream): String? {
        while (true) {
            val line = readHttpLine(input) ?: return null
            if (line.isNotEmpty()) return line
        }
    }

    private fun readHttpLine(input: InputStream): String? {
        val baos = ByteArrayOutputStream(128)
        var gotAny = false
        while (true) {
            val b = input.read()
            if (b == -1) {
                return if (gotAny) baos.toString(Charsets.ISO_8859_1.name()) else null
            }
            gotAny = true
            if (b == '\n'.code) break
            if (b != '\r'.code) {
                baos.write(b)
                if (baos.size() > 16384) throw IOException("HTTP header line too long")
            }
        }
        return baos.toString(Charsets.ISO_8859_1.name())
    }

    private class BoundedInputStream(
        private val delegate: InputStream,
        private var remaining: Long
    ) : InputStream() {
        fun remainingBytes(): Long = remaining

        override fun read(): Int {
            if (remaining <= 0L) return -1
            val b = delegate.read()
            if (b != -1) remaining--
            return b
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (remaining <= 0L) return -1
            val toRead = minOf(len.toLong(), remaining).toInt()
            val n = delegate.read(b, off, toRead)
            if (n > 0) remaining -= n
            return n
        }
    }

    private class ChunkedInputStream(
        private val delegate: InputStream
    ) : InputStream() {
        private var chunkRemaining = 0L
        private var eof = false

        private fun nextChunk(): Boolean {
            if (eof) return false
            val line = readChunkLine() ?: throw EOFException("missing final chunk")
            val sizeHex = line.substringBefore(';').trim()
            val size = sizeHex.toLongOrNull(16) ?: throw IOException("Invalid chunk size: $sizeHex")
            if (size < 0L) throw IOException("invalid chunk size")
            if (size == 0L) {
                // Consume trailing headers up to empty line
                while (true) {
                    val trailer = readChunkLine() ?: throw EOFException("missing trailer terminator")
                    if (trailer.isEmpty()) break
                }
                eof = true
                return false
            }
            chunkRemaining = size
            return true
        }

        private fun readChunkLine(): String? {
            val baos = ByteArrayOutputStream(32)
            var gotAny = false
            while (true) {
                val b = delegate.read()
                if (b == -1) return if (gotAny) baos.toString(Charsets.US_ASCII.name()) else null
                gotAny = true
                if (b == '\n'.code) break
                if (b != '\r'.code) baos.write(b)
            }
            return baos.toString(Charsets.US_ASCII.name())
        }

        private fun consumeCrlf() {
            val b1 = delegate.read()
            if (b1 != '\r'.code || delegate.read() != '\n'.code) throw IOException("invalid chunk framing")
        }

        override fun read(): Int {
            val single = ByteArray(1)
            val n = read(single, 0, 1)
            return if (n == -1) -1 else (single[0].toInt() and 0xFF)
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (eof) return -1
            if (chunkRemaining == 0L && !nextChunk()) return -1
            val toRead = minOf(len.toLong(), chunkRemaining).toInt()
            val n = delegate.read(b, off, toRead)
            if (n == -1) throw EOFException("incomplete chunk")
            chunkRemaining -= n
            if (chunkRemaining == 0L) {
                consumeCrlf()
            }
            return n
        }
    }

    companion object {
        private val PAUSE_ID = Regex("[0-9a-f]{32}")
        private val RESUME_PATH = Regex("/api/v1/lan/multipart/([A-Za-z0-9_-]{1,128})/resume")
        const val DEFAULT_LAN_PORT = 18443
        private const val SOCKET_BUFFER_BYTES = 2 * 1024 * 1024 // 2 MiB SO_RCVBUF / SO_SNDBUF
        private const val IO_BUFFER_BYTES = 262_144 // 256 KiB
        private const val DEFAULT_MULTIPART_CHUNK_SIZE = 4 * 1024 * 1024 // 4 MiB
        private const val MIN_MULTIPART_CHUNK_SIZE = 256 * 1024 // 256 KiB
        private const val MAX_MULTIPART_CHUNK_SIZE = 16 * 1024 * 1024 // 16 MiB
        private const val MAX_MULTIPART_CHUNKS = 65536
        private const val MAX_MULTIPART_SESSIONS = 8
        private const val DEFAULT_SESSION_IDLE_TIMEOUT_MS = 120_000L
        private const val DEFAULT_JANITOR_INTERVAL_MS = 30_000L

        internal fun createForTest(
            config: AirClipConfig,
            tempDir: File,
            identity: TlsServerIdentity,
            streamReceiver: (AirClipReceiverSink.IncomingMeta, InputStream) -> AirClipReceiverSink.ReceiveOutcome,
            fileCommitter: (AirClipReceiverSink.IncomingMeta, File, Long) -> AirClipReceiverSink.ReceiveOutcome,
            onTransferStateChange: ((Boolean) -> Unit)? = null,
            idleTimeoutMs: Long = DEFAULT_SESSION_IDLE_TIMEOUT_MS,
            janitorIntervalMs: Long = DEFAULT_JANITOR_INTERVAL_MS,
            clipboard: LanClipboardHandler? = null,
            currentConfig: () -> AirClipConfig = { config },
            removedPeer: (String) -> Boolean = { false },
            available: () -> Boolean = { true },
            onChunkRead: ((Int, Int) -> Unit)? = null,
            dropBeforeRequest: ((String) -> Boolean)? = null
        ): LanHttpsReceiverServer {
            return LanHttpsReceiverServer(
                context = null,
                configProvider = currentConfig,
                removedPeer = removedPeer,
                available = available,
                onChunkRead = onChunkRead,
                dropBeforeRequest = dropBeforeRequest,
                ledger = LanReceiveLedger(File(tempDir, "receipts")),
                clipboard = clipboard,
                tempDirProvider = { tempDir },
                streamReceiver = streamReceiver,
                fileCommitter = { meta, file, start, check ->
                    check?.invoke()
                    fileCommitter(meta, file, start)
                },
                identity = identity,
                onActivity = {},
                onTransferStateChange = onTransferStateChange,
                idleTimeoutMs = idleTimeoutMs,
                janitorIntervalMs = janitorIntervalMs
            )
        }
    }
}
