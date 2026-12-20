package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.Callable
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/** Presence, policy and storage limits must all be fresh. Cached online=false is never evidence. */
internal object SendRouteCheck {
    data class Decision(val route: AirClipClipboardSync.ResolvedTarget, val mask: Int,
                        val offer: SendGate.Offer?, val reason: String, val probe: LanProbeResult? = null,
                        val intentOnly: SendGate.Offer? = null) {
        // Unknown presence can solicit intent but must never satisfy a requested ticket.
        fun forCheck(ticket: SendGate.Check) = offer ?: intentOnly?.takeIf { ticket.requested == null }

        // Build the transport window from the verified route, never the button.
        // If a storage recipient came online the server must see online-only.
        fun authorize(items: List<PushItemRequest>, ticket: SendGate.Check, valid: () -> Boolean): SendWindow {
            val actual = offer
            check(actual != null && ticket.requested?.covers(actual) == true && probe == null &&
                actual.routes == mask && actual.option == route.offerFor(items.first().toDeviceId, mask)) {
                "本批公网授权已失效"
            }
            return SendWindow(items, actual.option, valid).also {
                check(it.choose(actual.option)) { "本批授权已失效" }
            }
        }

        fun rejection(ticket: SendGate.Check): String = when {
            ticket.requested?.option == SendOption.ONLINE && route.vpsFresh && !route.device.online ->
                "设备已离线，本批仅授权在线发送，未暂存，请重新发送"
            reason.endsWith("未发送") -> reason
            reason.isNotBlank() -> "$reason，本次未发送"
            else -> "通道权限已发生变化，本次未发送"
        }
    }

    fun allowsStorage(limits: JSONObject?, sizes: List<Long>): Boolean {
        if (limits == null || limits.opt("ok") != true || sizes.isEmpty()) return false
        fun bytes(name: String): Long = when (val value = limits.opt(name)) {
            is Long -> value
            is Int -> value.toLong()
            else -> -1L
        }
        val perFile = bytes("max_offline_file_bytes")
        var left = bytes("max_offline_total_bytes")
        if (perFile <= 0 || left <= 0 || bytes("offline_ttl_seconds") <= 0) return false
        for (size in sizes) {
            if (size < 0 || size > perFile || size > left) return false
            left -= size
        }
        return true
    }

    fun presence(roster: JSONObject?, peer: DeviceInfo): Boolean? {
        if (roster == null || roster.opt("ok") != true) return null
        val rows = roster.optJSONArray("devices") ?: return null
        var found: Boolean? = null
        var matches = 0
        for (i in 0 until rows.length()) {
            val row = rows.optJSONObject(i) ?: continue
            if (row.opt("device_id") != peer.deviceId) continue
            matches++
            val cert = row.optString("lan_cert_fp", "")
            check(cert.isEmpty() || cert.equals(peer.lanCertFp, true)) { "设备身份冲突，请核实配对后重选" }
            found = row.opt("online") as? Boolean
        }
        return found.takeIf { matches == 1 }
    }

    fun decide(peer: DeviceInfo, mask: Int, server: Boolean, online: Boolean?,
               storage: Boolean, probe: LanProbeResult?): Decision {
        val local = probe?.takeIf { it.deviceId == peer.deviceId && it.addr.isNotBlank() && mask and LAN != 0 }
        val live = online.takeIf { server }
        val route = AirClipClipboardSync.ResolvedTarget(peer.copy(online = live == true), local?.addr, live != null)
        val option = route.offerFor(peer.deviceId, mask)
        val reason = when {
            local != null -> ""
            mask == 0 -> "双方没有共同允许的通道，本次未发送"
            !server -> "局域网不可达，未连接服务器，本次未发送"
            mask and (DIRECT or RELAY) == 0 -> if (live == true) "目标在线，局域网不通，仅允许局域网传输" else "局域网不可达，仅允许局域网传输"
            live == null -> "暂时查不到对方状态"
            option == SendOption.NONE -> "设备离线，未允许公网暂存"
            option == SendOption.STORAGE && !storage -> "设备离线，暂存额度不足或文件大小未知"
            else -> ""
        }
        val offer = if (local == null && reason.isEmpty()) SendGate.Offer(option, mask) else null
        val intent = if (local == null && server && live == null && mask and RELAY != 0)
            SendGate.Offer(SendOption.STORAGE, mask) else null
        return Decision(route, mask, offer, reason, local, intent)
    }

    fun unavailable(peer: DeviceInfo, mask: Int, policy: PairRoute?, sync: Routes.SyncResult): Decision {
        val pending = decide(peer, mask, true, null, false, null)
        val intent = pending.intentOnly?.takeIf { sync.unreachable && confirmed(policy) }
        val reason = sync.serverError ?: "双方通道权限尚未同步，请检查通道设置"
        return pending.copy(reason = if (intent == null) reason else "暂时查不到对方状态 · $reason",
            intentOnly = intent?.copy(policy = policy?.policy))
    }

    internal fun get(config: AirClipConfig, path: String): JSONObject? = runCatching {
        val request = Request.Builder().url(config.normalizedServerUrl() + "/api/v1/" + path)
            .header("Cache-Control", "no-store").header("Authorization", "Bearer ${config.token}").get().build()
        val call = AirClipNet.relayHttpClient.forSend().newCall(request)
        call.timeout().timeout(3200, TimeUnit.MILLISECONDS)
        call.execute().use { if (it.code == 200) JSONObject(it.body!!.string()) else null }
    }.getOrNull()

