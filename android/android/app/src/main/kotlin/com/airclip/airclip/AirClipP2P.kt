package com.airclip.airclip

import org.json.JSONObject

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.IOException
import java.io.InputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NetworkInterface
import java.net.SocketTimeoutException
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.TreeMap
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.Callable
import java.util.concurrent.Executors
import java.util.concurrent.Future
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import javax.crypto.Cipher
import javax.crypto.Mac
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

/**
 * Pure-Kotlin AirClip P2P-UDP v1 Engine — byte-exact per docs/P2P_PROTOCOL.md.
 *
 * Interoperates directly with Go Windows & Go VPS signaling server:
 *  - RFC 5389 STUN Binding discovery on an already-bound DatagramSocket
 *  - 22-byte HMAC-SHA256 punch handshake (ROLE_INITIATOR=0x01, ROLE_RESPONDER=0x02)
 *  - AES-256-GCM encrypted frames with 16-byte plaintext header as AAD and 12-byte deterministic nonce
 *  - 256-packet sliding window with 40-byte 256-bit SACK bitmask, fast retransmit & adaptive RTO
 *  - Constant-memory streaming (~512 KB RAM) for multi-file batches over a single punched UDP tunnel
 */
object AirClipP2P {

    val MAGIC: ByteArray = byteArrayOf(0x41, 0x43, 0x50, 0x31) // "ACP1"

    const val ROLE_INITIATOR: Byte = 0x01
    const val ROLE_RESPONDER: Byte = 0x02

    const val TYPE_PUNCH: Byte = 0x01
    const val TYPE_PUNCH_ACK: Byte = 0x02
    const val TYPE_FILE_START: Byte = 0x10
    const val TYPE_FILE_START_ACK: Byte = 0x11
    const val TYPE_DATA: Byte = 0x12
    const val TYPE_SACK: Byte = 0x13
    const val TYPE_FILE_END: Byte = 0x14
    const val TYPE_FILE_END_ACK: Byte = 0x15
    const val TYPE_SESSION_CLOSE: Byte = 0x16

    const val PUNCH_PACKET_LEN: Int = 22
    const val FRAME_HEADER_LEN: Int = 16
    const val GCM_TAG_LEN: Int = 16
    const val CHUNK_SIZE: Int = 1200
    const val MAX_WINDOW: Int = 256
    const val INIT_CWND: Int = 64
    const val MIN_CWND: Int = 32
    const val SACK_PAYLOAD_LEN: Int = 40
    const val FILE_END_PAYLOAD_LEN: Int = 40
    const val FILE_END_OK: Byte = 0x00
    const val FILE_END_ERR: Byte = 0x01

    const val SOCKET_BUFFER_BYTES: Int = 4 * 1024 * 1024
    const val STUN_TIMEOUT_MS: Int = 600
    const val OFFER_TIMEOUT_MS: Long = 3000L
    const val PUNCH_TIMEOUT_MS: Long = 2000L
    const val PUNCH_INTERVAL_MS: Long = 80L
    const val STALL_TIMEOUT_MS: Long = 15_000L

    private const val STUN_MAGIC_COOKIE: Int = 0x2112A442
    private const val STUN_BINDING_REQUEST: Int = 0x0001
    private const val STUN_BINDING_RESPONSE: Int = 0x0101
    private const val STUN_ATTR_MAPPED_ADDRESS: Int = 0x0001
    private const val STUN_ATTR_XOR_MAPPED_ADDRESS: Int = 0x0020

    val DEFAULT_STUN_SERVERS: List<Pair<String, Int>> = listOf(
        "stun.miwifi.com" to 3478,
        "stun.chat.bilibili.com" to 3478,
        "stun.hitv.com" to 3478
    )

    // Diagnostic only. A retry may already be on a new network. Never cut the
    // STUN, HTTP answer or punch budget based on previous socket failures.
    internal class RetryHistory {
        private val failures = LinkedHashMap<Triple<String, String, String>, Long>()

        @Synchronized
        fun recent(peer: Triple<String, String, String>, now: Long): Boolean =
            failures[peer]?.let { now - it < TimeUnit.SECONDS.toNanos(30) } ?: false

        @Synchronized
        fun record(peer: Triple<String, String, String>, now: Long, timedOut: Boolean) {
            if (!timedOut) {
                failures.remove(peer)
            } else if (!recent(peer, now)) {
                if (failures.size >= 64) failures.clear()
                failures[peer] = now
            }
        }
    }

    private val recentFailures = RetryHistory()
    private val secureRandom = SecureRandom()
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()

    // =========================================================================
    // Data Models
    // =========================================================================

    data class Frame(
        val type: Byte,
        val role: Byte,
        val fileIdx: Int,
        val seq: Int,
        val nonceCounter: Int,
        val payload: ByteArray
    )

    data class SackPayload(
        val ackBase: Int,
        val bitmap: ByteArray,
        val rwnd: Int
    ) {
        fun isSacked(seq: Int): Boolean {
            val diff = seq - ackBase - 1
            if (diff !in 0..255) return false
            return (bitmap[diff ushr 3].toInt() and (1 shl (diff and 7))) != 0
        }
    }

    data class FileEndPayload(
        val totalBytes: Long,
        val sha256: ByteArray
    )

    data class FileStartMeta(
        val batchId: String,
        val batchIndex: Int,
        val batchTotal: Int,
        val fromDeviceId: String,
        val fromDeviceName: String,
        val toDeviceId: String,
        val kind: String,
        val filename: String,
        val mimeType: String,
        val size: Long,
        val syncSource: String = "share",
        val explicitPull: Boolean = false
    ) {
        val explicitTextPull: Boolean get() = explicitPull && kind == "text" &&
            syncSource == "clipboard" && batchIndex == 0 && batchTotal == 1
    }

    data class BatchItem(
        val req: PushItemRequest,
        val streamProvider: () -> InputStream
    )

    data class BatchSendResult(
        val ok: Boolean,
        val completedCount: Int,
        val bytesTransferred: Long,
        val targetOffline: Boolean = false,
        val errorCode: String? = null,
        val errorMessage: String? = null
    )

    data class SessionReceiveResult(
        val ok: Boolean,
        val filesReceived: Int,
        val totalBytes: Long,
        val errorMessage: String? = null
    )

    /**
     * Thin abstraction over DatagramSocket so unit tests can inject packet drop/reordering
     * over real loopback UDP sockets.
     */
    interface UdpTransport {
        fun send(data: ByteArray, length: Int, target: InetSocketAddress)
        fun receive(buf: ByteArray, timeoutMs: Int): ReceivedPacket?
        fun localPort(): Int
        fun close()
    }

    data class ReceivedPacket(
        val data: ByteArray,
        val length: Int,
        val sender: InetSocketAddress
    )

    class DatagramSocketTransport(val socket: DatagramSocket) : UdpTransport {
        override fun send(data: ByteArray, length: Int, target: InetSocketAddress) {
            socket.send(DatagramPacket(data, 0, length, target))
        }

