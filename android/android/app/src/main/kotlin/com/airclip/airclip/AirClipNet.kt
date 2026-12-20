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
    val receiptVersion: Int = 0,
    val resumeVersion: Int = 0,
    val gapVersion: Int = 0,
    val clipboardPullSupported: Boolean? = null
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
    val syncSource: String = "share", // "share" | "clipboard"
    val receiptSha256: String = "", // negotiated LAN files only
    val gapId: String = "", // transient: never persisted in the outbox
    val previousGap: String = ""
) {
    internal var restartAfter = ""
    internal var checkGap: (() -> Unit)? = null
    internal var requireGap = false
    internal var observeReceipt: ((String) -> Unit)? = null
}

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
    val relayResumeId: String? = null,
    val verifiedLanAddr: String? = null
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
                        }
                    }
                }
            }
        } catch (_: Exception) {
        }
        return result.sortedWith(
            compareByDescending<String> { it.startsWith("192.168.") }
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
                    Result.success(Pair(DeviceInfo.serverDevices(arr), elapsedMs))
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

        return firstSuccessfulLanProbe(uniqueAddrs, timeoutMs) { addr ->
            probeSingleLanAddress(addr, pinned, token, expectedDeviceId, timeoutMs)
        }
    }

    internal fun firstSuccessfulLanProbe(
        uniqueAddrs: List<String>,
        timeoutMs: Int,
        probe: (String) -> LanProbeResult?
    ): LanProbeResult? {
        if (uniqueAddrs.isEmpty()) return null
        val poolSize = uniqueAddrs.size.coerceAtMost(8)
        val executor = Executors.newFixedThreadPool(poolSize)
        val completion = ExecutorCompletionService<LanProbeResult?>(executor)
        try {
            val futures = uniqueAddrs.map { addr -> completion.submit(Callable { probe(addr) }) }

            val deadlineNanos = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs.toLong() + 180L)
            repeat(futures.size) {
                val remainingMs = TimeUnit.NANOSECONDS.toMillis(deadlineNanos - System.nanoTime())
                if (remainingMs <= 0L) return null
                val done = completion.poll(remainingMs, TimeUnit.MILLISECONDS) ?: return null
                val result = try {
                    done.get()
                } catch (_: Exception) {
                    null
                }
                if (result != null) {
                    futures.forEach { it.cancel(true) }
                    return result
                }
            }
            return null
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
                instanceFollowRedirects = false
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
                name = json.optString("name", ""),
                receiptVersion = when (json.opt("receipt_version")) {
                    null -> 0
                    1, 1L -> 1
                    else -> -1 // malformed or unsupported: never silently downgrade
                },
                resumeVersion = when (json.opt("resume_version")) { 1, 1L -> 1; else -> 0 },
                gapVersion = when (json.opt("gap_version")) { 1, 1L -> 1; else -> 0 },
                clipboardPullSupported = (json.opt("clipboard_pull_supported") as? Boolean)
                    ?.takeIf { expectedDeviceId == devId && devId.isNotBlank() }
            )
        } catch (_: Exception) {
            null
        } finally {
            conn?.disconnect()
        }
    }

    // Each discovery nonce has one accumulator. After a certificate conflict,
    // even a subsequent matching reply cannot restore that ID in this round.
    internal class DiscoveryRound {
        private val rows = linkedMapOf<String, DeviceInfo>()
        private val conflicts = mutableSetOf<String>()

        fun add(peer: DeviceInfo) {
            val id = peer.deviceId
            if (id in conflicts) return
            val old = rows[id]
            if (old != null && !old.lanCertFp.equals(peer.lanCertFp, true)) {
                conflicts.add(id)
                rows.remove(id)
                return
            }
            rows[id] = if (old == null) peer else peer.copy(
                platform = peer.platform.ifBlank { old.platform },
                lanAddrs = (old.lanAddrs + peer.lanAddrs).distinct()
            )
        }

        fun devices() = rows.values.toList()
    }

    fun discoverLanViaUdp(token: String, timeoutMs: Int = 650): List<DeviceInfo> {
        if (token.isBlank()) return emptyList()
        val nonce = randomHex(16)
        val mac = hmacSha256Hex(token, "discover:$nonce")
        val packetText = "AIRCLIP_DISCOVER_V1:$nonce:$mac"
        val packetBytes = packetText.toByteArray(Charsets.UTF_8)

        val discovered = DiscoveryRound()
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

            val deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs.toLong())
            val recvBuf = ByteArray(4096)
            while (!Thread.currentThread().isInterrupted && deadline - System.nanoTime() > 0L) {
                val remaining = TimeUnit.NANOSECONDS.toMillis(deadline - System.nanoTime()).toInt().coerceAtLeast(1)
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
                if (senderIp.isEmpty() || lanPort !in 1..65535) continue
                val lanAddr = "$senderIp:$lanPort"
                discovered.add(DeviceInfo(
                    deviceId = deviceId,
                    name = json.optString("name", "局域网设备").ifBlank { "局域网设备" },
                    platform = DeviceInfo.advertisedPlatform(json),
                    online = true,
                    lanAddrs = listOf(lanAddr),
                    lanCertFp = lanCertFp,
                    lastSeen = System.currentTimeMillis() / 1000L
                ))
            }
        } catch (_: Exception) {
        } finally {
            socket?.close()
        }
        return discovered.devices()
    }

    private fun collectBroadcastAddresses(): List<InetAddress> {
        val result = LinkedHashSet<InetAddress>()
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
                        result.add(bcast)
                    }
                }
            }
        } catch (_: Exception) {
        }
        return result.toList()
    }

    fun probeAndRefreshAll(prefs: AirClipPrefs): RefreshSummary {
        val (config, cached) = synchronized(Routes) { prefs.loadConfig() to prefs.getCachedDevices() }
        val cachedById = cached.groupBy { it.deviceId }.mapValues { (_, entries) ->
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
                    mergedById[d.deviceId] = d.copy(
                        platform = DeviceInfo.resolvePlatform(d.platform, prev),
                        lanAddrs = mergedAddrs, lanCertFp = fp
                    )
                }
            } else {
                vpsError = when (val failure = regResult.exceptionOrNull()) {
                    is java.io.IOException -> "服务器不可达"
                    is IllegalStateException -> if (failure.message?.startsWith("鉴权失败 (HTTP ") == true)
                        "服务器认证失败" else "设备名单获取失败"
                    else -> "设备名单获取失败"
                }
            }
        } else {
            // Pure-LAN mode or VPS toggle disabled: not an error
            vpsError = null
        }

        // 2. Always include cached remote devices if VPS was skipped or failed so offline LAN still works
        if (!vpsReachable) {
            for (d in cachedById.values) {
                if (d.deviceId != config.deviceId) {
                    mergedById[d.deviceId] = d.copy(online = false, publicOnline = null, lanReachable = false, bestLanAddr = "")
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
            val current = mergedById[u.deviceId]
            val existing = current ?: cachedById[u.deviceId]
            val sameIdentity = current?.lanCertFp.isNullOrBlank() || current?.lanCertFp == u.lanCertFp
            mergedById[u.deviceId] = u.mergeUdp(existing).copy(
                publicOnline = if (sameIdentity) current?.publicOnline else null
            )
        }

        // 4. Even peers with LAN file transfer disabled can exchange settings.
        val probedDevices = mergedById.values.map { dev ->
            if (!useLan || prefs.isRemoved(dev.deviceId)) {
                dev.copy(
                    lanReachable = false,
                    lanLatencyMs = -1L,
                    bestLanAddr = "",
                    lanProbeFailed = false,
                    clipboardPullSupported = null
                )
            } else {
                val manual = config.manual(dev.deviceId)
                val candidateAddrs = dev.lanAddrs - manual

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

                val result = if (lanProbe == null && manual.isNotBlank()) {
                    probeLanAddresses(listOf(manual), dev.lanCertFp, config.token, dev.deviceId, config.lanProbeTimeoutMs)
                } else lanProbe
                if (result != null && result.deviceId == dev.deviceId) {
                    dev.copy(
                        online = true,
                        lastSeen = System.currentTimeMillis() / 1000L,
                        lanReachable = true,
                        lanLatencyMs = result.latencyMs,
                        lanAddrs = dev.lanAddrs.sortedByDescending { it == result.addr },
                        bestLanAddr = result.addr,
                        lanProbeFailed = false,
                        clipboardPullSupported = result.clipboardPullSupported
                    )
                } else {
                    dev.copy(
                        online = if (vpsReachable) dev.online else false,
                        lanReachable = false,
                        lanLatencyMs = -1L,
                        bestLanAddr = "",
                        clipboardPullSupported = null,
                        lanProbeFailed = dev.lanCertFp.length == 64 && config.token.isNotBlank() &&
                            (candidateAddrs.any { it.isNotBlank() } || manual.isNotBlank())
                    )
                }
            }
        }

        // A signed discovery reply is evidence of prior contact even if the subsequent ping failed.
        val discovered = udpDevices.mapTo(mutableSetOf()) { it.deviceId }
        val accepted = prefs.saveCachedDevices(probedDevices, config.connectionEpoch, config.deviceRevision, discovered)
        if (accepted) {
            prefs.candidates(probedDevices, config).filter { it.lanReachable }.forEach {
                Routes.syncLan(prefs, it, it.bestLanAddr, config.connectionEpoch)
            }
        }

        // Include previously visible peers omitted by this roster, without treating them as online.
        val choices = prefs.targetChoices()
        val candidates = choices.devices
        if (!accepted || choices.config.connectionEpoch != config.connectionEpoch ||
            choices.config.deviceRevision != config.deviceRevision) {
            return RefreshSummary(false, -1L, null, 0, candidates)
        }

        return RefreshSummary(
            vpsReachable = vpsReachable,
            vpsLatencyMs = vpsLatency,
            vpsError = vpsError,
            udpDiscoveredCount = candidates.count { it.deviceId in discovered },
            devices = candidates
        )
    }

    internal fun lanReceiptBody(lanAddr: String, certFp: String, token: String, req: PushItemRequest): String = runCatching {
        val request = LanReceiptQuery.request(lanAddr, token, req)
        val client = getLanHttp1Client(certFp).forSend().newBuilder().callTimeout(5, TimeUnit.SECONDS).build()
        client.newCall(request).execute().use { LanReceiptQuery.read(it) }
    }.getOrDefault("")

    fun queryLanReceipt(lanAddr: String, certFp: String, token: String, req: PushItemRequest): Boolean =
        LanReceiptQuery.delivered(lanReceiptBody(lanAddr, certFp, token, req), req)

    fun queryLanPartial(lanAddr: String, certFp: String, token: String, req: PushItemRequest): LanPartial? =
        LanReceiptQuery.partial(lanReceiptBody(lanAddr, certFp, token, req), req)

    fun resumeLanMultipart(lanAddr: String, certFp: String, token: String, req: PushItemRequest,
                           chunkReader: RandomAccessChunkReader, enabled: () -> Boolean = { true },
                           onProgress: (Long) -> Unit = {}): PushItemResult =
        LanResumeSender.resume(lanAddr, certFp, token, req, chunkReader, enabled, onProgress)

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
            client = lanClient.forSend(),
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
        onProgress: (bytesSent: Long) -> Unit,
        rediscover: (() -> List<DeviceInfo>)? = null,
        enabled: () -> Boolean = { true }
    ): PushItemResult {
        if (!shouldUseLanMultipart(req.size, req.kind)) {
            return streamPushLan(lanAddr, certFp, token, req, fallbackStreamProvider, onProgress)
        }
        val cleanAddr = lanAddr.removePrefix("https://").removePrefix("http://").trimEnd('/')
        val baseUrl = "https://$cleanAddr"
        val lanClient = try {
            getLanHttp1Client(certFp).forSend()
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "TLS 证书指纹无效",
                networkFailure = false
            )
        }

        val task = TransferTasks.get(req)
        val negotiate = rediscover != null && req.receiptSha256.isNotEmpty()
        val reconnectable = if (negotiate) {
            val probe = if (enabled() && LanPutReconnect.local(cleanAddr))
                probeLanAddresses(listOf(cleanAddr), certFp, token, req.toDeviceId, 2000) else null
            if (probe == null || probe.deviceId != req.toDeviceId || probe.receiptVersion != 1 ||
                ((req.requireGap || req.gapId.isNotEmpty() || req.previousGap.isNotEmpty()) && probe.gapVersion != 1)) {
                return LanReceiptQuery.unknown(-1, 0)
            }
            probe.resumeVersion == 1
        } else false
        val proposedChunkSize = LAN_MULTIPART_CHUNK_SIZE
        val proposedChunkCount = ((req.size + proposedChunkSize - 1L) / proposedChunkSize).toInt().coerceAtLeast(1)

        // Step 1: POST /api/v1/lan/multipart/init
        val initReqBuilder = Request.Builder()
            .url("$baseUrl/api/v1/lan/multipart/init")
            .post(EmptySendBody)
        applyAirClipHeaders(initReqBuilder, token, req)
        LanGapSender.headers(initReqBuilder, req)
        initReqBuilder.header("X-AirClip-Chunk-Size", proposedChunkSize.toString())
        initReqBuilder.header("X-AirClip-Chunk-Count", proposedChunkCount.toString())

        val (transferId, chunkSize, chunkCount) = try {
            task?.await(enabled)
            check(enabled())
            req.checkGap?.invoke()
            lanClient.newCall(initReqBuilder.build()).useForSend(task) { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code == 404 && req.receiptSha256.isEmpty()) {
                    // Older peer: no session or payload yet. Never fall back after a successful init.
                    task?.await()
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
                        networkFailure = false
                    )
                }
                val json = JSONObject(respBody)
                val transferId = (json.opt("transfer_id") as? String).orEmpty().trim()
                check(json.optBoolean("ok") && transferId.isNotEmpty() && transferId != "." && transferId != "..") {
                    "局域网分片会话无效"
                }
                val chunkSize = json.getInt("chunk_size")
                check(chunkSize in 262_144..16 * 1024 * 1024) { "局域网分片大小无效" }
                val expected = (req.size - 1L) / chunkSize + 1L
                check(expected == json.getLong("chunk_count") && expected <= Int.MAX_VALUE) { "局域网分片数量无效" }
                Triple(transferId, chunkSize, expected.toInt())
            }
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = e.message ?: "初始化局域网并发分片失败",
                networkFailure = false
            )
        }

        // Step 2: 4~6 independent HTTP/1.1 TLS workers reading chunks via thread-safe FileChannel pread
        val encodedTrId = URLEncoder.encode(transferId, "UTF-8")
        val workerCount = computeEffectiveLanMultipartWorkers(req.size, chunkCount)
        val nextChunk = AtomicInteger(0)
        val bytesSent = AtomicLong(0L)
        val abortFailure = AtomicReference<PushItemResult?>(null)
        val calls = ConcurrentHashMap.newKeySet<okhttp3.Call>()
        fun checkpoint() {
            check(abortFailure.get() == null && !Thread.currentThread().isInterrupted) { "分片上传已停止" }
            task?.await { abortFailure.get() == null && enabled() }
            check(enabled())
        }
        val recovery = if (reconnectable && rediscover != null) try {
            LanPutReconnect.create(cleanAddr, req, certFp, token, transferId, chunkSize, chunkCount, rediscover,
                guard = {
                    check(enabled() && abortFailure.get() == null)
                    if (task != null) check(task === TransferTasks.get(req) && task.sending && task.state == "running" &&
                        !task.heldForRemoval && task.remote == "running")
                }, moved = { next ->
                    task?.connectLan(lanClient, "https://$next/api/v1/lan/control", token, req, enabled)
                })
        } catch (_: Exception) { return LanReceiptQuery.unknown(-1, 0) } else null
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
                            checkpoint()
                            val chunkBytes = chunkReader.readChunk(offset, len)
                            check(chunkBytes.size == len) { "局域网分片读取长度异常" }
                            val chunkRes = uploadSingleLanMultipartChunk(
                                lanClient, baseUrl, encodedTrId, token, idx, chunkBytes, bytesSent,
                                calls, ::checkpoint, revalidate = {
                                    // The supplied reader also enforces the live LAN route permission.
                                    // Never replay a changed source at an already assigned index.
                                    check(chunkBytes.contentEquals(chunkReader.readChunk(offset, len))) { "发送文件已更改" }
                                }, recovery = recovery, owner = task, onProgress = onProgress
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
                                networkFailure = false
                            )
                        )
                    } finally {
                        workersDone.countDown()
                    }
                }
            }
            // A stalled socket cannot observe a cancelled task from writeTo alone.
            while (!workersDone.await(150, TimeUnit.MILLISECONDS)) {
                if (task?.active == false || task?.expiredSend == true || abortFailure.get() != null) calls.forEach { it.cancel() }
            }
        } finally {
            calls.forEach { it.cancel() }
            workerPool.shutdownNow()
        }

        abortFailure.get()?.let { return it }

        // Step 3: POST /api/v1/lan/multipart/{transfer_id}/complete
        return try {
            checkpoint()
            val completeReq = Request.Builder()
                .url("${recovery?.baseUrl ?: baseUrl}/api/v1/lan/multipart/$encodedTrId/complete")
                .header("Authorization", "Bearer $token")
                .post(EmptySendBody)
                .build()
            lanClient.newCall(completeReq).useForSend(task) { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code in 200..299) {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    if (code != 200 || !LanReceiptQuery.ack(respBody, req.size)) return LanReceiptQuery.unknown(code, bytesSent.get())
                    val serverBytes = json?.optLong("bytes", req.size) ?: req.size
                    PushItemResult(
                        ok = true,
                        httpCode = code,
                        mode = "lan",
                        bytesTransferred = if (serverBytes > 0L) serverBytes else req.size,
                        verifiedLanAddr = recovery?.address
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
                        networkFailure = false
                    )
                }
            }
        } catch (e: Exception) {
            PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = bytesSent.get(),
                errorMessage = "局域网提交回执不明，请核对接收结果，未自动重投",
                verifiedLanAddr = recovery?.address,
                networkFailure = false
            )
        }
    }

    internal fun uploadSingleLanMultipartChunk(
        client: OkHttpClient,
        baseUrl: String,
        encodedTransferId: String,
        token: String,
        chunkIndex: Int,
        chunkBytes: ByteArray,
        bytesSent: AtomicLong,
        calls: MutableSet<okhttp3.Call>,
        checkpoint: () -> Unit,
        revalidate: () -> Unit,
        recovery: LanPutReconnect? = null,
        owner: TransferTasks.Job? = null,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        // Only this exact PUT may be replayed. Retries reuse the original bytes,
        // session ID and authorization. Only a verified peer may change address.
        var reported = 0
        val body = object : RequestBody() {
            override fun contentType() = octetStreamMediaType
            override fun contentLength() = chunkBytes.size.toLong()
            override fun isOneShot() = true
            override fun writeTo(sink: BufferedSink) {
                var off = 0
                while (off < chunkBytes.size) {
                    checkpoint()
                    val step = minOf(LAN_STREAM_BUFFER_SIZE, chunkBytes.size - off)
                    sink.write(chunkBytes, off, step)
                    off += step
                    if (off > reported) {
                        val total = bytesSent.addAndGet((off - reported).toLong())
                        reported = off
                        onProgress(total)
                    }
                }
                sink.flush()
            }
        }
        val started = System.nanoTime()
        fun elapsedMs() = (System.nanoTime() - started) / 1_000_000L
        var attempt = 0
        while (true) {
            checkpoint()
            if (attempt > 0) {
                revalidate()
                if (recovery != null) {
                    while (true) {
                        val received = recovery.received(chunkIndex, ::elapsedMs)
                        if (received == true) {
                            checkpoint()
                            if (reported < chunkBytes.size) onProgress(bytesSent.addAndGet((chunkBytes.size - reported).toLong()))
                            return PushItemResult(true, 200, "lan", body.contentLength())
                        }
                        if (received == false) {
                            // The source may have changed during address discovery or the receipt read.
                            revalidate()
                            break
                        }
                        var wait = lanRetryDelay(attempt++, elapsedMs()) ?: throw IOException("局域网分片恢复超时")
                        while (wait > 0) {
                            checkpoint()
                            val step = minOf(wait, 100L)
                            Thread.sleep(step)
                            wait -= step
                        }
                        revalidate()
                    }
                }
                if (elapsedMs() >= 90_000L) throw IOException("局域网分片恢复超时")
            }
            val request = Request.Builder()
                .url("${recovery?.baseUrl ?: baseUrl}/api/v1/lan/multipart/$encodedTransferId/$chunkIndex")
                .header("Authorization", "Bearer $token")
                .put(body).build()
            val call = client.newCall(request)
            if (attempt > 0 && recovery != null) {
                val remainingBudget = 90_000L - elapsedMs()
                check(remainingBudget > 0)
                call.timeout().timeout(remainingBudget, TimeUnit.MILLISECONDS)
            }
            calls.add(call)
            try {
                checkpoint()
                call.useForSend(owner) { resp ->
                    if (!resp.isSuccessful) {
                        // Even a truncated error body must not turn a rejection into a retry.
                        val json = runCatching { JSONObject(resp.peekBody(65536).string()) }.getOrNull()
                        val code = json?.optString("code")?.ifBlank { null }
                        return PushItemResult(false, resp.code, "failed", bytesSent.get(), code,
                            mapProtocolError(resp.code, code, json?.optString("error")))
                    }
                    check(LanReceiptQuery.chunkAck(LanReceiptQuery.read(resp), chunkIndex, body.contentLength())) {
                        "局域网分片回执不匹配"
                    }
                    return PushItemResult(true, resp.code, "lan", body.contentLength())
                }
            } catch (e: IOException) {
                val disconnected = e is java.net.SocketException || e is java.net.SocketTimeoutException ||
                    e is java.io.EOFException || e.cause is java.io.EOFException ||
                    (e is java.net.ProtocolException && e.message == "unexpected end of stream")
                // Some JDK/Android TLS stacks wrap a post-handshake reset as SSLException.
                // Never treat a certificate, protocol or handshake failure as a short outage.
                val wrappedReset = recovery != null && e.javaClass == javax.net.ssl.SSLException::class.java &&
                    (e.cause is java.net.SocketException || e.cause is java.io.EOFException)
                if ((!wrappedReset && (!disconnected || e is javax.net.ssl.SSLException)) || call.isCanceled() ||
                    lanRetryDelay(attempt, elapsedMs()) == null) throw e
            } finally {
                calls.remove(call)
            }
            var remaining = lanRetryDelay(attempt++, elapsedMs()) ?: throw IOException("局域网分片恢复超时")
            while (remaining > 0) {
                checkpoint()
                val slice = minOf(remaining, 100L)
                Thread.sleep(slice)
                remaining -= slice
            }
        }
    }

    private val sendClient by lazy { relayHttpClient.forSend() }
    private val chunkClient by lazy { multipartHttp1Client.forSend() }

    /** Always negotiate online files, including a single block or a single worker. */
    internal fun streamPushRelaySmart(
        serverUrl: String,
        token: String,
        req: PushItemRequest,
        streamProvider: () -> InputStream,
        maxWorkers: Int = MULTIPART_DEFAULT_WORKERS,
        enabled: () -> Boolean = { true },
        resumeId: String? = null,
        consent: SendWindow? = null,
        cleanupAllowed: () -> Boolean = enabled,
        onProgress: (bytesSent: Long) -> Unit
    ): PushItemResult {
        val base = serverUrl.trim().trimEnd('/')
        val task = TransferTasks.get(req)
        fun current() = enabled() && task?.active != false && consent?.permits(req) != false
        if (base.isEmpty() || !current() || (resumeId == null && consent?.claim(req) == false)) {
            return PushItemResult(false, -1, "failed", 0, errorMessage = "发送授权已失效")
        }
        val permit = try {
            if (resumeId != null) null else consent?.takePermit(req, ::current)
                ?: RelayPermit.request(sendClient, base, token, req, consent?.option == SendOption.STORAGE, ::current)
        } catch (_: RelayPermit.Offline) {
            return PushItemResult(false, 409, "failed", 0, "PREFLIGHT_OFFLINE", "目标设备已离线，未上传")
        } catch (_: Exception) {
            return PushItemResult(false, -1, "failed", 0, "PERMIT_REQUIRED", "中转预检失败，未上传。请检查授权和服务器版本")
        }
        if (resumeId != null || (req.size > 0 && !req.kind.equals("text", true))) {
            RelayV2Sender(base, token, req, streamProvider, maxWorkers, ::current, onProgress,
                task, sendClient, chunkClient, cleanupAllowed = cleanupAllowed).send(resumeId, permit)?.let { return it }
        }
        if (permit == null || !current()) return PushItemResult(false, -1, "failed", 0, errorMessage = "中转授权已失效")
        return if (shouldUseMultipart(req.size, maxWorkers, req.kind)) {
            streamPushRelayMultipartLegacy(base, token, req, streamProvider, maxWorkers, permit, onProgress)
        } else {
            streamPushOkHttp(sendClient, "$base/api/v1/relay/push", token, req, "stream", STREAM_BUFFER_SIZE,
                streamProvider, onProgress, permit)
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
        maxWorkers: Int,
        permit: RelayPermit,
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


        val initialChunkSize = MULTIPART_CHUNK_SIZE
        val initialChunkCount = ((req.size + initialChunkSize - 1L) / initialChunkSize).toInt().coerceAtLeast(1)

        // Step 1: POST /api/v1/relay/multipart/init (handles 409 TARGET_OFFLINE_TOO_LARGE before reading 1 byte!)
        val initReqBuilder = Request.Builder()
            .url("$base/api/v1/relay/multipart/init")
            .post(EmptySendBody)
        applyAirClipHeaders(initReqBuilder, token, req)
        initReqBuilder.header("X-AirClip-Chunk-Size", initialChunkSize.toString())
        initReqBuilder.header("X-AirClip-Chunk-Count", initialChunkCount.toString())

        val transferId: String
        val initMode: String
        val chunkSize: Int
        val chunkCount: Int
        try {
            permit.attach(initReqBuilder)
            sendClient.newCall(initReqBuilder.build()).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                if (code !in 200..299) {
                    val json = runCatching { JSONObject(respBody) }.getOrNull()
                    val errCode = json?.optString("code", "").orEmpty().ifBlank { null }
                    return PushItemResult(
                        ok = false,
                        httpCode = code,
                        mode = "failed",
                        bytesTransferred = 0L,
                        errorCode = errCode,
                        errorMessage = mapProtocolError(code, errCode, null),
                        networkFailure = false
                    )
                }
                val json = JSONObject(respBody)
                transferId = json.optString("transfer_id", "").trim()
                initMode = json.getString("mode")
                chunkSize = json.getInt("chunk_size")
                chunkCount = json.getInt("chunk_count")
                check(code == 200 && json.opt("ok") == true && transferId.matches(Regex("[a-zA-Z0-9_-]+")) &&
                    (initMode == "stream" || (permit.storage && initMode == "offline")) &&
                    chunkSize in 65536..2097152 && chunkCount.toLong() == (req.size - 1) / chunkSize + 1) {
                    "分片初始化回执不明，已停止发送"
                }
                permit.verify()
            }
        } catch (e: Exception) {
            return PushItemResult(
                ok = false,
                httpCode = -1,
                mode = "failed",
                bytesTransferred = 0L,
                errorMessage = "分片初始化未确认，未自动重投",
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
                            chunkBytes = job.bytes,
                            permit = permit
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
            permit.verify()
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
                        permit.verify()
                        val n = bufferedIn.read(buf, offset, chunkSize - offset)
                        if (n == -1) break
                        offset += n
                    }
                    if (offset == 0) break
                    val payload = if (offset == chunkSize) buf else buf.copyOf(offset)
                    val chunkIndex = producedChunks
                    producedChunks += 1
                    totalBytesRead += offset

                    if (chunkIndex >= chunkCount || totalBytesRead > req.size) {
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
                while (workersDone.count > 0 && !queue.offer(poison, 200, TimeUnit.MILLISECONDS)) {
                    // Never discard a previous worker's stop marker.
                }
            }
            runCatching { workersDone.await(180, TimeUnit.SECONDS) }
            workerPool.shutdownNow()
        }

        abortFailure.get()?.let { return it }

        if (producedChunks != chunkCount || totalBytesRead != req.size || bytesAcked.get() != req.size) {
            return PushItemResult(false, -1, "failed", bytesAcked.get(), errorMessage = "文件大小变化，已停止发送")
        }

        // Step 3: POST /api/v1/relay/multipart/{transfer_id}/complete
        return try {
            TransferTasks.get(req)?.await()
            val completeReq = Request.Builder()
                .url("$base/api/v1/relay/multipart/$encodedTrId/complete")
                .header("Authorization", "Bearer $token")
                .post(EmptySendBody)
                .build()
            permit.verify()
            sendClient.newCall(completeReq).execute().use { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                when (code) {
                    200, 202 -> relayReceipt(code, respBody, totalBytesRead, permit.storage, transferId)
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
        chunkBytes: ByteArray,
        permit: RelayPermit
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
                permit.verify()
                chunkClient.newCall(req).execute().use { resp ->
                    val code = resp.code
                    val body = resp.body?.string().orEmpty()
                    if (code in 200..299) {
                        val ack = runCatching { JSONObject(body) }.getOrNull()
                        if (code != 200 || ack?.opt("ok") != true || ack.optInt("chunk_index", -1) != chunkIndex ||
                            ack.optInt("bytes", -1) != chunkBytes.size) {
                            return PushItemResult(false, code, "failed", 0, errorMessage = "分片回执不明，已停止发送")
                        }
                        return PushItemResult(true, code, "stream", chunkBytes.size.toLong())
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
        if (req.receiptSha256.isNotEmpty()) LanReceiptQuery.headers(builder, req)
    }


    private fun streamPushOkHttp(
        client: OkHttpClient,
        urlStr: String,
        token: String,
        req: PushItemRequest,
        defaultSuccessMode: String,
        bufferSize: Int,
        streamProvider: () -> InputStream,
        onProgress: (bytesSent: Long) -> Unit,
        permit: RelayPermit? = null
    ): PushItemResult {
        val started = java.util.concurrent.atomic.AtomicBoolean()
        val bytesWritten = AtomicLong(0L)
        val mime = req.mimeType.ifBlank { "application/octet-stream" }
        val mediaType = runCatching { mime.toMediaType() }.getOrDefault(octetStreamMediaType)

        val body = object : RequestBody() {
            override fun contentType() = mediaType
            override fun contentLength(): Long = if (req.size >= 0L) req.size else -1L
            override fun isOneShot(): Boolean = true

            override fun writeTo(sink: BufferedSink) {
                permit?.verify()
                started.set(true)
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
                        permit?.verify()
                        val read = bufferedIn.read(buffer)
                        if (read == -1) break
                        permit?.verify()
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
        if (defaultSuccessMode == "lan") LanGapSender.headers(reqBuilder, req)

        return try {
            permit?.attach(reqBuilder)
            req.checkGap?.invoke()
            client.newCall(reqBuilder.build()).useForSend(TransferTasks.get(req)) { resp ->
                val code = resp.code
                val respBody = resp.body?.string().orEmpty()
                val written = bytesWritten.get()
                if (defaultSuccessMode == "lan" && code in 200..299 &&
                    (code != 200 || (req.size >= 0 && written != req.size) || !LanReceiptQuery.ack(respBody, written))) {
                    return LanReceiptQuery.unknown(code, written)
                }
                if (permit != null && code in 200..299) return relayReceipt(code, respBody, written, permit.storage)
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
                errorMessage = if (started.get()) "发送回执不明，请核对接收结果，未自动重投" else "连接失败或授权已失效",
                networkFailure = !started.get()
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
            code == "DELIVERY_UNCONFIRMED" -> "交付回执不明，请核对收件端，未自动重投"
            code == "STORAGE_CONSENT_REQUIRED" -> "中转许可无效或已过期"
            code == "TARGET_OFFLINE_TOO_LARGE" -> "超过服务器单项暂存上限"
            code == "TARGET_OFFLINE" -> "目标设备已离线"
            httpCode == 409 -> "传输被拒绝，请核对设备和通道状态"
            code == "TARGET_NOT_FOUND" || httpCode == 404 ->
                "目标设备未注册或不存在"
            code == "OFFLINE_QUOTA_FULL" || httpCode == 507 ->
                "服务器离线缓存池已满，请先让目标电脑上线清理"
            code == "RECEIVER_TIMEOUT" || httpCode == 504 ->
                "目标电脑响应超时（20秒内未拉取）"
            httpCode == 401 || httpCode == 403 ->
                "密钥鉴权失败，请重新核对 Token"
            !rawErr.isNullOrBlank() && !Regex("[0-9a-fA-F]{64}").containsMatchIn(rawErr) -> rawErr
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
        val epoch = prefs.loadConfig().connectionEpoch
        fun allowed() = prefs.loadConfig().let { it.connectionEpoch == epoch && RelayReceiverV2.allowed(it, base, token, meta) }
        if (!allowed()) return Result.failure(IllegalStateException("中转已关闭或接收设备不匹配"))
        val transferId = meta.transferId.trim()
        if (transferId.isEmpty()) return Result.failure(IllegalArgumentException("transfer_id 为空"))

        if (meta.relayVersion != 1) {
            return RelayReceiverV2.receive(context, prefs, base, token, meta, postNotification, epoch)
        }

        val key = sha256Hex(listOf(base, token, meta.toDeviceId, meta.fromDeviceId, transferId)
            .joinToString("\u0000").toByteArray())
        fun skipped() = Result.success(AirClipReceiverSink.ReceiveOutcome(true, 0L, meta.kind, skipped = true))
        if (!inFlightPullIds.add(key)) return skipped()

        return try {
            if (isTransferRecentlyCompleted(key)) return skipped()
            val incoming = AirClipReceiverSink.IncomingMeta(transferId, meta.batchId, meta.batchIndex, meta.batchTotal,
                meta.fromDeviceId, meta.fromDeviceName, meta.kind, meta.filename, meta.mimeType, meta.size,
                meta.mode, meta.syncSource)
            val outcome = RelayReadV1(relayHttpClient, base, token, meta).receive(
                checkAllowed = { check(allowed()) { "中转配置已更改" } },
                onSaved = { markTransferCompleted(key) }
            ) { input ->
                val saved = AirClipReceiverSink.receiveStream(context, prefs, incoming, input, postNotification)
                check(TransferTasks.get(incoming)?.state != "cancelled") { "传输已取消" }
                saved
            }
            Result.success(outcome)
        } catch (e: Exception) {
            Result.failure(e)
        } finally {
            inFlightPullIds.remove(key)
        }
    }

    /**
     * Industry-standard incremental clipboard coalescing for offline pending queues:
     *  - Keeps ALL files, images, videos, and explicit non-clipboard text shares intact.
     *  - Coalesces queued clipboard text items (kind=="text" && syncSource=="clipboard") so ONLY
     *    the single latest clipboard item is pulled; older superseded clipboard items are returned
     *    in the second list for local exclusion only. Never ACK an item we did not receive.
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

    internal fun canReceivePending(config: AirClipConfig, item: TransferMeta) =
        item.mode == "offline" && item.relayVersion == 1 && item.toDeviceId == config.deviceId &&
            item.fromDeviceId.isNotBlank() && item.fromDeviceId != config.deviceId && Routes.canPull(config, item)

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

            val rawItems = pendingRes.getOrThrow().filter { canReceivePending(config, it) }
            if (rawItems.isEmpty()) {
                return PullPendingSummary(ok = true, pulledCount = 0, textCount = 0, fileCount = 0)
            }

            val items = coalescePendingItems(rawItems).first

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
                    meta = item,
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

    private fun readResponseBody(conn: HttpURLConnection): String {
        val stream = try {
            if (conn.responseCode in 200..299) conn.inputStream else conn.errorStream
        } catch (_: Exception) {
            conn.errorStream
        } ?: return ""
        return stream.bufferedReader(Charsets.UTF_8).use { it.readText() }
    }
}
