package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.ExecutorCompletionService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/** Only metadata probes run in these workers. A timeout cannot leave a pending clipboard operation. */
internal object PullPreflight {
    const val UNKNOWN = "无法确认设备状态，本次未拉取"
    const val NONE = "无在线设备"
    const val UNREACHABLE = "unreachable"
    private const val LAN_BLOCKED = "来源设备在线，局域网不可达，当前权限不允许公网拉取"

    internal class Budget(private val now: () -> Long = System::nanoTime) {
        private val start = now()
        fun left() = (1_000_000_000L - (now() - start)).coerceIn(0, 1_000_000_000L)
        fun timeout(limit: Int) = minOf(limit, TimeUnit.NANOSECONDS.toMillis(left()).toInt())
    }

    internal data class Check(val peer: DeviceInfo, val probe: LanProbeResult? = null,
                              val online: Boolean? = null, val error: String? = null) {
        val reachable get() = probe != null || online == true
    }

    // A missing/malformed online field is unknown. DeviceInfo.fromJson otherwise defaults it to false.
    internal fun readRoster(data: JSONObject): List<DeviceInfo>? {
        if (data.opt("ok") != true) return null
        val rows = data.optJSONArray("devices") ?: return null
        return (0 until rows.length()).mapNotNull { index ->
            val row = rows.optJSONObject(index) ?: return@mapNotNull null
            val id = row.opt("device_id") as? String ?: return@mapNotNull null
            if (id.isBlank() || id != id.trim() || row.opt("online") !is Boolean) return@mapNotNull null
            DeviceInfo.fromJson(row, fallbackPlatform = "").copy(lanReachable = false)
        }
    }

    private fun fetchRoster(cfg: AirClipConfig, ms: Int): List<DeviceInfo>? = runCatching {
        val request = Request.Builder().url(cfg.normalizedServerUrl() + "/api/v1/devices")
            .header("Authorization", "Bearer ${cfg.token}").header("Cache-Control", "no-store").build()
        val client = AirClipNet.relayHttpClient.newBuilder().followRedirects(false).followSslRedirects(false)
            .retryOnConnectionFailure(false).callTimeout(ms.toLong(), TimeUnit.MILLISECONDS).build()
        client.newCall(request).execute().use { response ->
            if (response.code != 200) null else readRoster(JSONObject(response.body!!.string()))
        }
    }.getOrNull()

    internal fun classify(peer: DeviceInfo, probe: LanProbeResult?, roster: List<DeviceInfo>?): Check {
        if (probe != null) return if (probe.deviceId == peer.deviceId) Check(peer, probe)
            else Check(peer, error = LivePullRequest.REVOKED)
        val rows = roster?.filter { it.deviceId == peer.deviceId }.orEmpty()
        if (rows.size > 1) return Check(peer, error = LivePullRequest.REVOKED)
        val row = rows.singleOrNull() ?: return Check(peer)
        if (row.lanCertFp.isNotEmpty() && row.lanCertFp != peer.lanCertFp ||
            row.platform.isNotEmpty() && row.platform != peer.platform) return Check(peer, error = LivePullRequest.REVOKED)
        return Check(peer, online = row.online)
    }

    internal fun message(config: AirClipConfig, check: Check, alternatives: Boolean): String? = when {
        check.error != null -> check.error
        check.probe != null -> null
        check.online == true && config.allowed(check.peer.deviceId) and RELAY != 0 && check.peer.platform == "windows" -> null
        check.online == true -> LAN_BLOCKED
        check.online == null && config.effectiveVpsEnabled -> UNKNOWN
        alternatives -> "「${check.peer.name}」当前不可达，本次未拉取"
        else -> NONE
    }

    internal class Metadata(
        val discover: (String, Int) -> List<DeviceInfo> = AirClipNet::discoverLanViaUdp,
        val roster: (AirClipConfig, Int) -> List<DeviceInfo>? = PullPreflight::fetchRoster,
        val ping: (List<String>, String, String, String, Int) -> LanProbeResult? = AirClipNet::probeLanAddresses
    )

