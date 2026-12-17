package com.airclip.airclip

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.SocketTimeoutException
import java.security.MessageDigest
import java.util.Random
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import javax.crypto.Cipher
import javax.crypto.Mac
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

class AirClipP2PUnitTest {

    @Test
    fun deriveSessionKeyMatchesProtocolExactFormula() {
        val token = "airclip_secret_token_0123456789abcdef"
        val sessionId = "p2p_0123456789abcdef"

        val derived = AirClipP2P.deriveSessionKey(token, sessionId)
        val expected = MessageDigest.getInstance("SHA-256")
            .digest("airclip-p2p-key-v1:$token:$sessionId".toByteArray(Charsets.UTF_8))

        assertEquals(32, derived.size)
        assertArrayEquals(expected, derived)
    }

    @Test
    fun punchPacketExact22BytesHmacAndTamperRejection() {
        val key = AirClipP2P.deriveSessionKey("tok-abc", "p2p_deadbeef")
        val sessionId = "p2p_deadbeef"

        val pkt = AirClipP2P.buildPunchPacket(
            type = AirClipP2P.TYPE_PUNCH,
            role = AirClipP2P.ROLE_INITIATOR,
            sessionKey = key,
            sessionId = sessionId
        )
        assertEquals(22, pkt.size)
        assertEquals("ACP1", String(pkt, 0, 4, Charsets.US_ASCII))
        assertEquals(AirClipP2P.TYPE_PUNCH, pkt[4])
        assertEquals(AirClipP2P.ROLE_INITIATOR, pkt[5])

        // Independent HMAC verification: HMAC_SHA256(key, UTF8("punch:") || [0x01] || UTF8(":p2p_deadbeef"))[0:16]
        val macInput = "punch:".toByteArray(Charsets.UTF_8) +
            byteArrayOf(0x01) +
            ":$sessionId".toByteArray(Charsets.UTF_8)
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(key, "HmacSHA256"))
        val expected16 = mac.doFinal(macInput).copyOfRange(0, 16)
        assertArrayEquals(expected16, pkt.copyOfRange(6, 22))

