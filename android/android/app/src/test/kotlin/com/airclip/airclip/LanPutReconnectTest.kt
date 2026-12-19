package com.airclip.airclip

import java.io.EOFException
import java.util.concurrent.atomic.AtomicLong
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.*
import org.junit.Test

class LanPutReconnectTest {
    private val original = "127.0.0.1:1234"
    private val next = "127.0.0.1:4567"
    private val pin = "a".repeat(64)
    private val partSize = 262144
    private val req = PushItemRequest("from", "sender", "target", "b_" + "a".repeat(32), 0, 1, "file",
        "fixture", "application/octet-stream", partSize * 2L, receiptSha256 = "b".repeat(64))
    private val target = DeviceInfo("target", "pc", "windows", true, listOf(next), pin, 0)
    private var now = 0L
    private var active = true
    private val moves = mutableListOf<String>()
    private val probes = mutableListOf<String>()
    private val queries = mutableListOf<String>()
    private var searches = 0
    private var devices = listOf(target)
    private var proof = LanPartial("same", partSize, 2, "01", req.size)
    private fun session() = LanPutReconnect(original, req, pin, "same", partSize, 2,
        { searches++; devices }, { check(active) }, { moves.add(it) }, { address ->
            probes.add(address)
            if (address == next) LanProbeResult(address, 1, "target", "name", 1, 1) else null
        }, { queries.add(it); proof }, { now })

    @Test fun lostPutSkippedAndOnlyMissingPartMoves() {
        val path = session()
        val data = ByteArray(partSize) { (it % 256).toByte() }
        val attempts = mutableListOf<String>()
        val bytes = AtomicLong()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            attempts.add("${request.url.port}/${request.url.pathSegments.last()}")
            val buffer = Buffer()
            request.body!!.writeTo(buffer)
            assertArrayEquals(data, buffer.readByteArray())
            if (attempts.size <= 2) throw EOFException()
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("ok")
                .body("""{"ok":true,"chunk_index":1,"bytes":$partSize}""".toResponseBody()).build()
        }.build().forSend()
        for (index in 0..1) {
            val result = AirClipNet.uploadSingleLanMultipartChunk(client, "https://$original", "same", "test",
                index, data, bytes, mutableSetOf(), {}, {}, path) {}
            assertTrue(result.ok)
        }
        assertEquals(listOf("1234/0", "4567/1", "4567/1"), attempts)
        assertEquals(req.size, bytes.get())
        assertEquals(listOf(original, next, next), probes)
        assertEquals(listOf(next, next), queries)
        assertEquals(listOf(next), moves)
        assertEquals("https://$next", path.baseUrl)
        assertEquals(1, searches)
    }

    @Test fun filtersCandidatesAndThrottlesOutage() {
        devices = listOf(target.copy(deviceId = "target-2"), target.copy(lanCertFp = "b".repeat(64)),
            target.copy(lanAddrs = listOf("public.invalid:443", "8.8.8.8:443", "10.0.0.1:0", "010.0.0.1:443", "10.0.0.1:444/redirect")))
        val path = session()
        repeat(6) { assertNull(path.received(0) { now }) }
        assertEquals(1, searches)
        assertEquals(listOf(original), probes)
        assertTrue(queries.isEmpty())
        now += 1000
        devices = listOf(target)
        assertEquals(true, path.received(0) { now })
        assertEquals(2, searches)
    }

    @Test fun rejectsSessionChangeRevocationAndTimeout() {
        for (reason in 0..3) {
            active = true
            now = 0
            val path = session()
            when (reason) {
                0 -> proof = LanPartial("rotated", partSize, 2, "01", req.size)
                1 -> proof = LanPartial("same", partSize * 2, 1, "01", req.size)
                2 -> active = false
                3 -> now = 90000
            }
            assertThrows(IllegalStateException::class.java) { path.received(0) { now } }
            assertEquals(original, path.address)
            assertTrue(moves.isEmpty())
        }
    }

    @Test fun originalWinsWithoutDiscoveryAndUnknownIsTerminal() {
        var unknown = false
        val path = LanPutReconnect(original, req, pin, "same", partSize, 2,
            { error("unexpected discovery") }, {}, { error("unexpected move") },
            { LanProbeResult(it, 1, req.toDeviceId, "pc", 1, 1) }, { check(!unknown); proof })
        assertEquals(false, path.received(1) { 0L })
        unknown = true
        assertThrows(IllegalStateException::class.java) { path.received(1) { 0L } }
        unknown = false
        assertThrows(IllegalStateException::class.java) { path.received(1) { 0L } }
    }
}
