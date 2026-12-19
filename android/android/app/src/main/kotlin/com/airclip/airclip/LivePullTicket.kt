package com.airclip.airclip

import java.net.InetAddress
import java.util.concurrent.ConcurrentHashMap

/** Lives only until the original GET gets headers. A pending check allows a prompt,
 * never a read. Confirm, failure of a live check, and cancellation are terminal. */
internal class LivePullTicket(
    private val original: AirClipConfig, private val source: String, address: String,
    private val valid: () -> Boolean
) : AutoCloseable {
    val id = AirClipNet.randomHex(16)
    private val ip = InetAddress.getByName(address.substringBeforeLast(':').removeSurrounding("[", "]"))
    private var pending = false
    private var done = false

    init { check(tickets.putIfAbsent(id, this) == null) }

    @Synchronized private fun accept(cfg: AirClipConfig, remote: InetAddress, from: String?, probe: Boolean): Boolean {
        if (done || probe && pending || ip != remote || source != from || cfg.deviceId != original.deviceId ||
            cfg.token != original.token || cfg.connectionEpoch != original.connectionEpoch) return false
        done = true
        if (!runCatching(valid).getOrDefault(false)) return false
        pending = probe
        done = !probe
        return true
    }

    @Synchronized fun cancelIfPending(changed: () -> Boolean): Boolean {
        if (done || !pending || !changed()) return false
        done = true
        return true
    }

    @Synchronized override fun close() {
        done = true
        tickets.remove(id, this)
    }

    companion object {
        private val tickets = ConcurrentHashMap<String, LivePullTicket>()
        const val PENDING = "/api/v1/lan/clipboard/pending"
        const val CONFIRM = "/api/v1/lan/clipboard/confirm"
        val format = Regex("[0-9a-f]{32}")

        // The listener has already verified the bearer and rejected duplicate headers.
        fun accept(path: String, cfg: AirClipConfig, remote: InetAddress, headers: Map<String, String>): Boolean {
            if (path !in listOf(PENDING, CONFIRM) || headers["x-airclip-to-id"] != cfg.deviceId ||
                "transfer-encoding" in headers || (headers["content-length"] ?: "0") != "0") return false
            val id = headers["x-airclip-pull-id"] ?: return false
            return tickets[id]?.accept(cfg, remote, headers["x-airclip-from-id"], path == PENDING) == true
        }
    }
}
