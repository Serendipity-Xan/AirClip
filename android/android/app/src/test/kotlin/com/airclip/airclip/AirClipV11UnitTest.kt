package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.File
import java.io.FileInputStream
import java.nio.file.Files
import java.security.SecureRandom
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

class AirClipV11UnitTest {

    private fun testConfig(token: String, deviceId: String, deviceName: String) = AirClipConfig(
        deviceId = deviceId,
        deviceName = deviceName,
        serverUrl = "",
        token = token,
        manualLanAddr = "",
        defaultTargetId = "",
        askWhenMultiple = false,
        lanProbeTimeoutMs = 300,
        excludeFromRecents = false,
        themeMode = "system",
        seedColor = 0
    )

    @Test fun routeMasksArePerPeerAndKeepActiveBatches(){
        val c=testConfig("sample","phone","phone").copy(serverUrl="https://example.invalid",routes=mapOf("pc" to PairRoute(1,RELAY),"aux" to PairRoute(2,DIRECT)))
        assertEquals(RELAY,c.allowed("pc")); assertEquals(DIRECT,c.allowed("aux"))
        assertEquals(0,c.copy(disconnected=true).allowed("pc"))
        assertFalse(Routes.accept(c,"pc","batch1",2,LAN))
        assertTrue(Routes.accept(c,"pc","batch1",2,RELAY))
        val pending=c.copy(routes=mapOf("pc" to PairRoute(2,LAN,waiting="phone")))
        assertEquals(LAN,pending.allowed("pc"))
        assertEquals(DIRECT, c.copy(routes=mapOf("pc" to PairRoute(2,LAN,edit=DIRECT))).allowed("pc"))
        assertTrue(Routes.accept(pending,"pc","batch1",2,RELAY))
        assertFalse(Routes.accept(pending.copy(connectionEpoch = 2), "pc", "batch1", 2, RELAY))
        assertFalse(Routes.accept(pending,"pc","batch2",2,RELAY))
    }

    @Before
    fun setUp() {
        EchoGuard.resetForTest()
    }

