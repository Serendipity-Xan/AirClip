package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class RelayV2SenderTest {
    private val block = 524_288
    private val payload = byteArrayOf(11, 12, 13)
    private val meta = PushItemRequest("phone", "Phone", "pc", "batch", 2, 4, "image", "a.png", "image/png", 3)
    private val progress = mutableListOf<Long>()
    private val task = TransferTasks.Job("batch", 2, 4, "a.png", "PC", 3L, true)

    private fun state(next: Int = 0, done: Boolean = false) = 200 to
        """{"ok":true,"transfer_id":"t_1","mode":"stream","chunk_size":524288,"next":$next,"done":$done}"""

    private fun send(
        base: String = "https://test.invalid",
        size: Long = 3,
        open: () -> InputStream = { payload.inputStream() },
        workers: Int = 1,
        resume: String? = null,
        enabled: () -> Boolean = { true },
        now: () -> Long = { System.nanoTime() / 1_000_000 },
        reply: (Request) -> Pair<Int, String>
    ): PushItemResult? {
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            assertEquals("Bearer test", request.header("Authorization"))
            assertTrue(request.url.encodedPath.startsWith("/api/v2/relay/"))
            val (status, body) = reply(request)
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(status)
                .message("test").body(body.toResponseBody()).build()
        }.build()
        return RelayV2Sender(base, "test", meta.copy(size = size), open, workers, enabled,
            { progress.add(it) }, task, client, client, now).send(resume)
    }

    private fun body(request: Request): ByteArray = Buffer().apply { request.body!!.writeTo(this) }.readByteArray()

    @Test fun smallFileNegotiatesBeforeReadingAndWaitsForReceiver() {
        var opened = false
        var checks = 0
        val result = send(open = { opened = true; payload.inputStream() }) { req ->
            when (req.method) {
                "POST" -> {
                    assertFalse(opened)
                    assertEquals(0L, req.body!!.contentLength())
                    assertEquals("3", req.header("X-AirClip-Size"))
                    assertEquals("batch", req.header("X-AirClip-Batch-Id"))
                    assertEquals("2", req.header("X-AirClip-Batch-Index"))
                    state()
                }
                "PUT" -> {
                    assertArrayEquals(payload, body(req))
                    assertEquals(AirClipNet.sha256Hex(payload), req.header("X-AirClip-SHA256"))
                    200 to """{"ok":true,"next":0,"done":false}"""
                }
                else -> {
                    assertEquals("after=0", req.url.query)
                    assertEquals(listOf(0L), progress)
                    if (++checks == 1) state() else state(1, true)
                }
            }
        }!!
        assertTrue(result.ok)
        assertEquals(2, checks)
        assertEquals(listOf(0L, 3L), progress)
    }

    @Test(timeout = 8000) fun lostPutReconcilesBeforeRetryWithoutReopeningOrDoubleCounting() {
        val data = ByteArray(block) + payload
        var opens = 0
        val trace = mutableListOf<String>()
        var attempts = 0
        val result = send(size = data.size.toLong(), open = { opens++; data.inputStream() }) { req ->
            val part = req.url.pathSegments.last()
            trace.add(part)
            when (part) {
                "init" -> state()
                "0" -> throw IOException("lost reply")
                "1" -> {
                    assertArrayEquals(payload, body(req))
                    if (++attempts == 1) 425 to "{}" else state(1)
                }
                "status" -> if (req.url.query == null) state(1) else state(2, true)
                else -> error("unexpected call")
            }
        }!!
        assertTrue(result.ok)
        assertEquals(1, opens)
        assertEquals(listOf("init", "0", "status", "1", "status", "1", "status"), trace)
        assertEquals(listOf(0L, block.toLong(), data.size.toLong()), progress)
    }

    @Test(timeout = 10000) fun boundedParallelWindowDoesNotReadAheadOfSixteenUnconfirmedChunks() {
        val data = ByteArray(block * 16 + 1)
        val firstPair = CountDownLatch(2)
        val uploads = ConcurrentHashMap.newKeySet<Int>()
        val active = AtomicInteger()
        val ack = AtomicInteger()
        val result = send(size = data.size.toLong(), open = { data.inputStream() }, workers = 2) { req ->
            when (req.method) {
                "POST" -> state()
                "PUT" -> {
                    assertTrue(active.incrementAndGet() <= 2)
                    val index = req.url.pathSegments.last().toInt()
                    assertTrue(index < ack.get() + 16)
                    assertTrue(uploads.add(index))
                    firstPair.countDown()
                    assertTrue(firstPair.await(3, TimeUnit.SECONDS))
                    active.decrementAndGet()
                    state(ack.get())
                }
                else -> {
                    if (ack.get() == 0) assertEquals(16, uploads.size)
                    ack.set(uploads.size)
                    state(ack.get(), ack.get() == 17)
                }
            }
        }!!
        assertTrue(result.ok)
        assertEquals(17, uploads.size)
        assertEquals(listOf(0L, 16L * block, data.size.toLong()), progress)
    }

    @Test fun manualResumeOnPipeUsesOnlyConfirmedPrefixAndNeverInitsAgain() {
        val data = ByteArray(block) + payload
        val pipe = object : ByteArrayInputStream(data) {
            override fun skip(n: Long): Long = throw IOException("pipe")
            override fun read(b: ByteArray, off: Int, len: Int) = super.read(b, off, minOf(8192, len))
        }
        val result = send(size = data.size.toLong(), open = { pipe }, resume = "t_1") { req ->
            when (req.method) {
                "GET" -> if (req.url.query == null) state(1) else state(2, true)
                "PUT" -> {
                    assertEquals("1", req.url.pathSegments.last())
                    assertArrayEquals(payload, body(req))
                    state(1)
                }
                else -> error("unexpected call")
            }
        }!!
        assertTrue(result.ok)
        assertEquals(listOf(block.toLong(), data.size.toLong()), progress)
    }

    @Test fun noProgressIsRetryableAndCompletedReceiptSkipsTheSource() {
        val clock = AtomicLong()
        val failed = send(now = clock::get) { req ->
            if (req.method == "GET") clock.addAndGet(91_000)
            state()
        }!!
        assertFalse(failed.ok)
        assertEquals("RELAY_RETRY", failed.errorCode)
        assertEquals("t_1", failed.relayResumeId)
        assertEquals(0L, failed.bytesTransferred)
        val result = send(resume = failed.relayResumeId, open = { error("must not reopen") }) { req ->
            assertEquals("GET", req.method)
            state(1, true)
        }!!
        assertTrue(result.ok)
        assertEquals(listOf(0L, 3L), progress)
    }

    @Test fun onlyExplicitLegacyOrPlainMissingEndpointCanFallBack() {
        val neverRead: () -> InputStream = { error("unexpected open") }
        assertFalse(send(open = neverRead) { 404 to """{"code":"TARGET_NOT_FOUND"}""" }!!.ok)
        assertFalse(send(open = neverRead) { state(0, true) }!!.ok)
        assertFalse(send(open = neverRead) { state(1, false) }!!.ok)
        assertNull(send(open = neverRead) { 200 to """{"ok":true,"mode":"legacy"}""" })
        val old = "https://old.invalid"
        assertNull(send(base = old, open = neverRead) { 405 to "Method Not Allowed" })
        assertNull(send(base = old, open = neverRead) { error("missing endpoint should be cached") })
        assertFalse(send(base = old, open = neverRead, resume = "t_1") { req ->
            assertEquals("GET", req.method)
            404 to "Not Found"
        }!!.ok)
    }

    @Test fun wrongLengthFailsBeforeLastPutAndCancelsSession() {
        for (size in listOf(2L, 4L)) {
            val calls = mutableListOf<String>()
            val result = send(size = size) { req -> calls.add(req.method); state() }!!
            assertEquals("SOURCE_ERROR", result.errorCode)
            assertEquals(listOf("POST", "DELETE"), calls)
        }
    }

    @Test fun disconnectStopsRetriesEvenWhenRemoteIsPaused() {
        val online = AtomicBoolean(true)
        val result = send(enabled = online::get) { req ->
            if (req.method == "PUT") {
                task.action("paused", true)
                online.set(false)
                throw IOException("disconnected")
            }
            assertEquals("POST", req.method)
            state()
        }!!
        assertFalse(result.ok)
        assertNull(result.relayResumeId)
    }

    @Test fun cancellationDeletesTheSessionAndDoesNotReportSuccess() {
        val calls = mutableListOf<String>()
        val result = send { req ->
            calls.add(req.method)
            if (req.method == "PUT") task.action("cancelled")
            state()
        }!!
        assertFalse(result.ok)
        assertEquals("CANCELLED", result.errorCode)
        assertEquals(listOf("POST", "PUT", "DELETE"), calls)
    }
}