    private fun probe(config: AirClipConfig, peer: DeviceInfo, found: List<DeviceInfo>, timeout: Int): LanProbeResult? {
        val id = peer.deviceId
        if (config.allowed(id) and LAN == 0 || peer.lanCertFp.length != 64) return null
        val fresh = found.filter { it.deviceId == id }
        check(fresh.all { it.lanCertFp.equals(peer.lanCertFp, true) }) { "设备证书冲突，请核实配对后重选" }
        val addresses = (listOf(peer.bestLanAddr, config.manual(id)) + fresh.flatMap { it.lanAddrs } + peer.lanAddrs)
            .map { it.trim().removePrefix("https://").trimEnd('/') }.distinct()
            .filter { LanClipboardResponse.local(it, config.manual(id)) }.take(8)
        return AirClipNet.probeLanAddresses(addresses, peer.lanCertFp, config.token, id, timeout)
            ?.takeIf { it.deviceId == id && it.addr in addresses }
    }

    /** Cap local reachability at one second including discovery and address changes. */
    private fun local(config: AirClipConfig, peer: DeviceInfo, discover: Boolean): LanProbeResult? {
        if (config.allowed(peer.deviceId) and LAN == 0) return null
        val until = System.nanoTime() + TimeUnit.SECONDS.toNanos(1)
        val cached = probe(config, peer, emptyList(), if (discover) 200 else 650)
        if (cached != null || !discover) return cached?.takeIf { System.nanoTime() < until }
        val budget = TimeUnit.NANOSECONDS.toMillis(until - System.nanoTime()).toInt()
        if (budget <= 185) return null
        val found = AirClipNet.discoverLanViaUdp(config.token, minOf(170, budget - 185))
        val left = TimeUnit.NANOSECONDS.toMillis(until - System.nanoTime()).toInt() - 185
        return if (left > 0) probe(config, peer, found, left)?.takeIf { System.nanoTime() < until } else null
    }

    fun run(prefs: AirClipPrefs, config: AirClipConfig, peer: DeviceInfo, sizes: List<Long>,
            discover: Boolean, onlineOnly: Boolean = false, valid: () -> Boolean): Decision {
        val id = peer.deviceId
        val initial = config.allowed(id) and prefs.loadConfig().allowed(id)
        val probe = if (initial and LAN != 0) local(config, peer, discover) else null
        check(valid()) { "设备或发送授权已变化，请重新选择" }
        if (probe != null) {
            check(Routes.syncLan(prefs, peer, probe.addr, config.connectionEpoch, activeSend = true)) {
                "局域网通道权限同步失败，本次未发送"
            }
            val fresh = prefs.loadConfig()
            check(fresh.routes[id]?.conflict == null && valid()) { "双方通道设置冲突，请重新确认" }
            val mask = initial and fresh.allowed(id)
            if (mask and LAN != 0) {
                check(prefs.noteSendProbe(config, peer, probe)) { "局域网设备身份已变化，本次未发送" }
                return decide(peer, mask, false, null, false, probe)
            }
        }
        val server = config.effectiveVpsEnabled && !config.disconnected
        if (!server || initial and (DIRECT or RELAY) == 0) {
            return decide(peer, initial and prefs.loadConfig().allowed(id), server, null, false, null)
        }
        // Both requests are independent. Neither a cached offline bit nor a roster
        // response alone establishes permission. Fail closed on a pending peer edit.
        val executor = Executors.newSingleThreadExecutor()
        val roster = executor.submit(Callable { get(config, "devices") to System.nanoTime() })
        try {
            val synced = Routes.syncSend(prefs, id, config.connectionEpoch)
            val fresh = prefs.loadConfig()
            check(valid()) { "设备组或通道设置已变化，请重新选择" }
            val mask = initial and fresh.allowed(id)
            val policy = fresh.routes[id]
            if (!synced.ok || !confirmed(policy)) return unavailable(peer, mask, policy, synced)
            val (rows, observedAt) = roster.get()
            var online = presence(rows, peer)
            val checkQuota = !onlineOnly && mask and RELAY != 0
            var limits = if (online == false && checkQuota && valid()) get(fresh, "server/config") else null
            // A slow sync or quota read can outlive the online observation.
            if (online != null && System.nanoTime() - observedAt > TimeUnit.SECONDS.toNanos(1) && valid()) {
                val previous = online == true
                online = presence(get(fresh, "devices"), peer)
                if (previous && online == false && checkQuota && valid()) limits = get(fresh, "server/config")
            }
            check(valid()) { "设备组或通道设置已变化，请重新选择" }
            if (online != null) {
                val choice = TargetChoice(id, config.connectionEpoch, config.deviceRevision, peer.lanCertFp, true)
                prefs.notePullProbe(choice, config.manual(id), null, online)
            }
            val decision = decide(peer, mask, server, online, allowsStorage(limits, sizes), null)
            val reason = if (online == false && checkQuota && limits?.opt("ok") != true)
                "设备离线，暂存额度核验失败" else decision.reason
            return decision.copy(reason = reason, offer = decision.offer?.copy(policy = policy?.policy),
                intentOnly = decision.intentOnly?.copy(policy = policy?.policy))
        } finally {
            executor.shutdownNow()
        }
    }

    fun confirmed(policy: PairRoute?) = policy?.conflict == null && (policy?.edit ?: 0) == 0 &&
        policy?.waiting.orEmpty().isEmpty()

}
