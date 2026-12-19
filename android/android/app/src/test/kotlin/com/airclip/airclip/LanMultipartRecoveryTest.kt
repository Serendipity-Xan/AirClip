package com.airclip.airclip

import java.io.EOFException
import java.io.File
import java.io.RandomAccessFile
import java.net.SocketException
import java.util.concurrent.atomic.AtomicLong
import javax.net.ssl.SSLHandshakeException
import okhttp3.Call
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.*
import org.junit.Test

class LanMultipartRecoveryTest {
    private val data = ByteArray(262_151) { it.toByte() }
    private val progress = mutableListOf<Long>()
    private val calls = mutableSetOf<Call>()
    private var attempts = 0
    private var validations = 0

    // An application interceptor terminates every call before DNS or socket creation.
    private fun send(
        checkpoint: () -> Unit = {},
        validate: () -> Unit = {},
        intercept: (Request) -> Response
    ): PushItemResult {
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            attempts++
            val req = chain.request()
            assertEquals("PUT", req.method)
            assertEquals("https://peer.invalid/api/v1/lan/multipart/same/3", req.url.toString())
            assertEquals("Bearer test", req.header("Authorization"))
            val buffer = Buffer()
            val body = requireNotNull(req.body)
            assertTrue(body.isOneShot())
            body.writeTo(buffer)
            assertArrayEquals(data, buffer.readByteArray())
            intercept(req)
        }.build().forSend()
        return AirClipNet.uploadSingleLanMultipartChunk(client, "https://peer.invalid", "same", "test",
            3, data, AtomicLong(), calls, checkpoint, { validations++; validate() }) { progress.add(it) }
    }

    private fun reply(request: Request, code: Int, body: String) = Response.Builder()
        .request(request).protocol(Protocol.HTTP_1_1).code(code).message("synthetic")
        .body(body.toResponseBody()).build()

    @Test fun removedDeviceNeverAdvertisesAvailabilityOrReadsClipboard() {
        for (path in listOf("/api/v1/lan/ping", "/api/v1/lan/clipboard", "/api/v1/lan/multipart/init", "/api/v1/routes/peer")) {
            assertFalse(acceptLanRequest(false, "GET", path))
            assertFalse(acceptLanRequest(false, "POST", path))
            assertTrue(acceptLanRequest(true, "GET", path))
        }
        assertTrue(acceptLanRequest(false, "POST", "/api/v1/lan/control"))
    }

    @Test fun shortOutageCanOutlastOfflineWindowButNotSession() {
        var elapsed = 0L
        var attempt = 0
        while (elapsed < 30_000L) elapsed += requireNotNull(lanRetryDelay(attempt++, elapsed))
        assertTrue(elapsed < 35_000L)
        assertNull(lanRetryDelay(attempt, 90_000L))
    }

    @Test fun lostAckReplaysOnlyIdenticalPutWithoutInflatingProgress() {
        val result = send { req ->
            if (attempts == 1) throw EOFException()
            reply(req, 200, """{"ok":true,"chunk_index":3,"bytes":${data.size}}""")
        }
        assertTrue(result.ok)
        assertEquals(2, attempts)
        assertEquals(1, validations)
        assertEquals(listOf(262144L, data.size.toLong()), progress)
        assertTrue(calls.isEmpty())
    }

    @Test fun cancellationStopsBackoffBeforeAnotherPut() {
        var cancelled = false
        assertThrows(IllegalStateException::class.java) {
            send(checkpoint = { check(!cancelled) }) {
                cancelled = true
                throw SocketException("reset")
            }
        }
        assertEquals(1, attempts)
        assertEquals(0, validations)
        assertTrue(calls.isEmpty())
    }

    @Test fun revokedPermissionStopsReplay() {
        assertThrows(IllegalStateException::class.java) {
            send(validate = { error("route disabled") }) { throw SocketException("reset") }
        }
        assertEquals(1, attempts)
        assertEquals(1, validations)
    }

    @Test fun rejectionTlsAndMismatchedAckAreTerminal() {
        for (status in listOf(307, 401, 404, 409, 500, 503)) {
            val result = send { reply(it, status, "{}") }
            assertFalse(result.ok)
            assertFalse(result.networkFailure)
            assertEquals(status, result.httpCode)
        }
        assertThrows(SSLHandshakeException::class.java) { send { throw SSLHandshakeException("pin") } }
        assertThrows(IllegalStateException::class.java) {
            send { reply(it, 200, """{"ok":true,"chunk_index":2,"bytes":${data.size}}""") }
        }
        assertEquals(8, attempts)
        assertEquals(0, validations)
    }

    @Test fun receiverDoesNotOverwriteAcceptedBytesOrCountDuplicates() {
        val dir = File("build/lan-replay-test").apply { mkdirs() }
        val file = File.createTempFile("lan-replay", ".part", dir)
        try {
            RandomAccessFile(file, "rw").use { raf ->
                val parts = LanMultipartParts(2)
                val channel = raf.channel
                assertEquals(LanMultipartParts.Result.NEW, parts.accept(channel, 1, 5L, data))
                assertEquals(LanMultipartParts.Result.REPLAY, parts.accept(channel, 1, 5L, data.copyOf()))
                val conflict = data.copyOf().apply { this[lastIndex] = 77 }
                assertEquals(LanMultipartParts.Result.CONFLICT, parts.accept(channel, 1, 5L, conflict))
                assertEquals(1, parts.receivedCount)
                assertEquals(LanMultipartParts.Result.NEW, parts.accept(channel, 0, 0L, ByteArray(5)))
                assertEquals(2, parts.receivedCount)
                raf.seek(5L)
                val actual = ByteArray(data.size)
                raf.readFully(actual)
                assertArrayEquals(data, actual)
            }
        } finally {
            file.delete()
        }
    }
}
