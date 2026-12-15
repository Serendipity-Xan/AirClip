package com.airclip.airclip

import android.content.Context
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.InetSocketAddress
import java.net.SocketException
import java.util.Locale
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket

/**
 * Lightweight embedded LAN HTTPS server for Android on-demand Live Receiver Mode.
 *
 * Implements PROTOCOL.md §5.1:
 *  - GET  /api/v1/lan/ping (Authorization: Bearer <token>)
 *  - POST /api/v1/lan/push (Authorization: Bearer <token>, X-AirClip-* headers, streaming body)
 *
 * Supports both Content-Length and Transfer-Encoding: chunked request bodies and streams directly
 * into AirClipReceiverSink with 0 temp file copies.
 */
class LanHttpsReceiverServer(
    private val context: Context,
    private val prefs: AirClipPrefs,
    private val identity: TlsServerIdentity,
    private val onActivity: () -> Unit,
    private val onTransferStateChange: ((Boolean) -> Unit)? = null
) {
    private val running = AtomicBoolean(false)
    private var serverSocket: SSLServerSocket? = null
    private var acceptThread: Thread? = null
    private val workerPool: ExecutorService = Executors.newCachedThreadPool()

    @Volatile
    var boundPort: Int = 0
        private set

    fun start(preferredPort: Int = DEFAULT_LAN_PORT): Int {
        if (!running.compareAndSet(false, true)) return boundPort
        val factory = identity.sslContext.serverSocketFactory
        val sock = try {
            (factory.createServerSocket() as SSLServerSocket).apply {
                reuseAddress = true
                bind(InetSocketAddress("0.0.0.0", preferredPort), 16)
            }
        } catch (_: Exception) {
            (factory.createServerSocket() as SSLServerSocket).apply {
                reuseAddress = true
                bind(InetSocketAddress("0.0.0.0", 0), 16)
            }
        }
        serverSocket = sock
        boundPort = sock.localPort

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
        try {
            serverSocket?.close()
        } catch (_: Exception) {
        }
        serverSocket = null
        boundPort = 0
        try {
            workerPool.shutdownNow()
        } catch (_: Exception) {
        }
    }

    private fun handleClient(socket: SSLSocket) {
        socket.use { s ->
            try {
                s.soTimeout = 30_000
                s.startHandshake()
                val rawIn = BufferedInputStream(s.inputStream, 65536)
                val rawOut = s.outputStream

                val requestLine = readHttpLine(rawIn) ?: return
                val parts = requestLine.split(' ')
                if (parts.size < 2) {
                    sendJson(rawOut, 400, "Bad Request", """{"ok":false,"error":"bad request line"}""")
                    return
                }
                val method = parts[0].uppercase(Locale.ROOT)
                val fullPath = parts[1]
                val path = fullPath.substringBefore('?')

                val headers = LinkedHashMap<String, String>()
                while (true) {
                    val line = readHttpLine(rawIn) ?: break
                    if (line.isEmpty()) break
                    val colon = line.indexOf(':')
                    if (colon > 0) {
                        val k = line.substring(0, colon).trim().lowercase(Locale.ROOT)
                        val v = line.substring(colon + 1).trim()
                        headers[k] = v
                    }
                }

                val config = prefs.loadConfig()
                val auth = headers["authorization"].orEmpty()
                val expectedAuth = "Bearer ${config.token}"
                if (config.token.isBlank() || !AirClipNet.constantTimeEquals(auth, expectedAuth)) {
                    sendJson(rawOut, 401, "Unauthorized", """{"ok":false,"error":"unauthorized"}""")
                    return
                }

                when {
                    method == "GET" && path == "/api/v1/lan/ping" -> {
                        val body = JSONObject().apply {
                            put("ok", true)
                            put("device_id", config.deviceId)
                            put("name", config.deviceName)
                            put("platform", "android")
                        }.toString()
                        sendJson(rawOut, 200, "OK", body)
                    }
                    method == "POST" && path == "/api/v1/lan/push" -> {
                        s.soTimeout = 120_000
                        onActivity()
                        onTransferStateChange?.invoke(true)
                        try {
                            handleLanPush(headers, rawIn, rawOut)
                        } finally {
                            onTransferStateChange?.invoke(false)
                            onActivity()
                        }
                    }
                    else -> {
                        sendJson(rawOut, 404, "Not Found", """{"ok":false,"error":"not found"}""")
                    }
                }
            } catch (_: Exception) {
            }
        }
    }

    private fun handleLanPush(
        headers: Map<String, String>,
        rawIn: BufferedInputStream,
        rawOut: OutputStream
    ) {
        val fromId = headers["x-airclip-from-id"].orEmpty()
        val fromName = AirClipNet.urlDecodeHeader(headers["x-airclip-from-name"].orEmpty())
            .ifBlank { "局域网设备" }
        val batchId = headers["x-airclip-batch-id"].orEmpty().ifBlank { "lan_${AirClipNet.randomHex(6)}" }
        val batchIndex = headers["x-airclip-batch-index"]?.toIntOrNull() ?: 0
        val batchTotal = (headers["x-airclip-batch-total"]?.toIntOrNull() ?: 1).coerceAtLeast(1)
        val kind = headers["x-airclip-kind"].orEmpty().ifBlank { "file" }
        val filename = AirClipNet.urlDecodeHeader(headers["x-airclip-filename"].orEmpty())
        val mime = headers["x-airclip-mime"].orEmpty()
            .ifBlank { headers["content-type"]?.substringBefore(';')?.trim().orEmpty() }
            .ifBlank { "application/octet-stream" }
        val declaredSize = headers["x-airclip-size"]?.toLongOrNull() ?: -1L
        val syncSource = headers["x-airclip-sync-source"].orEmpty().ifBlank { "share" }

        val transferEncoding = headers["transfer-encoding"].orEmpty().lowercase(Locale.ROOT)
        val contentLength = headers["content-length"]?.toLongOrNull()

        val bodyStream: InputStream = when {
            transferEncoding.contains("chunked") -> ChunkedInputStream(rawIn)
            contentLength != null && contentLength >= 0L -> BoundedInputStream(rawIn, contentLength)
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

        val outcome = AirClipReceiverSink.receiveStream(
            context = context,
            prefs = prefs,
            meta = incoming,
            inputStream = bodyStream,
            postNotification = true
        )

        if (outcome.ok) {
            val resp = JSONObject().apply {
                put("ok", true)
                put("mode", "lan")
                put("bytes", outcome.bytesReceived)
            }.toString()
            sendJson(rawOut, 200, "OK", resp)
        } else {
            val resp = JSONObject().apply {
                put("ok", false)
                put("error", outcome.error ?: "receive failed")
            }.toString()
            sendJson(rawOut, 500, "Internal Server Error", resp)
        }
    }

    private fun sendJson(out: OutputStream, statusCode: Int, reason: String, jsonBody: String) {
        val bodyBytes = jsonBody.toByteArray(Charsets.UTF_8)
        val header = buildString {
            append("HTTP/1.1 ").append(statusCode).append(' ').append(reason).append("\r\n")
            append("Content-Type: application/json; charset=utf-8\r\n")
            append("Content-Length: ").append(bodyBytes.size).append("\r\n")
            append("Connection: close\r\n")
            append("\r\n")
        }.toByteArray(Charsets.US_ASCII)
        out.write(header)
        out.write(bodyBytes)
        out.flush()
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
    }
}
