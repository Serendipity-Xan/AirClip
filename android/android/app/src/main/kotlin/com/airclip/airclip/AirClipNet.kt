package com.airclip.airclip

import android.content.Context
import okhttp3.ConnectionPool
import okhttp3.Dispatcher
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okio.BufferedSink
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.ByteArrayInputStream
import java.io.IOException
import java.io.InputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.HttpURLConnection
import java.net.Inet4Address
import java.net.InetAddress
import java.net.NetworkInterface
import java.net.Socket
import java.net.URL
import java.net.URLDecoder
import java.net.URLEncoder
import java.nio.ByteBuffer
import java.nio.channels.FileChannel
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.Collections
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.Callable
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.ExecutorCompletionService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec
import javax.net.SocketFactory
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

data class LanProbeResult(
    val addr: String,
    val latencyMs: Long,
    val deviceId: String,
    val name: String,
    val usb: Boolean = false
)

data class PushItemRequest(
    val fromDeviceId: String,
    val fromDeviceName: String,
    val toDeviceId: String,
    val batchId: String,
    val batchIndex: Int,
    val batchTotal: Int,
    val kind: String, // "image" | "video" | "file" | "text"
    val filename: String,
    val mimeType: String,
    val size: Long, // -1 if unknown
    val syncSource: String = "share" // "share" | "clipboard"
)

data class PullPendingSummary(
    val ok: Boolean,
    val pulledCount: Int,
    val textCount: Int,
    val fileCount: Int,
    val lastTextPreview: String? = null,
    val error: String? = null
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "ok" to ok,
        "pulled_count" to pulledCount,
        "text_count" to textCount,
        "file_count" to fileCount,
        "last_text_preview" to lastTextPreview,
        "error" to error
    )
}

data class PushItemResult(
    val ok: Boolean,
    val httpCode: Int,
    val mode: String, // "lan" | "stream" | "offline" | "failed"
    val bytesTransferred: Long,
    val errorCode: String? = null,
    val errorMessage: String? = null,
    val networkFailure: Boolean = false,
    val relayResumeId: String? = null
)

data class RefreshSummary(
    val vpsReachable: Boolean,
    val vpsLatencyMs: Long,
    val vpsError: String?,
    val udpDiscoveredCount: Int,
    val devices: List<DeviceInfo>
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "vps_reachable" to vpsReachable,
        "vps_latency_ms" to vpsLatencyMs,
        "vps_error" to vpsError,
        "udp_discovered_count" to udpDiscoveredCount,
        "devices" to devices.map { it.toMap() }
    )
}

object AirClipNet {
    private const val STREAM_BUFFER_SIZE = 65536
    const val LAN_STREAM_BUFFER_SIZE = 262_144 // 256 KiB LAN streaming buffer
    const val LAN_TCP_SOCKET_BUFFER_SIZE = 2 * 1024 * 1024 // 2 MiB SO_SNDBUF / SO_RCVBUF
    const val LAN_MULTIPART_THRESHOLD_BYTES = 8L * 1024L * 1024L // 8 MiB
    const val LAN_MULTIPART_LARGE_TIER_BYTES = 64L * 1024L * 1024L // > 64 MiB -> 6 workers
    const val LAN_MULTIPART_CHUNK_SIZE = 4 * 1024 * 1024 // 4 MiB chunks
    const val LAN_MULTIPART_BASE_WORKERS = 4
    const val LAN_MULTIPART_MAX_WORKERS = 6
    const val LAN_BATCH_FILE_CONCURRENCY = 4
    const val UDP_DISCOVERY_PORT = 18444
    // Adaptive multipart thresholds: avoid extra init/complete RTTs & TCP handshakes on small/medium files
    const val MULTIPART_THRESHOLD_BYTES = 2L * 1024L * 1024L // 2 MiB
    const val MULTIPART_MEDIUM_TIER_BYTES = 5L * 1024L * 1024L // 2..5 MiB -> cap at 4 workers
    const val MULTIPART_LARGE_TIER_BYTES = 15L * 1024L * 1024L // 5..15 MiB -> cap at 6 workers; >15 MiB -> up to max
    const val MULTIPART_CHUNK_SIZE = 524_288 // 512 KiB (12 * 512 KiB = 6 MiB < server 8 MiB reorder window)
    const val MULTIPART_MIN_WORKERS = 1
    const val MULTIPART_DEFAULT_WORKERS = 6
    const val MULTIPART_MAX_WORKERS = 12

    fun interface RandomAccessChunkReader {
        @Throws(IOException::class)
        fun readChunk(offset: Long, length: Int): ByteArray
    }

    /**
     * Thread-safe FileChannel pread reader (does not mutate channel position).
     */
    fun fileChannelChunkReader(channel: FileChannel): RandomAccessChunkReader =
        RandomAccessChunkReader { offset, length ->
            val buf = ByteArray(length)
            val bb = ByteBuffer.wrap(buf)
            var pos = offset
            while (bb.hasRemaining()) {
                val n = channel.read(bb, pos)
                if (n <= 0) {
                    throw IOException("Unexpected EOF reading LAN chunk at offset=$pos remaining=${bb.remaining()}")
                }
                pos += n.toLong()
            }
            buf
        }

    /**
     * Decide whether a Tier-1 LAN upload should use parallel multipart instead of single-stream /api/v1/lan/push.
     */
    fun shouldUseLanMultipart(sizeBytes: Long, kind: String = "file"): Boolean {
        if (kind.equals("text", ignoreCase = true)) return false
        return sizeBytes > LAN_MULTIPART_THRESHOLD_BYTES
    }

    /**
     * Adaptive LAN parallel worker count:
     *  - <= 8 MiB or chunkCount <= 1 -> 1 (single-stream)
     *  - 8..64 MiB                   -> min(4, chunkCount)
     *  - > 64 MiB                    -> min(6, chunkCount)
     */
    fun computeEffectiveLanMultipartWorkers(sizeBytes: Long, chunkCount: Int): Int {
        if (sizeBytes <= LAN_MULTIPART_THRESHOLD_BYTES || chunkCount <= 1) return 1
        val desired = if (sizeBytes > LAN_MULTIPART_LARGE_TIER_BYTES) {
            LAN_MULTIPART_MAX_WORKERS
        } else {
            LAN_MULTIPART_BASE_WORKERS
        }
        return minOf(desired, chunkCount).coerceAtLeast(1)
    }

    /**
     * Decide whether a Tier-3 relay upload should use parallel multipart instead of single-stream push.
     * Small/medium files (<= 2 MiB), unknown sizes, text items, or 1-thread mode always use single-stream.
     */
    fun shouldUseMultipart(sizeBytes: Long, maxConfiguredWorkers: Int, kind: String = "file"): Boolean {
        if (kind.equals("text", ignoreCase = true)) return false
        if (sizeBytes <= MULTIPART_THRESHOLD_BYTES) return false
        return maxConfiguredWorkers.coerceIn(MULTIPART_MIN_WORKERS, MULTIPART_MAX_WORKERS) > 1
    }

    /**
     * Volume-tiered adaptive worker count so small/medium files never spin up excessive TCP sockets:
     *  - <= 2 MiB or maxConfigured <= 1 -> 1 (single-stream)
     *  - 2..5 MiB                       -> min(maxConfigured, 4)
     *  - 5..15 MiB                      -> min(maxConfigured, 6)
     *  - > 15 MiB                       -> maxConfigured (up to 12)
     * Always bounded by chunkCount.
     */
    fun computeEffectiveMultipartWorkers(
        sizeBytes: Long,
        chunkCount: Int,
        maxConfiguredWorkers: Int = MULTIPART_DEFAULT_WORKERS
    ): Int {
        val configured = maxConfiguredWorkers.coerceIn(MULTIPART_MIN_WORKERS, MULTIPART_MAX_WORKERS)
        if (sizeBytes <= MULTIPART_THRESHOLD_BYTES || configured <= 1 || chunkCount <= 1) {
            return 1
        }
        val tierCap = when {
            sizeBytes <= MULTIPART_MEDIUM_TIER_BYTES -> 4
            sizeBytes <= MULTIPART_LARGE_TIER_BYTES -> 6
            else -> configured
        }
        return minOf(configured, tierCap, chunkCount).coerceAtLeast(1)
    }

    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private val octetStreamMediaType = "application/octet-stream".toMediaType()

    private val sharedPool = ConnectionPool(12, 60, TimeUnit.SECONDS)

    // Single-flight & idempotent deduplication guards for offline/relay pulls.
    private const val COMPLETED_PULL_TTL_MS = 10L * 60L * 1000L
    private const val COMPLETED_PULL_MAX_ENTRIES = 256
    private val pullPendingInProgress = AtomicBoolean(false)
    private val inFlightPullIds = Collections.newSetFromMap(ConcurrentHashMap<String, Boolean>())
    private val completedPullLock = Any()
    private val completedPullIds = LinkedHashMap<String, Long>(64, 0.75f, true)

    private fun isTransferRecentlyCompleted(transferId: String): Boolean {
        val now = System.currentTimeMillis()
        synchronized(completedPullLock) {
            val ts = completedPullIds[transferId] ?: return false
            if (now - ts > COMPLETED_PULL_TTL_MS) {
                completedPullIds.remove(transferId)
                return false
            }
            return true
        }
    }

    private fun markTransferCompleted(transferId: String) {
        val now = System.currentTimeMillis()
        synchronized(completedPullLock) {
            completedPullIds[transferId] = now
            val it = completedPullIds.entries.iterator()
            while (it.hasNext() && completedPullIds.size > COMPLETED_PULL_MAX_ENTRIES) {
                it.next()
                it.remove()
            }
        }
    }

