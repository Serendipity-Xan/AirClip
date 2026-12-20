package com.airclip.airclip

import com.sun.net.httpserver.HttpServer
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.io.IOException
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.nio.ByteBuffer
import java.security.MessageDigest
import java.util.ArrayDeque
import java.util.concurrent.CompletableFuture
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

class P2PSetupTest {
    private val remote = InetSocketAddress("127.0.0.1", 21337)
    private val session = "p2p_synthetic_session"
    private val token = "synthetic_private_token"
    private val key = AirClipP2P.deriveSessionKey(token, session)
    private val request = PushItemRequest("and-private", "Private Phone", "win-private", "b_private", 0, 1,
        "text", "private.txt", "text/plain", 7L, "clipboard")
    private val bytes = "private".toByteArray()
    private val loopback = { socket: DatagramSocket, _: Int -> listOf("127.0.0.1:${socket.localPort}") }

    private class Script : AirClipP2P.UdpTransport {
        val received = ArrayDeque<AirClipP2P.ReceivedPacket>()
        val sent = mutableListOf<Pair<ByteArray, InetSocketAddress>>()
        fun queue(data: ByteArray, source: InetSocketAddress) {
            received.add(AirClipP2P.ReceivedPacket(data, data.size, source))
        }
        override fun send(data: ByteArray, length: Int, target: InetSocketAddress) { sent.add(data.copyOf(length) to target) }
        override fun receive(buf: ByteArray, timeoutMs: Int) = received.poll() ?: throw IOException("private network error")
        override fun localPort() = 10002
        override fun close() = Unit
    }

    @Test fun punchRequiresTheReturnPathAndProbesObservedPorts() {
        val io = Script()
        val observed = InetSocketAddress("127.0.0.1", 21338)
        io.queue(AirClipP2P.buildPunchPacket(AirClipP2P.TYPE_PUNCH, AirClipP2P.ROLE_RESPONDER, key, session), observed)
        io.queue(AirClipP2P.buildPunchPacket(AirClipP2P.TYPE_PUNCH_ACK, AirClipP2P.ROLE_RESPONDER, key, session), remote)
        assertEquals(remote, AirClipP2P.punchAsInitiator(io, listOf(remote), key, session))
        assertTrue(io.sent.any { (payload, target) -> target == observed && payload[4] == AirClipP2P.TYPE_PUNCH })
        assertTrue(io.sent.any { (payload, target) -> target == observed && payload[4] == AirClipP2P.TYPE_PUNCH_ACK })
    }

    @Test fun ipv6StunUsesBothCookieAndTransactionId() {
        val tx = ByteArray(12) { (it + 7).toByte() }
        val address = InetAddress.getByName("2001:db8::42")
        val packet = ByteBuffer.allocate(44).putShort(0x101).putShort(24).putInt(0x2112a442).put(tx)
            .putShort(0x20).putShort(20).putShort(2).putShort((40000 xor 0x2112).toShort()).array()
        address.address.forEachIndexed { i, b -> packet[28 + i] = (b.toInt() xor packet[4 + i].toInt()).toByte() }
        assertNull(AirClipP2P.parseStunBindingResponse(packet, packet.size, emptySet()))
        val mapped = AirClipP2P.parseStunBindingResponse(packet, packet.size, setOf(AirClipNet.bytesToHex(tx)))!!
        assertEquals(listOf(InetSocketAddress(address, 40000)), AirClipP2P.parseCandidateAddresses(
            listOf(mapped, mapped, "bad.invalid:9", "[fe80::1]:3456", "0.0.0.0:1234", "1.2.3.4:65536")))
    }

    @Test fun rejectedOrThrowingWebSocketNeverAdvancesToPunch() {
        for (throws in listOf(false, true)) {
            val events = mutableListOf<String>()
            val result = AirClipP2P.handleIncomingOffer(token, session, listOf("127.0.0.1:1234"),
                sendAnswer = { if (throws) error("private ws error") else false },
                trace = P2PTrace(sessionId = session) { events.add(it) }, discover = loopback) { _, _ -> error("unexpected sink") }
            assertFalse(result.ok)
            assertTrue(events.any { "P2P_ANSWER_REJECTED" in it })
            assertFalse(events.any { "stage=punch" in it || "answer_queued" in it || "private" in it })
        }
    }

