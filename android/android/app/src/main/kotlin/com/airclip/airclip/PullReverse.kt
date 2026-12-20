package com.airclip.airclip

import java.io.IOException
import javax.net.ssl.SSLException

/** Pings only. Never repeat a pending/confirm HEAD, or derive a destination from a request header. */
internal object PullReverse {
    fun resolve(cfg: AirClipConfig, peer: DeviceInfo, remote: String, expires: Long,
                running: () -> Boolean, trace: PullTrace,
                discover: (String, Int) -> List<DeviceInfo> = AirClipNet::discoverLanViaUdp,
                probe: (AirClipConfig, DeviceInfo, String, Int) -> Boolean = LanClipboardResponse::ping): DeviceInfo? {
        if (!peer.lanCertFp.matches(Regex("[a-fA-F0-9]{64}"))) {
            trace.step("reverse", "missing_pin", true)
            return null
        }
        val manual = cfg.manual(peer.deviceId)
        val tried = mutableSetOf<String>()
        val started = System.nanoTime()
        fun left() = (minOf(expires - System.nanoTime(), 2_800_000_000L - (System.nanoTime() - started)) / 1_000_000).toInt()
        fun check(addresses: List<String>): DeviceInfo? {
            for (address in addresses) {
                val endpoint = LanClipboardResponse.endpoint(address, remote, manual) ?: continue
                if (!tried.add(endpoint)) continue
                if (tried.size > 4 || !running() || left() <= 0) return null
                // Freeze the successful endpoint for both ticket checks, even if the
                // preferred address changes while the user is deciding.
                val bound = peer.copy(bestLanAddr = address, lanAddrs = listOf(address))
                val timeout = left().coerceIn(1, 1500)
                try {
                    if (!probe(cfg, bound, remote, timeout)) {
                        trace.step("reverse", "identity_denied", true)
                        throw SecurityException()
                    }
                    if (left() <= 0 || !running()) return null
                    trace.step("reverse", "verified")
                    return bound
                } catch (failure: SSLException) {
                    trace.step("reverse", "tls_denied", true)
                    throw failure
                } catch (_: IOException) {
                    trace.step("reverse", "transport", true)
                }
            }
            return null
        }
        return try {
            check(listOf(peer.bestLanAddr, manual) + peer.lanAddrs)?.let { return it }
            // Reacquire a moved requester only with signed discovery, the original
            // full identity and pin, and the actual socket peer's literal IP.
            if (manual.isBlank() && running() && left() > 300) {
                trace.step("reverse", "rediscover")
                val fresh = discover(cfg.token, left().coerceIn(1, 400)).singleOrNull { it.deviceId == peer.deviceId }
                if (fresh != null && fresh.lanCertFp.equals(peer.lanCertFp, ignoreCase = true) &&
                    (fresh.platform.isBlank() || fresh.platform == peer.platform)) {
                    check(fresh.lanAddrs)?.let { return it }
                }
            }
            trace.step("reverse", if (left() <= 0) "timeout" else "no_endpoint", true)
            null
        } catch (_: Exception) {
            trace.step("reverse", "rejected", true)
            null
        }
    }
}
