package com.airclip.airclip

import android.content.Context
import android.net.wifi.WifiManager
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetSocketAddress
import java.net.SocketException
import java.net.SocketTimeoutException
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Lightweight UDP 18444 Discovery Responder for Android Live Receiver Mode (PROTOCOL.md §5.2).
 *
 * Answers HMAC-authenticated broadcast/unicast probes:
 *   Request: AIRCLIP_DISCOVER_V1:<nonce_hex>:<hmac_sha256_hex(token, "discover:" + nonce_hex)>
 *   Reply:   JSON with device_id, name, platform="android", lan_port, lan_cert_fp, nonce, sig
 *            where sig = hmac_sha256_hex(token, "reply:" + nonce + ":" + device_id + ":" + lan_cert_fp)
 */
class LanUdpDiscoveryResponder(
    private val context: Context?,
    private val tokenProvider: () -> String,
    private val deviceIdProvider: () -> String,
    private val deviceNameProvider: () -> String,
    private val certFpProvider: () -> String,
    private val lanPortProvider: () -> Int
) {
    private val running = AtomicBoolean(false)
    private val lockGuard = Any()
    private var socket: DatagramSocket? = null
    private var workerThread: Thread? = null
    private var multicastLock: WifiManager.MulticastLock? = null

    @Volatile
    var boundPort: Int = 0
        private set

    fun start(port: Int = AirClipNet.UDP_DISCOVERY_PORT, initialMulticastEnabled: Boolean = true): Int {
        if (!running.compareAndSet(false, true)) return boundPort

        if (initialMulticastEnabled) {
            acquireMulticastLock()
        }
        val sock = try {
            DatagramSocket(null).apply {
                reuseAddress = true
                broadcast = true
                // Pure blocking receive (soTimeout = 0): zero periodic CPU wakeups while idle!
                // stop() closes the socket, which immediately unblocks receive() via SocketException.
                soTimeout = 0
                bind(InetSocketAddress("0.0.0.0", port))
            }
        } catch (_: Exception) {
            running.set(false)
            releaseMulticastLock()
            return 0
        }

        socket = sock
        boundPort = sock.localPort

        workerThread = Thread({
            val buf = ByteArray(2048)
            while (running.get()) {
                val packet = DatagramPacket(buf, buf.size)
                try {
                    sock.receive(packet)
                } catch (_: SocketTimeoutException) {
                    continue
                } catch (_: SocketException) {
                    break
                } catch (_: Exception) {
                    if (!running.get()) break
                    continue
                }

                val text = String(packet.data, packet.offset, packet.length, Charsets.UTF_8)
                val replyJson = buildReplyIfValid(
                    rawText = text,
                    token = tokenProvider(),
                    deviceId = deviceIdProvider(),
                    deviceName = deviceNameProvider(),
                    lanPort = lanPortProvider(),
                    certFp = certFpProvider(),
                    platform = "android"
                ) ?: continue

                val replyBytes = replyJson.toByteArray(Charsets.UTF_8)
                try {
                    val replyPacket = DatagramPacket(
                        replyBytes,
                        replyBytes.size,
                        packet.socketAddress
                    )
                    sock.send(replyPacket)
                } catch (_: Exception) {
                }
            }
        }, "AirClip-UdpDiscovery-Responder").apply {
            isDaemon = true
            start()
        }
        return boundPort
    }

    /**
     * Dynamically toggle Wi-Fi MulticastLock to save battery:
     * hold ONLY when screen is ON and Wi-Fi is active; release when screen turns OFF or on cellular.
     */
    fun setMulticastLockEnabled(enabled: Boolean) {
        if (!running.get()) {
            releaseMulticastLock()
            return
        }
        if (enabled) {
            acquireMulticastLock()
        } else {
            releaseMulticastLock()
        }
    }

    fun stop() {
        if (!running.compareAndSet(true, false)) return
        try {
            socket?.close()
        } catch (_: Exception) {
        }
        socket = null
        boundPort = 0
        try {
            workerThread?.interrupt()
        } catch (_: Exception) {
        }
        workerThread = null
        releaseMulticastLock()
    }

    private fun acquireMulticastLock() {
        val ctx = context ?: return
        synchronized(lockGuard) {
            try {
                if (multicastLock?.isHeld == true) return
                val wm = ctx.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager ?: return
                val lock = (multicastLock ?: wm.createMulticastLock("AirClip-UdpDiscovery").apply {
                    setReferenceCounted(false)
                })
                if (!lock.isHeld) {
                    lock.acquire()
                }
                multicastLock = lock
            } catch (_: Exception) {
            }
        }
    }

    private fun releaseMulticastLock() {
        synchronized(lockGuard) {
            try {
                multicastLock?.let { lock ->
                    if (lock.isHeld) lock.release()
                }
            } catch (_: Exception) {
            }
            multicastLock = null
        }
    }

    companion object {
        const val PREFIX = "AIRCLIP_DISCOVER_V1"

        fun verifyDiscoverRequest(rawText: String, token: String): String? {
            if (token.isBlank()) return null
            val trimmed = rawText.trim()
            val parts = trimmed.split(':')
            if (parts.size != 3) return null
            if (parts[0] != PREFIX) return null
            val nonce = parts[1].trim()
            val mac = parts[2].trim().lowercase()
            if (nonce.isEmpty() || nonce.length > 128 || mac.length != 64) return null

            val expectedMac = AirClipNet.hmacSha256Hex(token, "discover:$nonce")
            if (!AirClipNet.constantTimeEquals(mac, expectedMac)) return null
            return nonce
        }

        fun buildSignedReplyJson(
            nonce: String,
            token: String,
            deviceId: String,
            deviceName: String,
            lanPort: Int,
            certFp: String,
            platform: String = "android"
        ): String? {
            val cleanToken = token.trim()
            val cleanId = deviceId.trim()
            val cleanFp = certFp.trim().lowercase()
            val cleanNonce = nonce.trim()
            if (cleanToken.isEmpty() || cleanId.isEmpty() || cleanFp.length != 64 || cleanNonce.isEmpty() || lanPort <= 0) {
                return null
            }
            val cleanName = deviceName.trim().ifBlank { "Android Device" }
            val cleanPlatform = platform.trim().ifBlank { "android" }
            val sig = AirClipNet.hmacSha256Hex(cleanToken, "reply:$cleanNonce:$cleanId:$cleanFp")

            return buildString {
                append("{\"device_id\":\"").append(escapeJsonString(cleanId)).append('"')
                append(",\"name\":\"").append(escapeJsonString(cleanName)).append('"')
                append(",\"platform\":\"").append(escapeJsonString(cleanPlatform)).append('"')
                append(",\"lan_port\":").append(lanPort)
                append(",\"lan_cert_fp\":\"").append(escapeJsonString(cleanFp)).append('"')
                append(",\"nonce\":\"").append(escapeJsonString(cleanNonce)).append('"')
                append(",\"sig\":\"").append(escapeJsonString(sig)).append("\"}")
            }
        }

        fun buildReplyIfValid(
            rawText: String,
            token: String,
            deviceId: String,
            deviceName: String,
            lanPort: Int,
            certFp: String,
            platform: String = "android"
        ): String? {
            val nonce = verifyDiscoverRequest(rawText, token) ?: return null
            return buildSignedReplyJson(
                nonce = nonce,
                token = token,
                deviceId = deviceId,
                deviceName = deviceName,
                lanPort = lanPort,
                certFp = certFp,
                platform = platform
            )
        }

        fun escapeJsonString(value: String): String {
            val sb = StringBuilder(value.length + 8)
            for (ch in value) {
                when (ch) {
                    '\\' -> sb.append("\\\\")
                    '"' -> sb.append("\\\"")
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
    }
}