        override fun receive(buf: ByteArray, timeoutMs: Int): ReceivedPacket? {
            socket.soTimeout = timeoutMs.coerceAtLeast(1)
            val pkt = DatagramPacket(buf, buf.size)
            return try {
                socket.receive(pkt)
                ReceivedPacket(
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

    // =========================================================================
    // Wire & Crypto Primitives (Byte-exact per docs/P2P_PROTOCOL.md §3)
    // =========================================================================

    fun createTunedSocket(): DatagramSocket {
        return DatagramSocket(0).apply {
            runCatching { receiveBufferSize = SOCKET_BUFFER_BYTES }
            runCatching { sendBufferSize = SOCKET_BUFFER_BYTES }
        }
    }

    /**
     * §3.1: session_key = SHA256(UTF8("airclip-p2p-key-v1:" + token + ":" + session_id))
     */
    fun deriveSessionKey(token: String, sessionId: String): ByteArray {
        val raw = "airclip-p2p-key-v1:$token:$sessionId".toByteArray(Charsets.UTF_8)
        return MessageDigest.getInstance("SHA-256").digest(raw)
    }

    private fun computePunchMac16(sessionKey: ByteArray, role: Byte, sessionId: String): ByteArray {
        val prefix = "punch:".toByteArray(Charsets.UTF_8)
        val suffix = ":$sessionId".toByteArray(Charsets.UTF_8)
        val msg = ByteArray(prefix.size + 1 + suffix.size)
        System.arraycopy(prefix, 0, msg, 0, prefix.size)
        msg[prefix.size] = role
        System.arraycopy(suffix, 0, msg, prefix.size + 1, suffix.size)

        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(sessionKey, "HmacSHA256"))
        val full = mac.doFinal(msg)
        return full.copyOfRange(0, 16)
    }

    /**
     * §3.2: 22-byte punch packet:
     * 0..3: "ACP1", 4: type (0x01/0x02), 5: role (0x01/0x02), 6..21: HMAC_SHA256(...)[0:16]
     */
    fun buildPunchPacket(
        type: Byte,
        role: Byte,
        sessionKey: ByteArray,
        sessionId: String
    ): ByteArray {
        require(type == TYPE_PUNCH || type == TYPE_PUNCH_ACK) { "Invalid punch type: $type" }
        require(role == ROLE_INITIATOR || role == ROLE_RESPONDER) { "Invalid role: $role" }
        val out = ByteArray(PUNCH_PACKET_LEN)
        System.arraycopy(MAGIC, 0, out, 0, 4)
        out[4] = type
        out[5] = role
        val mac16 = computePunchMac16(sessionKey, role, sessionId)
        System.arraycopy(mac16, 0, out, 6, 16)
        return out
    }

    /**
     * Verifies a 22-byte punch packet with constant-time HMAC comparison.
     * Returns packet type (TYPE_PUNCH or TYPE_PUNCH_ACK) if valid, else null.
     */
    fun verifyPunchPacket(
        packet: ByteArray,
        length: Int,
        sessionKey: ByteArray,
        sessionId: String,
        expectedRole: Byte
    ): Byte? {
        if (length != PUNCH_PACKET_LEN || packet.size < PUNCH_PACKET_LEN) return null
        if (!hasMagic(packet, length)) return null
        val type = packet[4]
        if (type != TYPE_PUNCH && type != TYPE_PUNCH_ACK) return null
        val role = packet[5]
        if (role != expectedRole) return null

        val expectedMac16 = computePunchMac16(sessionKey, role, sessionId)
        val receivedMac16 = packet.copyOfRange(6, 22)
        return if (MessageDigest.isEqual(expectedMac16, receivedMac16)) type else null
    }

    /**
     * §3.3: 16-byte plaintext header (AAD) + 12-byte GCM nonce + AES-256-GCM ciphertext + 16-byte tag.
     */
    fun sealFrame(
        sessionKey: ByteArray,
        type: Byte,
        role: Byte,
        fileIdx: Int,
        seq: Int,
        nonceCounter: Int,
        payload: ByteArray,
        payloadLength: Int = payload.size,
        reusableCipher: Cipher? = null,
        reusableKeySpec: SecretKeySpec? = null
    ): ByteArray {
        val header = ByteArray(FRAME_HEADER_LEN)
        System.arraycopy(MAGIC, 0, header, 0, 4)
        header[4] = type
        header[5] = role
        writeUint16BE(header, 6, fileIdx)
        writeUint32BE(header, 8, seq)
        writeUint32BE(header, 12, nonceCounter)

        val nonce = buildNonce12(role, seq, nonceCounter)
        val cipher = reusableCipher ?: Cipher.getInstance("AES/GCM/NoPadding")
        val keySpec = reusableKeySpec ?: SecretKeySpec(sessionKey, "AES")
        cipher.init(Cipher.ENCRYPT_MODE, keySpec, GCMParameterSpec(128, nonce))
        cipher.updateAAD(header)
        val ctWithTag = if (payloadLength == 0) {
            cipher.doFinal()
        } else {
            cipher.doFinal(payload, 0, payloadLength)
        }

        val frame = ByteArray(FRAME_HEADER_LEN + ctWithTag.size)
        System.arraycopy(header, 0, frame, 0, FRAME_HEADER_LEN)
        System.arraycopy(ctWithTag, 0, frame, FRAME_HEADER_LEN, ctWithTag.size)
        return frame
    }

    /**
     * Verifies and decrypts an AES-256-GCM frame. Returns null on any format, role, or GCM tag failure.
     */
    fun openFrame(
        sessionKey: ByteArray,
        packet: ByteArray,
        length: Int = packet.size,
        expectedRole: Byte? = null,
        reusableCipher: Cipher? = null,
        reusableKeySpec: SecretKeySpec? = null
    ): Frame? {
        if (length < FRAME_HEADER_LEN + GCM_TAG_LEN || packet.size < length) return null
        if (!hasMagic(packet, length)) return null
        val type = packet[4]
        val role = packet[5]
        if (expectedRole != null && role != expectedRole) return null

        val fileIdx = readUint16BE(packet, 6)
        val seq = readUint32BE(packet, 8)
        val nonceCounter = readUint32BE(packet, 12)
        val nonce = buildNonce12(role, seq, nonceCounter)

        return try {
            val cipher = reusableCipher ?: Cipher.getInstance("AES/GCM/NoPadding")
            val keySpec = reusableKeySpec ?: SecretKeySpec(sessionKey, "AES")
            cipher.init(Cipher.DECRYPT_MODE, keySpec, GCMParameterSpec(128, nonce))
            cipher.updateAAD(packet, 0, FRAME_HEADER_LEN)
            val plaintext = cipher.doFinal(packet, FRAME_HEADER_LEN, length - FRAME_HEADER_LEN)
            Frame(
                type = type,
                role = role,
                fileIdx = fileIdx,
                seq = seq,
                nonceCounter = nonceCounter,
                payload = plaintext
            )
        } catch (_: Exception) {
            null
        }
    }

    /**
     * §3.3: 12-byte nonce = [role, 0, 0, 0, seq_BE(4B), nonceCounter_BE(4B)]
     */
    fun buildNonce12(role: Byte, seq: Int, nonceCounter: Int): ByteArray {
        val nonce = ByteArray(12)
        nonce[0] = role
        nonce[1] = 0
        nonce[2] = 0
        nonce[3] = 0
        writeUint32BE(nonce, 4, seq)
        writeUint32BE(nonce, 8, nonceCounter)
        return nonce
    }

    /**
     * §3.3: 40-byte SACK = ackBase(4B BE) + bitmap(32B, bit i = ackBase+1+i at bitmap[i/8] & (1<<(i%8))) + rwnd(4B BE)
     */
    fun encodeSack(ackBase: Int, bitmap: ByteArray, rwnd: Int): ByteArray {
        require(bitmap.size == 32) { "SACK bitmap must be 32 bytes" }
        val out = ByteArray(SACK_PAYLOAD_LEN)
        writeUint32BE(out, 0, ackBase)
        System.arraycopy(bitmap, 0, out, 4, 32)
        writeUint32BE(out, 36, rwnd)
        return out
    }

    fun decodeSack(payload: ByteArray): SackPayload? {
        if (payload.size != SACK_PAYLOAD_LEN) return null
        val ackBase = readUint32BE(payload, 0)
        val bitmap = payload.copyOfRange(4, 36)
        val rwnd = readUint32BE(payload, 36)
        return SackPayload(ackBase = ackBase, bitmap = bitmap, rwnd = rwnd)
    }

    fun buildSackBitmap(ackBase: Int, receivedSeqs: Iterable<Int>): ByteArray {
        val bitmap = ByteArray(32)
        for (seq in receivedSeqs) {
            val diff = seq - ackBase - 1
            if (diff in 0..255) {
                val byteIdx = diff ushr 3
                val bitMask = 1 shl (diff and 7)
                bitmap[byteIdx] = (bitmap[byteIdx].toInt() or bitMask).toByte()
            }
        }
        return bitmap
    }

    /**
     * §3.3: 40-byte FILE_END = totalBytes(8B BE) + sha256(32B)
     */
    fun encodeFileEnd(totalBytes: Long, sha256: ByteArray): ByteArray {
        require(sha256.size == 32) { "SHA-256 digest must be 32 bytes" }
        val out = ByteArray(FILE_END_PAYLOAD_LEN)
        writeUint64BE(out, 0, totalBytes)
        System.arraycopy(sha256, 0, out, 8, 32)
        return out
    }

    fun decodeFileEnd(payload: ByteArray): FileEndPayload? {
        if (payload.size != FILE_END_PAYLOAD_LEN) return null
        val totalBytes = readUint64BE(payload, 0)
        val sha256 = payload.copyOfRange(8, 40)
        return FileEndPayload(totalBytes = totalBytes, sha256 = sha256)
    }

    // =========================================================================
    // RFC 5389 STUN Discovery on Already-Bound DatagramSocket (§2.1)
    // =========================================================================

    fun buildStunBindingRequest(txId: ByteArray): ByteArray {
        require(txId.size == 12) { "STUN transaction ID must be 12 bytes" }
        val req = ByteArray(20)
        writeUint16BE(req, 0, STUN_BINDING_REQUEST)
        writeUint16BE(req, 2, 0)
        writeUint32BE(req, 4, STUN_MAGIC_COOKIE)
        System.arraycopy(txId, 0, req, 8, 12)
        return req
    }

    fun parseStunBindingResponse(packet: ByteArray, length: Int, expectedTxIds: Set<String>): String? {
        if (length < 20 || packet.size < length) return null
        val msgType = readUint16BE(packet, 0)
        if (msgType != STUN_BINDING_RESPONSE) return null
        val msgLen = readUint16BE(packet, 2)
        if (20 + msgLen > length) return null
        val cookie = readUint32BE(packet, 4)
        if (cookie != STUN_MAGIC_COOKIE) return null
        val txHex = AirClipNet.bytesToHex(packet.copyOfRange(8, 20))
        if (txHex !in expectedTxIds) return null

        var offset = 20
        val end = 20 + msgLen
        var mappedFallback: String? = null
        while (offset + 4 <= end) {
            val attrType = readUint16BE(packet, offset)
            val attrLen = readUint16BE(packet, offset + 2)
            val valStart = offset + 4
            if (valStart + attrLen > end) break

            if ((attrType == STUN_ATTR_XOR_MAPPED_ADDRESS || attrType == STUN_ATTR_MAPPED_ADDRESS) &&
                attrLen == 20 && packet[valStart + 1] == 0x02.toByte()) {
                val masked = attrType == STUN_ATTR_XOR_MAPPED_ADDRESS
                val port = readUint16BE(packet, valStart + 2) xor (if (masked) STUN_MAGIC_COOKIE ushr 16 else 0)
                // RFC 5389: IPv6 uses the cookie followed by the 96-bit transaction ID.
                val ip = InetAddress.getByAddress(ByteArray(16) { i ->
                    (packet[valStart + 4 + i].toInt() xor (if (masked) packet[4 + i].toInt() else 0)).toByte()
                })
                if (port in 1..65535 && isGlobalV6(ip)) {
                    val mapped = "[${ip.hostAddress}]:$port"
                    if (masked) return mapped
                    mappedFallback = mapped
                }
            } else if (attrType == STUN_ATTR_XOR_MAPPED_ADDRESS && attrLen == 8 && packet[valStart + 1] == 0x01.toByte()) {
                val port = readUint16BE(packet, valStart + 2) xor (STUN_MAGIC_COOKIE ushr 16)
                val b0 = (packet[valStart + 4].toInt() and 0xFF) xor 0x21
                val b1 = (packet[valStart + 5].toInt() and 0xFF) xor 0x12
                val b2 = (packet[valStart + 6].toInt() and 0xFF) xor 0xA4
                val b3 = (packet[valStart + 7].toInt() and 0xFF) xor 0x42
                if (port in 1..65535) {
                    return "$b0.$b1.$b2.$b3:$port"
                }
            } else if (attrType == STUN_ATTR_MAPPED_ADDRESS && attrLen == 8 && packet[valStart + 1] == 0x01.toByte()) {
                val port = readUint16BE(packet, valStart + 2)
                val b0 = packet[valStart + 4].toInt() and 0xFF
                val b1 = packet[valStart + 5].toInt() and 0xFF
                val b2 = packet[valStart + 6].toInt() and 0xFF
                val b3 = packet[valStart + 7].toInt() and 0xFF
                if (port in 1..65535) {
                    mappedFallback = "$b0.$b1.$b2.$b3:$port"
                }
            }

            offset = valStart + ((attrLen + 3) and 3.inv())
        }
        return mappedFallback
    }

    /**
     * Concurrent RFC 5389 STUN discovery plus LAN IPv4 and global IPv6 on the same socket.
     */
    fun discoverCandidates(
        socket: DatagramSocket,
        timeoutMs: Int = STUN_TIMEOUT_MS,
        stunServers: List<Pair<String, Int>> = DEFAULT_STUN_SERVERS
    ): List<String> {
        val candidates = LinkedHashSet<String>()
        val deadlineNanos = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs.toLong())

        if (stunServers.isNotEmpty()) {
            val dnsPool = Executors.newFixedThreadPool(stunServers.size.coerceAtMost(4))
            val pending = HashMap<String, DatagramPacket>()
            try {
                val futures = stunServers.map { (host, port) ->
                    dnsPool.submit(Callable {
                        runCatching {
                            InetAddress.getAllByName(host).distinct().groupBy { it.address.size }
                                .values.flatMap { family -> family.take(2) }.map { InetSocketAddress(it, port) }
                        }.getOrDefault(emptyList())
                    })
                }.toMutableList()
                var deadline = deadlineNanos
                var retryAt = Long.MAX_VALUE
                val recvBuf = ByteArray(1500)
                while (System.nanoTime() < deadline) {
                    // Query each resolved host immediately, even if another resolver hangs.
                    futures.removeAll { future ->
                        if (!future.isDone) return@removeAll false
                        for (target in future.get()) {
                            val tx = ByteArray(12).also(secureRandom::nextBytes)
                            val bytes = buildStunBindingRequest(tx)
                            val request = DatagramPacket(bytes, bytes.size, target)
                            if (runCatching { socket.send(request) }.isSuccess) {
                                pending[AirClipNet.bytesToHex(tx)] = request
                                if (retryAt == Long.MAX_VALUE) retryAt = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(180)
                            }
                        }
                        true
                    }
                    if (futures.isEmpty() && pending.isEmpty()) break
                    if (System.nanoTime() >= retryAt) {
                        for (req in pending.values) runCatching { socket.send(req) }
                        retryAt = Long.MAX_VALUE
                    }
                    val remMs = TimeUnit.NANOSECONDS.toMillis(deadline - System.nanoTime()).toInt().coerceAtLeast(1)
                    socket.soTimeout = remMs.coerceAtMost(if (futures.isEmpty()) 80 else 20)
                    val pkt = DatagramPacket(recvBuf, recvBuf.size)
                    try {
                        socket.receive(pkt)
                        val mapped = parseStunBindingResponse(pkt.data, pkt.length, pending.keys) ?: continue
                        val tx = AirClipNet.bytesToHex(pkt.data.copyOfRange(8, 20))
                        if (pending[tx]?.socketAddress != pkt.socketAddress) continue
                        pending.remove(tx)
                        // A private/CGNAT mapping or fast IPv6 reply must not cut off IPv4 STUN.
                        if (4 in publicFamilies(parseCandidateAddresses(listOf(mapped)))) {
                            deadline = minOf(deadline, System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(150))
                        }
                        if (parseCandidateAddresses(listOf(mapped)).isNotEmpty()) candidates.add(mapped)
                    } catch (_: SocketTimeoutException) {
                        // Check the DNS queue and retransmit deadline.
                    } catch (_: IOException) {
                        break
                    }
                }
            } finally {
                dnsPool.shutdownNow()
            }
        }

        // Share the bound socket's port for both address families. Only global
        // IPv6 addresses are meaningful on a different network.
        val localPort = socket.localPort
        if (localPort > 0) {
            if (socket.localAddress.address.size == 16 || socket.localAddress.isAnyLocalAddress) {
                runCatching {
                    for (iface in NetworkInterface.getNetworkInterfaces()) {
                        if (!iface.isUp || iface.isLoopback) continue
                        for (ip in iface.inetAddresses) {
                            if (isGlobalV6(ip)) {
                                val host = ip.hostAddress?.substringBefore('%') ?: continue
                                candidates.add("[$host]:$localPort")
                            }
                        }
                    }
                }
            }
            for (ip in AirClipNet.collectLocalLanIpv4Addresses()) {
                candidates.add("$ip:$localPort")
            }
        }
        return candidates.toList()
    }

    // =========================================================================
    // P2P Initiator — Signaling + Hole Punch + Multi-File Batch Transfer
    // =========================================================================

    fun sendBatchOverP2P(
        serverUrl: String,
        token: String,
        fromDeviceId: String,
        toDeviceId: String,
        items: List<BatchItem>,
        setupRemainingMs: () -> Long,
        prefs: AirClipPrefs? = null,
        trace: P2PTrace? = null,
        discover: (DatagramSocket, Int) -> List<String> = { socket, ms -> discoverCandidates(socket, ms) },
        onStatus: (String) -> Unit = {},
        onItemProgress: (fileIdx: Int, bytesAcked: Long) -> Unit = { _, _ -> }
    ): BatchSendResult {
        if (items.isEmpty()) {
            return BatchSendResult(ok = true, completedCount = 0, bytesTransferred = 0L)
        }
        val base = serverUrl.trim().trimEnd('/')
        val peer = Triple(base, fromDeviceId, toDeviceId)
        val sessionId = "p2p_${AirClipNet.randomHex(8)}"
        trace?.begin(sessionId, recentFailures.recent(peer, System.nanoTime()))
        // Only setup spends the original selection's budget. Once the peer is
        // connected a large transfer may legitimately take much longer.
        fun expired() = BatchSendResult(false, 0, 0, errorCode = "P2P_TIMEOUT", errorMessage = "等待直连已超时")
        if (setupRemainingMs() <= 0) return expired()
        if (base.isEmpty() || token.isBlank()) {
            return BatchSendResult(
                ok = false,
                completedCount = 0,
                bytesTransferred = 0L,
                errorCode = "P2P_NOT_CONFIGURED",
                errorMessage = "未配置信令服务器或密钥"
            )
        }

        val socket = try {
            createTunedSocket()
        } catch (e: Exception) {
            return BatchSendResult(
                ok = false,
                completedCount = 0,
                bytesTransferred = 0L,
                errorCode = "P2P_SOCKET_ERROR",
                errorMessage = "P2P UDP 套接字不可用"
            )
        }

        val transport = DatagramSocketTransport(socket)
        try {
            onStatus("正在探测 P2P 候选地址...")
            val discoveryMs = minOf(setupRemainingMs(), STUN_TIMEOUT_MS.toLong())
            if (discoveryMs <= 0) return expired()
            val localCandidates = discover(socket, discoveryMs.toInt())
            trace?.candidates(true, parseCandidateAddresses(localCandidates))
            if (localCandidates.isEmpty()) {
                return BatchSendResult(
                    ok = false,
                    completedCount = 0,
                    bytesTransferred = 0L,
                    errorCode = "P2P_NO_CANDIDATES",
                    errorMessage = "未获取到本机 UDP 候选地址"
                )
            }

            val sessionKey = deriveSessionKey(token, sessionId)

            onStatus("正在通过信令协商 P2P 国内直连...")
            if (prefs?.loadConfig()?.disconnected == true) return BatchSendResult(false, 0, 0,
                errorCode = "ROUTE_DISABLED", errorMessage = "已断开服务器")
            val offerMs = minOf(setupRemainingMs(), OFFER_TIMEOUT_MS)
            if (offerMs <= 0) return expired()
            trace?.mark(P2PStep.OFFER, offerMs)
            val offerRes = postP2POffer(
                serverBaseUrl = base,
                token = token,
                sessionId = sessionId,
                fromDeviceId = fromDeviceId,
                toDeviceId = toDeviceId,
                candidates = localCandidates,
                timeoutMs = offerMs
            )
            if (!offerRes.ok) {
                if (offerRes.errorCode == "P2P_TIMEOUT") recentFailures.record(peer, System.nanoTime(), true)
                return BatchSendResult(
                    ok = false,
                    completedCount = 0,
                    bytesTransferred = 0L,
                    targetOffline = offerRes.targetOffline,
                    errorCode = offerRes.errorCode,
                    errorMessage = offerRes.errorMessage
                )
            }

            trace?.mark(P2PStep.ANSWER)
            val peerAddrs = parseCandidateAddresses(offerRes.candidates)
            trace?.candidates(false, peerAddrs)
            if (peerAddrs.isEmpty()) {
                return BatchSendResult(
                    ok = false,
                    completedCount = 0,
                    bytesTransferred = 0L,
                    errorCode = "P2P_NO_PEER_CANDIDATES",
                    errorMessage = "对端未返回可用的 UDP 候选地址"
                )
            }

            onStatus("正在 UDP 打洞建立国内直连...")
            val punchMs = minOf(setupRemainingMs(), PUNCH_TIMEOUT_MS)
            if (punchMs <= 0) return expired()
            trace?.mark(P2PStep.PUNCH, punchMs)
            val remoteAddr = punchAsInitiator(
                transport = transport,
                peerCandidates = peerAddrs,
                sessionKey = sessionKey,
                sessionId = sessionId,
                timeoutMs = punchMs
            )
            if (setupRemainingMs() <= 0) return expired()
            recentFailures.record(peer, System.nanoTime(), remoteAddr == null)
            if (remoteAddr == null) {
                val localFamilies = publicFamilies(parseCandidateAddresses(localCandidates))
                val common = localFamilies.intersect(publicFamilies(peerAddrs))
                return BatchSendResult(false, 0, 0, errorCode = "P2P_PUNCH_TIMEOUT",
                    errorMessage = if (common.isEmpty()) "UDP 打洞超时，双方缺少可配对的公网地址" else "UDP 打洞超时")
            }

            trace?.punched(remoteAddr)
            return sendBatchOnConnectedTransport(
                trace = trace,
                transport = transport,
                remoteAddr = remoteAddr,
                sessionKey = sessionKey,
                sessionId = sessionId,
                items = items,
                onItemProgress = onItemProgress,
                policyProvider = { prefs?.loadConfig()?.routes?.get(toDeviceId)?.policy },
                onPolicy = { if (prefs != null) Routes.exchange(prefs, toDeviceId, it, token) }
            )
        } catch (_: java.net.SocketException) {
            return BatchSendResult(false, 0, 0, errorCode = "P2P_SOCKET_ERROR", errorMessage = "P2P UDP 套接字不可用")
        } finally {
            transport.close()
        }
    }

    internal data class OfferResponse(
        val ok: Boolean,
        val candidates: List<String> = emptyList(),
        val targetOffline: Boolean = false,
        val errorCode: String? = null,
        val errorMessage: String? = null
    )

    private fun postP2POffer(
        serverBaseUrl: String,
        token: String,
        sessionId: String,
        fromDeviceId: String,
        toDeviceId: String,
        candidates: List<String>,
        timeoutMs: Long
    ): OfferResponse = try {
        val bodyJson = encodeOfferRequestJson(sessionId, fromDeviceId, toDeviceId, candidates)
        val req = Request.Builder()
            .url("$serverBaseUrl/api/v1/p2p/offer")
            .header("Authorization", "Bearer $token")
            .post(bodyJson.toRequestBody(jsonMediaType))
            .build()

        val call = AirClipNet.p2pSignalingClient().newCall(req)
        call.timeout().timeout(timeoutMs, TimeUnit.MILLISECONDS)
        call.execute().use { resp ->
            decodeOfferResponse(resp.code, resp.body?.string().orEmpty(), sessionId)
        }
    } catch (_: java.io.InterruptedIOException) {
        OfferResponse(false, errorCode = "P2P_TIMEOUT", errorMessage = "P2P 信令应答超时")
    } catch (_: Exception) {
        OfferResponse(false, errorCode = "P2P_SIGNAL_ERROR", errorMessage = "P2P 信令协商失败")
    }

    internal fun decodeOfferResponse(status: Int, raw: String, sessionId: String): OfferResponse {
        val json = runCatching { JSONObject(raw) }.getOrNull()
        if (status == 200 && json != null && json.optBoolean("ok") && json.optString("session_id") == sessionId) {
            val array = json.optJSONArray("candidates")
            val candidates = if (array == null) emptyList() else (0 until array.length()).mapNotNull { array.opt(it) as? String }
            return OfferResponse(true, candidates)
        }
        return when (json?.optString("code")) {
            "TARGET_OFFLINE" -> OfferResponse(false, targetOffline = true, errorCode = "TARGET_OFFLINE", errorMessage = "目标设备离线")
            "ROUTE_DISABLED" -> OfferResponse(false, errorCode = "ROUTE_DISABLED", errorMessage = "对方已关闭 P2P 直连")
            "P2P_TIMEOUT" -> OfferResponse(false, errorCode = "P2P_TIMEOUT", errorMessage = "P2P 信令应答超时")
            else -> OfferResponse(false, errorCode = "P2P_SIGNAL_ERROR", errorMessage = "P2P 信令协商失败")
        }
    }

    fun punchAsInitiator(
        transport: UdpTransport,
        peerCandidates: List<InetSocketAddress>,
        sessionKey: ByteArray,
        sessionId: String,
        timeoutMs: Long = PUNCH_TIMEOUT_MS
    ): InetSocketAddress? {
        if (peerCandidates.isEmpty()) return null
        val punchPkt = buildPunchPacket(TYPE_PUNCH, ROLE_INITIATOR, sessionKey, sessionId)
        val punchAckPkt = buildPunchPacket(TYPE_PUNCH_ACK, ROLE_INITIATOR, sessionKey, sessionId)
        fun nowMs() = TimeUnit.NANOSECONDS.toMillis(System.nanoTime())
        val deadline = nowMs() + timeoutMs
        var nextSendAt = nowMs()
        val targets = peerCandidates.toMutableSet()
        val recvBuf = ByteArray(2048)

        while (nowMs() < deadline) {
            val now = nowMs()
            if (now >= nextSendAt) {
                for (cand in targets) {
                    runCatching { transport.send(punchPkt, punchPkt.size, cand) }
                }
                nextSendAt = now + PUNCH_INTERVAL_MS
            }

            val waitMs = (minOf(deadline, nextSendAt) - nowMs()).toInt().coerceIn(1, 45)
            val pkt = transport.receive(recvBuf, waitMs) ?: continue
            if (nowMs() >= deadline) return null
            val punchType = verifyPunchPacket(pkt.data, pkt.length, sessionKey, sessionId, ROLE_RESPONDER)
            if (punchType == TYPE_PUNCH_ACK) return pkt.sender
            if (punchType == TYPE_PUNCH) {
                // A one-way path can win the first packet race. Keep probing all
                // paths, including the authenticated peer's observed NAT port.
                repeat(3) { runCatching { transport.send(punchAckPkt, punchAckPkt.size, pkt.sender) } }
                runCatching { transport.send(punchPkt, punchPkt.size, pkt.sender) }
                if (targets.size < peerCandidates.size + 8) targets.add(pkt.sender)
            }
        }
        return null
    }

    /**
     * Streams a multi-file batch over an already-punched UDP tunnel.
     * Public for direct loopback unit testing.
     */
    fun sendBatchOnConnectedTransport(
        transport: UdpTransport,
        remoteAddr: InetSocketAddress,
        sessionKey: ByteArray,
        sessionId: String,
        items: List<BatchItem>,
        policyProvider: () -> RoutePolicy? = { null },
        onPolicy: (JSONObject) -> Unit = {},
        trace: P2PTrace? = null,
        onItemProgress: (fileIdx: Int, bytesAcked: Long) -> Unit = { _, _ -> }
    ): BatchSendResult {
        val encCipher = Cipher.getInstance("AES/GCM/NoPadding")
        val decCipher = Cipher.getInstance("AES/GCM/NoPadding")
        val keySpec = SecretKeySpec(sessionKey, "AES")
        val punchAckPkt = buildPunchPacket(TYPE_PUNCH_ACK, ROLE_INITIATOR, sessionKey, sessionId)

        var nonceCounter = 0
        fun nextNonce(): Int {
            nonceCounter += 1
            return nonceCounter
        }

        var completedCount = 0
        var totalBytesSent = 0L
        val recvBuf = ByteArray(2048)

        for ((idx, item) in items.withIndex()) {
            val fileIdx = item.req.batchIndex.coerceAtLeast(0).let { if (items.size > 1) idx else it }
            val startMeta = FileStartMeta(
                batchId = item.req.batchId,
                batchIndex = item.req.batchIndex,
                batchTotal = item.req.batchTotal,
                fromDeviceId = item.req.fromDeviceId,
                fromDeviceName = item.req.fromDeviceName,
                toDeviceId = item.req.toDeviceId,
                kind = item.req.kind,
                filename = item.req.filename,
                mimeType = item.req.mimeType,
                size = item.req.size,
                syncSource = item.req.syncSource
            )

            var phase = SendPhase.START
            trace?.mark(P2PStep.FILE_START)
            try {
                val fileBytes = sendSingleFile(
                    advance = { phase = it; trace?.mark(it.step) },
                    transport = transport,
                    remoteAddr = remoteAddr,
                    sessionKey = sessionKey,
                    sessionId = sessionId,
                    punchAckPkt = punchAckPkt,
                    fileIdx = fileIdx,
                    meta = startMeta,
                    policy = policyProvider(),
                    onPolicy = onPolicy,
                    streamProvider = item.streamProvider,
                    nextNonce = ::nextNonce,
                    encCipher = encCipher,
                    decCipher = decCipher,
                    keySpec = keySpec,
                    recvBuf = recvBuf,
                    onProgress = { acked -> onItemProgress(idx, acked) }
                )
                TransferTasks.get(item.req)?.finish(true)
                completedCount += 1
                totalBytesSent += fileBytes
            } catch (e: Exception) {
                return BatchSendResult(
                    ok = false,
                    completedCount = completedCount,
                    bytesTransferred = totalBytesSent,
                    errorCode = if (e is RouteRejected) "ROUTE_DISABLED" else phase.code,
                    errorMessage = if (e is RouteRejected) e.message else phase.message
                )
            }
        }

        // §3.3: Send 3x SESSION_CLOSE frames gracefully
        repeat(3) {
            val closeFrame = sealFrame(
                sessionKey = sessionKey,
                type = TYPE_SESSION_CLOSE,
                role = ROLE_INITIATOR,
                fileIdx = 0,
                seq = 0,
                nonceCounter = nextNonce(),
                payload = ByteArray(0),
                reusableCipher = encCipher,
                reusableKeySpec = keySpec
            )
            runCatching { transport.send(closeFrame, closeFrame.size, remoteAddr) }
            if (it < 2) {
                runCatching { Thread.sleep(15L) }
            }
        }

        return BatchSendResult(
            ok = true,
            completedCount = completedCount,
            bytesTransferred = totalBytesSent
        )
    }

    private class SentChunk(
        val seq: Int,
        val data: ByteArray,
        var lastSentMs: Long,
        var retransmitted: Boolean = false,
        var acked: Boolean = false,
        var lastFastRetransmitMs: Long = 0L
    )

    private class RouteRejected : IOException("对方已关闭 P2P 直连")

    private enum class SendPhase(val step: P2PStep, val code: String, val message: String) {
        START(P2PStep.FILE_START, "P2P_START_ERROR", "P2P 文件开始未获确认"),
        READY(P2PStep.START_ACK, "P2P_BODY_ERROR", "P2P 已连接，未能读取文件或发送授权已失效"),
        SENDING(P2PStep.BODY, "P2P_DATA_ERROR", "P2P 正文传输中断，未获得首个数据确认"),
        ACKED(P2PStep.FIRST_DATA_ACK, "P2P_DATA_ERROR", "P2P 正文传输中断，已收到部分数据确认"),
        END(P2PStep.RECEIPT, "P2P_RECEIPT_ERROR", "P2P 最终回执不明"),
        REJECTED(P2PStep.PEER_ERROR, "P2P_PEER_REJECTED", "P2P 对端校验或保存失败"),
        RECEIVED(P2PStep.RECEIVED, "P2P_TRANSFER_ERROR", "P2P 已获回执，本地状态更新失败")
    }

    private fun sendSingleFile(
        advance: (SendPhase) -> Unit,
        transport: UdpTransport,
        remoteAddr: InetSocketAddress,
        sessionKey: ByteArray,
        sessionId: String,
        punchAckPkt: ByteArray,
        fileIdx: Int,
        meta: FileStartMeta,
        policy: RoutePolicy?,
        onPolicy: (JSONObject) -> Unit,
        streamProvider: () -> InputStream,
        nextNonce: () -> Int,
        encCipher: Cipher,
        decCipher: Cipher,
        keySpec: SecretKeySpec,
        recvBuf: ByteArray,
        onProgress: (Long) -> Unit
    ): Long {
        // 1. FILE_START handshake (retry every 150ms, up to 2000ms)
        val startPayload = encodeFileStartJson(meta, policy).toByteArray(Charsets.UTF_8)
        val startDeadline = System.currentTimeMillis() + 2000L
        var nextStartSend = 0L
        var startAcked = false
        while (System.currentTimeMillis() < startDeadline && !startAcked) {
            val now = System.currentTimeMillis()
            if (now >= nextStartSend) {
                val frame = sealFrame(
                    sessionKey = sessionKey,
                    type = TYPE_FILE_START,
                    role = ROLE_INITIATOR,
                    fileIdx = fileIdx,
                    seq = 0,
                    nonceCounter = nextNonce(),
                    payload = startPayload,
                    reusableCipher = encCipher,
                    reusableKeySpec = keySpec
                )
                transport.send(frame, frame.size, remoteAddr)
                nextStartSend = now + 150L
            }
            val waitMs = (minOf(startDeadline, nextStartSend) - System.currentTimeMillis()).toInt().coerceIn(5, 50)
            val pkt = transport.receive(recvBuf, waitMs) ?: continue
            if (verifyPunchPacket(pkt.data, pkt.length, sessionKey, sessionId, ROLE_RESPONDER) == TYPE_PUNCH) {
                runCatching { transport.send(punchAckPkt, punchAckPkt.size, pkt.sender) }
                continue
            }
            val decoded = openFrame(sessionKey, pkt.data, pkt.length, ROLE_RESPONDER, decCipher, keySpec) ?: continue
            if (decoded.fileIdx != fileIdx || (decoded.type != TYPE_FILE_START_ACK && decoded.type != TYPE_SESSION_CLOSE)) continue
            val reply = if (decoded.payload.isEmpty()) null else runCatching { JSONObject(String(decoded.payload, Charsets.UTF_8)) }.getOrNull()
            reply?.optJSONObject("policy")?.let(onPolicy)
            if (decoded.type == TYPE_SESSION_CLOSE && reply?.optString("code") == "ROUTE_DISABLED") throw RouteRejected()
            startAcked = decoded.type == TYPE_FILE_START_ACK
        }
        if (!startAcked) {
            throw IOException("P2P 等待对端 FILE_START_ACK 超时")
        }

        advance(SendPhase.READY)
        // 2. Streaming DATA transfer with 256-packet sliding window, SACK fast-retransmit & adaptive RTO
        val sha256 = MessageDigest.getInstance("SHA-256")
        val unacked = TreeMap<Int, SentChunk>()
        var baseSeq = 0
        var nextSeqToRead = 0
        var eofReached = false
        var totalBytesRead = 0L
        var bytesAcked = 0L

        var cwnd = INIT_CWND
        var peerRwnd = MAX_WINDOW
        var srttMs = 40.0
        var rttInitialized = false
        var rtoMs = 150L
        var lastBackoffMs = 0L
        var lastProgressMs = System.currentTimeMillis()

        fun updateRtt(sampleMs: Long) {
            val clamped = sampleMs.coerceIn(2L, 2000L).toDouble()
            srttMs = if (!rttInitialized) {
                rttInitialized = true
                clamped
            } else {
                srttMs * 0.875 + clamped * 0.125
            }
            rtoMs = (2.5 * srttMs).toLong().coerceIn(60L, 500L)
        }

        fun sendDataChunk(chunk: SentChunk, nowMs: Long) {
            val frame = sealFrame(
                sessionKey = sessionKey,
                type = TYPE_DATA,
                role = ROLE_INITIATOR,
                fileIdx = fileIdx,
                seq = chunk.seq,
                nonceCounter = nextNonce(),
                payload = chunk.data,
                reusableCipher = encCipher,
                reusableKeySpec = keySpec
            )
            transport.send(frame, frame.size, remoteAddr)
            chunk.lastSentMs = nowMs
        }

        streamProvider().use { rawIn ->
            while (!eofReached || baseSeq < nextSeqToRead) {
                val task=TransferTasks.get(meta.batchId,meta.batchIndex)
                if(task?.state=="cancelled") throw IOException("传输已取消")
                if(task?.state=="paused" || task?.remote=="paused") {task.await();lastProgressMs=System.currentTimeMillis()}
                val nowBeforeSend = System.currentTimeMillis()
                if (nowBeforeSend - lastProgressMs > STALL_TIMEOUT_MS) {
                    throw IOException("P2P 传输超时（15 秒无进展）")
                }

                // Fill window on demand (never holds > MAX_WINDOW * 1200B in RAM)
                val effectiveWindow = minOf(cwnd, peerRwnd, MAX_WINDOW).coerceAtLeast(1)
                while (!eofReached && (nextSeqToRead - baseSeq) < effectiveWindow) {
                    val chunkBytes = readExactUpTo(rawIn, CHUNK_SIZE)
                    if (chunkBytes.isEmpty()) {
                        eofReached = true
                        break
                    }
                    sha256.update(chunkBytes)
                    totalBytesRead += chunkBytes.size
                    if (nextSeqToRead == 0) advance(SendPhase.SENDING)
                    val sentNow = System.currentTimeMillis()
                    val chunk = SentChunk(seq = nextSeqToRead, data = chunkBytes, lastSentMs = sentNow)
                    unacked[nextSeqToRead] = chunk
                    sendDataChunk(chunk, sentNow)
                    nextSeqToRead += 1
                }

                if (eofReached && baseSeq >= nextSeqToRead) break

                // Check RTO timeouts for unacked packets
                val nowRto = System.currentTimeMillis()
                var hadTimeout = false
                var earliestDeadline = nowRto + rtoMs
                for (entry in unacked.values) {
                    if (entry.acked) continue
                    val age = nowRto - entry.lastSentMs
                    if (age >= rtoMs) {
                        entry.retransmitted = true
                        sendDataChunk(entry, nowRto)
                        hadTimeout = true
                    } else {
                        val deadline = entry.lastSentMs + rtoMs
                        if (deadline < earliestDeadline) earliestDeadline = deadline
                    }
                }
                if (hadTimeout && (nowRto - lastBackoffMs >= rtoMs)) {
                    cwnd = maxOf(MIN_CWND, (cwnd * 3) / 4)
                    lastBackoffMs = nowRto
                }

                // Wait for SACK frames (short timeout bounded by next RTO)
                val waitMs = (earliestDeadline - System.currentTimeMillis()).toInt().coerceIn(5, 25)
                val pkt = transport.receive(recvBuf, waitMs) ?: continue
                if (verifyPunchPacket(pkt.data, pkt.length, sessionKey, sessionId, ROLE_RESPONDER) == TYPE_PUNCH) {
                    runCatching { transport.send(punchAckPkt, punchAckPkt.size, pkt.sender) }
                    continue
                }
                val frame = openFrame(sessionKey, pkt.data, pkt.length, ROLE_RESPONDER, decCipher, keySpec) ?: continue
                if (frame.fileIdx != fileIdx) continue

                if (frame.type == TYPE_SACK) {
                    val sack = decodeSack(frame.payload) ?: continue
                    if (sack.ackBase !in 0..nextSeqToRead) continue
                    val first = bytesAcked == 0L
                    val recvNow = System.currentTimeMillis()
                    peerRwnd = sack.rwnd.coerceIn(1, MAX_WINDOW)

                    var progressed = false
                    val oldBase = baseSeq
                    if (sack.ackBase > baseSeq) {
                        val iter = unacked.entries.iterator()
                        while (iter.hasNext()) {
                            val e = iter.next()
                            if (e.key < sack.ackBase) {
                                val c = e.value
                                if (!c.acked) {
                                    bytesAcked += c.data.size
                                    if (!c.retransmitted) {
                                        updateRtt(recvNow - c.lastSentMs)
                                    }
                                }
                                iter.remove()
                                progressed = true
                            } else {
                                break
                            }
                        }
                        baseSeq = sack.ackBase
                    }

                    // Mark SACKed out-of-order packets & compute highest acked count for fast retransmit
                    var totalHigherAcked = 0
                    val orderedUnacked = ArrayList<SentChunk>(unacked.size)
                    for (c in unacked.values) {
                        if (!c.acked && sack.isSacked(c.seq)) {
                            c.acked = true
                            bytesAcked += c.data.size
                            if (!c.retransmitted) {
                                updateRtt(recvNow - c.lastSentMs)
                            }
                            progressed = true
                        }
                        if (c.acked) totalHigherAcked += 1
                        orderedUnacked.add(c)
                    }

                    // §3.5 Fast Retransmit: >= 3 higher-seq packets acked after an unacked packet
                    val fastCooldownMs = maxOf(15L, (srttMs * 0.75).toLong())
                    var seenAcked = 0
                    for (c in orderedUnacked) {
                        if (c.acked) {
                            seenAcked += 1
                        } else {
                            val higherAcked = totalHigherAcked - seenAcked
                            if (higherAcked >= 3 && (recvNow - c.lastFastRetransmitMs >= fastCooldownMs)) {
                                c.retransmitted = true
                                c.lastFastRetransmitMs = recvNow
                                sendDataChunk(c, recvNow)
                            }
                        }
                    }

                    if (baseSeq > oldBase) {
                        val delta = (baseSeq - oldBase).coerceIn(1, 16)
                        cwnd = (cwnd + delta).coerceAtMost(MAX_WINDOW)
                    }
                    if (progressed) {
                        if (first) advance(SendPhase.ACKED)
                        lastProgressMs = recvNow
                        onProgress(bytesAcked)
                    }
                }
            }
        }

        // 3. FILE_END handshake (40-byte payload: totalBytes uint64 BE + 32B SHA-256)
        advance(SendPhase.END)
        val fileEndPayload = encodeFileEnd(totalBytesRead, sha256.digest())
        val endDeadline = System.currentTimeMillis() + 8000L
        var nextEndSend = 0L
        while (System.currentTimeMillis() < endDeadline) {
            val now = System.currentTimeMillis()
            if (now >= nextEndSend) {
                val frame = sealFrame(
                    sessionKey = sessionKey,
                    type = TYPE_FILE_END,
                    role = ROLE_INITIATOR,
                    fileIdx = fileIdx,
                    seq = nextSeqToRead,
                    nonceCounter = nextNonce(),
                    payload = fileEndPayload,
                    reusableCipher = encCipher,
                    reusableKeySpec = keySpec
                )
                transport.send(frame, frame.size, remoteAddr)
                nextEndSend = now + 150L
            }
            val waitMs = (minOf(endDeadline, nextEndSend) - System.currentTimeMillis()).toInt().coerceIn(5, 50)
            val pkt = transport.receive(recvBuf, waitMs) ?: continue
            val decoded = openFrame(sessionKey, pkt.data, pkt.length, ROLE_RESPONDER, decCipher, keySpec) ?: continue
            if (decoded.type == TYPE_FILE_END_ACK && decoded.fileIdx == fileIdx && decoded.payload.size == 1) {
                return if (decoded.payload[0] == FILE_END_OK) {
                    advance(SendPhase.RECEIVED)
                    onProgress(totalBytesRead)
                    totalBytesRead
                } else {
                    advance(SendPhase.REJECTED)
                    throw IOException("P2P 对端校验或保存失败")
                }
            }
        }

        throw IOException("P2P 等待对端 FILE_END_ACK 超时")
    }

    // =========================================================================
    // P2P Responder — Punch + Constant-Memory Streaming Multi-File Receive
    // =========================================================================

    /**
     * Full responder handler wired into ReceiverForegroundService when WS receives `p2p_offer`:
     *  1. Binds UDP socket & runs STUN
     *  2. Invokes [sendAnswer] with our candidates immediately
     *  3. Punches initiator's candidates while accepting PUNCH / FILE_START
     *  4. Streams multi-file batch with constant ~512 KB RAM directly into [onReceiveFile]
     */
    fun handleIncomingOffer(
        token: String,
        sessionId: String,
        peerCandidateStrings: List<String>,
        sendAnswer: (localCandidates: List<String>) -> Boolean,
        trace: P2PTrace = P2PTrace(sessionId = sessionId),
        discover: (DatagramSocket, Int) -> List<String> = { socket, ms -> discoverCandidates(socket, ms) },
        onActivity: () -> Unit = {},
        negotiate: (FileStartMeta, JSONObject?) -> Pair<Boolean, RoutePolicy?> = { _, _ -> true to null },
        onReceiveFile: (meta: FileStartMeta, stream: InputStream) -> Boolean
    ): SessionReceiveResult {
        trace.begin(sessionId, retry = false)
        fun failed(code: String, message: String): SessionReceiveResult {
            trace.fail(code)
            trace.finish(null, false)
            return SessionReceiveResult(false, 0, 0, message)
        }
        val socket = try {
            createTunedSocket()
        } catch (_: Exception) {
            return failed("P2P_SOCKET_ERROR", "P2P UDP 套接字不可用")
        }
        val transport = DatagramSocketTransport(socket)
        try {
            val localCandidates = discover(socket, STUN_TIMEOUT_MS)
            trace.candidates(true, parseCandidateAddresses(localCandidates))
            val peerAddrs = parseCandidateAddresses(peerCandidateStrings)
            trace.candidates(false, peerAddrs)
            if (!runCatching { sendAnswer(localCandidates) }.getOrDefault(false)) {
                return failed("P2P_ANSWER_REJECTED", "P2P 应答未进入 WebSocket 发送队列")
            }
            trace.mark(P2PStep.ANSWER_QUEUED)
            if (localCandidates.isEmpty()) return failed("P2P_NO_CANDIDATES", "未获取到本机 UDP 候选地址")
            if (peerAddrs.isEmpty()) return failed("P2P_NO_PEER_CANDIDATES", "未收到可用的对端 UDP 候选地址")
            val sessionKey = deriveSessionKey(token, sessionId)
            val result = runResponderSession(
                trace = trace,
                transport = transport,
                peerCandidates = peerAddrs,
                sessionKey = sessionKey,
                sessionId = sessionId,
                onActivity = onActivity,
                negotiate = negotiate,
                onReceiveFile = onReceiveFile
            )
            trace.finish(if (result.filesReceived > 0) "p2p" else null, result.ok)
            return result
        } catch (_: Exception) {
            return failed("P2P_RECEIVE_ERROR", "P2P 接收中断")
        } finally {
            transport.close()
        }
    }

    /**
     * Core responder loop (public for loopback UDP unit tests).
     */
    fun runResponderSession(
        transport: UdpTransport,
        peerCandidates: List<InetSocketAddress>,
        sessionKey: ByteArray,
        sessionId: String,
        punchTimeoutMs: Long = PUNCH_TIMEOUT_MS,
        trace: P2PTrace? = null,
        onActivity: () -> Unit = {},
        negotiate: (FileStartMeta, JSONObject?) -> Pair<Boolean, RoutePolicy?> = { _, _ -> true to null },
        onReceiveFile: (meta: FileStartMeta, stream: InputStream) -> Boolean
    ): SessionReceiveResult {
        val encCipher = Cipher.getInstance("AES/GCM/NoPadding")
        val decCipher = Cipher.getInstance("AES/GCM/NoPadding")
        val keySpec = SecretKeySpec(sessionKey, "AES")

        val punchPkt = buildPunchPacket(TYPE_PUNCH, ROLE_RESPONDER, sessionKey, sessionId)
        val punchAckPkt = buildPunchPacket(TYPE_PUNCH_ACK, ROLE_RESPONDER, sessionKey, sessionId)
        val recvBuf = ByteArray(65535) // FILE_START metadata can exceed a single 2 KiB buffer.

        // Phase 1: Punch until verified PUNCH / PUNCH_ACK or direct encrypted FILE_START
        var remoteAddr: InetSocketAddress? = null
        var firstFrame: Frame? = null
        // Match the Windows responder's grace for answer delivery through WS + HTTP.
        trace?.mark(P2PStep.PUNCH, punchTimeoutMs + 1500L)
        val punchDeadline = System.currentTimeMillis() + punchTimeoutMs + 1500L
        var nextPunchSend = 0L

        while (System.currentTimeMillis() < punchDeadline && remoteAddr == null) {
            val now = System.currentTimeMillis()
            if (now >= nextPunchSend) {
                for (cand in peerCandidates) {
                    runCatching { transport.send(punchPkt, punchPkt.size, cand) }
                }
                nextPunchSend = now + PUNCH_INTERVAL_MS
            }
            val waitMs = (minOf(punchDeadline, nextPunchSend) - System.currentTimeMillis()).toInt().coerceIn(5, 45)
            val pkt = transport.receive(recvBuf, waitMs) ?: continue

            val punchType = verifyPunchPacket(pkt.data, pkt.length, sessionKey, sessionId, ROLE_INITIATOR)
            if (punchType != null) {
                remoteAddr = pkt.sender
                if (punchType == TYPE_PUNCH) {
                    repeat(3) {
                        runCatching { transport.send(punchAckPkt, punchAckPkt.size, pkt.sender) }
                    }
                }
                break
            }

            // §3.2: Responder may directly receive a valid encrypted FILE_START frame
            val decoded = openFrame(sessionKey, pkt.data, pkt.length, ROLE_INITIATOR, decCipher, keySpec)
            if (decoded != null && decoded.type == TYPE_FILE_START) {
                remoteAddr = pkt.sender
                firstFrame = decoded
                break
            }
        }

        if (remoteAddr == null) {
            trace?.fail("P2P_PUNCH_TIMEOUT")
            return SessionReceiveResult(false, 0, 0, "P2P 应答端打洞超时")
        }
        var lockedRemote: InetSocketAddress = remoteAddr
        trace?.punched(lockedRemote)

        // Phase 2: Multi-file streaming receive
        var nonceCounter = 0
        fun nextNonce(): Int {
            nonceCounter += 1
            return nonceCounter
        }

        val sinkExecutor = Executors.newSingleThreadExecutor()
        var activeFileIdx: Int? = null
        var activeMeta: FileStartMeta? = null
        var activeExpectedSeq = 0
        var activeBytesWritten = 0L
        var activeSha256: MessageDigest? = null
        var activeOoo = TreeMap<Int, ByteArray>()
        var activeStream: ChunkQueueInputStream? = null
        var activeSinkFuture: Future<Boolean>? = null
        var pendingFileEnd: FileEndPayload? = null
        var packetsSinceSack = 0
        var lastSackSentMs = System.currentTimeMillis()
        var lastActivityMs = System.currentTimeMillis()

        val completedFiles = HashMap<Int, Byte>()
        val batchIndices = HashSet<Int>()
        var declaredBatch: String? = null
        var expectedFiles = 0
        var interrupted = false
        var filesReceived = 0
        var sessionTotalBytes = 0L

        var routeReply = ByteArray(0)
        var rejected = false
        fun sendControl(type: Byte, fileIdx: Int, seq: Int, payload: ByteArray, repeatCount: Int = 1): Boolean {
            var sent = false
            repeat(repeatCount) {
                val frame = sealFrame(
                    sessionKey = sessionKey,
                    type = type,
                    role = ROLE_RESPONDER,
                    fileIdx = fileIdx,
                    seq = seq,
                    nonceCounter = nextNonce(),
                    payload = payload,
                    reusableCipher = encCipher,
                    reusableKeySpec = keySpec
                )
                if (runCatching { transport.send(frame, frame.size, lockedRemote) }.isSuccess) sent = true
            }
            return sent
        }

        fun sendSackNow(fileIdx: Int) {
            val qSize = activeStream?.queuedCount() ?: 0
            val rwnd = (MAX_WINDOW - activeOoo.size - qSize).coerceIn(1, MAX_WINDOW)
            val bitmap = buildSackBitmap(activeExpectedSeq, activeOoo.keys)
            val sackPayload = encodeSack(activeExpectedSeq, bitmap, rwnd)
            if (sendControl(TYPE_SACK, fileIdx, activeExpectedSeq, sackPayload) && activeBytesWritten > 0) {
                trace?.mark(P2PStep.FIRST_DATA_ACK)
            }
            packetsSinceSack = 0
            lastSackSentMs = System.currentTimeMillis()
        }

        fun abortActiveFile(reason: String) {
            interrupted = true
            activeStream?.abort(IOException(reason))
            activeSinkFuture?.let { f -> runCatching { f.get(3, TimeUnit.SECONDS) } }
            activeFileIdx = null
            activeMeta = null
            activeStream = null
            activeSinkFuture = null
            activeSha256 = null
            activeOoo.clear()
            pendingFileEnd = null
        }

        fun tryFinalizeActiveFile() {
            val fIdx = activeFileIdx ?: return
            val endInfo = pendingFileEnd ?: return
            if (activeBytesWritten < endInfo.totalBytes) {
                // Tail DATA packets still in flight; nudge sender with immediate SACK
                sendSackNow(fIdx)
                return
            }

            val actualDigest = activeSha256?.digest() ?: ByteArray(0)
            val expectedSize = activeMeta?.size ?: -1L
            val valid = (activeBytesWritten == endInfo.totalBytes) &&
                (expectedSize < 0 || expectedSize == activeBytesWritten) && activeOoo.isEmpty() &&
                MessageDigest.isEqual(actualDigest, endInfo.sha256)

            trace?.mark(P2PStep.RECEIPT)
            var status = FILE_END_ERR
            if (valid) {
                activeStream?.finishEof()
                val sinkOk = try {
                    activeSinkFuture?.get(15, TimeUnit.SECONDS) ?: false
                } catch (_: Exception) {
                    false
                }
                if (sinkOk) {
                    status = FILE_END_OK
                    filesReceived += 1
                    sessionTotalBytes += activeBytesWritten
                }
            } else {
                activeStream?.abort(IOException("P2P 文件 SHA-256 或长度校验失败"))
                activeSinkFuture?.let { f -> runCatching { f.get(3, TimeUnit.SECONDS) } }
            }
            // Cache negative receipts too. A delayed retransmission must never reopen the sink.
            completedFiles[fIdx] = status
            if (status != FILE_END_OK) trace?.fail("P2P_RECEIVE_ERROR")
            if (sendControl(TYPE_FILE_END_ACK, fIdx, activeExpectedSeq, byteArrayOf(status), repeatCount = 3)) {
                trace?.mark(P2PStep.RECEIPT_SENT)
            }

            activeFileIdx = null
            activeMeta = null
            activeStream = null
            activeSinkFuture = null
            activeSha256 = null
            activeOoo.clear()
            pendingFileEnd = null
            packetsSinceSack = 0
        }

        fun flushContiguous(): Boolean {
            val stream = activeStream ?: return false
            val digest = activeSha256 ?: return false
            while (true) {
                val nextChunk = activeOoo.remove(activeExpectedSeq) ?: break
                digest.update(nextChunk)
                activeBytesWritten += nextChunk.size
                if (!stream.offerChunk(nextChunk)) {
                    return false
                }
                activeExpectedSeq += 1
            }
            return true
        }

        fun handleFrame(frame: Frame): Boolean {
            lastActivityMs = System.currentTimeMillis()
            onActivity()

            when (frame.type) {
                TYPE_SESSION_CLOSE -> {
                    if (activeFileIdx != null) {
                        abortActiveFile("对端关闭会话")
                    }
                    return false // end session loop
                }

                TYPE_FILE_START -> {
                    if (frame.fileIdx in completedFiles) {
                        sendControl(TYPE_FILE_START_ACK, frame.fileIdx, 0, routeReply)
                        return true
                    }
                    if (activeFileIdx == frame.fileIdx) {
                        // Duplicate FILE_START retransmission
                        sendControl(TYPE_FILE_START_ACK, frame.fileIdx, 0, routeReply)
                        return true
                    }
                    if (activeFileIdx != null) {
                        abortActiveFile("切换到新文件")
                    }
                    val raw = String(frame.payload, Charsets.UTF_8)
                    val meta = decodeFileStartJson(raw) ?: return true
                    trace?.bindBatch(meta.batchId)
                    trace?.mark(P2PStep.FILE_START)
                    if (declaredBatch == null) {
                        declaredBatch = meta.batchId
                        expectedFiles = meta.batchTotal
                    }
                    if (declaredBatch != meta.batchId || meta.batchTotal != expectedFiles ||
                        meta.batchIndex !in 0 until expectedFiles || !batchIndices.add(meta.batchIndex)) {
                        interrupted = true
                        return false
                    }
                    val incoming = runCatching { JSONObject(raw).optJSONObject("policy") }.getOrNull()
                    val (accepted, policy) = negotiate(meta, incoming)
                    val reply = JSONObject().put("policy", policy?.json())
                    if (!accepted) {
                        rejected = true
                        val error = reply.put("code", "ROUTE_DISABLED").toString().toByteArray()
                        sendControl(TYPE_SESSION_CLOSE, frame.fileIdx, 0, error, repeatCount = 3)
                        return false
                    }
                    routeReply = if (policy == null) ByteArray(0) else reply.toString().toByteArray()
                    val chunkStream = ChunkQueueInputStream(capacity = 64)
                    activeFileIdx = frame.fileIdx
                    activeMeta = meta
                    activeExpectedSeq = 0
                    activeBytesWritten = 0L
                    activeSha256 = MessageDigest.getInstance("SHA-256")
                    activeOoo = TreeMap()
                    activeStream = chunkStream
                    pendingFileEnd = null
                    packetsSinceSack = 0
                    lastSackSentMs = System.currentTimeMillis()
                    activeSinkFuture = sinkExecutor.submit(Callable {
                        try {
                            onReceiveFile(meta, chunkStream)
                        } catch (_: Exception) {
                            false
                        }
                    })
                    if (sendControl(TYPE_FILE_START_ACK, frame.fileIdx, 0, routeReply)) trace?.mark(P2PStep.START_ACK)
                }

                TYPE_DATA -> {
                    val fIdx = activeFileIdx ?: return true
                    if (frame.fileIdx != fIdx) return true

                    val seq = frame.seq
                    val now = System.currentTimeMillis()
                    var outOfOrderGap = false

                    if (seq < activeExpectedSeq) {
                        // Duplicate already flushed
                        packetsSinceSack += 1
                    } else if (seq == activeExpectedSeq) {
                        val stream = activeStream
                        val digest = activeSha256
                        if (stream != null && digest != null) {
                            digest.update(frame.payload)
                            activeBytesWritten += frame.payload.size
                            if (!stream.offerChunk(frame.payload)) {
                                abortActiveFile("本地写入流关闭")
                                return true
                            }
                            activeExpectedSeq += 1
                            if (!flushContiguous()) {
                                abortActiveFile("本地写入流关闭")
                                return true
                            }
                        }
                        packetsSinceSack += 1
                        if (activeOoo.isNotEmpty()) {
                            outOfOrderGap = true
                        }
                    } else if (seq <= activeExpectedSeq + MAX_WINDOW) {
                        if (!activeOoo.containsKey(seq)) {
                            activeOoo[seq] = frame.payload
                        }
                        outOfOrderGap = true
                    }

                    val expectedSize = activeMeta?.size ?: -1L
                    val reachedKnownEnd = expectedSize >= 0L && activeBytesWritten >= expectedSize && activeOoo.isEmpty()

                    if (pendingFileEnd != null && activeBytesWritten >= pendingFileEnd!!.totalBytes) {
                        tryFinalizeActiveFile()
                    } else if (outOfOrderGap || reachedKnownEnd || packetsSinceSack >= 8 || (now - lastSackSentMs >= 15L)) {
                        sendSackNow(fIdx)
                    }
                }

                TYPE_FILE_END -> {
                    completedFiles[frame.fileIdx]?.let { status ->
                        sendControl(TYPE_FILE_END_ACK, frame.fileIdx, frame.seq, byteArrayOf(status), repeatCount = 2)
                        return true
                    }
                    if (activeFileIdx != frame.fileIdx) return true
                    val endInfo = decodeFileEnd(frame.payload) ?: return true
                    pendingFileEnd = endInfo
                    tryFinalizeActiveFile()
                }
            }
            return true
        }

        try {
            var keepRunning = true
            if (firstFrame != null) {
                keepRunning = handleFrame(firstFrame)
            }

            while (keepRunning) {
                val now = System.currentTimeMillis()
                val job=activeMeta?.let{TransferTasks.get(it.batchId,it.batchIndex)}
                if(job?.state=="cancelled"){abortActiveFile("已取消");break}
                if(job?.state=="paused" || job?.remote=="paused") lastActivityMs=now
                if (now - lastActivityMs > STALL_TIMEOUT_MS) {
                    if (activeFileIdx != null) {
                        abortActiveFile("P2P 接收超时（15 秒无活动）")
                    }
                    break
                }

                val activeIdx = activeFileIdx
                if (activeIdx != null && (packetsSinceSack > 0 || pendingFileEnd != null) && (now - lastSackSentMs >= 15L)) {
                    sendSackNow(activeIdx)
                }

                val pkt = transport.receive(recvBuf, 15) ?: continue
                if (verifyPunchPacket(pkt.data, pkt.length, sessionKey, sessionId, ROLE_INITIATOR) == TYPE_PUNCH) {
                    repeat(2) {
                        runCatching { transport.send(punchAckPkt, punchAckPkt.size, pkt.sender) }
                    }
                    continue
                }

                val frame = openFrame(sessionKey, pkt.data, pkt.length, ROLE_INITIATOR, decCipher, keySpec) ?: continue
                // IPv4 and IPv6 punches can cross. Reply on the path actually chosen
                // by the sender only after verifying the role and AES-GCM tag.
                lockedRemote = pkt.sender
                keepRunning = handleFrame(frame)
            }

            val error = when {
                rejected -> "P2P 直连未获授权"
                FILE_END_ERR in completedFiles.values -> "P2P 本机校验或保存失败"
                interrupted || filesReceived == 0 || filesReceived != expectedFiles -> "P2P 接收未完成"
                else -> null
            }
            if (rejected) trace?.fail("ROUTE_DISABLED")
            else if (error != null && FILE_END_ERR !in completedFiles.values) trace?.fail("P2P_INCOMPLETE")
            return SessionReceiveResult(error == null, filesReceived, sessionTotalBytes, error)
        } finally {
            if (activeFileIdx != null) {
                abortActiveFile("会话结束")
            }
            sinkExecutor.shutdownNow()
        }
    }

    // =========================================================================
    // Bounded Streaming InputStream (~76 KB queue -> constant RAM)
    // =========================================================================

    private class ChunkQueueInputStream(capacity: Int) : InputStream() {
        private val queue = ArrayBlockingQueue<ByteArray>(capacity)
        private val abortCause = AtomicReference<IOException?>(null)
        private var current: ByteArray? = null
        private var pos = 0
        private var eof = false

        fun queuedCount(): Int = queue.size

        fun offerChunk(bytes: ByteArray): Boolean {
            if (abortCause.get() != null) return false
            if (bytes.isEmpty()) return true
            return try {
                queue.offer(bytes, 15, TimeUnit.SECONDS)
            } catch (_: InterruptedException) {
                false
            }
        }

        fun finishEof() {
            if (abortCause.get() != null) return
            try {
                queue.offer(EOF_SENTINEL, 15, TimeUnit.SECONDS)
            } catch (_: InterruptedException) {
            }
        }

        fun abort(cause: IOException) {
            if (abortCause.compareAndSet(null, cause)) {
                queue.clear()
                queue.offer(ABORT_SENTINEL)
            }
        }

        override fun read(): Int {
            val single = ByteArray(1)
            val n = read(single, 0, 1)
            return if (n == -1) -1 else (single[0].toInt() and 0xFF)
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (len == 0) return 0
            if (eof) return -1
            abortCause.get()?.let { throw it }

            while (current == null || pos >= current!!.size) {
                val next = try {
                    queue.take()
                } catch (e: InterruptedException) {
                    throw IOException("读取被中断", e)
                }
                if (next === ABORT_SENTINEL) {
                    throw (abortCause.get() ?: IOException("P2P 流已中止"))
                }
                if (next === EOF_SENTINEL) {
                    eof = true
                    return -1
                }
                current = next
                pos = 0
            }

            val cur = current!!
            val avail = cur.size - pos
            val toCopy = minOf(len, avail)
            System.arraycopy(cur, pos, b, off, toCopy)
            pos += toCopy
            return toCopy
        }

        override fun close() {
            abort(IOException("接收流已关闭"))
        }

        companion object {
            private val EOF_SENTINEL = ByteArray(0)
            private val ABORT_SENTINEL = ByteArray(0)
        }
    }

    // =========================================================================
    // Byte Helpers & Dependency-Free RFC 8259 JSON (JVM unit-test safe)
    // =========================================================================

    private fun readExactUpTo(input: InputStream, maxBytes: Int): ByteArray {
        val buf = ByteArray(maxBytes)
        var offset = 0
        while (offset < maxBytes) {
            val n = input.read(buf, offset, maxBytes - offset)
            if (n == -1) break
            offset += n
        }
        return if (offset == 0) {
            ByteArray(0)
        } else if (offset == maxBytes) {
            buf
        } else {
            buf.copyOf(offset)
        }
    }

    private fun isGlobalV6(ip: InetAddress): Boolean =
        ip.address.size == 16 && (ip.address[0].toInt() and 0xe0) == 0x20

    internal fun publicFamilies(addresses: List<InetSocketAddress>): Set<Int> =
        addresses.mapNotNull { addr ->
            val ip = addr.address
            val b = ip.address
            when {
                isGlobalV6(ip) -> 6
                b.size != 4 || ip.isSiteLocalAddress || ip.isLoopbackAddress || ip.isLinkLocalAddress -> null
                b[0].toInt() == 100 && (b[1].toInt() and 0xc0) == 0x40 -> null // 100.64.0.0/10
                else -> 4
            }
        }.toSet()

    internal fun parseCandidateAddresses(candidates: List<String>): List<InetSocketAddress> {
        val out = LinkedHashSet<InetSocketAddress>()
        for (raw in candidates) {
            val trimmed = raw.trim()
            val colon = trimmed.lastIndexOf(':')
            if (colon <= 0 || colon >= trimmed.length - 1) continue
            val host = trimmed.substring(0, colon)
            val port = trimmed.substring(colon + 1).toIntOrNull() ?: continue
            if (port !in 1..65535) continue
            // Numeric literals only. A DNS lookup here can outlive the punch budget.
            val ip = if (host.startsWith('[') && host.endsWith(']') && ':' in host && '%' !in host) {
                runCatching { InetAddress.getByName(host.substring(1, host.length - 1)) }.getOrNull()
            } else {
                val parts = host.split('.')
                if (parts.size != 4 || parts.any { it.isEmpty() || it.length > 3 || it.any { ch -> ch !in '0'..'9' } || it.toInt() > 255 }) continue
                InetAddress.getByAddress(ByteArray(4) { parts[it].toInt().toByte() })
            } ?: continue
            if (ip.isAnyLocalAddress || ip.isLinkLocalAddress || ip.isMulticastAddress || ip.hostAddress == "255.255.255.255") continue
            out.add(InetSocketAddress(ip, port))
        }
        return out.toList()
    }

    private fun hasMagic(buf: ByteArray, length: Int): Boolean {
        return length >= 4 &&
            buf[0] == MAGIC[0] &&
            buf[1] == MAGIC[1] &&
            buf[2] == MAGIC[2] &&
            buf[3] == MAGIC[3]
    }

    private fun writeUint16BE(buf: ByteArray, offset: Int, value: Int) {
        buf[offset] = ((value ushr 8) and 0xFF).toByte()
        buf[offset + 1] = (value and 0xFF).toByte()
    }

    private fun readUint16BE(buf: ByteArray, offset: Int): Int {
        return ((buf[offset].toInt() and 0xFF) shl 8) or
            (buf[offset + 1].toInt() and 0xFF)
    }

    private fun writeUint32BE(buf: ByteArray, offset: Int, value: Int) {
        buf[offset] = ((value ushr 24) and 0xFF).toByte()
        buf[offset + 1] = ((value ushr 16) and 0xFF).toByte()
        buf[offset + 2] = ((value ushr 8) and 0xFF).toByte()
        buf[offset + 3] = (value and 0xFF).toByte()
    }

    private fun readUint32BE(buf: ByteArray, offset: Int): Int {
        return ((buf[offset].toInt() and 0xFF) shl 24) or
            ((buf[offset + 1].toInt() and 0xFF) shl 16) or
            ((buf[offset + 2].toInt() and 0xFF) shl 8) or
            (buf[offset + 3].toInt() and 0xFF)
    }

    private fun writeUint64BE(buf: ByteArray, offset: Int, value: Long) {
        buf[offset] = ((value ushr 56) and 0xFFL).toByte()
        buf[offset + 1] = ((value ushr 48) and 0xFFL).toByte()
        buf[offset + 2] = ((value ushr 40) and 0xFFL).toByte()
        buf[offset + 3] = ((value ushr 32) and 0xFFL).toByte()
        buf[offset + 4] = ((value ushr 24) and 0xFFL).toByte()
        buf[offset + 5] = ((value ushr 16) and 0xFFL).toByte()
        buf[offset + 6] = ((value ushr 8) and 0xFFL).toByte()
        buf[offset + 7] = (value and 0xFFL).toByte()
    }

    private fun readUint64BE(buf: ByteArray, offset: Int): Long {
        return ((buf[offset].toLong() and 0xFFL) shl 56) or
            ((buf[offset + 1].toLong() and 0xFFL) shl 48) or
            ((buf[offset + 2].toLong() and 0xFFL) shl 40) or
            ((buf[offset + 3].toLong() and 0xFFL) shl 32) or
            ((buf[offset + 4].toLong() and 0xFFL) shl 24) or
            ((buf[offset + 5].toLong() and 0xFFL) shl 16) or
            ((buf[offset + 6].toLong() and 0xFFL) shl 8) or
            (buf[offset + 7].toLong() and 0xFFL)
    }

    private fun escapeJson(s: String): String {
        val sb = StringBuilder(s.length + 8)
        for (ch in s) {
            when (ch) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\b' -> sb.append("\\b")
                '\u000C' -> sb.append("\\f")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                else -> {
                    if (ch.code < 0x20) {
                        sb.append(String.format("\\u%04x", ch.code))
                    } else {
                        sb.append(ch)
                    }
                }
            }
        }
        return sb.toString()
    }