        // Valid verification
        assertEquals(
            AirClipP2P.TYPE_PUNCH,
            AirClipP2P.verifyPunchPacket(pkt, pkt.size, key, sessionId, AirClipP2P.ROLE_INITIATOR)
        )
        // Wrong expected role rejected
        assertNull(AirClipP2P.verifyPunchPacket(pkt, pkt.size, key, sessionId, AirClipP2P.ROLE_RESPONDER))
        // Wrong sessionId rejected
        assertNull(AirClipP2P.verifyPunchPacket(pkt, pkt.size, key, "p2p_wrong", AirClipP2P.ROLE_INITIATOR))
        // Tampered HMAC rejected
        val tampered = pkt.copyOf()
        tampered[21] = (tampered[21].toInt() xor 0x01).toByte()
        assertNull(AirClipP2P.verifyPunchPacket(tampered, tampered.size, key, sessionId, AirClipP2P.ROLE_INITIATOR))
        // Wrong length rejected
        assertNull(AirClipP2P.verifyPunchPacket(pkt, 21, key, sessionId, AirClipP2P.ROLE_INITIATOR))
    }

    @Test
    fun aes256GcmFrameExactHeaderAadNonceAndTamperRejection() {
        val key = AirClipP2P.deriveSessionKey("secret-key", "p2p_11223344")
        val payload = "Hello AirClip P2P 国内直连!".toByteArray(Charsets.UTF_8)
        val fileIdx = 0x0102
        val seq = 0x00010203
        val nonceCounter = 0x04050607

        val wire = AirClipP2P.sealFrame(
            sessionKey = key,
            type = AirClipP2P.TYPE_DATA,
            role = AirClipP2P.ROLE_INITIATOR,
            fileIdx = fileIdx,
            seq = seq,
            nonceCounter = nonceCounter,
            payload = payload
        )

        // Exact length: 16B header + payload + 16B GCM tag
        assertEquals(16 + payload.size + 16, wire.size)
        // Verify exact 16-byte header layout
        assertArrayEquals(
            byteArrayOf(
                0x41, 0x43, 0x50, 0x31, // "ACP1"
                0x12,                   // DATA
                0x01,                   // INITIATOR
                0x01, 0x02,             // fileIdx BE
                0x00, 0x01, 0x02, 0x03, // seq BE
                0x04, 0x05, 0x06, 0x07  // nonceCounter BE
            ),
            wire.copyOfRange(0, 16)
        )

        // Independently decrypt using raw JCE AES/GCM/NoPadding with exact 12-byte nonce & 16-byte AAD
        val expectedNonce = byteArrayOf(
            0x01, 0x00, 0x00, 0x00,
            0x00, 0x01, 0x02, 0x03,
            0x04, 0x05, 0x06, 0x07
        )
        assertArrayEquals(expectedNonce, AirClipP2P.buildNonce12(AirClipP2P.ROLE_INITIATOR, seq, nonceCounter))

        val rawCipher = Cipher.getInstance("AES/GCM/NoPadding")
        rawCipher.init(Cipher.DECRYPT_MODE, SecretKeySpec(key, "AES"), GCMParameterSpec(128, expectedNonce))
        rawCipher.updateAAD(wire, 0, 16)
        val rawPlain = rawCipher.doFinal(wire, 16, wire.size - 16)
        assertArrayEquals(payload, rawPlain)

        // Open via engine
        val decoded = AirClipP2P.openFrame(key, wire, wire.size, AirClipP2P.ROLE_INITIATOR)
        assertNotNull(decoded)
        assertEquals(AirClipP2P.TYPE_DATA, decoded!!.type)
        assertEquals(AirClipP2P.ROLE_INITIATOR, decoded.role)
        assertEquals(fileIdx, decoded.fileIdx)
        assertEquals(seq, decoded.seq)
        assertEquals(nonceCounter, decoded.nonceCounter)
        assertArrayEquals(payload, decoded.payload)

        // Tamper in AAD header (fileIdx byte) -> rejected
        val tamperHeader = wire.copyOf()
        tamperHeader[7] = (tamperHeader[7].toInt() xor 0xFF).toByte()
        assertNull(AirClipP2P.openFrame(key, tamperHeader, tamperHeader.size, AirClipP2P.ROLE_INITIATOR))

        // Tamper in ciphertext -> rejected
        val tamperCt = wire.copyOf()
        tamperCt[20] = (tamperCt[20].toInt() xor 0x01).toByte()
        assertNull(AirClipP2P.openFrame(key, tamperCt, tamperCt.size, AirClipP2P.ROLE_INITIATOR))

        // Tamper in GCM tag -> rejected
        val tamperTag = wire.copyOf()
        tamperTag[tamperTag.size - 1] = (tamperTag[tamperTag.size - 1].toInt() xor 0x80).toByte()
        assertNull(AirClipP2P.openFrame(key, tamperTag, tamperTag.size, AirClipP2P.ROLE_INITIATOR))

        // Empty payload control frame (FILE_START_ACK) -> exact 32 bytes
        val emptyWire = AirClipP2P.sealFrame(
            sessionKey = key,
            type = AirClipP2P.TYPE_FILE_START_ACK,
            role = AirClipP2P.ROLE_RESPONDER,
            fileIdx = 3,
            seq = 0,
            nonceCounter = 1,
            payload = ByteArray(0)
        )
        assertEquals(32, emptyWire.size)
        val emptyDecoded = AirClipP2P.openFrame(key, emptyWire, emptyWire.size, AirClipP2P.ROLE_RESPONDER)
        assertNotNull(emptyDecoded)
        assertEquals(0, emptyDecoded!!.payload.size)
        assertEquals(3, emptyDecoded.fileIdx)
    }

    @Test
    fun sack40Byte256BitMaskExactBitPositions() {
        val ackBase = 1000
        val rwnd = 240
        // Set bits i = 0, 63, 127, 255 -> seqs = 1001, 1064, 1128, 1256
        val receivedSeqs = listOf(ackBase + 1 + 0, ackBase + 1 + 63, ackBase + 1 + 127, ackBase + 1 + 255)
        val bitmap = AirClipP2P.buildSackBitmap(ackBase, receivedSeqs)
        assertEquals(32, bitmap.size)

        // Exact byte/bit layout check: bitmap[i/8] & (1 << (i%8))
        assertEquals(0x01, bitmap[0].toInt() and 0xFF)
        assertEquals(0x80, bitmap[7].toInt() and 0xFF)
        assertEquals(0x80, bitmap[15].toInt() and 0xFF)
        assertEquals(0x80, bitmap[31].toInt() and 0xFF)
        assertEquals(0x00, bitmap[1].toInt() and 0xFF)

        val encoded = AirClipP2P.encodeSack(ackBase, bitmap, rwnd)
        assertEquals(40, encoded.size)

        val decoded = AirClipP2P.decodeSack(encoded)
        assertNotNull(decoded)
        assertEquals(ackBase, decoded!!.ackBase)
        assertEquals(rwnd, decoded.rwnd)
        assertTrue(decoded.isSacked(ackBase + 1 + 0))
        assertTrue(decoded.isSacked(ackBase + 1 + 63))
        assertTrue(decoded.isSacked(ackBase + 1 + 127))
        assertTrue(decoded.isSacked(ackBase + 1 + 255))
        assertFalse(decoded.isSacked(ackBase))
        assertFalse(decoded.isSacked(ackBase + 2))
        assertFalse(decoded.isSacked(ackBase + 1 + 254))
        assertFalse(decoded.isSacked(ackBase + 1 + 256))
    }

    @Test
    fun fileEndAndStunAndFileStartJsonRoundTrip() {
        val sha = MessageDigest.getInstance("SHA-256").digest("abc".toByteArray())
        val total = 0x00000001_23456789L
        val encodedEnd = AirClipP2P.encodeFileEnd(total, sha)
        assertEquals(40, encodedEnd.size)
        val decodedEnd = AirClipP2P.decodeFileEnd(encodedEnd)
        assertNotNull(decodedEnd)
        assertEquals(total, decodedEnd!!.totalBytes)
        assertArrayEquals(sha, decodedEnd.sha256)

        val meta = AirClipP2P.FileStartMeta(
            batchId = "b_test123",
            batchIndex = 2,
            batchTotal = 5,
            fromDeviceId = "and-11223344",
            fromDeviceName = "小米 14 \"Ultra\"",
            toDeviceId = "win-aabbccdd",
            kind = "video",
            filename = "旅行\\测试_2026.mp4",
            mimeType = "video/mp4",
            size = 98765432L,
            syncSource = "share"
        )
        val json = AirClipP2P.encodeFileStartJson(meta)
        val parsed = AirClipP2P.decodeFileStartJson(json)
        assertEquals(meta, parsed)

        // RFC 5389 STUN XOR-MAPPED-ADDRESS parsing for 203.0.113.10:6043
        val txId = byteArrayOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
        val txHex = AirClipNet.bytesToHex(txId)
        val stunResp = ByteArray(32)
        // Binding Success Response 0x0101, length 12, magic cookie 0x2112A442
        stunResp[0] = 0x01; stunResp[1] = 0x01
        stunResp[2] = 0x00; stunResp[3] = 0x0C
        stunResp[4] = 0x21; stunResp[5] = 0x12; stunResp[6] = 0xA4.toByte(); stunResp[7] = 0x42
        System.arraycopy(txId, 0, stunResp, 8, 12)
        // Attribute XOR-MAPPED-ADDRESS (0x0020), len 8
        stunResp[20] = 0x00; stunResp[21] = 0x20
        stunResp[22] = 0x00; stunResp[23] = 0x08
        stunResp[24] = 0x00; stunResp[25] = 0x01 // IPv4
        val xPort = 6043 xor 0x2112
        stunResp[26] = ((xPort ushr 8) and 0xFF).toByte()
        stunResp[27] = (xPort and 0xFF).toByte()
        stunResp[28] = (203 xor 0x21).toByte()
        stunResp[29] = (0 xor 0x12).toByte()
        stunResp[30] = (113 xor 0xA4).toByte()
        stunResp[31] = (10 xor 0x42).toByte()

        val mapped = AirClipP2P.parseStunBindingResponse(stunResp, stunResp.size, setOf(txHex))
        assertEquals("203.0.113.10:6043", mapped)
    }

    /**
     * Simulates 5% random packet drop + ~15% out-of-order packet reordering on a real loopback UDP socket.
     */
    private class LossyReorderingTransport(
        private val socket: DatagramSocket,
        seed: Long,
        private val dropRate: Double = 0.05,
        private val reorderRate: Double = 0.15
    ) : AirClipP2P.UdpTransport {
        private val rng = Random(seed)
        private val delayedLock = Any()
        private var delayedPacket: Pair<ByteArray, InetSocketAddress>? = null
        private var delayCountdown = 0
        val droppedCount = AtomicInteger(0)
        val reorderedCount = AtomicInteger(0)

        override fun send(data: ByteArray, length: Int, target: InetSocketAddress) {
            val copy = data.copyOf(length)
            synchronized(delayedLock) {
                if (rng.nextDouble() < dropRate) {
                    droppedCount.incrementAndGet()
                    return
                }

                // Flush previously delayed packet when countdown hits 0
                if (delayedPacket != null) {
                    delayCountdown -= 1
                    if (delayCountdown <= 0) {
                        val (dBytes, dTarget) = delayedPacket!!
                        delayedPacket = null
                        socket.send(DatagramPacket(copy, copy.size, target))
                        socket.send(DatagramPacket(dBytes, dBytes.size, dTarget))
                        return
                    }
                } else if (rng.nextDouble() < reorderRate) {
                    delayedPacket = copy to target
                    delayCountdown = 1 + rng.nextInt(3)
                    reorderedCount.incrementAndGet()
                    return
                }

                socket.send(DatagramPacket(copy, copy.size, target))
            }
        }

        override fun receive(buf: ByteArray, timeoutMs: Int): AirClipP2P.ReceivedPacket? {
            // Flush any stranded delayed packet before blocking on receive
            synchronized(delayedLock) {
                delayedPacket?.let { (dBytes, dTarget) ->
                    if (delayCountdown <= 1) {
                        delayedPacket = null
                        runCatching { socket.send(DatagramPacket(dBytes, dBytes.size, dTarget)) }
                    }
                }
            }
            socket.soTimeout = timeoutMs.coerceAtLeast(1)
            val pkt = DatagramPacket(buf, buf.size)
            return try {
                socket.receive(pkt)
                AirClipP2P.ReceivedPacket(
                    data = pkt.data,
                    length = pkt.length,
                    sender = InetSocketAddress(pkt.address, pkt.port)
                )
            } catch (_: SocketTimeoutException) {
                null
            }
        }

        override fun localPort(): Int = socket.localPort

        override fun close() {
            runCatching { socket.close() }
        }
    }

    @Test
    fun latePunchReplyCannotStartATransfer() {
        val remote = InetSocketAddress("127.0.0.1", 10001)
        val key = ByteArray(32) { 1 }
        val session = "p2p_late_reply"
        val ack = AirClipP2P.buildPunchPacket(AirClipP2P.TYPE_PUNCH_ACK, AirClipP2P.ROLE_RESPONDER, key, session)
        val transport = object : AirClipP2P.UdpTransport {
            override fun send(data: ByteArray, length: Int, target: InetSocketAddress) = Unit
            override fun receive(buf: ByteArray, timeoutMs: Int): AirClipP2P.ReceivedPacket {
                // Simulate resuming the receiver thread after the remaining budget elapsed.
                Thread.sleep(60)
                return AirClipP2P.ReceivedPacket(ack, ack.size, remote)
            }
            override fun localPort() = 10002
            override fun close() = Unit
        }
        assertNull(AirClipP2P.punchAsInitiator(transport, listOf(remote), key, session, timeoutMs = 30))
    }

    @Test
    fun fullLoopbackMultiFileBatchWith5PercentDropAndReorderingMatchesSha256() {
        val token = "unit-test-cluster-token-2026"
        val sessionId = "p2p_loopback_batch_01"
        val sessionKey = AirClipP2P.deriveSessionKey(token, sessionId)

        val rng = Random(42L)
        val file0Bytes = ByteArray(0) // Empty file edge case
        val file1Bytes = ByteArray(350 * 1024).also { rng.nextBytes(it) } // ~299 chunks (> 256 window!)
        val file2Bytes = ByteArray(180 * 1024).also { rng.nextBytes(it) } // ~154 chunks

        val files = listOf(
            Triple("empty.txt", "text/plain", file0Bytes),
            Triple("big_photo_raw.bin", "application/octet-stream", file1Bytes),
            Triple("测试视频_2026.mp4", "video/mp4", file2Bytes)
        )
        val expectedSha = files.map { (_, _, data) -> AirClipNet.sha256Hex(data) }

        val initSock = DatagramSocket(0, InetAddress.getByName("127.0.0.1"))
        val respSock = DatagramSocket(0, InetAddress.getByName("127.0.0.1"))
        val initTransport = LossyReorderingTransport(initSock, seed = 20261214L, dropRate = 0.05, reorderRate = 0.15)
        val respTransport = LossyReorderingTransport(respSock, seed = 20261215L, dropRate = 0.05, reorderRate = 0.15)

        val initAddr = InetSocketAddress("127.0.0.1", initSock.localPort)
        val respAddr = InetSocketAddress("127.0.0.1", respSock.localPort)

        data class ReceivedItem(val meta: AirClipP2P.FileStartMeta, val sha256Hex: String, val size: Int)
        val received = CopyOnWriteArrayList<ReceivedItem>()
        val responderResult = AtomicReference<AirClipP2P.SessionReceiveResult?>()
        val responderDone = CountDownLatch(1)

        val responderThread = Thread {
            try {
                val res = AirClipP2P.runResponderSession(
                    transport = respTransport,
                    peerCandidates = listOf(initAddr),
                    sessionKey = sessionKey,
                    sessionId = sessionId,
                    punchTimeoutMs = 4000L,
                    onReceiveFile = { meta, stream ->
                        val baos = ByteArrayOutputStream()
                        val buf = ByteArray(8192)
                        while (true) {
                            val n = stream.read(buf)
                            if (n == -1) break
                            baos.write(buf, 0, n)
                        }
                        val bytes = baos.toByteArray()
                        received.add(ReceivedItem(meta, AirClipNet.sha256Hex(bytes), bytes.size))
                        true
                    }
                )
                responderResult.set(res)
            } finally {
                responderDone.countDown()
            }
        }
        responderThread.start()

        try {
            val punchedPeer = AirClipP2P.punchAsInitiator(
                transport = initTransport,
                peerCandidates = listOf(respAddr),
                sessionKey = sessionKey,
                sessionId = sessionId,
                timeoutMs = 4000L
            )
            assertNotNull("Loopback UDP punch should succeed even with 5% drop", punchedPeer)

            val batchItems = files.mapIndexed { idx, (name, mime, bytes) ->
                AirClipP2P.BatchItem(
                    req = PushItemRequest(
                        fromDeviceId = "and-test",
                        fromDeviceName = "Pixel Test",
                        toDeviceId = "win-test",
                        batchId = "b_loopback_1",
                        batchIndex = idx,
                        batchTotal = files.size,
                        kind = if (idx == 2) "video" else "file",
                        filename = name,
                        mimeType = mime,
                        size = bytes.size.toLong(),
                        syncSource = "share"
                    ),
                    streamProvider = { ByteArrayInputStream(bytes) }
                )
            }

            val sendRes = AirClipP2P.sendBatchOnConnectedTransport(
                transport = initTransport,
                remoteAddr = punchedPeer!!,
                sessionKey = sessionKey,
                sessionId = sessionId,
                items = batchItems
            )

            assertTrue("Send failed: ${sendRes.errorMessage}", sendRes.ok)
            assertEquals(files.size, sendRes.completedCount)
            assertEquals((file0Bytes.size + file1Bytes.size + file2Bytes.size).toLong(), sendRes.bytesTransferred)

            assertTrue("Responder did not finish in time", responderDone.await(15, TimeUnit.SECONDS))
            val rxRes = responderResult.get()
            assertNotNull(rxRes)
            assertTrue("Responder failed: ${rxRes?.errorMessage}", rxRes!!.ok)
            assertEquals(files.size, rxRes.filesReceived)
            assertEquals(files.size, received.size)

            // Verify every file matches exact size, filename, and SHA-256
            for (i in files.indices) {
                assertEquals(files[i].first, received[i].meta.filename)
                assertEquals(files[i].third.size, received[i].size)
                assertEquals(expectedSha[i], received[i].sha256Hex)
            }

            // Confirm packet loss and reordering actually occurred during the test
            assertTrue("Expected simulated drops > 0", initTransport.droppedCount.get() > 0)
            assertTrue("Expected simulated reorders > 0", initTransport.reorderedCount.get() > 0)
        } finally {
            initTransport.close()
            respTransport.close()
        }
    }
}
