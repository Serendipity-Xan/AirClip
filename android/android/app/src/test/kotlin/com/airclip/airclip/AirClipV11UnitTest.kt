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
    fun headerUrlEncodeDecodePreservesUnicodeSpacesAndPlus() {
        val original = "截屏 2026+测试_final.png"
        val encoded = AirClipNet.urlEncodeHeader(original)
        assertEquals(original, AirClipNet.urlDecodeHeader(encoded))
    }
}