    fun encodeOfferRequestJson(
        sessionId: String,
        fromDeviceId: String,
        toDeviceId: String,
        candidates: List<String>
    ): String {
        val sb = StringBuilder(256)
        sb.append("{\"session_id\":\"").append(escapeJson(sessionId)).append('"')
        sb.append(",\"from_device_id\":\"").append(escapeJson(fromDeviceId)).append('"')
        sb.append(",\"to_device_id\":\"").append(escapeJson(toDeviceId)).append('"')
        sb.append(",\"candidates\":[")
        for (i in candidates.indices) {
            if (i > 0) sb.append(',')
            sb.append('"').append(escapeJson(candidates[i])).append('"')
        }
        sb.append("]}")
        return sb.toString()
    }

    fun encodeFileStartJson(meta: FileStartMeta, policy: RoutePolicy? = null): String {
        return buildString(256) {
            append("{\"batch_id\":\"").append(escapeJson(meta.batchId)).append('"')
            append(",\"batch_index\":").append(meta.batchIndex)
            append(",\"batch_total\":").append(meta.batchTotal)
            append(",\"from_device_id\":\"").append(escapeJson(meta.fromDeviceId)).append('"')
            append(",\"from_device_name\":\"").append(escapeJson(meta.fromDeviceName)).append('"')
            append(",\"to_device_id\":\"").append(escapeJson(meta.toDeviceId)).append('"')
            append(",\"kind\":\"").append(escapeJson(meta.kind)).append('"')
            append(",\"filename\":\"").append(escapeJson(meta.filename)).append('"')
            append(",\"mime_type\":\"").append(escapeJson(meta.mimeType)).append('"')
            append(",\"size\":").append(meta.size)
            append(",\"sync_source\":\"").append(escapeJson(meta.syncSource)).append('"')
            if (meta.explicitTextPull) append(",\"explicit_pull\":true")
            if (policy != null) append(",\"policy\":").append(policy.json())
            append('}')
        }
    }