    @Test fun noServerOrExpiredBudgetNeverTriggersDiscovery() {
        for (base in listOf("", "http://127.0.0.1")) {
            val result = AirClipP2P.sendBatchOverP2P(base, token, request.fromDeviceId, request.toDeviceId,
                listOf(AirClipP2P.BatchItem(request) { error("unexpected body") }),
                setupRemainingMs = { if (base.isBlank()) 15000 else 0 }, discover = { _, _ -> error("unexpected discovery") })
            assertFalse(result.ok)
            if (base.isBlank()) assertFalse(result.canTryOnlineRelay())
        }
    }

    @Test fun failedSinkRetainsNegativeReceiptForDuplicateEndAndNeverCountsAsSuccess() {
        val io = Script()
        var counter = 0
        fun frame(type: Byte, data: ByteArray = byteArrayOf()) = io.queue(
            AirClipP2P.sealFrame(key, type, AirClipP2P.ROLE_INITIATOR, 0, 0, ++counter, data), remote)
        val meta = AirClipP2P.FileStartMeta("b_test", 0, 1, "from", "test", "to", "file", "empty", "test", 0)
        frame(AirClipP2P.TYPE_FILE_START, AirClipP2P.encodeFileStartJson(meta).toByteArray())
        repeat(2) { frame(AirClipP2P.TYPE_FILE_END, AirClipP2P.encodeFileEnd(0, MessageDigest.getInstance("SHA-256").digest())) }
        frame(AirClipP2P.TYPE_SESSION_CLOSE)
        val copies = AtomicInteger()
        val result = AirClipP2P.runResponderSession(io, listOf(remote), key, session) { _, stream ->
            copies.incrementAndGet(); stream.readBytes(); false
        }
        assertFalse(result.ok)
        assertEquals(0, result.filesReceived)
        assertEquals(1, copies.get())
        val receipts = io.sent.mapNotNull { (data, _) -> AirClipP2P.openFrame(key, data, data.size, AirClipP2P.ROLE_RESPONDER) }
            .filter { it.type == AirClipP2P.TYPE_FILE_END_ACK }
        assertEquals(5, receipts.size)
        assertTrue(receipts.all { it.payload.single() == AirClipP2P.FILE_END_ERR })
    }

    @Test fun noWholeBatchReplayAfterStartDataOrLostReceipt() {
        for ((stage, code) in listOf("P2P_START_ERROR", "P2P_DATA_ERROR", "P2P_RECEIPT_ERROR").withIndex()) {
            val io = Script()
            if (stage > 0) io.queue(AirClipP2P.sealFrame(key, AirClipP2P.TYPE_FILE_START_ACK,
                AirClipP2P.ROLE_RESPONDER, 0, 0, 1, byteArrayOf()), remote)
            if (stage > 1) io.queue(AirClipP2P.sealFrame(key, AirClipP2P.TYPE_SACK,
                AirClipP2P.ROLE_RESPONDER, 0, 1, 2, AirClipP2P.encodeSack(1, ByteArray(32), 256)), remote)
            val result = AirClipP2P.sendBatchOnConnectedTransport(io, remote, key, session,
                listOf(AirClipP2P.BatchItem(request) { bytes.inputStream() }))
            assertFalse(result.ok)
            assertEquals(code, result.errorCode)
            assertFalse(result.canTryOnlineRelay())
            assertFalse(result.errorMessage!!.contains("private"))
        }
    }

