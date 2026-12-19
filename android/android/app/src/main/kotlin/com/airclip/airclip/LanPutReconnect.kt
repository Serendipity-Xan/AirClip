package com.airclip.airclip

import java.io.IOException
import java.util.concurrent.TimeUnit

/** Shared by PUT workers of one transfer only. No init, rotation, fallback, or complete retry. */
internal class LanPutReconnect(
    initial: String, private val req: PushItemRequest, private val cert: String,
    private val transfer: String, private val width: Int, private val count: Int,
    private val discover: () -> List<DeviceInfo>, private val guard: () -> Unit,
    private val moved: (String) -> Unit,
    private val probe: (String) -> LanProbeResult?, private val query: (String) -> LanPartial?,
    private val now: () -> Long = { System.nanoTime() / 1_000_000L }
) {
    @Volatile var address = initial
        private set
    val baseUrl get() = "https://$address"
    private var nextSearch = Long.MIN_VALUE
    private var nextProbe = Long.MIN_VALUE
    private var rejected = false

    init {
        require(local(initial) && transfer.matches(Regex("[A-Za-z0-9_-]{1,128}")))
        require(width in 262144..16777216 && count in 1..65536 && req.size > 0 && (req.size - 1) / width + 1 == count.toLong())
    }

    // null: no reachable endpoint, keep backing off. true: already received. false: only this index may retry.
    // Serialize discovery, but never reuse an earlier missing bit for a later failed PUT.
    @Synchronized fun received(index: Int, elapsed: () -> Long): Boolean? {
        fun checkLive() {
            check(!rejected && elapsed() < 90_000L && !Thread.currentThread().isInterrupted)
            guard()
        }
        fun inspect(addr: String): Boolean? {
            checkLive()
            val identity = probe(addr) ?: return null
            checkLive()
            if (identity.deviceId != req.toDeviceId || identity.resumeVersion != 1 || identity.receiptVersion != 1 ||
                (req.requireGap && identity.gapVersion != 1)) {
                if (address == addr) error("局域网设备或能力已变化")
                return null
            }
            val proof = query(addr) ?: return null
            checkLive()
            check(proof.transferId == transfer && proof.chunkSize == width && proof.chunkCount == count)
            if (address != addr) {
                moved(addr)
                address = addr
            }
            return proof.has(index)
        }
        try {
            checkLive()
            if (now() < nextProbe) return null
            inspect(address)?.let { return it }
            if (now() >= nextSearch) {
                checkLive()
                val candidates = discover().asSequence().filter {
                    it.deviceId == req.toDeviceId && it.lanCertFp.equals(cert, ignoreCase = true)
                }.flatMap { (listOf(it.bestLanAddr) + it.lanAddrs).asSequence() }
                    .filter { it != address && local(it) }.distinct().take(6)
                for (addr in candidates) inspect(addr)?.let { return it }
                nextSearch = now() + 900
            }
            nextProbe = now() + 200
            return null
        } catch (e: Exception) {
            rejected = true
            throw e
        }
    }

    companion object {
        // No URL normalization, DNS, public address, or ambiguous legacy octal forms.
        fun local(addr: String): Boolean {
            if (addr.length !in 9..21 || !addr.matches(Regex("[0-9]{1,3}(?:\\.[0-9]{1,3}){3}:[1-9][0-9]{0,4}"))) return false
            if (addr.substringAfter(':').toInt() !in 1..65535) return false
            val ip = addr.substringBefore(':').split('.').map {
                val n = it.toInt()
                if (n > 255 || n.toString() != it) return false
                n
            }
            return ip[0] == 10 || ip[0] == 127 || (ip[0] == 192 && ip[1] == 168) ||
                (ip[0] == 172 && ip[1] in 16..31) || (ip[0] == 169 && ip[1] == 254)
        }

        fun create(initial: String, req: PushItemRequest, cert: String, token: String,
                   transfer: String, width: Int, count: Int, discover: () -> List<DeviceInfo>,
                   guard: () -> Unit, moved: (String) -> Unit): LanPutReconnect {
            val client = AirClipNet.getLanHttp1Client(cert).forSend().newBuilder()
                .callTimeout(2500, TimeUnit.MILLISECONDS).build()
            return LanPutReconnect(initial, req, cert, transfer, width, count, discover, guard, moved,
                probe = { addr -> AirClipNet.probeLanAddresses(listOf(addr), cert, token, req.toDeviceId, 1200) },
                query = { addr ->
                    val request = LanReceiptQuery.request(addr, token, req)
                    try {
                        client.newCall(request).execute().use { response ->
                            // An authenticated rejection or unknown receipt is terminal, not an outage.
                            val body = LanReceiptQuery.read(response)
                            req.observeReceipt?.invoke(body)
                            checkNotNull(LanReceiptQuery.partial(body, req))
                        }
                    } catch (e: IOException) {
                        if (e is javax.net.ssl.SSLException) throw e
                        null
                    }
                })
        }
    }
}