    /**
     * Shared pooled OkHttpClient for VPS control/signaling/single-stream relay calls.
     * Eliminates repeated cold TCP+TLS handshakes across China -> Japan.
     */
    internal val relayHttpClient: OkHttpClient by lazy {
        val dispatcher = Dispatcher().apply {
            maxRequests = 32
            maxRequestsPerHost = 12
        }
        OkHttpClient.Builder().proxy(java.net.Proxy.NO_PROXY)
            .connectionPool(sharedPool)
            .dispatcher(dispatcher)
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(120, TimeUnit.SECONDS)
            .writeTimeout(120, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    /**
     * Dedicated HTTP/1.1 pooled client for parallel multipart chunk uploads (up to 12 workers).
     * Forces Protocol.HTTP_1_1 so each parallel worker gets its own dedicated TCP congestion window
     * across lossy cross-border WAN links instead of sharing a single HTTP/2 TCP connection.
     */
    private val multipartHttp1Client: OkHttpClient by lazy {
        val dispatcher = Dispatcher().apply {
            maxRequests = 48
            maxRequestsPerHost = 16
        }
        OkHttpClient.Builder().proxy(java.net.Proxy.NO_PROXY)
            .protocols(listOf(Protocol.HTTP_1_1))
            .connectionPool(ConnectionPool(16, 60, TimeUnit.SECONDS))
            .dispatcher(dispatcher)
            .connectTimeout(10, TimeUnit.SECONDS)
            .writeTimeout(60, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    /**
     * Short-timeout client sharing relayHttpClient's connection pool for POST /api/v1/p2p/offer (3s cap).
     */
    fun p2pSignalingClient(): OkHttpClient {
        return relayHttpClient.newBuilder()
            .callTimeout(3, TimeUnit.SECONDS)
            .connectTimeout(2500, TimeUnit.MILLISECONDS)
            .readTimeout(3, TimeUnit.SECONDS)
            .build()
    }

    fun randomHex(byteCount: Int): String {
        val bytes = ByteArray(byteCount)
        SecureRandom().nextBytes(bytes)
        return bytesToHex(bytes)
    }

    fun bytesToHex(bytes: ByteArray): String {
        val sb = StringBuilder(bytes.size * 2)
        for (b in bytes) {
            sb.append(String.format("%02x", b))
        }
        return sb.toString()
    }

    fun sha256Hex(bytes: ByteArray): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
        return bytesToHex(digest)
    }

    fun hmacSha256Hex(secret: String, message: String): String {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(secret.toByteArray(Charsets.UTF_8), "HmacSHA256"))
        return bytesToHex(mac.doFinal(message.toByteArray(Charsets.UTF_8)))
    }

    fun constantTimeEquals(a: String, b: String): Boolean {
        val aBytes = a.lowercase().toByteArray(Charsets.UTF_8)
        val bBytes = b.lowercase().toByteArray(Charsets.UTF_8)
        return MessageDigest.isEqual(aBytes, bBytes)
    }

    fun urlEncodeHeader(value: String): String {
        return URLEncoder.encode(value, "UTF-8").replace("+", "%20")
    }

    fun urlDecodeHeader(value: String): String {
        if (value.isEmpty()) return ""
        return try {
            URLDecoder.decode(value.replace("+", "%2B"), "UTF-8")
        } catch (_: Exception) {
            value
        }
    }

    fun collectLocalLanIpv4Addresses(): List<String> {
        val result = LinkedHashSet<String>()
        val usb = mutableSetOf<String>()
        try {
            val interfaces = NetworkInterface.getNetworkInterfaces()
            while (interfaces != null && interfaces.hasMoreElements()) {
                val iface = interfaces.nextElement()
                if (!iface.isUp || iface.isLoopback || iface.isVirtual) continue
                val name = iface.name.lowercase()
                if (name.startsWith("tun") || name.startsWith("ppp") || name.startsWith("rmnet") || name.startsWith("ccmni")) {
                    continue
                }
                val addrs = iface.inetAddresses
                while (addrs.hasMoreElements()) {
                    val addr = addrs.nextElement()
                    if (addr is Inet4Address && !addr.isLoopbackAddress && !addr.isLinkLocalAddress) {
                        val ip = addr.hostAddress?.trim().orEmpty()
                        if (ip.isNotEmpty() && addr.isSiteLocalAddress) {
                            result.add(ip)
                            if (UsbLink.isTetherInterface(name)) usb.add(ip)
                        }
                    }
                }
            }
        } catch (_: Exception) {
        }
        return result.sortedWith(
            compareByDescending<String> { it in usb }
                .thenByDescending { it.startsWith("192.168.") }
                .thenByDescending { it.startsWith("10.") }
                .thenBy { it }
        )
    }

    private data class PinnedTls(
        val socketFactory: SSLSocketFactory,
        val trustManager: X509TrustManager,
        val hostnameVerifier: HostnameVerifier
    )

    private object LanTunedSocketFactory : SocketFactory() {
        private val delegate = getDefault()

        private fun tune(socket: Socket): Socket {
            runCatching { socket.tcpNoDelay = true }
            runCatching { socket.sendBufferSize = LAN_TCP_SOCKET_BUFFER_SIZE }
            runCatching { socket.receiveBufferSize = LAN_TCP_SOCKET_BUFFER_SIZE }
            runCatching { socket.keepAlive = true }
            return socket
        }

        override fun createSocket(): Socket = tune(delegate.createSocket())
        override fun createSocket(host: String?, port: Int): Socket = tune(delegate.createSocket(host, port))
        override fun createSocket(host: String?, port: Int, localHost: InetAddress?, localPort: Int): Socket =
            tune(delegate.createSocket(host, port, localHost, localPort))
        override fun createSocket(host: InetAddress?, port: Int): Socket = tune(delegate.createSocket(host, port))
        override fun createSocket(address: InetAddress?, port: Int, localAddress: InetAddress?, localPort: Int): Socket =
            tune(delegate.createSocket(address, port, localAddress, localPort))
    }

    private val lanClientCacheLock = Any()
    private val lanClientCache = LinkedHashMap<String, OkHttpClient>(4, 0.75f, true)

    /**
     * Returns a cached pinned-TLS HTTP/1.1 OkHttpClient tuned for LAN multi-connection throughput:
     *  - Forces Protocol.HTTP_1_1 so 4~6 workers open genuinely independent TCP sockets
     *  - TCP_NODELAY + 2 MiB SO_SNDBUF / SO_RCVBUF via LanTunedSocketFactory
     *  - Keep-Alive ConnectionPool (12 sockets, 45s) reused across chunks and multi-file batches
     */
    internal fun getLanHttp1Client(certFp: String): OkHttpClient {
        val normalizedFp = certFp.trim().lowercase()
        synchronized(lanClientCacheLock) {
            lanClientCache[normalizedFp]?.let { return it }
        }
        val pinned = createPinnedTls(normalizedFp)
        val dispatcher = Dispatcher().apply {
            maxRequests = 32
            maxRequestsPerHost = 12
        }
        val client = OkHttpClient.Builder().proxy(java.net.Proxy.NO_PROXY)
            .protocols(listOf(Protocol.HTTP_1_1))
            .socketFactory(LanTunedSocketFactory)
            .sslSocketFactory(pinned.socketFactory, pinned.trustManager)
            .hostnameVerifier(pinned.hostnameVerifier)
            .connectionPool(ConnectionPool(12, 45, TimeUnit.SECONDS))
            .dispatcher(dispatcher)
            .connectTimeout(3, TimeUnit.SECONDS)
            .writeTimeout(60, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
        synchronized(lanClientCacheLock) {
            lanClientCache[normalizedFp] = client
            val it = lanClientCache.entries.iterator()
            while (it.hasNext() && lanClientCache.size > 4) {
                it.next()
                it.remove()
            }
        }
        return client
    }

    private fun createPinnedTls(expectedFpHex: String): PinnedTls {
        val normalizedFp = expectedFpHex.trim().lowercase()
        if (normalizedFp.length != 64) {
            throw IllegalArgumentException("无效的局域网 TLS 证书指纹")
        }

        val trustManager = object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {}

            override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
                if (chain.isNullOrEmpty()) {
                    throw CertificateException("Empty server certificate chain")
                }
                val leafFp = sha256Hex(chain[0].encoded)
                if (!constantTimeEquals(leafFp, normalizedFp)) {
                    throw CertificateException("LAN TLS certificate SHA-256 fingerprint mismatch")
                }
            }

            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
        }

        val sslContext = SSLContext.getInstance("TLS")
        sslContext.init(null, arrayOf<TrustManager>(trustManager), SecureRandom())

        val hostnameVerifier = HostnameVerifier { _, session ->
            try {
                val peerCerts = session.peerCertificates
                if (peerCerts.isNullOrEmpty()) return@HostnameVerifier false
                val leaf = peerCerts[0] as? X509Certificate ?: return@HostnameVerifier false
                val leafFp = sha256Hex(leaf.encoded)
                constantTimeEquals(leafFp, normalizedFp)
            } catch (_: Exception) {
                false
            }
        }

        return PinnedTls(sslContext.socketFactory, trustManager, hostnameVerifier)
    }

    fun checkHealth(serverUrl: String, timeoutMs: Int = 2500): Pair<Boolean, Long> {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty()) return Pair(false, -1L)
        val start = System.nanoTime()
        return try {
            val client = relayHttpClient.newBuilder()
                .connectTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .readTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .callTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .build()
            val req = Request.Builder()
                .url("$base/api/v1/health")
                .get()
                .build()
            client.newCall(req).execute().use { resp ->
                val body = resp.body?.string().orEmpty()
                val elapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start)
                if (resp.code == 200) {
                    val ok = runCatching { JSONObject(body).optBoolean("ok", false) }.getOrDefault(false)
                    Pair(ok, elapsedMs)
                } else {
                    Pair(false, elapsedMs)
                }
            }
        } catch (_: Exception) {
            Pair(false, -1L)
        }
    }

    fun registerAndFetchDevices(
        config: AirClipConfig,
        timeoutMs: Int = 3000
    ): Result<Pair<List<DeviceInfo>, Long>> {
        val base = config.normalizedServerUrl()
        if (base.isEmpty()) return Result.failure(IllegalStateException("未配置服务器地址"))
        if (config.token.isBlank()) return Result.failure(IllegalStateException("未配置集群密钥"))

        val start = System.nanoTime()
        return try {
            val payload = JSONObject().apply {
                put("device_id", config.deviceId)
                put("name", config.deviceName)
                put("platform", "android")
                put("lan_addrs", JSONArray())
                put("lan_cert_fp", "")
            }.toString()

            val client = relayHttpClient.newBuilder()
                .connectTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .readTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .callTimeout(timeoutMs.toLong() + 500L, TimeUnit.MILLISECONDS)
                .build()
            val req = Request.Builder()
                .url("$base/api/v1/devices/register")
                .header("Authorization", "Bearer ${config.token}")
                .post(payload.toRequestBody(jsonMediaType))
                .build()

            client.newCall(req).execute().use { resp ->
                val code = resp.code
                val body = resp.body?.string().orEmpty()
                val elapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start)
                if (code == 200) {
                    val json = JSONObject(body)
                    val arr = json.optJSONArray("devices") ?: JSONArray()
                    val devices = mutableListOf<DeviceInfo>()
                    for (i in 0 until arr.length()) {
                        val obj = arr.optJSONObject(i) ?: continue
                        val d = DeviceInfo.fromJson(obj)
                        if (d.deviceId.isNotBlank()) devices.add(d)
                    }
                    Result.success(Pair(devices, elapsedMs))
                } else if (code == 401 || code == 403) {
                    Result.failure(IllegalStateException("鉴权失败 (HTTP $code)，请检查 Token"))
                } else {
                    val msg = extractErrorMessage(body) ?: "服务器返回 HTTP $code"
                    Result.failure(IllegalStateException(msg))
                }
            }
        } catch (e: Exception) {
            Result.failure(e)
        }
    }

    fun probeLanAddresses(
        lanAddrs: List<String>,
        certFp: String,
        token: String,
        expectedDeviceId: String? = null,
        timeoutMs: Int = 300
    ): LanProbeResult? {
        val uniqueAddrs = lanAddrs.map { it.trim() }.filter { it.isNotEmpty() }.distinct()
        if (uniqueAddrs.isEmpty() || certFp.trim().length != 64 || token.isBlank()) return null

        val pinned = try {
            createPinnedTls(certFp)
        } catch (_: Exception) {
            return null
        }

        val order = UsbLink.ProbeOrder<LanProbeResult>(uniqueAddrs)
        val poolSize = uniqueAddrs.size.coerceAtMost(8)
        val executor = Executors.newFixedThreadPool(poolSize)
        val completion = ExecutorCompletionService<LanProbeResult?>(executor)
        try {
            val futures = order.ordered.associateBy { addr ->
                completion.submit(Callable {
                    probeSingleLanAddress(addr, pinned, token, expectedDeviceId, timeoutMs)
                })
            }

            val deadlineNanos = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs.toLong() + 180L)
            repeat(futures.size) {
                val remainingMs = TimeUnit.NANOSECONDS.toMillis(deadlineNanos - System.nanoTime())
                if (remainingMs <= 0L) return order.fallback
                val done = completion.poll(remainingMs, TimeUnit.MILLISECONDS) ?: return order.fallback
                val result = try {
                    done.get()
                } catch (_: Exception) {
                    null
                }
                order.completed(futures.getValue(done), result) { it.copy(usb = true) }?.let { selected ->
                    futures.keys.forEach { it.cancel(true) }
                    return selected
                }
            }
            return order.fallback
        } finally {
            executor.shutdownNow()
        }
    }

    private fun probeSingleLanAddress(
        addr: String,
        pinned: PinnedTls,
        token: String,
        expectedDeviceId: String?,
        timeoutMs: Int
    ): LanProbeResult? {
        val cleanAddr = addr.removePrefix("https://").removePrefix("http://").trimEnd('/')
        if (cleanAddr.isEmpty()) return null
        val start = System.nanoTime()
        var conn: HttpsURLConnection? = null
        return try {
            conn = (URL("https://$cleanAddr/api/v1/lan/ping").openConnection(java.net.Proxy.NO_PROXY) as HttpsURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = timeoutMs
                readTimeout = timeoutMs
                useCaches = false
                sslSocketFactory = pinned.socketFactory
                hostnameVerifier = pinned.hostnameVerifier
                setRequestProperty("Authorization", "Bearer $token")
            }
            val code = conn.responseCode
            if (code != 200) return null
            val body = readResponseBody(conn)
            val json = JSONObject(body)
            if (!json.optBoolean("ok", false)) return null
            val devId = json.optString("device_id", "").trim()
            if (!expectedDeviceId.isNullOrBlank() && devId.isNotBlank() && devId != expectedDeviceId) {
                return null
            }
            val elapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start).coerceAtLeast(1L)
            LanProbeResult(
                addr = cleanAddr,
                latencyMs = elapsedMs,
                deviceId = devId,
                name = json.optString("name", "")
            )
        } catch (_: Exception) {
            null
        } finally {
            conn?.disconnect()
        }
    }

    fun discoverLanViaUdp(token: String, timeoutMs: Int = 650): List<DeviceInfo> {
        if (token.isBlank()) return emptyList()
        val nonce = randomHex(16)
        val mac = hmacSha256Hex(token, "discover:$nonce")
        val packetText = "AIRCLIP_DISCOVER_V1:$nonce:$mac"
        val packetBytes = packetText.toByteArray(Charsets.UTF_8)

        val discovered = LinkedHashMap<String, DeviceInfo>()
        var socket: DatagramSocket? = null
        try {
            socket = DatagramSocket().apply {
                broadcast = true
                soTimeout = 150
            }

            val targets = collectBroadcastAddresses()
            for (addr in targets) {
                try {
                    socket.send(DatagramPacket(packetBytes, packetBytes.size, addr, UDP_DISCOVERY_PORT))
                } catch (_: Exception) {
                }
            }

            val deadline = System.currentTimeMillis() + timeoutMs
            val recvBuf = ByteArray(4096)
            while (System.currentTimeMillis() < deadline) {
                val remaining = (deadline - System.currentTimeMillis()).toInt().coerceAtLeast(1)
                socket.soTimeout = remaining.coerceAtMost(200)
                val reply = DatagramPacket(recvBuf, recvBuf.size)
                try {
                    socket.receive(reply)
                } catch (_: Exception) {
                    continue
                }
                val text = String(reply.data, reply.offset, reply.length, Charsets.UTF_8).trim()
                val json = try {
                    JSONObject(text)
                } catch (_: Exception) {
                    continue
                }
                val respNonce = json.optString("nonce", "")
                val deviceId = json.optString("device_id", "").trim()
                val lanCertFp = json.optString("lan_cert_fp", "").trim().lowercase()
                val sig = json.optString("sig", "").trim().lowercase()
                val lanPort = json.optInt("lan_port", 18443)
                if (respNonce != nonce || deviceId.isEmpty() || lanCertFp.length != 64 || sig.isEmpty()) {
                    continue
                }
                val expectedSig = hmacSha256Hex(token, "reply:$nonce:$deviceId:$lanCertFp")
                if (!constantTimeEquals(sig, expectedSig)) {
                    continue
                }
                val senderIp = reply.address?.hostAddress?.trim().orEmpty()
                if (senderIp.isEmpty()) continue
                val lanAddr = "$senderIp:$lanPort"
                val existing = discovered[deviceId]
                val mergedAddrs = if (existing != null) {
                    (existing.lanAddrs + lanAddr).distinct()
                } else {
                    listOf(lanAddr)
                }
                discovered[deviceId] = DeviceInfo(
                    deviceId = deviceId,
                    name = json.optString("name", "局域网设备").ifBlank { "局域网设备" },
                    platform = json.optString("platform", "windows").ifBlank { "windows" },
                    online = true,
                    lanAddrs = mergedAddrs,
                    lanCertFp = lanCertFp,
                    lastSeen = System.currentTimeMillis() / 1000L
                )
            }
        } catch (_: Exception) {
        } finally {
            socket?.close()
        }
        return discovered.values.map { device ->
            val (usb, other) = device.lanAddrs.partition(UsbLink::isUsbPeer)
            device.copy(lanAddrs = usb + other)
        }
    }

    private fun collectBroadcastAddresses(): List<InetAddress> {
        val result = LinkedHashSet<InetAddress>()
        val usb = LinkedHashSet<InetAddress>()
        try {
            result.add(InetAddress.getByName("255.255.255.255"))
        } catch (_: Exception) {
        }
        try {
            val interfaces = NetworkInterface.getNetworkInterfaces()
            while (interfaces != null && interfaces.hasMoreElements()) {
                val iface = interfaces.nextElement()
                if (!iface.isUp || iface.isLoopback) continue
                for (ia in iface.interfaceAddresses) {
                    val bcast = ia.broadcast
                    if (bcast is Inet4Address) {
                        if (UsbLink.isTetherInterface(iface.name)) usb.add(bcast) else result.add(bcast)
                    }
                }
            }
        } catch (_: Exception) {
        }
        return (usb + result).toList()
    }

    fun probeAndRefreshAll(prefs: AirClipPrefs): RefreshSummary {
        val config = prefs.loadConfig()
        val cachedById = prefs.getCachedDevices().groupBy { it.deviceId }.mapValues { (_, entries) ->
            entries.last().copy(lanAddrs = entries.flatMap { it.lanAddrs }.distinct())
        }

        val useVps = config.effectiveVpsEnabled
        val useLan = config.effectiveLanEnabled

        var vpsReachable = false
        var vpsLatency = -1L
        var vpsError: String? = null
        val mergedById = LinkedHashMap<String, DeviceInfo>()

        // 1. Try VPS register/devices refresh only when VPS channel is enabled
        if (useVps && config.token.isNotBlank()) {
            val regResult = registerAndFetchDevices(config, timeoutMs = 3000)
            if (regResult.isSuccess) {
                val (devices, elapsed) = regResult.getOrThrow()
                vpsReachable = true
                vpsLatency = elapsed
                for (d in devices) {
                    if (d.deviceId == config.deviceId) continue
                    val prev = mergedById[d.deviceId] ?: cachedById[d.deviceId]
                    val mergedAddrs = (d.lanAddrs + (prev?.lanAddrs ?: emptyList())).distinct()
                    val fp = d.lanCertFp.ifBlank { prev?.lanCertFp.orEmpty() }
                    mergedById[d.deviceId] = d.copy(lanAddrs = mergedAddrs, lanCertFp = fp)
                }
            } else {
                vpsError = regResult.exceptionOrNull()?.message ?: "无法连接公网服务端"
            }
        } else {
            // Pure-LAN mode or VPS toggle disabled: not an error
            vpsError = null
        }

        // 2. Always include cached remote devices if VPS was skipped or failed so offline LAN still works
        if (!vpsReachable) {
            for (d in cachedById.values) {
                if (d.deviceId != config.deviceId) {
                    mergedById[d.deviceId] = d.copy(online=false,lanReachable=false,bestLanAddr="")
                }
            }
        }

        // 3. UDP 18444 LAN discovery fallback / enrichment only when LAN channel is enabled
        val udpDevices = if (useLan && config.token.isNotBlank()) {
            discoverLanViaUdp(config.token, timeoutMs = 650)
        } else {
            emptyList()
        }
        for (u in udpDevices) {
            if (u.deviceId == config.deviceId) continue
            val existing = mergedById[u.deviceId] ?: cachedById[u.deviceId]
            if (existing != null) {
                mergedById[u.deviceId] = existing.copy(
                    name = u.name.ifBlank { existing.name },
                    online = true,
                    lanAddrs = (u.lanAddrs + existing.lanAddrs).distinct(),
                    lanCertFp = u.lanCertFp.ifBlank { existing.lanCertFp },
                    lastSeen = u.lastSeen
                )
            } else {
                mergedById[u.deviceId] = u
            }
        }

        // 4. Even peers with LAN file transfer disabled can exchange settings.
        val probedDevices = mergedById.values.map { dev ->
            if (!useLan) {
                dev.copy(
                    lanReachable = false,
                    lanLatencyMs = -1L,
                    bestLanAddr = ""
                )
            } else {
                val manual = config.manual(dev.deviceId)
                val usbManual = UsbLink.isUsbPeer(manual)
                val candidateAddrs = if (usbManual) (dev.lanAddrs + manual).distinct() else dev.lanAddrs - manual

                val lanProbe = if (candidateAddrs.isNotEmpty() && dev.lanCertFp.length == 64 && config.token.isNotBlank()) {
                    probeLanAddresses(
                        lanAddrs = candidateAddrs,
                        certFp = dev.lanCertFp,
                        token = config.token,
                        expectedDeviceId = dev.deviceId,
                        timeoutMs = config.lanProbeTimeoutMs
                    )
                } else {
                    null
                }

                val result = if (lanProbe == null && !usbManual && manual.isNotBlank()) {
                    probeLanAddresses(listOf(manual), dev.lanCertFp, config.token, dev.deviceId, config.lanProbeTimeoutMs)
                } else lanProbe
                if (result != null) {
                    dev.copy(
                        online = true,
                        lanReachable = true,
                        lanLatencyMs = result.latencyMs,
                        lanAddrs = dev.lanAddrs.sortedByDescending { it == result.addr },
                        bestLanAddr = result.addr,
                        bestLanUsb = result.usb
                    )
                } else {
                    dev.copy(
                        online = if (vpsReachable) dev.online else false,
                        lanReachable = false,
                        lanLatencyMs = -1L,
                        bestLanAddr = ""
                    )
                }
            }
        }

        prefs.saveCachedDevices(probedDevices)
        probedDevices.filter { it.lanReachable }.forEach { Routes.syncLan(prefs, it, it.bestLanAddr) }

        val candidates=prefs.candidates(probedDevices,config)

        return RefreshSummary(
            vpsReachable = vpsReachable,
            vpsLatencyMs = vpsLatency,
            vpsError = vpsError,
            udpDiscoveredCount = udpDevices.size,
            devices = candidates
        )
    }

    fun streamPushLan(
        lanAddr: String,
        certFp: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val cleanAddr = lanAddr.removePrefix("https://").removePrefix("http://").trimEnd('/')
        val lanClient = try {
            getLanHttp1Client(certFp)
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "TLS 证书指纹无效",
                networkFailure = true
            )
        }
        return streamPushOkHttp(
            client = lanClient,
            urlStr = "https://$cleanAddr/api/v1/lan/push",
            token = token,
            req = req,
            defaultSuccessMode = "lan",
            bufferSize = LAN_STREAM_BUFFER_SIZE,
            streamProvider = streamProvider,
            onProgress = onProgress
        )
    }

    /**
     * Tier 1 LAN parallel HTTP/1.1 multipart upload for large files (> 8 MiB, 4 MiB chunks, 4~6 independent TCP sockets).
     * Uses thread-safe random-access [chunkReader] (FileChannel.read pread) with smooth sub-chunk progress reporting.
     * Transparently falls back to single-stream [streamPushLan] if peer returns HTTP 404 on /api/v1/lan/multipart/init.
     */
    fun streamPushLanMultipart(
        lanAddr: String,
        certFp: String,
        token: String,
        req: PushItemRequest,
        chunkReader: RandomAccessChunkReader,
        fallbackStreamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        if (!shouldUseLanMultipart(req.size, req.kind)) {
            return streamPushLan(lanAddr, certFp, token, req, fallbackStreamProvider, onProgress)
        }
        val cleanAddr = lanAddr.removePrefix("https://").removePrefix("http://").trimEnd('/')
        val baseUrl = "https://$cleanAddr"
        val lanClient = try {
            getLanHttp1Client(certFp)
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "TLS 证书指纹无效",
                networkFailure = true
            )
        }

        val proposedChunkSize = LAN_MULTIPART_CHUNK_SIZE
        val proposedChunkCount = ((req.size + proposedChunkSize - 1L) / proposedChunkSize).toInt().coerceAtLeast(1)

        // Step 1: POST /api/v1/lan/multipart/init
        val initReqBuilder = Request.Builder()
            .url("$baseUrl/api/v1/lan/multipart/init")
            .post(ByteArray(0).toRequestBody(null))
        applyAirClipHeaders(initReqBuilder, token, req)
        initReqBuilder.header("X-AirClip-Chunk-Size", proposedChunkSize.toString())
        initReqBuilder.header("X-AirClip-Chunk-Count", proposedChunkCount.toString())

        val transferId: String
        val chunkSize: Int
        val chunkCount: Int
        try {
            lanClient.newCall(initReqBuilder.build()).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code == 404) {
                    // Older peer without /api/v1/lan/multipart/* -> seamless single-stream fallback
                    return streamPushLan(lanAddr, certFp, token, req, fallbackStreamProvider, onProgress)
                }
                if (code !in 200..299) {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    return PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = 0L,
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, rawErr),
                        networkFailure = code >= 500
                    )
                }
                val json = JSONObject(respBody)
                transferId = json.optString("transfer_id", "").trim()
                if (transferId.isEmpty()) {
                    return streamPushLan(lanAddr, certFp, token, req, fallbackStreamProvider, onProgress)
                }
                chunkSize = json.optInt("chunk_size", proposedChunkSize).coerceIn(262_144, 16 * 1024 * 1024)
                chunkCount = ((req.size + chunkSize - 1L) / chunkSize).toInt().coerceAtLeast(1)
            }
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "初始化局域网并发分片失败",
                networkFailure = true
            )
        }

        // Step 2: 4~6 independent HTTP/1.1 TLS workers reading chunks via thread-safe FileChannel pread
        val encodedTrId = URLEncoder.encode(transferId, "UTF-8")
        val workerCount = computeEffectiveLanMultipartWorkers(req.size, chunkCount)
        val nextChunk = AtomicInteger(0)
        val bytesSent = AtomicLong(0L)
        val abortFailure = AtomicReference<PushItemResult?>(null)
        val workerPool = Executors.newFixedThreadPool(workerCount)
        val workersDone = CountDownLatch(workerCount)

        try {
            repeat(workerCount) {
                workerPool.execute {
                    try {
                        while (abortFailure.get() == null) {
                            val idx = nextChunk.getAndIncrement()
                            if (idx >= chunkCount) break
                            val offset = idx.toLong() * chunkSize.toLong()
                            val len = minOf(chunkSize.toLong(), req.size - offset).toInt()
                            TransferTasks.get(req)?.await()
                            val chunkBytes = chunkReader.readChunk(offset, len)
                            val chunkRes = uploadSingleLanMultipartChunk(
                                client = lanClient,
                                baseUrl = baseUrl,
                                encodedTransferId = encodedTrId,
                                token = token,
                                chunkIndex = idx,
                                chunkBytes = chunkBytes,
                                bytesSent = bytesSent,
                                onProgress = onProgress
                            )
                            if (!chunkRes.ok) {
                                abortFailure.compareAndSet(null, chunkRes)
                                break
                            }
                        }
                    } catch (e: Exception) {
                        abortFailure.compareAndSet(
                            null,
                            PushItemResult(
                                ok = false,
                                httpCode = -1,
                                mode = "failed",
                                bytesTransferred = bytesSent.get(),
                                errorMessage = e.message ?: "局域网并发分片线程异常",
                                networkFailure = e !is IOException || e.message?.contains("EOF") != true
                            )
                        )
                    } finally {
                        workersDone.countDown()
                    }
                }
            }
            workersDone.await()
        } finally {
            workerPool.shutdownNow()
        }

        abortFailure.get()?.let { return it }

        // Step 3: POST /api/v1/lan/multipart/{transfer_id}/complete
        return try {
            TransferTasks.get(req)?.await()
            val completeReq = Request.Builder()
                .url("$baseUrl/api/v1/lan/multipart/$encodedTrId/complete")
                .header("Authorization", "Bearer $token")
                .post(ByteArray(0).toRequestBody(null))
                .build()
            lanClient.newCall(completeReq).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code in 200..299) {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val serverBytes = json?.optLong("bytes", req.size) ?: req.size
                    PushItemResult(
                        ok = true,
                        httpCode = code,
                        mode = "lan",
                        bytesTransferred = if (serverBytes > 0L) serverBytes else req.size
                    )
                } else {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = bytesSent.get(),
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, rawErr),
                        networkFailure = code >= 500
                    )
                }
            }
        } catch (e: Exception) {
            PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = bytesSent.get(),
                errorMessage = e.message ?: "提交局域网并发分片失败",
                networkFailure = true
            )
        }
    }

    private fun uploadSingleLanMultipartChunk(
        client: OkHttpClient,
        baseUrl: String,
        encodedTransferId: String,
        token: String,
        chunkIndex: Int,
        chunkBytes: ByteArray,
        bytesSent: AtomicLong,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val url = "$baseUrl/api/v1/lan/multipart/$encodedTransferId/$chunkIndex"
        var lastError: PushItemResult? = null
        for (attempt in 0..2) {
            val attemptWritten = AtomicLong(0L)
            try {
                val body = object : RequestBody() {
                    override fun contentType() = octetStreamMediaType
                    override fun contentLength(): Long = chunkBytes.size.toLong()
                    override fun writeTo(sink: BufferedSink) {
                        var off = 0
                        while (off < chunkBytes.size) {
                            val step = minOf(LAN_STREAM_BUFFER_SIZE, chunkBytes.size - off)
                            sink.write(chunkBytes, off, step)
                            off += step
                            attemptWritten.addAndGet(step.toLong())
                            val totalNow = bytesSent.addAndGet(step.toLong())
                            onProgress(totalNow)
                        }
                        sink.flush()
                    }
                }
                val req = Request.Builder()
                    .url(url)
                    .header("Authorization", "Bearer $token")
                    .put(body)
                    .build()
                client.newCall(req).execute().use { resp ->
                    val code = resp.code
                    val respBody = resp.body?.string().orEmpty()
                    if (code in 200..299) {
                        return PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = "lan",
                            bytesTransferred = chunkBytes.size.toLong()
                        )
                    }
                    // Roll back progress from failed attempt before retry/return
                    val rollback = attemptWritten.getAndSet(0L)
                    if (rollback > 0L) bytesSent.addAndGet(-rollback)
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    lastError = PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = 0L,
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, rawErr),
                        networkFailure = code >= 500
                    )
                    if (code in 400..499) return lastError!!
                }
            } catch (e: Exception) {
                val rollback = attemptWritten.getAndSet(0L)
                if (rollback > 0L) bytesSent.addAndGet(-rollback)
                lastError = PushItemResult(
                    ok = false,
                    httpCode = -1,
                    mode = "failed",
                    bytesTransferred = 0L,
                    errorMessage = e.message ?: "局域网分片 #$chunkIndex 传输中断",
                    networkFailure = true
                )
            }
            if (attempt < 2) {
                runCatching { Thread.sleep(150L * (attempt + 1)) }
            }
        }
        return lastError ?: PushItemResult(
            ok = false,
            httpCode = -1,
            mode = "failed",
            bytesTransferred = 0L,
            errorMessage = "局域网分片 #$chunkIndex 上传失败",
            networkFailure = true
        )
    }

    private fun streamPushRelayLegacy(
        serverUrl: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty()) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = "未配置公网服务器地址",
                networkFailure = true
            )
        }
        return streamPushRelayOkHttp(
            urlStr = "$base/api/v1/relay/push",
            token = token,
            req = req,
            streamProvider = streamProvider,
            onProgress = onProgress
        )
    }

    /** Always negotiate online files, including a single block or a single worker. */
    fun streamPushRelaySmart(
        serverUrl: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        maxWorkers: Int = MULTIPART_DEFAULT_WORKERS,
        enabled: () -> Boolean = { true },
        resumeId: String? = null,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val base = serverUrl.trim().trimEnd('/')
        if (resumeId != null || (base.isNotEmpty() && req.size > 0 && !req.kind.equals("text", true))) {
            RelayV2Sender(base, token, req, streamProvider, maxWorkers, enabled, onProgress,
                TransferTasks.get(req), relayHttpClient, multipartHttp1Client).send(resumeId)?.let { return it }
        }
        if (!enabled()) return PushItemResult(false, -1, "failed", 0, errorMessage = "中转已关闭或连接配置已更改")
        return if (shouldUseMultipart(req.size, maxWorkers, req.kind)) {
            streamPushRelayMultipartLegacy(serverUrl, token, req, streamProvider, maxWorkers, onProgress)
        } else {
            streamPushRelayLegacy(serverUrl, token, req, streamProvider, onProgress)
        }
    }

    private class ChunkJob(val index: Int, val bytes: ByteArray)

    /**
     * Tier 3 — Adaptive parallel HTTP/1.1 multipart relay upload (docs/P2P_PROTOCOL.md §4.2–§4.4).
     *
     * Uses a bounded producer queue of up to `workerCount` x 512 KiB buffers (3 MiB @ 6 threads,
     * 6 MiB @ 12 threads) so it works cleanly with ALL Android content:// providers while staying
     * within the server's 8 MiB out-of-order reassembly window.
     */
    private fun streamPushRelayMultipartLegacy(
        serverUrl: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        maxWorkers: Int = MULTIPART_DEFAULT_WORKERS,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty()) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = "未配置公网服务器地址",
                networkFailure = true
            )
        }
        if (!shouldUseMultipart(req.size, maxWorkers, req.kind)) {
            return streamPushRelayLegacy(serverUrl, token, req, streamProvider, onProgress)
        }

        val initialChunkSize = MULTIPART_CHUNK_SIZE
        val initialChunkCount = ((req.size + initialChunkSize - 1L) / initialChunkSize).toInt().coerceAtLeast(1)

        // Step 1: POST /api/v1/relay/multipart/init (handles 409 TARGET_OFFLINE_TOO_LARGE before reading 1 byte!)
        val initReqBuilder = Request.Builder()
            .url("$base/api/v1/relay/multipart/init")
            .post(ByteArray(0).toRequestBody(null))
        applyAirClipHeaders(initReqBuilder, token, req)
        initReqBuilder.header("X-AirClip-Chunk-Size", initialChunkSize.toString())
        initReqBuilder.header("X-AirClip-Chunk-Count", initialChunkCount.toString())

        val transferId: String
        val initMode: String
        val chunkSize: Int
        val chunkCount: Int
        try {
            relayHttpClient.newCall(initReqBuilder.build()).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code !in 200..299) {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    // Backward compatibility: if server hasn't been upgraded to v1.2 multipart route (plain 404), fall back
                    if (code == 404 && errCode != "TARGET_NOT_FOUND") {
                        return streamPushRelayLegacy(serverUrl, token, req, streamProvider, onProgress)
                    }
                    return PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = 0L,
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, rawErr),
                        networkFailure = false
                    )
                }
                val json = JSONObject(respBody)
                transferId = json.optString("transfer_id", "").trim()
                if (transferId.isEmpty()) {
                    return streamPushRelayLegacy(serverUrl, token, req, streamProvider, onProgress)
                }
                initMode = json.optString("mode", "stream").ifBlank { "stream" }
                chunkSize = json.optInt("chunk_size", initialChunkSize).coerceIn(65536, 2097152)
                chunkCount = json.optInt("chunk_count", initialChunkCount).coerceAtLeast(1)
            }
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "初始化多路分片上传失败",
                networkFailure = true
            )
        }

        // Step 2: Bounded producer + adaptive parallel HTTP/1.1 worker threads
        val encodedTrId = URLEncoder.encode(transferId, "UTF-8")
        val workerCount = computeEffectiveMultipartWorkers(req.size, chunkCount, maxWorkers)
        val queue = ArrayBlockingQueue<ChunkJob>(workerCount)
        val poison = ChunkJob(-1, ByteArray(0))
        val abortFailure = AtomicReference<PushItemResult?>(null)
        val bytesAcked = AtomicLong(0L)
        val workerPool = Executors.newFixedThreadPool(workerCount)
        val workersDone = CountDownLatch(workerCount)

        repeat(workerCount) {
            workerPool.execute {
                try {
                    while (true) {
                        val job = queue.take()
                        if (job === poison) break
                        if (abortFailure.get() != null) continue

                        val chunkRes = uploadSingleMultipartChunk(
                            baseUrl = base,
                            encodedTransferId = encodedTrId,
                            token = token,
                            chunkIndex = job.index,
                            chunkBytes = job.bytes
                        )
                        if (!chunkRes.ok) {
                            abortFailure.compareAndSet(null, chunkRes)
                            continue
                        }
                        val acked = bytesAcked.addAndGet(job.bytes.size.toLong())
                        onProgress(acked)
                    }
                } catch (e: Exception) {
                    abortFailure.compareAndSet(
                        null,
                        PushItemResult(
                            ok = false,
                            httpCode = -1,
                            mode = "failed",
                            bytesTransferred = bytesAcked.get(),
                            errorMessage = e.message ?: "分片上传线程异常",
                            networkFailure = true
                        )
                    )
                } finally {
                    workersDone.countDown()
                }
            }
        }

        var producedChunks = 0
        var totalBytesRead = 0L
        try {
            streamProvider().use { rawIn ->
                val bufferedIn = if (rawIn is BufferedInputStream || rawIn is ByteArrayInputStream) {
                    rawIn
                } else {
                    BufferedInputStream(rawIn, STREAM_BUFFER_SIZE)
                }
                while (abortFailure.get() == null) {
                    val buf = ByteArray(chunkSize)
                    var offset = 0
                    while (offset < chunkSize) {
                        TransferTasks.get(req)?.await()
                        val n = bufferedIn.read(buf, offset, chunkSize - offset)
                        if (n == -1) break
                        offset += n
                    }
                    if (offset == 0) break
                    val payload = if (offset == chunkSize) buf else buf.copyOf(offset)
                    val chunkIndex = producedChunks
                    producedChunks += 1
                    totalBytesRead += offset

                    if (chunkIndex >= chunkCount) {
                        abortFailure.compareAndSet(
                            null,
                            PushItemResult(
                                ok = false,
                                httpCode = -1,
                                mode = "failed",
                                bytesTransferred = bytesAcked.get(),
                                errorMessage = "文件大小与分片数不匹配",
                                networkFailure = false
                            )
                        )
                        break
                    }

                    val job = ChunkJob(chunkIndex, payload)
                    while (abortFailure.get() == null) {
                        if (queue.offer(job, 150, TimeUnit.MILLISECONDS)) break
                    }
                }
            }
        } catch (e: Exception) {
            abortFailure.compareAndSet(
                null,
                PushItemResult(
                    ok = false,
                    httpCode = -1,
                    mode = "failed",
                    bytesTransferred = bytesAcked.get(),
                    errorMessage = e.message ?: "读取待上传文件失败",
                    networkFailure = false
                )
            )
        } finally {
            if (abortFailure.get() != null) {
                queue.clear()
            }
            repeat(workerCount) {
                while (!queue.offer(poison, 200, TimeUnit.MILLISECONDS)) {
                    if (abortFailure.get() != null) queue.clear()
                }
            }
            runCatching { workersDone.await(180, TimeUnit.SECONDS) }
            workerPool.shutdownNow()
        }

        abortFailure.get()?.let { return it }

        if (producedChunks != chunkCount) {
            // Stream ended shorter than declared ContentResolver size — retry cleanly via single-stream push
            return streamPushRelayLegacy(serverUrl, token, req.copy(size = -1L), streamProvider, onProgress)
        }

        // Step 3: POST /api/v1/relay/multipart/{transfer_id}/complete
        return try {
            TransferTasks.get(req)?.await()
            val completeReq = Request.Builder()
                .url("$base/api/v1/relay/multipart/$encodedTrId/complete")
                .header("Authorization", "Bearer $token")
                .post(ByteArray(0).toRequestBody(null))
                .build()
            relayHttpClient.newCall(completeReq).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                when (code) {
                    200 -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val mode = json?.optString("mode", initMode).orEmpty().ifBlank { initMode }
                        val serverBytes = json?.optLong("bytes", totalBytesRead) ?: totalBytesRead
                        PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = mode,
                            bytesTransferred = if (serverBytes > 0) serverBytes else totalBytesRead
                        )
                    }
                    202 -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val serverBytes = json?.optLong("bytes", totalBytesRead) ?: totalBytesRead
                        PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = "offline",
                            bytesTransferred = if (serverBytes > 0) serverBytes else totalBytesRead
                        )
                    }
                    else -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                        val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                        PushItemResult(
                            ok = false,
                            httpCode = code,
                            mode = "failed",
                            bytesTransferred = bytesAcked.get(),
                            errorCode = errCode,
                            errorMessage = mapProtocolError(code, errCode, rawErr),
                            networkFailure = false
                        )
                    }
                }
            }
        } catch (e: Exception) {
            PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = bytesAcked.get(),
                errorMessage = e.message ?: "提交分片上传失败",
                networkFailure = true
            )
        }
    }

    private fun uploadSingleMultipartChunk(
        baseUrl: String,
        encodedTransferId: String,
        token: String,
        chunkIndex: Int,
        chunkBytes: ByteArray
    ): PushItemResult {
        val url = "$baseUrl/api/v1/relay/multipart/$encodedTransferId/$chunkIndex"
        var lastError: PushItemResult? = null
        for (attempt in 0..2) {
            try {
                val req = Request.Builder()
                    .url(url)
                    .header("Authorization", "Bearer $token")
                    .put(chunkBytes.toRequestBody(octetStreamMediaType))
                    .build()
                multipartHttp1Client.newCall(req).execute().use { resp ->
                    val code = resp.code
                    val body = resp.body?.string().orEmpty()
                    if (code in 200..299) {
                        return PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = "stream",
                            bytesTransferred = chunkBytes.size.toLong()
                        )
                    }
                    val json = runCatching { JSONObject(body) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    lastError = PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = 0L,
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, rawErr),
                        networkFailure = code >= 500
                    )
                    if (code in 400..499) return lastError!!
                }
            } catch (e: Exception) {
                lastError = PushItemResult(
                    ok = false,
                    httpCode = -1,
                    mode = "failed",
                    bytesTransferred = 0L,
                    errorMessage = e.message ?: "分片 #$chunkIndex 网络中断",
                    networkFailure = true
                )
            }
            if (attempt < 2) {
                runCatching { Thread.sleep(200L * (attempt + 1)) }
            }
        }
        return lastError ?: PushItemResult(
            ok = false,
            httpCode = -1,
            mode = "failed",
            bytesTransferred = 0L,
            errorMessage = "分片 #$chunkIndex 上传失败",
            networkFailure = true
        )
    }

    internal fun applyAirClipHeaders(builder: Request.Builder, token: String, req: PushItemRequest) {
        builder.header("Authorization", "Bearer $token")
        builder.header("X-AirClip-From-Id", req.fromDeviceId)
        builder.header("X-AirClip-From-Name", urlEncodeHeader(req.fromDeviceName))
        builder.header("X-AirClip-To-Id", req.toDeviceId)
        builder.header("X-AirClip-Batch-Id", req.batchId)
        builder.header("X-AirClip-Batch-Index", req.batchIndex.toString())
        builder.header("X-AirClip-Batch-Total", req.batchTotal.toString())
        builder.header("X-AirClip-Kind", req.kind)
        builder.header("X-AirClip-Filename", urlEncodeHeader(req.filename))
        builder.header("X-AirClip-Mime", req.mimeType.ifBlank { "application/octet-stream" })
        builder.header("X-AirClip-Size", req.size.toString())
        builder.header("X-AirClip-Sync-Source", req.syncSource.ifBlank { "share" })
    }

    private fun streamPushRelayOkHttp(
        urlStr: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        return streamPushOkHttp(
            client = relayHttpClient,
            urlStr = urlStr,
            token = token,
            req = req,
            defaultSuccessMode = "stream",
            bufferSize = STREAM_BUFFER_SIZE,
            streamProvider = streamProvider,
            onProgress = onProgress
        )
    }

    private fun streamPushOkHttp(
        client: OkHttpClient,
        urlStr: String,
        token: String,
        req: PushItemRequest,
        defaultSuccessMode: String,
        bufferSize: Int,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val bytesWritten = AtomicLong(0L)
        val mime = req.mimeType.ifBlank { "application/octet-stream" }
        val mediaType = runCatching { mime.toMediaType() }.getOrDefault(octetStreamMediaType)

        val body = object : RequestBody() {
            override fun contentType() = mediaType
            override fun contentLength(): Long = if (req.size >= 0L) req.size else -1L
            override fun isOneShot(): Boolean = true

            override fun writeTo(sink: BufferedSink) {
                val buffer = ByteArray(bufferSize)
                var written = 0L
                streamProvider().use { rawIn ->
                    val bufferedIn = if (rawIn is BufferedInputStream || rawIn is ByteArrayInputStream) {
                        rawIn
                    } else {
                        BufferedInputStream(rawIn, bufferSize)
                    }
                    while (true) {
                        TransferTasks.get(req)?.await()
                        val read = bufferedIn.read(buffer)
                        if (read == -1) break
                        sink.write(buffer, 0, read)
                        written += read
                        bytesWritten.set(written)
                        onProgress(written)
                    }
                    sink.flush()
                }
            }
        }

        val reqBuilder = Request.Builder()
            .url(urlStr)
            .post(body)
        applyAirClipHeaders(reqBuilder, token, req)

        return try {
            client.newCall(reqBuilder.build()).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                val written = bytesWritten.get()
                when (code) {
                    200 -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val mode = json?.optString("mode", defaultSuccessMode).orEmpty().ifBlank { defaultSuccessMode }
                        val serverBytes = json?.optLong("bytes", written) ?: written
                        PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = mode,
                            bytesTransferred = if (serverBytes > 0) serverBytes else written
                        )
                    }
                    202 -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val serverBytes = json?.optLong("bytes", written) ?: written
                        PushItemResult(
                            ok = true,
                            httpCode = code,
                            mode = "offline",
                            bytesTransferred = if (serverBytes > 0) serverBytes else written
                        )
                    }
                    else -> {
                        val json = runCatching { JSONObject(respBody) }.getOrNull()
                        val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                        val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                        PushItemResult(
                            ok = false,
                            httpCode = code,
                            mode = "failed",
                            bytesTransferred = written,
                            errorCode = errCode,
                            errorMessage = mapProtocolError(code, errCode, rawErr),
                            networkFailure = false
                        )
                    }
                }
            }
        } catch (e: Exception) {
            PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = bytesWritten.get(),
                errorMessage = e.message ?: "网络连接中断",
                networkFailure = true
            )
        }
    }

    fun streamTextBytes(text: String): Pair<ByteArray, () -> InputStream> {
        val bytes = text.toByteArray(Charsets.UTF_8)
        return Pair(bytes) { ByteArrayInputStream(bytes) }
    }

    private fun streamPushInternal(
        urlStr: String,
        token: String,
        req: PushItemRequest,
        pinnedTls: PinnedTls?,
        defaultSuccessMode: String,
        connectTimeoutMs: Int,
        readTimeoutMs: Int,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        var conn: HttpURLConnection? = null
        var bytesWritten = 0L
        return try {
            val connection = URL(urlStr).openConnection(java.net.Proxy.NO_PROXY) as HttpURLConnection
            conn = connection
            if (pinnedTls != null && connection is HttpsURLConnection) {
                connection.sslSocketFactory = pinnedTls.socketFactory
                connection.hostnameVerifier = pinnedTls.hostnameVerifier
            }

            connection.requestMethod = "POST"
            connection.doOutput = true
            connection.doInput = true
            connection.useCaches = false
            connection.connectTimeout = connectTimeoutMs
            connection.readTimeout = readTimeoutMs

            // Exact PROTOCOL.md §4.5 & §5.1 headers
            connection.setRequestProperty("Authorization", "Bearer $token")
            connection.setRequestProperty("X-AirClip-From-Id", req.fromDeviceId)
            connection.setRequestProperty("X-AirClip-From-Name", urlEncodeHeader(req.fromDeviceName))
            connection.setRequestProperty("X-AirClip-To-Id", req.toDeviceId)
            connection.setRequestProperty("X-AirClip-Batch-Id", req.batchId)
            connection.setRequestProperty("X-AirClip-Batch-Index", req.batchIndex.toString())
            connection.setRequestProperty("X-AirClip-Batch-Total", req.batchTotal.toString())
            connection.setRequestProperty("X-AirClip-Kind", req.kind)
            connection.setRequestProperty("X-AirClip-Filename", urlEncodeHeader(req.filename))
            connection.setRequestProperty("X-AirClip-Mime", req.mimeType.ifBlank { "application/octet-stream" })
            connection.setRequestProperty("X-AirClip-Size", req.size.toString())
            connection.setRequestProperty("X-AirClip-Sync-Source", req.syncSource.ifBlank { "share" })
            connection.setRequestProperty("Content-Type", req.mimeType.ifBlank { "application/octet-stream" })

            // Zero-copy streaming mode: never buffer entire file in RAM!
            if (req.size >= 0L) {
                connection.setFixedLengthStreamingMode(req.size)
            } else {
                connection.setChunkedStreamingMode(STREAM_BUFFER_SIZE)
            }

            val buffer = ByteArray(STREAM_BUFFER_SIZE)
            streamProvider().use { rawIn ->
                val bufferedIn = if (rawIn is BufferedInputStream || rawIn is ByteArrayInputStream) {
                    rawIn
                } else {
                    BufferedInputStream(rawIn, STREAM_BUFFER_SIZE)
                }
                connection.outputStream.use { out ->
                    while (true) {
                        TransferTasks.get(req)?.await()
                        val read = bufferedIn.read(buffer)
                        if (read == -1) break
                        out.write(buffer, 0, read)
                        bytesWritten += read
                        onProgress(bytesWritten)
                    }
                    out.flush()
                }
            }

            val code = connection.responseCode
            val respBody = readResponseBody(connection)
            when (code) {
                200 -> {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val mode = json?.optString("mode", defaultSuccessMode).orEmpty().ifBlank { defaultSuccessMode }
                    val serverBytes = json?.optLong("bytes", bytesWritten) ?: bytesWritten
                    PushItemResult(
                        ok = true,
                        httpCode = code,
                        mode = mode,
                        bytesTransferred = if (serverBytes > 0) serverBytes else bytesWritten
                    )
                }
                202 -> {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val serverBytes = json?.optLong("bytes", bytesWritten) ?: bytesWritten
                    PushItemResult(
                        ok = true,
                        httpCode = code,
                        mode = "offline",
                        bytesTransferred = if (serverBytes > 0) serverBytes else bytesWritten
                    )
                }
                else -> {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    val rawErr = json?.optString("error", "").orEmpty().ifBlank { null }
                    val friendly = mapProtocolError(code, errCode, rawErr)
                    PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = bytesWritten,
                        errorCode = errCode,
                        errorMessage = friendly,
                        networkFailure = false
                    )
                }
            }
        } catch (e: Exception) {
            PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = bytesWritten,
                errorMessage = e.message ?: "网络连接中断",
                networkFailure = true
            )
        } finally {
            conn?.disconnect()
        }
    }

    private fun mapProtocolError(httpCode: Int, code: String?, rawErr: String?): String {
        return when {
            code == "TARGET_OFFLINE_TOO_LARGE" || httpCode == 409 ->
                "目标电脑离线，超过 50MB 的文件不暂存服务器"
            code == "TARGET_NOT_FOUND" || httpCode == 404 ->
                "目标设备未注册或不存在"
            code == "OFFLINE_QUOTA_FULL" || httpCode == 507 ->
                "服务器离线缓存池已满，请先让目标电脑上线清理"
            code == "RECEIVER_TIMEOUT" || httpCode == 504 ->
                "目标电脑响应超时（20秒内未拉取）"
            httpCode == 401 || httpCode == 403 ->
                "密钥鉴权失败，请重新核对 Token"
            !rawErr.isNullOrBlank() -> rawErr
            else -> "上传失败 (HTTP $httpCode)"
        }
    }

    private fun extractErrorMessage(body: String): String? {
        return runCatching {
            JSONObject(body).optString("error", "").ifBlank { null }
        }.getOrNull()
    }

    fun fetchPendingItems(
        config: AirClipConfig,
        timeoutMs: Int = 5000
    ): Result<List<TransferMeta>> {
        val base = config.normalizedServerUrl()
        if (base.isEmpty()) return Result.failure(IllegalStateException("未配置服务器地址"))
        if (config.token.isBlank()) return Result.failure(IllegalStateException("未配置集群密钥"))
        if (config.deviceId.isBlank()) return Result.failure(IllegalStateException("设备 ID 为空"))

        return try {
            val encodedId = URLEncoder.encode(config.deviceId, "UTF-8")
            val client = relayHttpClient.newBuilder()
                .connectTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .readTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS)
                .callTimeout(timeoutMs.toLong() + 1000L, TimeUnit.MILLISECONDS)
                .build()
            val req = Request.Builder()
                .url("$base/api/v1/relay/pending?device_id=$encodedId")
                .header("Authorization", "Bearer ${config.token}")
                .get()
                .build()
            client.newCall(req).execute().use { resp ->
                val code = resp.code
                val body = resp.body?.string().orEmpty()
                if (code == 200) {
                    val json = JSONObject(body)
                    val arr = json.optJSONArray("items") ?: JSONArray()
                    val items = mutableListOf<TransferMeta>()
                    for (i in 0 until arr.length()) {
                        val obj = arr.optJSONObject(i) ?: continue
                        val meta = TransferMeta.fromJson(obj)
                        if (meta.transferId.isNotBlank()) items.add(meta)
                    }
                    Result.success(items)
                } else if (code == 404) {
                    Result.success(emptyList())
                } else if (code == 401 || code == 403) {
                    Result.failure(IllegalStateException("鉴权失败 (HTTP $code)"))
                } else {
                    val msg = extractErrorMessage(body) ?: "查询离线条目失败 (HTTP $code)"
                    Result.failure(IllegalStateException(msg))
                }
            }
        } catch (e: Exception) {
            Result.failure(e)
        }
    }

    fun pullRelayItem(
        context: Context,
        prefs: AirClipPrefs,
        serverUrl: String,
        token: String,
        meta: TransferMeta,
        postNotification: Boolean = true
    ): Result<AirClipReceiverSink.ReceiveOutcome> {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty()) return Result.failure(IllegalStateException("未配置服务器地址"))
        if (token.isBlank()) return Result.failure(IllegalStateException("未配置集群密钥"))
        if(!Routes.accept(prefs.loadConfig(),meta.fromDeviceId,meta.batchId,meta.batchTotal,RELAY))return Result.failure(IllegalStateException("该设备已关闭公网中转"))
        val transferId = meta.transferId.trim()
        if (transferId.isEmpty()) return Result.failure(IllegalArgumentException("transfer_id 为空"))

        if (meta.relayVersion != 1) {
            return RelayReceiverV2.receive(context, prefs, base, token, meta, postNotification)
        }

        if (isTransferRecentlyCompleted(transferId)) {
            if (meta.mode.equals("offline", ignoreCase = true) || meta.mode.isBlank()) {
                ackRelayItem(base, token, transferId)
            }
            return Result.success(
                AirClipReceiverSink.ReceiveOutcome(
                    ok = true,
                    bytesReceived = 0L,
                    kind = meta.kind.ifBlank { "file" },
                    skipped = true
                )
            )
        }

        if (!inFlightPullIds.add(transferId)) {
            return Result.success(
                AirClipReceiverSink.ReceiveOutcome(
                    ok = true,
                    bytesReceived = 0L,
                    kind = meta.kind.ifBlank { "file" },
                    skipped = true
                )
            )
        }

        return try {
            val encodedTrId = URLEncoder.encode(transferId, "UTF-8")
            val req = Request.Builder()
                .url("$base/api/v1/relay/pull/$encodedTrId")
                .header("Authorization", "Bearer $token")
                .get()
                .build()
            relayHttpClient.newCall(req).execute().use { resp ->
                val code = resp.code
                if (code == 409 || code == 404) {
                    // Already being pulled by another connection or already ACKed & deleted.
                    resp.body?.close()
                    return Result.success(
                        AirClipReceiverSink.ReceiveOutcome(
                            ok = true,
                            bytesReceived = 0L,
                            kind = meta.kind.ifBlank { "file" },
                            skipped = true
                        )
                    )
                }
                if (code !in 200..299) {
                    val errBody = resp.body?.string().orEmpty()
                    val msg = extractErrorMessage(errBody) ?: "拉取失败 (HTTP $code)"
                    return Result.failure(IllegalStateException(msg))
                }

                val hdrFromId = resp.header("X-AirClip-From-Id")?.trim().orEmpty()
                val hdrFromName = urlDecodeHeader(resp.header("X-AirClip-From-Name")?.trim().orEmpty())
                val hdrBatchId = resp.header("X-AirClip-Batch-Id")?.trim().orEmpty()
                val hdrBatchIdx = resp.header("X-AirClip-Batch-Index")?.trim()?.toIntOrNull()
                val hdrBatchTotal = resp.header("X-AirClip-Batch-Total")?.trim()?.toIntOrNull()
                val hdrKind = resp.header("X-AirClip-Kind")?.trim().orEmpty()
                val hdrFilename = urlDecodeHeader(resp.header("X-AirClip-Filename")?.trim().orEmpty())
                val hdrMime = resp.header("X-AirClip-Mime")?.trim().orEmpty()
                    .ifBlank { resp.header("Content-Type")?.substringBefore(';')?.trim().orEmpty() }
                val hdrSize = resp.header("X-AirClip-Size")?.trim()?.toLongOrNull()
                val hdrSyncSource = resp.header("X-AirClip-Sync-Source")?.trim().orEmpty()

                val incoming = AirClipReceiverSink.IncomingMeta(
                    transferId = transferId,
                    batchId = hdrBatchId.ifBlank { meta.batchId },
                    batchIndex = hdrBatchIdx ?: meta.batchIndex,
                    batchTotal = (hdrBatchTotal ?: meta.batchTotal).coerceAtLeast(1),
                    fromDeviceId = hdrFromId.ifBlank { meta.fromDeviceId },
                    fromDeviceName = hdrFromName.ifBlank { meta.fromDeviceName },
                    kind = hdrKind.ifBlank { meta.kind },
                    filename = hdrFilename.ifBlank { meta.filename },
                    mimeType = hdrMime.ifBlank { meta.mimeType },
                    size = hdrSize ?: meta.size,
                    mode = meta.mode.ifBlank { "offline" },
                    syncSource = hdrSyncSource.ifBlank { meta.syncSource }
                )

                val bodyStream = resp.body?.byteStream()
                    ?: return Result.failure(IllegalStateException("拉取响应体为空"))
                val outcome = bodyStream.use { input ->
                    AirClipReceiverSink.receiveStream(
                        context = context,
                        prefs = prefs,
                        meta = incoming,
                        inputStream = input,
                        postNotification = postNotification
                    )
                }
                if (outcome.ok) {
                    markTransferCompleted(transferId)
                    Result.success(outcome)
                } else {
                    Result.failure(IllegalStateException(outcome.error ?: "写入本地失败"))
                }
            }
        } catch (e: Exception) {
            Result.failure(e)
        } finally {
            inFlightPullIds.remove(transferId)
        }
    }

    fun ackRelayItem(serverUrl: String, token: String, transferId: String): Boolean {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty() || token.isBlank() || transferId.isBlank()) return false
        return try {
            val encodedTrId = URLEncoder.encode(transferId, "UTF-8")
            val client = relayHttpClient.newBuilder()
                .connectTimeout(5, TimeUnit.SECONDS)
                .readTimeout(5, TimeUnit.SECONDS)
                .callTimeout(6, TimeUnit.SECONDS)
                .build()
            val req = Request.Builder()
                .url("$base/api/v1/relay/ack/$encodedTrId")
                .header("Authorization", "Bearer $token")
                .delete()
                .build()
            client.newCall(req).execute().use { resp ->
                resp.code in 200..299
            }
        } catch (_: Exception) {
            false
        }
    }

    /**
     * Industry-standard incremental clipboard coalescing for offline pending queues:
     *  - Keeps ALL files, images, videos, and explicit non-clipboard text shares intact.
     *  - Coalesces queued clipboard text items (kind=="text" && syncSource=="clipboard") so ONLY
     *    the single latest clipboard item is pulled; older superseded clipboard items are returned
     *    in the second list to be silently ACKed without replaying stale history.
     */
    fun coalescePendingItems(items: List<TransferMeta>): Pair<List<TransferMeta>, List<TransferMeta>> {
        if (items.size <= 1) return Pair(items, emptyList())

        var latestClipIdx = -1
        var latestClipCreatedAt = Long.MIN_VALUE
        for (i in items.indices) {
            val item = items[i]
            val isClipText = item.kind.equals("text", ignoreCase = true) &&
                item.syncSource.equals("clipboard", ignoreCase = true)
            if (isClipText) {
                if (latestClipIdx == -1 || item.createdAt >= latestClipCreatedAt) {
                    latestClipIdx = i
                    latestClipCreatedAt = item.createdAt
                }
            }
        }

        if (latestClipIdx == -1) return Pair(items, emptyList())

        val toPull = ArrayList<TransferMeta>(items.size)
        val staleClipboard = ArrayList<TransferMeta>()
        for (i in items.indices) {
            val item = items[i]
            val isClipText = item.kind.equals("text", ignoreCase = true) &&
                item.syncSource.equals("clipboard", ignoreCase = true)
            if (isClipText && i != latestClipIdx) {
                staleClipboard.add(item)
            } else {
                toPull.add(item)
            }
        }
        return Pair(toPull, staleClipboard)
    }

    fun pullPendingItems(
        context: Context,
        prefs: AirClipPrefs,
        postNotification: Boolean = true
    ): PullPendingSummary {
        val config = prefs.loadConfig()
        if (!config.effectiveVpsEnabled) {
            return PullPendingSummary(
                ok = true,
                pulledCount = 0,
                textCount = 0,
                fileCount = 0
            )
        }
        val base = config.normalizedServerUrl()
        if (base.isEmpty() || config.token.isBlank()) {
            return PullPendingSummary(
                ok = false,
                pulledCount = 0,
                textCount = 0,
                fileCount = 0,
                error = "未配置公网服务器"
            )
        }

        if (!pullPendingInProgress.compareAndSet(false, true)) {
            return PullPendingSummary(ok = true, pulledCount = 0, textCount = 0, fileCount = 0)
        }

        return try {
            val pendingRes = fetchPendingItems(config)
            if (pendingRes.isFailure) {
                return PullPendingSummary(
                    ok = false,
                    pulledCount = 0,
                    textCount = 0,
                    fileCount = 0,
                    error = pendingRes.exceptionOrNull()?.message ?: "拉取待收列表失败"
                )
            }

            val rawItems = pendingRes.getOrThrow().filter { Routes.canPull(config, it) }
            if (rawItems.isEmpty()) {
                return PullPendingSummary(ok = true, pulledCount = 0, textCount = 0, fileCount = 0)
            }

            val (items, staleClipboardItems) = coalescePendingItems(rawItems)
            for (stale in staleClipboardItems) {
                ackRelayItem(base, config.token, stale.transferId)
            }

            var pulled = 0
            var texts = 0
            var files = 0
            var lastText: String? = null
            var lastErr: String? = null

            for (item in items) {
                val res = pullRelayItem(
                    context = context,
                    prefs = prefs,
                    serverUrl = base,
                    token = config.token,
                    meta = item.copy(mode = item.mode.ifBlank { "offline" }),
                    postNotification = postNotification
                )
                if (res.isSuccess) {
                    val out = res.getOrThrow()
                    if (!out.skipped) {
                        pulled++
                        if (out.kind == "text") {
                            texts++
                            if (!out.textPreview.isNullOrBlank()) lastText = out.textPreview
                        } else {
                            files++
                        }
                        ackRelayItem(base, config.token, item.transferId)
                    }
                } else {
                    lastErr = res.exceptionOrNull()?.message
                }
            }

            PullPendingSummary(
                ok = pulled > 0 || lastErr == null,
                pulledCount = pulled,
                textCount = texts,
                fileCount = files,
                lastTextPreview = lastText,
                error = if (pulled == 0) lastErr else null
            )
        } finally {
            pullPendingInProgress.set(false)
        }
    }

    data class ClipboardPullHttpResult(
        val ok: Boolean,
        val kind: String = "empty", // "text" | "image" | "files" | "empty" | "error"
        val mimeType: String = "",
        val filename: String = "",
        val fromDeviceId: String = "",
        val fromDeviceName: String = "",
        val mode: String = "lan",
        val message: String? = null,
        val body: ByteArray = ByteArray(0),
        val targetOffline: Boolean = false,
        val error: String? = null
    )

    data class ServerConfigInfo(
        val ok: Boolean,
        val maxOfflineMb: Long = 50L,
        val minOfflineMb: Long = 50L,
        val ttlSeconds:Long=86400L,
        val maxOfflineTotalMb: Long = 200L,
        val error: String? = null
    ) {
        fun toMap(): Map<String, Any?> = mapOf(
            "ok" to ok,
            "max_offline_mb" to maxOfflineMb,
            "min_offline_mb" to minOfflineMb,
            "offline_ttl_seconds" to ttlSeconds,
            "max_offline_total_mb" to maxOfflineTotalMb,
            "error" to error
        )
    }

    fun getServerConfig(serverUrl: String, token: String, timeoutMs: Int = 6000): ServerConfigInfo {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty() || token.isBlank()) {
            return ServerConfigInfo(ok = false, error = "未配置公网服务器")
        }
        return try {
            val conn = (URL("$base/api/v1/server/config").openConnection(java.net.Proxy.NO_PROXY) as HttpURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = timeoutMs
                readTimeout = timeoutMs
                setRequestProperty("Authorization", "Bearer $token")
            }
            val code = conn.responseCode
            val raw = readResponseBody(conn)
            conn.disconnect()
            if (code in 200..299) {
                val obj = JSONObject(raw)
                ServerConfigInfo(
                    ok = true,
                    ttlSeconds=obj.optLong("offline_ttl_seconds",86400L),
                    maxOfflineMb = obj.optLong("max_offline_mb", 50L),
                    minOfflineMb = obj.optLong("min_offline_mb", 50L),
                    maxOfflineTotalMb = obj.optLong("max_offline_total_bytes", 200L * 1024L * 1024L) / (1024L * 1024L)
                )
            } else {
                ServerConfigInfo(ok = false, error = extractErrorMessage(raw) ?: "获取服务器配置失败 (HTTP $code)")
            }
        } catch (e: Exception) {
            ServerConfigInfo(ok = false, error = e.message ?: "连接服务器失败")
        }
    }

    fun updateServerConfig(serverUrl: String, token: String, maxOfflineMb: Long, timeoutMs: Int = 8000, ttl:Long=0L): ServerConfigInfo {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty() || token.isBlank()) {
            return ServerConfigInfo(ok = false, error = "未配置公网服务器")
        }
        if (maxOfflineMb < 50L) {
            return ServerConfigInfo(ok = false, error = "VPS 缓冲下限为 50 MB")
        }
        return try {
            val payload = JSONObject().apply { put("max_offline_mb", maxOfflineMb); if(ttl>0)put("offline_ttl_seconds",ttl) }.toString().toByteArray(Charsets.UTF_8)
            val conn = (URL("$base/api/v1/server/config").openConnection(java.net.Proxy.NO_PROXY) as HttpURLConnection).apply {
                requestMethod = "PUT"
                doOutput = true
                connectTimeout = timeoutMs
                readTimeout = timeoutMs
                setRequestProperty("Authorization", "Bearer $token")
                setRequestProperty("Content-Type", "application/json; charset=utf-8")
                setFixedLengthStreamingMode(payload.size)
            }
            conn.outputStream.use { it.write(payload) }
            val code = conn.responseCode
            val raw = readResponseBody(conn)
            conn.disconnect()
            if (code in 200..299) {
                val obj = JSONObject(raw)
                ServerConfigInfo(
                    ok = true,
                    ttlSeconds=obj.optLong("offline_ttl_seconds",86400L),
                    maxOfflineMb = obj.optLong("max_offline_mb", maxOfflineMb),
                    minOfflineMb = obj.optLong("min_offline_mb", 50L),
                    maxOfflineTotalMb = obj.optLong("max_offline_total_bytes", 200L * 1024L * 1024L) / (1024L * 1024L)
                )
            } else {
                ServerConfigInfo(ok = false, error = extractErrorMessage(raw) ?: "更新服务器缓冲失败 (HTTP $code)")
            }
        } catch (e: Exception) {
            ServerConfigInfo(ok = false, error = e.message ?: "连接服务器失败")
        }
    }

    fun pullClipboardLan(
        lanAddr: String,
        certFp: String,
        token: String,
        timeoutMs: Int = 8000,
        fromId: String = ""
    ): ClipboardPullHttpResult {
        var conn: HttpsURLConnection? = null
        return try {
            val pinned = createPinnedTls(certFp)
            conn = (URL("https://$lanAddr/api/v1/lan/clipboard").openConnection(java.net.Proxy.NO_PROXY) as HttpsURLConnection).apply {
                setRequestProperty("X-AirClip-From-Id",fromId)
                sslSocketFactory = pinned.socketFactory
                hostnameVerifier = pinned.hostnameVerifier
                requestMethod = "GET"
                connectTimeout = 2500
                readTimeout = timeoutMs
                setRequestProperty("Authorization", "Bearer $token")
            }
            val code = conn.responseCode
            if (code !in 200..299) {
                val raw = readResponseBody(conn)
                return ClipboardPullHttpResult(
                    ok = false,
                    mode = "lan",
                    error = extractErrorMessage(raw) ?: "局域网读取剪贴板失败 (HTTP $code)"
                )
            }
            val kind = conn.getHeaderField("X-AirClip-Kind")?.trim()?.lowercase().orEmpty().ifBlank { "empty" }
            val mime = conn.getHeaderField("X-AirClip-Mime")?.trim().orEmpty()
            val filename = urlDecodeHeader(conn.getHeaderField("X-AirClip-Filename").orEmpty())
            val msg = urlDecodeHeader(conn.getHeaderField("X-AirClip-Message").orEmpty()).ifBlank { null }
            val fromId = conn.getHeaderField("X-AirClip-From-Id")?.trim().orEmpty()
            val fromName = urlDecodeHeader(conn.getHeaderField("X-AirClip-From-Name").orEmpty())
            val body = conn.inputStream.use { it.readBytes() }
            ClipboardPullHttpResult(
                ok = true,
                kind = kind,
                mimeType = mime,
                filename = filename,
                fromDeviceId = fromId,
                fromDeviceName = fromName,
                mode = "lan",
                message = msg,
                body = body
            )
        } catch (e: Exception) {
            ClipboardPullHttpResult(
                ok = false,
                mode = "lan",
                error = e.message ?: "局域网连接失败"
            )
        } finally {
            conn?.disconnect()
        }
    }

    fun pullClipboardRelay(
        serverUrl: String,
        token: String,
        fromDeviceId: String,
        toDeviceId: String,
        allowContent: Boolean,
        timeoutMs: Int = 12000
    ): ClipboardPullHttpResult {
        val base = serverUrl.trim().trimEnd('/')
        if (base.isEmpty() || token.isBlank()) {
            return ClipboardPullHttpResult(ok = false, mode = "stream", error = "未配置公网服务器")
        }
        var conn: HttpURLConnection? = null
        return try {
            val payload = JSONObject().apply {
                put("from_device_id", fromDeviceId)
                put("to_device_id", toDeviceId)
            }.toString().toByteArray(Charsets.UTF_8)
            conn = (URL("$base/api/v1/clipboard/pull").openConnection(java.net.Proxy.NO_PROXY) as HttpURLConnection).apply {
                requestMethod = "POST"
                doOutput = true
                connectTimeout = 5000
                readTimeout = timeoutMs
                setRequestProperty("Authorization", "Bearer $token")
                setRequestProperty("Content-Type", "application/json; charset=utf-8")
                setFixedLengthStreamingMode(payload.size)
            }
            conn.outputStream.use { it.write(payload) }
            val code = conn.responseCode
            if (code !in 200..299) {
                val raw = readResponseBody(conn)
                val errCode = runCatching { JSONObject(raw).optString("code", "") }.getOrDefault("")
                return ClipboardPullHttpResult(
                    ok = false,
                    mode = "stream",
                    targetOffline = code == 409 && errCode == "TARGET_OFFLINE",
                    error = extractErrorMessage(raw) ?: "拉取电脑剪贴板失败 (HTTP $code)"
                )
            }
            val kind = conn.getHeaderField("X-AirClip-Kind")?.trim()?.lowercase().orEmpty().ifBlank { "empty" }
            val mime = conn.getHeaderField("X-AirClip-Mime")?.trim().orEmpty()
            val filename = urlDecodeHeader(conn.getHeaderField("X-AirClip-Filename").orEmpty())
            val msg = urlDecodeHeader(conn.getHeaderField("X-AirClip-Message").orEmpty()).ifBlank { null }
            val fromId = conn.getHeaderField("X-AirClip-From-Id")?.trim().orEmpty()
            val fromName = urlDecodeHeader(conn.getHeaderField("X-AirClip-From-Name").orEmpty())
            if (!allowContent && kind != "queued") {
                return ClipboardPullHttpResult(ok = false, mode = "stream", error = "已关闭公网中转，请通过直连发送剪贴板内容")
            }
            val body = if (allowContent) conn.inputStream.use { it.readBytes() } else ByteArray(0)
            ClipboardPullHttpResult(
                ok = true,
                kind = kind,
                mimeType = mime,
                filename = filename,
                fromDeviceId = fromId,
                fromDeviceName = fromName,
                mode = "stream",
                message = msg,
                body = body
            )
        } catch (e: Exception) {
            ClipboardPullHttpResult(
                ok = false,
                mode = "stream",
                error = e.message ?: "请求服务器失败"
            )
        } finally {
            conn?.disconnect()
        }
    }

    private fun readResponseBody(conn: HttpURLConnection): String {
        val stream = try {
            if (conn.responseCode in 200..299) conn.inputStream else conn.errorStream
        } catch (_: Exception) {
            conn.errorStream
        } ?: return ""
        return stream.bufferedReader(Charsets.UTF_8).use { it.readText() }
    }
}
