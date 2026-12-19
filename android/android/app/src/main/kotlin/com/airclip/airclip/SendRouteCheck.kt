package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.Callable
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/** Presence, policy and storage limits must all be fresh. Cached online=false is never evidence. */
internal object SendRouteCheck {
    data class Decision(val route: AirClipClipboardSync.ResolvedTarget, val mask: Int,
                        val offer: SendGate.Offer?, val reason: String, val probe: LanProbeResult? = null)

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
        for (i in 0 until rows.length()) {
            val row = rows.optJSONObject(i) ?: continue
            if (row.opt("device_id") != peer.deviceId) continue
            val cert = row.optString("lan_cert_fp", "")
            check(cert.isBlank() || cert.equals(peer.lanCertFp, true)) { "设备证书已变化，请重新配对" }
            if (found != null) return null
            found = row.opt("online") as? Boolean ?: return null
        }
        return found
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
            live == null -> "无法确认设备状态，本次未发送"
            option == SendOption.NONE -> "目标设备离线，未允许离线暂存"
            option == SendOption.STORAGE && !storage -> "目标设备离线，无法核实暂存额度或本批超出上限"
            else -> ""
        }
        val offer = if (local == null && reason.isEmpty()) SendGate.Offer(option, mask) else null
        return Decision(route, mask, offer, reason, local)
    }

    private fun get(config: AirClipConfig, path: String): JSONObject? = runCatching {
        val request = Request.Builder().url(config.normalizedServerUrl() + "/api/v1/" + path)
            .header("Cache-Control", "no-store").header("Authorization", "Bearer ${config.token}").get().build()
        val call = AirClipNet.relayHttpClient.forSend().newCall(request)
        call.timeout().timeout(950, TimeUnit.MILLISECONDS)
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
            discover: Boolean, valid: () -> Boolean): Decision {
        val id = peer.deviceId
        val initial = config.allowed(id) and prefs.loadConfig().allowed(id)
        val probe = if (initial and LAN != 0) local(config, peer, discover) else null
        check(valid()) { "设备或发送授权已变化，请重新选择" }
        if (probe != null) {
            Routes.syncLan(prefs, peer, probe.addr, config.connectionEpoch)
            val fresh = prefs.loadConfig()
            check(fresh.routes[id]?.conflict == null && valid()) { "双方通道设置冲突，请重新确认" }
            val mask = initial and fresh.allowed(id)
            if (mask and LAN != 0) {
                prefs.noteSendProbe(config, peer, probe)
                return decide(peer, mask, false, null, false, probe)
            }
        }
        val server = config.effectiveVpsEnabled && !config.disconnected
        if (!server || initial and (DIRECT or RELAY) == 0) {
            return decide(peer, initial and prefs.loadConfig().allowed(id), server, null, false, null)
        }
        val synced = Routes.syncServer(prefs)
        val fresh = prefs.loadConfig()
        check(fresh.routes[id]?.conflict == null && valid()) { "通道设置已变化，请重新确认" }
        val mask = initial and fresh.allowed(id)
        val policy = fresh.routes[id]
        val confirmed = synced && policy?.conflict == null && (policy?.edit ?: 0) == 0 && policy?.waiting.orEmpty().isEmpty()
        if (!confirmed && synced && mask and (DIRECT or RELAY) != 0) {
            return decide(peer, mask, server, null, false, null).copy(reason = "无法核实双方通道权限，请检查通道设置")
        }
        val online = if (confirmed && mask and (DIRECT or RELAY) != 0) presence(get(fresh, "devices"), peer) else null
        if (online != null && valid()) {
            val choice = TargetChoice(id, config.connectionEpoch, config.deviceRevision, peer.lanCertFp, true)
            prefs.notePullProbe(choice, config.manual(id), null, online)
        }
        val storage = online == false && mask and RELAY != 0 && valid() && allowsStorage(get(fresh, "server/config"), sizes)
        val decision = decide(peer, mask, server, online, storage, null)
        return decision.copy(offer = decision.offer?.copy(policy = policy?.policy))
    }

    /** An ambiguous entry point can refresh the list but may never pick a peer on the user's behalf. */
    fun checkTargets(prefs: AirClipPrefs, choices: TargetChoices): String? {
        val c = choices.config
        val peers = choices.devices
        val pool = Executors.newFixedThreadPool(minOf(5, peers.size + 1))
        return try {
            val until = System.nanoTime() + TimeUnit.SECONDS.toNanos(1)
            val roster = pool.submit(Callable { if (c.effectiveVpsEnabled) get(c, "devices") else null })
            val found = AirClipNet.discoverLanViaUdp(c.token, 170)
            val checks = peers.map { peer -> Callable { probe(c, peer, found, 500)?.let { peer to it } } }
            val results = pool.invokeAll(checks, 750, TimeUnit.MILLISECONDS)
            var local = false
            for (future in results) {
                if (future.isCancelled) continue
                val (peer, result) = future.get() ?: continue
                if (prefs.noteSendProbe(c, peer, result)) local = true
            }
            if (local) return null
            val remaining = (until - System.nanoTime()).coerceAtLeast(0L)
            val rows = runCatching { roster.get(remaining, TimeUnit.NANOSECONDS) }.getOrNull()
            val status = peers.map { peer ->
                val online = presence(rows, peer)
                val choice = choices.resolve(peer.deviceId)
                if (choice != null && online != null) prefs.notePullProbe(choice, c.manual(peer.deviceId), null, online)
                online
            }
            when {
                true in status -> null
                c.effectiveVpsEnabled && null in status || results.any { it.isCancelled } -> "无法确认设备状态，本次未发送"
                else -> "无在线设备"
            }
        } catch (_: Exception) { "无法确认设备状态，请刷新后重试" }
        finally { pool.shutdownNow() }
    }
}
