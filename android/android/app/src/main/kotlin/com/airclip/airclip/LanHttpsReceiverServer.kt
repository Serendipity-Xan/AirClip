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
import java.nio.ByteBuffer
import java.nio.channels.FileChannel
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

/**
 * Embedded LAN HTTPS server for Android on-demand Live Receiver Mode.
 *
 * Implements PROTOCOL.md §5.1 + LAN parallel multipart endpoints:
 *  - GET  /api/v1/lan/ping
 *  - GET  /api/v1/lan/clipboard
 *  - POST /api/v1/lan/push
 *  - POST /api/v1/lan/multipart/init
 *  - PUT  /api/v1/lan/multipart/{transfer_id}/{chunk_index}
 *  - POST /api/v1/lan/multipart/{transfer_id}/complete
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
    private val fileCommitter: (AirClipReceiverSink.IncomingMeta, File, Long) -> AirClipReceiverSink.ReceiveOutcome,
    private val identity: TlsServerIdentity,
    private val onActivity: () -> Unit,
    private val onTransferStateChange: ((Boolean) -> Unit)?,
    private val idleTimeoutMs: Long,
    private val janitorIntervalMs: Long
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
        fileCommitter = { meta, file, startedAtMs ->
            AirClipReceiverSink.receivePreassembledFile(
                context = context.applicationContext,
                prefs = prefs,
                meta = meta,
                sourceFile = file,
                startedAtMs = startedAtMs,
                postNotification = true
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
        val stateLock = Any()
        val received = BooleanArray(chunkCount)
        var receivedCount = 0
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
            { sweepExpiredSessions() },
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
            if (sess.job.active) sess.job.fail("局域网接收中断，请让发送方重新发送", null)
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
        val now = System.currentTimeMillis()
        val it = sessions.entries.iterator()
        while (it.hasNext()) {
            val entry = it.next()
            val sess = entry.value
            val task = sess.job
            if (!task.active || TransferTasks.get(sess.meta) !== task ||
                now - maxOf(sess.lastActivityMs.get(), task.seen) > idleTimeoutMs) {
                if (sessions.remove(entry.key, sess)) {
                    sess.closeAndDeleteTemp()
                    releaseSessionTransferState(sess)
                }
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

                    val parts = requestLine.split(' ')
                    if (parts.size < 2) {
                        sendJson(rawOut, 400, "Bad Request", """{"ok":false,"error":"bad request line"}""", keepAlive = false)
                        break
                    }
                    val method = parts[0].uppercase(Locale.ROOT)
                    val fullPath = parts[1]
                    val path = fullPath.substringBefore('?')
                    val httpVersion = if (parts.size >= 3) parts[2].uppercase(Locale.ROOT) else "HTTP/1.1"

                    val headers = LinkedHashMap<String, String>()
                    while (true) {
                        val line = readHttpLine(rawIn) ?: break
                        if (line.isEmpty()) break
                        val colon = line.indexOf(':')
                        if (colon > 0) {
                            val k = line.substring(0, colon).trim().lowercase(Locale.ROOT)
                            val v = line.substring(colon + 1).trim()
                            if (path == "/api/v1/lan/clipboard" && k in headers &&
                                (k == "authorization" || k == "content-length" || k == "x-airclip-from-id" || k == "x-airclip-to-id")) {
                                sendJson(rawOut, 400, "Bad Request", "{}", keepAlive = false)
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
                    if (config.token.isBlank() || !AirClipNet.constantTimeEquals(auth, expectedAuth)) {
                        sendJson(rawOut, 401, "Unauthorized", """{"ok":false,"code":"UNAUTHORIZED","error":"unauthorized"}""", keepAlive = false)
                        break
                    }

                    val keepAliveAfter = when {
                        method == "POST" && path == "/api/v1/routes/peer" -> {
                            val response = runCatching {
                                val length = headers["content-length"]?.toIntOrNull() ?: 0
                                require(length in 1..8192 && !headers.containsKey("transfer-encoding"))
                                val data = ByteArray(length)
                                java.io.DataInputStream(rawIn).readFully(data)
                                val request = JSONObject(String(data, Charsets.UTF_8))
                                val peer = request.getString("device")
                                require(peer.isNotBlank() && peer != config.deviceId && request.getString("target") == config.deviceId)
                                val fresh = exchangePolicy?.invoke(peer, request.optJSONObject("policy"), config.token) ?: config
                                JSONObject().put("device", fresh.deviceId).put("target", peer)
                                    .put("policy", fresh.routes[peer]?.policy?.json()).toString()
                            }.getOrNull()
                            if (response == null) sendJson(rawOut, 400, "Bad Request", "{}", keepAlive = false)
                            else sendJson(rawOut, 200, "OK", response, keepAlive = clientWantsKeepAlive)
                            response != null && clientWantsKeepAlive
                        }
                        method=="POST" && path=="/api/v1/lan/control" -> {
                            val state=TransferTasks.peer(headers["x-airclip-task"].orEmpty(),headers["x-airclip-state"].orEmpty())
                            if(state=="cancelled") sweepExpiredSessions()
                            sendJson(rawOut,200,"OK",JSONObject().put("state",state).put("group",TransferTasks.group(headers["x-airclip-task"].orEmpty())).toString(),keepAlive=clientWantsKeepAlive)
                            clientWantsKeepAlive
                        }
                        method == "GET" && path == "/api/v1/lan/clipboard" -> {
                            val pull = ClipboardPull.lan(headers, config.deviceId)
                            if (pull == null || clipboard == null) {
                                sendJson(rawOut, 400, "Bad Request", """{"error":"请刷新设备并选择正确的手机后重试"}""", keepAlive = false)
                            } else {
                                clipboard.invoke(config, pull, s.inetAddress.hostAddress.orEmpty(), rawOut) { running.get() }
                            }
                            false
                        }
                        method == "GET" && path == "/api/v1/lan/ping" -> {
                            val body = JSONObject().apply {
                                put("ok", true)
                                put("device_id", config.deviceId)
                                put("name", config.deviceName)
                                put("platform", "android")
                            }.toString()
                            sendJson(rawOut, 200, "OK", body, keepAlive = clientWantsKeepAlive)
                            clientWantsKeepAlive
                        }

                        method == "POST" && path == "/api/v1/lan/push" -> {
                            s.soTimeout = 120_000
                            onActivity()
                            onTransferStateChange?.invoke(true)
                            try {
                                handleLanPush(headers, rawIn, rawOut, clientWantsKeepAlive)
                            } finally {
                                onTransferStateChange?.invoke(false)
                                onActivity()
                            }
                        }

                        method == "POST" && path == "/api/v1/lan/multipart/init" -> {
                            val drained = drainEmptyOrSmallBody(headers, rawIn)
                            onActivity()
                            handleMultipartInit(headers, rawOut, clientWantsKeepAlive && drained)
                        }

                        path.startsWith("/api/v1/lan/multipart/") -> {
                            s.soTimeout = 120_000
                            onActivity()
                            handleMultipartSubroute(method, path, headers, rawIn, rawOut, clientWantsKeepAlive)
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

    private fun handleLanPush(
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream,
        clientWantsKeepAlive: Boolean
    ): Boolean {
        val fromId = headers["x-airclip-from-id"].orEmpty()
        val fromName = AirClipNet.urlDecodeHeader(headers["x-airclip-from-name"].orEmpty())
            .ifBlank { "局域网设备" }
        val batchId = headers["x-airclip-batch-id"].orEmpty().ifBlank { "lan_${AirClipNet.randomHex(6)}" }
        val batchIndex = headers["x-airclip-batch-index"]?.toIntOrNull() ?: 0
        val batchTotal = (headers["x-airclip-batch-total"]?.toIntOrNull() ?: 1).coerceAtLeast(1)
        if(!Routes.accept(configProvider(),fromId,batchId,batchTotal,LAN)){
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

        val outcome = streamReceiver(incoming, bodyStream)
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
        canKeepAlive: Boolean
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
        if(!Routes.accept(configProvider(),fromId,batchId,batchTotal,LAN)){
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

        val tempDir = tempDirProvider().apply { mkdirs() }
        val tempFile = File(tempDir, "$transferId.part")
        val raf: RandomAccessFile
        try {
            raf = RandomAccessFile(tempFile, "rw")
            raf.setLength(totalSize)
        } catch (e: Exception) {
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
        val sess = MultipartSession(
            id = transferId,
            meta = incoming,
            job = TransferTasks.receive(context, incoming),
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
        clientWantsKeepAlive: Boolean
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

        if (action == "complete") {
            if (method != "POST") {
                sendJson(rawOut, 405, "Method Not Allowed", """{"ok":false,"code":"METHOD_NOT_ALLOWED","error":"POST required"}""", keepAlive = false)
                return false
            }
            val drained = drainEmptyOrSmallBody(headers, rawIn)
            return handleMultipartComplete(transferId, rawOut, clientWantsKeepAlive && drained)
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
        return handleMultipartChunk(transferId, chunkIdx, headers, rawIn, rawOut, clientWantsKeepAlive)
    }

    private fun handleMultipartChunk(
        transferId: String,
        chunkIdx: Int,
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream,
        clientWantsKeepAlive: Boolean
    ): Boolean {
        val sess = sessions[transferId]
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
        sess.touch()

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

        // Thread-safe POSIX pwrite via FileChannel.write(ByteBuffer, position) under readLock
        val rLock = sess.fileLock.readLock()
        rLock.lock()
        try {
            if (sess.closed.get()) {
                sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"SESSION_NOT_FOUND","error":"session closed"}""", keepAlive = false)
                return false
            }
            val bb = ByteBuffer.wrap(buf)
            var writePos = offset
            while (bb.hasRemaining()) {
                val written = sess.channel.write(bb, writePos)
                if (written <= 0) throw IOException("FileChannel wrote 0 bytes at offset $writePos")
                writePos += written.toLong()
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

        var newlyReceived = false
        synchronized(sess.stateLock) {
            if (!sess.received[chunkIdx]) {
                sess.received[chunkIdx] = true
                sess.receivedCount++
                newlyReceived = true
            }
        }
        sess.touch()
        if (newlyReceived) {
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
        canKeepAlive: Boolean
    ): Boolean {
        val sess = sessions[transferId]
        if (sess == null) {
            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"SESSION_NOT_FOUND","error":"multipart session not found or expired"}""", keepAlive = canKeepAlive)
            return canKeepAlive
        }
        val receivedCount = synchronized(sess.stateLock) { sess.receivedCount }
        if (receivedCount < sess.chunkCount) {
            val resp = JSONObject().apply {
                put("ok", false)
                put("code", "INCOMPLETE_CHUNKS")
                put("error", "received $receivedCount of ${sess.chunkCount} chunks")
            }.toString()
            sendJson(rawOut, 400, "Bad Request", resp, keepAlive = canKeepAlive)
            return canKeepAlive
        }
        if (!sessions.remove(transferId, sess)) {
            sendJson(rawOut, 404, "Not Found", """{"ok":false,"code":"SESSION_NOT_FOUND","error":"session already completed"}""", keepAlive = canKeepAlive)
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
            val outcome = fileCommitter(sess.meta, sess.tempFile, sess.startedAtMs)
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
            val line = readChunkLine() ?: run {
                eof = true
                return false
            }
            val sizeHex = line.substringBefore(';').trim()
            val size = sizeHex.toLongOrNull(16) ?: throw IOException("Invalid chunk size: $sizeHex")
            if (size == 0L) {
                // Consume trailing headers up to empty line
                while (true) {
                    val trailer = readChunkLine() ?: break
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
            if (b1 == '\r'.code) {
                delegate.read() // expect '\n'
            }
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
            if (n == -1) {
                eof = true
                return -1
            }
            chunkRemaining -= n
            if (chunkRemaining == 0L) {
                consumeCrlf()
            }
            return n
        }
    }

    companion object {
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
            clipboard: LanClipboardHandler? = null
        ): LanHttpsReceiverServer {
            return LanHttpsReceiverServer(
                context = null,
                configProvider = { config },
                clipboard = clipboard,
                tempDirProvider = { tempDir },
                streamReceiver = streamReceiver,
                fileCommitter = fileCommitter,
                identity = identity,
                onActivity = {},
                onTransferStateChange = onTransferStateChange,
                idleTimeoutMs = idleTimeoutMs,
                janitorIntervalMs = janitorIntervalMs
            )
        }
    }
}
