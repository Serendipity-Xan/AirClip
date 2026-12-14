package com.airclip.airclip

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.security.SecureRandom
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

class AirClipV11UnitTest {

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
}