    @Test
    fun selfSignedEcdsaCertGeneratesValidX509v3AndCompletesPinnedTlsHandshake() {
        val identity = SelfSignedTlsIdentity.generateNew("AirClip Android Test")
        assertEquals(3, identity.certificate.version)
        assertEquals(64, identity.certFingerprintHex.length)
        assertTrue(identity.certFingerprintHex.matches(Regex("^[0-9a-f]{64}$")))
        assertEquals(AirClipNet.sha256Hex(identity.certificate.encoded), identity.certFingerprintHex)
        identity.certificate.verify(identity.certificate.publicKey)
        identity.certificate.checkValidity()

        val serverSock = identity.sslContext.serverSocketFactory.createServerSocket(0) as SSLServerSocket
        val port = serverSock.localPort
        val serverDone = CountDownLatch(1)
        var serverErr: Throwable? = null

        val serverThread = Thread {
            try {
                serverSock.use { ss ->
                    val client = ss.accept() as SSLSocket
                    client.use { s ->
                        s.startHandshake()
                        s.outputStream.write("OK".toByteArray(Charsets.UTF_8))
                        s.outputStream.flush()
                    }
                }
            } catch (t: Throwable) {
                serverErr = t
            } finally {
                serverDone.countDown()
            }
        }
        serverThread.start()

        val pinnedTm = object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {}
            override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
                val leaf = chain?.firstOrNull() ?: throw CertificateException("no cert")
                val fp = AirClipNet.sha256Hex(leaf.encoded)
                if (!AirClipNet.constantTimeEquals(fp, identity.certFingerprintHex)) {
                    throw CertificateException("fingerprint mismatch")
                }
            }
            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
        }
        val clientCtx = SSLContext.getInstance("TLS")
        clientCtx.init(null, arrayOf<TrustManager>(pinnedTm), SecureRandom())

        val clientSock = clientCtx.socketFactory.createSocket("127.0.0.1", port) as SSLSocket
        val payload = clientSock.use { s ->
            s.startHandshake()
            s.inputStream.readBytes().toString(Charsets.UTF_8)
        }

        assertTrue("server did not finish in time", serverDone.await(5, TimeUnit.SECONDS))
        assertEquals(null, serverErr)
        assertEquals("OK", payload)
    }

    @Test
    fun echoGuardSuppressesWithinSixSecondWindowAndTracksChanges() {
        EchoGuard.recordRemoteClipboard("hello from PC", nowMs = 10_000L)
        assertTrue(EchoGuard.isRemoteEcho("hello from PC", nowMs = 12_000L))
        assertTrue(EchoGuard.isRemoteEcho("hello from PC", nowMs = 16_000L))
        assertFalse(EchoGuard.isRemoteEcho("hello from PC", nowMs = 16_001L))
        assertFalse(EchoGuard.isRemoteEcho("different text", nowMs = 12_000L))

        // Unchanged clipboard should NOT auto-push on resume even after 6s window
        assertFalse(EchoGuard.shouldAutoPushOnResume("hello from PC", nowMs = 30_000L))
        // Changed clipboard SHOULD auto-push
        assertTrue(EchoGuard.shouldAutoPushOnResume("new phone clip", nowMs = 30_000L))

        EchoGuard.recordLocalPushedClipboard("new phone clip")
        assertFalse(EchoGuard.shouldAutoPushOnResume("new phone clip", nowMs = 31_000L))
    }

    @Test
    fun echoGuardNormalizesLineEndingsAndSupportsIncrementalBaseline() {
        EchoGuard.markBaseline("stale line1\r\nline2")
        // Same text with LF must be treated as already synced (no incremental push)
        assertTrue(EchoGuard.isAlreadySynced("stale line1\nline2"))
        assertFalse(EchoGuard.shouldPushIncremental("stale line1\nline2"))
        // Genuine new change triggers incremental push
        assertTrue(EchoGuard.shouldPushIncremental("fresh incremental text"))
    }

    @Test
    fun coalescePendingItemsKeepsAllFilesAndOnlyLatestClipboardText() {
        val items = listOf(
            TransferMeta("c1", "b1", 0, 1, "pc", "PC", "and", "text", "clipboard.txt", "text/plain", 5, "offline", "clipboard", 100L),
            TransferMeta("f1", "b2", 0, 1, "pc", "PC", "and", "image", "photo.png", "image/png", 2048, "offline", "share", 150L),
            TransferMeta("c2", "b3", 0, 1, "pc", "PC", "and", "text", "clipboard.txt", "text/plain", 6, "offline", "clipboard", 200L),
            TransferMeta("s1", "b4", 0, 1, "pc", "PC", "and", "text", "note.txt", "text/plain", 12, "offline", "share", 250L),
            TransferMeta("c3", "b5", 0, 1, "pc", "PC", "and", "text", "clipboard.txt", "text/plain", 7, "offline", "clipboard", 300L),
            TransferMeta("f2", "b6", 0, 1, "pc", "PC", "and", "file", "doc.pdf", "application/pdf", 9999, "offline", "share", 350L)
        )

        val (toPull, staleClips) = AirClipNet.coalescePendingItems(items)
        assertEquals(listOf("f1", "s1", "c3", "f2"), toPull.map { it.transferId })
        assertEquals(listOf("c1", "c2"), staleClips.map { it.transferId })
    }

    @Test
    fun headerUrlEncodeDecodePreservesUnicodeSpacesAndPlus() {
        val original = "截屏 2026+测试_final.png"
        val encoded = AirClipNet.urlEncodeHeader(original)
        assertEquals(original, AirClipNet.urlDecodeHeader(encoded))
    }

    @Test
    fun adaptiveMultipartSkipsSmallFilesAndScalesByVolumeUpToTwelve() {
        val mb = 1024L * 1024L
        // <= 2 MiB never uses multipart even when 12 threads configured
        assertFalse(AirClipNet.shouldUseMultipart(512 * 1024L, 12, "image"))
        assertFalse(AirClipNet.shouldUseMultipart(2 * mb, 12, "file"))
        assertEquals(1, AirClipNet.computeEffectiveMultipartWorkers(2 * mb, 4, 12))

        // Text never uses multipart
        assertFalse(AirClipNet.shouldUseMultipart(10 * mb, 12, "text"))

        // 1-thread mode disables multipart for all sizes
        assertFalse(AirClipNet.shouldUseMultipart(50 * mb, 1, "video"))
        assertEquals(1, AirClipNet.computeEffectiveMultipartWorkers(50 * mb, 100, 1))

        // 2..5 MiB capped at 4 threads even if configured to 12
        assertTrue(AirClipNet.shouldUseMultipart(3 * mb, 12, "file"))
        assertEquals(4, AirClipNet.computeEffectiveMultipartWorkers(3 * mb, 6, 12))
        assertEquals(3, AirClipNet.computeEffectiveMultipartWorkers(3 * mb, 6, 3))

        // 5..15 MiB capped at 6 threads even if configured to 12
        assertEquals(6, AirClipNet.computeEffectiveMultipartWorkers(10 * mb, 20, 12))
        assertEquals(5, AirClipNet.computeEffectiveMultipartWorkers(10 * mb, 20, 5))

        // > 15 MiB uses up to configured max (clamped to 12)
        assertEquals(6, AirClipNet.computeEffectiveMultipartWorkers(30 * mb, 60, 6))
        assertEquals(12, AirClipNet.computeEffectiveMultipartWorkers(30 * mb, 60, 12))
        assertEquals(12, AirClipNet.computeEffectiveMultipartWorkers(30 * mb, 60, 99))
    }

    @Test
    fun lanMultipartThresholdsAndWorkersScaleCorrectly() {
        val mb = 1024L * 1024L
        assertFalse(AirClipNet.shouldUseLanMultipart(4 * mb, "image"))
        assertFalse(AirClipNet.shouldUseLanMultipart(8 * mb, "file"))
        assertFalse(AirClipNet.shouldUseLanMultipart(50 * mb, "text"))
        assertTrue(AirClipNet.shouldUseLanMultipart(8 * mb + 1, "video"))

        assertEquals(1, AirClipNet.computeEffectiveLanMultipartWorkers(8 * mb, 2))
        assertEquals(3, AirClipNet.computeEffectiveLanMultipartWorkers(10 * mb, 3))
        assertEquals(4, AirClipNet.computeEffectiveLanMultipartWorkers(20 * mb, 5))
        assertEquals(6, AirClipNet.computeEffectiveLanMultipartWorkers(100 * mb, 25))
    }

    @Test
    fun lanMultipartEndToEndPinnedTlsKeepAliveAndSha256Verified() {
        val token = "android-lan-mp-test-token-0123456789abcdef"
        val identity = SelfSignedTlsIdentity.generateNew("AirClip Android LAN MP Test")
        val tempDir = Files.createTempDirectory("airclip-lan-mp-test").toFile()
        val srcFile = File(tempDir, "source_13mb.mp4")

        // 13 MiB + 777 bytes -> 4 chunks of 4 MiB (3 full + 1 partial)
        val totalSize = 13 * 1024 * 1024 + 777
        val payload = ByteArray(totalSize) { i -> ((i * 41 + 17) and 0xff).toByte() }
        srcFile.writeBytes(payload)
        val wantSha = AirClipNet.sha256Hex(payload)

        val receivedSha = AtomicReference<String?>(null)
        val receivedFilename = AtomicReference<String?>(null)
        val activeBalance = AtomicInteger(0)
        val serverTempDir = File(tempDir, "rx_parts").apply { mkdirs() }

        val serverCfg = testConfig(token = token, deviceId = "and-rx-1", deviceName = "Pixel Test")
        val server = LanHttpsReceiverServer.createForTest(
            config = serverCfg,
            tempDir = serverTempDir,
            identity = identity,
            streamReceiver = { _, _ ->
                AirClipReceiverSink.ReceiveOutcome(ok = false, bytesReceived = 0L, kind = "file", error = "unexpected single-stream")
            },
            fileCommitter = { meta, file, _ ->
                receivedFilename.set(meta.filename)
                receivedSha.set(AirClipNet.sha256Hex(file.readBytes()))
                AirClipReceiverSink.ReceiveOutcome(ok = true, bytesReceived = file.length(), kind = meta.kind)
            },
            onTransferStateChange = { started ->
                if (started) activeBalance.incrementAndGet() else activeBalance.decrementAndGet()
            }
        )
        val port = server.start(0)
        try {
            val req = PushItemRequest(
                fromDeviceId = "and-tx-1",
                fromDeviceName = "Xiaomi 14",
                toDeviceId = "and-rx-1",
                batchId = "b_lan_e2e",
                batchIndex = 0,
                batchTotal = 1,
                kind = "video",
                filename = "测试大视频 4K.mp4",
                mimeType = "video/mp4",
                size = totalSize.toLong()
            )
            val maxProgress = AtomicLong(0L)
            val progressCallbacks = AtomicInteger(0)

            val res = FileInputStream(srcFile).use { fis ->
                AirClipNet.streamPushLanMultipart(
                    lanAddr = "127.0.0.1:$port",
                    certFp = identity.certFingerprintHex,
                    token = token,
                    req = req,
                    chunkReader = AirClipNet.fileChannelChunkReader(fis.channel),
                    fallbackStreamProvider = { FileInputStream(srcFile) },
                    onProgress = { sent ->
                        progressCallbacks.incrementAndGet()
                        maxProgress.accumulateAndGet(sent) { cur, v -> maxOf(cur, v) }
                    }
                )
            }

            assertTrue("expected multipart push ok, got error=${res.errorMessage}", res.ok)
            assertEquals("lan", res.mode)
            assertEquals(totalSize.toLong(), res.bytesTransferred)
            assertEquals(totalSize.toLong(), maxProgress.get())
            assertTrue("expected smooth sub-chunk progress callbacks, got ${progressCallbacks.get()}", progressCallbacks.get() > 10)
            assertEquals("测试大视频 4K.mp4", receivedFilename.get())
            assertEquals(wantSha, receivedSha.get())
            assertEquals(0, server.activeMultipartSessionCount())
            assertEquals(0, activeBalance.get())
            assertEquals(0, serverTempDir.listFiles()?.size ?: 0)
        } finally {
            server.stop()
            tempDir.deleteRecursively()
        }
    }

    @Test
    fun lanMultipartFallsBackToSingleStreamOn404() {
        val token = "android-lan-404-token-0123456789abcdef"
        val identity = SelfSignedTlsIdentity.generateNew("AirClip Legacy Peer Test")

        // 9 MiB payload (> 8 MiB threshold)
        val totalSize = 9 * 1024 * 1024 + 123
        val payload = ByteArray(totalSize) { i -> ((i * 29 + 5) and 0xff).toByte() }
        val wantSha = AirClipNet.sha256Hex(payload)

        val fallbackSha = AtomicReference<String?>(null)
        val fallbackHits = AtomicInteger(0)
        val serverSock = identity.sslContext.serverSocketFactory.createServerSocket(0) as SSLServerSocket
        val port = serverSock.localPort
        val running = java.util.concurrent.atomic.AtomicBoolean(true)

        val serverThread = Thread {
            while (running.get()) {
                val client = try {
                    serverSock.accept() as SSLSocket
                } catch (_: Exception) {
                    break
                }
                Thread {
                    client.use { s ->
                        runCatching {
                            s.soTimeout = 15_000
                            s.startHandshake()
                            val rawIn = s.inputStream.buffered(65536)
                            val rawOut = s.outputStream
                            fun readLine(): String? {
                                val buf = java.io.ByteArrayOutputStream()
                                var any = false
                                while (true) {
                                    val b = rawIn.read()
                                    if (b == -1) return if (any) buf.toString("ISO-8859-1") else null
                                    any = true
                                    if (b == '\n'.code) break
                                    if (b != '\r'.code) buf.write(b)
                                }
                                return buf.toString("ISO-8859-1")
                            }
                            val reqLine = readLine() ?: return@use
                            val path = reqLine.split(' ').getOrNull(1).orEmpty()
                            var cl = 0
                            while (true) {
                                val h = readLine() ?: break
                                if (h.isEmpty()) break
                                if (h.lowercase().startsWith("content-length:")) {
                                    cl = h.substringAfter(':').trim().toIntOrNull() ?: 0
                                }
                            }
                            if (path == "/api/v1/lan/multipart/init") {
                                val resp = """{"ok":false,"error":"not found"}"""
                                rawOut.write("HTTP/1.1 404 Not Found\r\nContent-Length: ${resp.length}\r\nConnection: close\r\n\r\n$resp".toByteArray())
                                rawOut.flush()
                            } else if (path == "/api/v1/lan/push") {
                                val data = ByteArray(cl)
                                var off = 0
                                while (off < cl) {
                                    val n = rawIn.read(data, off, cl - off)
                                    if (n == -1) break
                                    off += n
                                }
                                fallbackHits.incrementAndGet()
                                fallbackSha.set(AirClipNet.sha256Hex(data.copyOf(off)))
                                val resp = """{"ok":true,"mode":"lan","bytes":$off}"""
                                rawOut.write("HTTP/1.1 200 OK\r\nContent-Length: ${resp.length}\r\nConnection: close\r\n\r\n$resp".toByteArray())
                                rawOut.flush()
                            }
                        }
                    }
                }.start()
            }
        }.apply { isDaemon = true; start() }

        try {
            val req = PushItemRequest(
                fromDeviceId = "and-tx",
                fromDeviceName = "Phone",
                toDeviceId = "pc-old",
                batchId = "b_404",
                batchIndex = 0,
                batchTotal = 1,
                kind = "file",
                filename = "archive.bin",
                mimeType = "application/octet-stream",
                size = totalSize.toLong()
            )
            val res = AirClipNet.streamPushLanMultipart(
                lanAddr = "127.0.0.1:$port",
                certFp = identity.certFingerprintHex,
                token = token,
                req = req,
                chunkReader = { off, len -> payload.copyOfRange(off.toInt(), off.toInt() + len) },
                fallbackStreamProvider = { ByteArrayInputStream(payload) },
                onProgress = {}
            )
            assertTrue("expected 404 fallback success, got ${res.errorMessage}", res.ok)
            assertEquals("lan", res.mode)
            assertEquals(1, fallbackHits.get())
            assertEquals(wantSha, fallbackSha.get())
        } finally {
            running.set(false)
            runCatching { serverSock.close() }
            serverThread.join(1000)
        }
    }

    @Test
    fun lanReceiverJanitorReapsAbandonedMultipartSessionAndTempFile() {
        val token = "android-janitor-token-0123456789abcdef"
        val identity = SelfSignedTlsIdentity.generateNew("AirClip Janitor Test")
        val tempDir = Files.createTempDirectory("airclip-janitor-test").toFile()
        val activeBalance = AtomicInteger(0)

        val server = LanHttpsReceiverServer.createForTest(
            config = testConfig(token = token, deviceId = "and-rx", deviceName = "Phone"),
            tempDir = tempDir,
            identity = identity,
            streamReceiver = { _, _ -> AirClipReceiverSink.ReceiveOutcome(true, 0, "file") },
            fileCommitter = { _, _, _ -> AirClipReceiverSink.ReceiveOutcome(true, 0, "file") },
            onTransferStateChange = { started ->
                if (started) activeBalance.incrementAndGet() else activeBalance.decrementAndGet()
            },
            idleTimeoutMs = 120L,
            janitorIntervalMs = 40L
        )
        val port = server.start(0)
        try {
            // Manually invoke /api/v1/lan/multipart/init and abandon the session without uploading chunks
            val pinnedTm = object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {}
                override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {}
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            }
            val ctx = SSLContext.getInstance("TLS").apply {
                init(null, arrayOf<TrustManager>(pinnedTm), SecureRandom())
            }
            val sock = ctx.socketFactory.createSocket("127.0.0.1", port) as SSLSocket
            sock.use { s ->
                s.startHandshake()
                val reqStr = buildString {
                    append("POST /api/v1/lan/multipart/init HTTP/1.1\r\n")
                    append("Host: 127.0.0.1:$port\r\n")
                    append("Authorization: Bearer $token\r\n")
                    append("X-AirClip-Kind: file\r\n")
                    append("X-AirClip-Filename: abandoned.bin\r\n")
                    append("X-AirClip-Size: 1048576\r\n")
                    append("X-AirClip-Chunk-Size: 524288\r\n")
                    append("Content-Length: 0\r\n")
                    append("Connection: close\r\n\r\n")
                }
                s.outputStream.write(reqStr.toByteArray(Charsets.US_ASCII))
                s.outputStream.flush()
                val respText = s.inputStream.readBytes().toString(Charsets.UTF_8)
                assertTrue("expected 200 OK init, got: $respText", respText.startsWith("HTTP/1.1 200"))
            }

            assertEquals(1, server.activeMultipartSessionCount())
            assertEquals(1, activeBalance.get())
            assertTrue("expected preallocated .part file", (tempDir.listFiles()?.size ?: 0) == 1)

            val deadline = System.currentTimeMillis() + 2500L
            while (System.currentTimeMillis() < deadline) {
                if (server.activeMultipartSessionCount() == 0 && (tempDir.listFiles()?.size ?: 0) == 0 && activeBalance.get() == 0) {
                    break
                }
                Thread.sleep(30L)
            }
            assertEquals(0, server.activeMultipartSessionCount())
            assertEquals(0, activeBalance.get())
            assertEquals(0, tempDir.listFiles()?.size ?: 0)
        } finally {
            server.stop()
            tempDir.deleteRecursively()
        }
    }
}