    fun decodeFileStartJson(raw: String): FileStartMeta? {
        val map = parseFlatJsonObject(raw) ?: return null
        return FileStartMeta(
            batchId = (map["batch_id"] as? String).orEmpty(),
            batchIndex = (map["batch_index"] as? Number)?.toInt() ?: 0,
            batchTotal = ((map["batch_total"] as? Number)?.toInt() ?: 1).coerceAtLeast(1),
            fromDeviceId = (map["from_device_id"] as? String).orEmpty(),
            fromDeviceName = (map["from_device_name"] as? String).orEmpty().ifBlank { "远端设备" },
            toDeviceId = (map["to_device_id"] as? String).orEmpty(),
            kind = (map["kind"] as? String).orEmpty().ifBlank { "file" },
            filename = (map["filename"] as? String).orEmpty().ifBlank { "file" },
            mimeType = (map["mime_type"] as? String).orEmpty().ifBlank { "application/octet-stream" },
            size = (map["size"] as? Number)?.toLong() ?: -1L,
            syncSource = (map["sync_source"] as? String).orEmpty().ifBlank { "share" },
            explicitPull = map["explicit_pull"] == true
        )
    }

    private fun parseFlatJsonObject(raw: String): Map<String, Any?>? {
        var idx = 0
        val len = raw.length

        fun skipWs() {
            while (idx < len && raw[idx].isWhitespace()) idx++
        }

        fun parseString(): String? {
            skipWs()
            if (idx >= len || raw[idx] != '"') return null
            idx++
            val sb = StringBuilder()
            while (idx < len) {
                val c = raw[idx++]
                if (c == '"') return sb.toString()
                if (c == '\\') {
                    if (idx >= len) return null
                    when (val esc = raw[idx++]) {
                        '"' -> sb.append('"')
                        '\\' -> sb.append('\\')
                        '/' -> sb.append('/')
                        'b' -> sb.append('\b')
                        'f' -> sb.append('\u000C')
                        'n' -> sb.append('\n')
                        'r' -> sb.append('\r')
                        't' -> sb.append('\t')
                        'u' -> {
                            if (idx + 4 > len) return null
                            val hex = raw.substring(idx, idx + 4)
                            sb.append(hex.toInt(16).toChar())
                            idx += 4
                        }
                        else -> sb.append(esc)
                    }
                } else {
                    sb.append(c)
                }
            }
            return null
        }

        fun parseValue(): Any? {
            skipWs()
            if (idx >= len) return null
            return when (raw[idx]) {
                '"' -> parseString()
                '[' -> {
                    idx++
                    val arr = ArrayList<Any?>()
                    skipWs()
                    if (idx < len && raw[idx] == ']') {
                        idx++
                        return arr
                    }
                    while (idx < len) {
                        arr.add(parseValue())
                        skipWs()
                        if (idx < len && raw[idx] == ',') {
                            idx++
                            continue
                        }
                        if (idx < len && raw[idx] == ']') {
                            idx++
                            break
                        }
                        return null
                    }
                    arr
                }
                '{' -> {
                    // Skip nested object gracefully
                    var depth = 0
                    var inStr = false
                    while (idx < len) {
                        val c = raw[idx++]
                        if (inStr) {
                            if (c == '\\') idx++
                            else if (c == '"') inStr = false
                        } else {
                            when (c) {
                                '"' -> inStr = true
                                '{' -> depth++
                                '}' -> {
                                    depth--
                                    if (depth == 0) return null
                                }
                            }
                        }
                    }
                    null
                }
                't' -> if (raw.startsWith("true", idx)) { idx += 4; true } else null
                'f' -> if (raw.startsWith("false", idx)) { idx += 5; false } else null
                'n' -> if (raw.startsWith("null", idx)) { idx += 4; null } else null
                else -> {
                    val start = idx
                    if (raw[idx] == '-') idx++
                    while (idx < len && (raw[idx].isDigit() || raw[idx] == '.' || raw[idx] == 'e' || raw[idx] == 'E' || raw[idx] == '+' || raw[idx] == '-')) {
                        idx++
                    }
                    val token = raw.substring(start, idx)
                    token.toLongOrNull() ?: token.toDoubleOrNull()
                }
            }
        }

        skipWs()
        if (idx >= len || raw[idx] != '{') return null
        idx++
        val out = LinkedHashMap<String, Any?>()
        skipWs()
        if (idx < len && raw[idx] == '}') return out

        while (idx < len) {
            val key = parseString() ?: return null
            skipWs()
            if (idx >= len || raw[idx] != ':') return null
            idx++
            val value = parseValue()
            out[key] = value
            skipWs()
            if (idx < len && raw[idx] == ',') {
                idx++
                continue
            }
            if (idx < len && raw[idx] == '}') {
                idx++
                break
            }
            return null
        }
        return out
    }
}