    internal fun check(prefs: AirClipPrefs, choices: TargetChoices, peers: List<DeviceInfo>,
                       budget: Budget, stopOnFirst: Boolean, io: Metadata = Metadata()): List<Check> {
        val cfg = choices.config
        val pool = Executors.newFixedThreadPool(minOf(peers.size, 4) + 1)
        val completion = ExecutorCompletionService<Check>(pool)
        // One discovery and one roster lookup per action, shared by all candidates.
        val discovered by lazy {
            val ms = budget.timeout(210)
            if (ms > 0) io.discover(cfg.token, ms) else emptyList()
        }
        val roster = if (cfg.effectiveVpsEnabled) pool.submit<List<DeviceInfo>?> {
            val ms = budget.timeout(900)
            if (ms > 0) io.roster(cfg, ms) else null
        } else null
        val results = mutableListOf<Check>()
        try {
            for (peer in peers) completion.submit {
                val id = peer.deviceId
                val manual = cfg.manual(id)
                val seen = mutableSetOf<String>()
                fun probe(addresses: List<String>): LanProbeResult? {
                    val local = addresses.filter { seen.add(it) && LanClipboardResponse.local(it, manual) }.take(8)
                    val ms = budget.timeout(minOf(260, cfg.lanProbeTimeoutMs))
                    if (local.isEmpty() || ms <= 0) return null
                    return io.ping(local, peer.lanCertFp, cfg.token, id, ms)
                }
                if (cfg.allowed(id) and LAN != 0 && peer.lanCertFp.length == 64) {
                    probe(listOf(peer.bestLanAddr, manual) + peer.lanAddrs)?.let { return@submit classify(peer, it, null) }
                    val fresh = discovered.singleOrNull { it.deviceId == id }
                    if (fresh != null) {
                        if (fresh.lanCertFp != peer.lanCertFp) return@submit Check(peer, error = LivePullRequest.REVOKED)
                        probe(fresh.lanAddrs)?.let { return@submit classify(peer, it, null) }
                    }
                }
                val list = roster?.get(budget.left(), TimeUnit.NANOSECONDS)
                val result = classify(peer, null, list)
                if (result.error == null && cfg.allowed(id) and LAN != 0 && peer.lanCertFp.length == 64) {
                    val remote = list?.singleOrNull { it.deviceId == id }
                    probe(remote?.lanAddrs.orEmpty())?.let { return@submit classify(peer, it, null) }
                }
                result
            }
            for (i in peers.indices) {
                val next = completion.poll(budget.left(), TimeUnit.NANOSECONDS) ?: break
                val checked = runCatching { next.get() }.getOrNull() ?: continue
                if (budget.left() == 0L) break
                results.add(checked)
                if (stopOnFirst && checked.reachable) break
            }
        } finally {
            pool.shutdownNow()
        }
        for (result in results) {
            val choice = choices.resolve(result.peer.deviceId) ?: continue
            if (result.error != null) continue
            if (result.probe != null && !prefs.noteSendProbe(cfg, result.peer, result.probe)) continue
            if (result.probe != null || result.online != null || !cfg.effectiveVpsEnabled) {
                prefs.notePullProbe(choice, cfg.manual(choice.id), result.probe, result.online)
            }
        }
        return results
    }

    /** Empty message permits a picker only. Never select the sole online peer for the user. */
    fun checkList(prefs: AirClipPrefs, choices: TargetChoices): String {
        val peers = choices.devices
        if (peers.isEmpty()) return "暂无可用来源，请刷新或配对设备"
        if (peers.any { it.online || it.lanReachable }) return ""
        val allowed = peers.filter { choices.config.pullRestriction(it) == null }
        if (allowed.isEmpty()) return choices.config.pullRestriction(peers.first()) ?: UNKNOWN
        val checked = check(prefs, choices, allowed, Budget(), true)
        return when {
            checked.any { it.reachable } -> ""
            checked.any { it.error != null } -> LivePullRequest.REVOKED
            checked.size < allowed.size || choices.config.effectiveVpsEnabled && checked.any { it.online == null } -> UNKNOWN
            else -> NONE
        }
    }

    fun resolve(prefs: AirClipPrefs, choice: TargetChoice, cfg: AirClipConfig,
                failure: (String, String) -> Unit): AirClipClipboardSync.ResolvedTarget? {
        val choices = prefs.targetChoices()
        val id = choice.id
        fun stop(message: String, kind: String = "error"): AirClipClipboardSync.ResolvedTarget? {
            failure(message, kind)
            return null
        }
        if (!choices.accepts(choice) || choices.config.allowed(id) != cfg.allowed(id) ||
            choices.config.manual(id) != cfg.manual(id)) return stop(LivePullRequest.REVOKED)
        val peer = choices.devices.single { it.deviceId == id }
        choices.config.pullRestriction(peer)?.let { return stop(it) }
        if (!cfg.effectiveVpsEnabled && peer.lanCertFp.length != 64) {
            return stop("无法核实来源设备的局域网证书，请刷新或重新配对")
        }
        val budget = Budget()
        val result = check(prefs, choices, listOf(peer), budget, false).singleOrNull()
            ?: return stop(UNKNOWN, UNREACHABLE)
        val other = prefs.targetChoices().devices.any { it.deviceId != id && (it.online || it.lanReachable) }
        if (result.error != null) {
            if (choices.defaultPullSourceId == id) prefs.savePullSource(choice, false)
            return stop(result.error)
        }
        message(cfg, result, other)?.let {
            return stop(it, UNREACHABLE)
        }
        if (!prefs.targetChoices().accepts(choice)) return stop(LivePullRequest.REVOKED)
        val hit = result.probe
        if (hit != null) {
            // The pinned endpoint has answered. Policy exchange and user consent retain their own deadlines.
            Routes.syncLan(prefs, peer, hit.addr, cfg.connectionEpoch)
            return AirClipClipboardSync.ResolvedTarget(peer.copy(clipboardPullSupported = hit.clipboardPullSupported), hit.addr, false)
        }
        if (!Routes.syncServer(prefs)) return stop("无法核实公网拉取权限，本次未拉取")
        return AirClipClipboardSync.ResolvedTarget(peer.copy(online = true), null, true)
    }
}