    @Test(timeout = 12000) fun timeoutThenImmediateRetryKeepsFullBudgetAndTransfersExactlyOnce() {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        val base = "http://127.0.0.1:${server.address.port}"
        val replies = AtomicInteger()
        val copies = AtomicInteger()
        val answers = CompletableFuture<List<String>>()
        val done = CompletableFuture<AirClipP2P.SessionReceiveResult>()
        val sendEvents = mutableListOf<String>()
        val receiveEvents = mutableListOf<String>()
        server.createContext("/api/v1/p2p/offer") { exchange ->
            exchange.use {
                val offer = JSONObject(exchange.requestBody.bufferedReader().readText())
                val sid = offer.getString("session_id")
                val reply = when (replies.incrementAndGet()) {
                    1 -> JSONObject().put("code", "P2P_TIMEOUT")
                    2 -> {
                        val candidate = offer.getJSONArray("candidates").getString(0)
                        CompletableFuture.runAsync {
                            try {
                                val result = AirClipP2P.handleIncomingOffer(token, sid, listOf(candidate),
                                    sendAnswer = { answers.complete(it) }, discover = loopback,
                                    trace = P2PTrace(sessionId = sid) { receiveEvents.add(it) }) { _, stream ->
                                    copies.incrementAndGet() == 1 && stream.readBytes().contentEquals(bytes)
                                }
                                done.complete(result)
                            } catch (e: Exception) { done.completeExceptionally(e) }
                        }
                        JSONObject().put("ok", true).put("session_id", sid)
                            .put("candidates", JSONArray(answers.get(2, TimeUnit.SECONDS)))
                    }
                    else -> JSONObject().put("ok", true).put("session_id", sid).put("candidates", JSONArray())
                }
                val body = reply.toString().toByteArray()
                exchange.sendResponseHeaders(if (replies.get() == 1) 504 else 200, body.size.toLong())
                exchange.responseBody.use { it.write(body) }
            }
        }
        server.start()
        try {
            val budgets = mutableListOf<Int>()
            val opens = AtomicInteger()
            fun attempt(): AirClipP2P.BatchSendResult {
                val trace = P2PTrace(batchId = request.batchId) { sendEvents.add(it) }
                val r = AirClipP2P.sendBatchOverP2P(base, token, request.fromDeviceId, request.toDeviceId,
                    listOf(AirClipP2P.BatchItem(request) { opens.incrementAndGet(); bytes.inputStream() }),
                    setupRemainingMs = { 15000L }, trace = trace, discover = { socket, ms -> budgets.add(ms); loopback(socket, ms) })
                if (!r.ok) trace.fail(r.errorCode)
                trace.finish(if (r.ok) "p2p" else null, r.ok)
                return r
            }
            val timeout = attempt()
            assertEquals("P2P_TIMEOUT", timeout.errorCode)
            assertTrue(timeout.canTryOnlineRelay())
            assertEquals(0, opens.get())
            val result = attempt()
            assertTrue(result.errorMessage, result.ok)
            assertTrue(done.get(3, TimeUnit.SECONDS).ok)
            val empty = attempt()
            assertEquals("P2P_NO_PEER_CANDIDATES", empty.errorCode)
            assertTrue(empty.canTryOnlineRelay())
            assertEquals(1, opens.get())
            assertEquals(1, copies.get())
            assertEquals(listOf(600, 600, 600), budgets)
            assertTrue(sendEvents.any { "retry=true stun_ms=600 offer_ms=3000 punch_ms=2000" in it })
            assertTrue(sendEvents.any { "stage=offer" in it && "budget_ms=3000" in it })
            assertTrue(sendEvents.any { "stage=punch " in it && "budget_ms=2000" in it })
            val sessionTag = Regex("session=[0-9a-f]{12}").find(sendEvents.single { "stage=received " in it })!!.value
            assertTrue(receiveEvents.any { sessionTag in it && "stage=answer_queued" in it })
            for (log in listOf(sendEvents, receiveEvents)) {
                assertTrue(log.any { "stage=first_data_ack" in it })
                assertTrue(log.any { "stage=final" in it && "route=p2p ok=true" in it })
                assertFalse(log.any { "private" in it || "127.0.0.1" in it || token in it || "session=p2p_" in it })
            }
        } finally { server.stop(0) }
    }
}
