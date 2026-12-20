package com.airclip.airclip

import java.util.concurrent.TimeUnit
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject

const val LAN = 1
const val DIRECT = 2
const val RELAY = 4

internal fun AirClipConfig.allowsTransfer(original: AirClipConfig, peer: String, via: Int): Boolean =
    connectionEpoch == original.connectionEpoch && deviceId == original.deviceId && token == original.token && isConfigured &&
        (via == LAN || (effectiveVpsEnabled && normalizedServerUrl() == original.normalizedServerUrl())) &&
        original.allowed(peer) and via != 0 && allowed(peer) and via != 0

object Routes {
    private data class BatchKey(val epoch: Long, val device: String, val peer: String, val batch: String, val via: Int)
    private val batches = mutableMapOf<BatchKey, Long>()

    fun canPull(c: AirClipConfig, meta: TransferMeta) = accept(c, meta.fromDeviceId, meta.batchId, meta.batchTotal, RELAY, false)

    fun accept(c: AirClipConfig, peer: String, batch: String, total: Int, via: Int, start: Boolean = true): Boolean = synchronized(batches) {
        if (via != LAN && !c.effectiveVpsEnabled) return false
        val ok = c.allowed(peer) and via != 0
        if (total <= 1 || batch.isEmpty()) return ok
        val key = BatchKey(c.connectionEpoch, c.deviceId, peer, batch, via)
        val now = System.currentTimeMillis()
        batches.entries.removeAll { now - it.value > 86_400_000L }
        if (key in batches) return true
        if (start && ok) batches[key] = now
        ok
    }

    fun decode(raw: String?, own: String): Map<String, PairRoute> {
        val data = JSONObject(raw ?: "{}")
        return data.keys().asSequence().associateWith { PairRoute.read(data.getJSONObject(it), own, it) }
    }

    private fun validPeer(own: String, id: String) = id.isNotEmpty() && id != own &&
        id == id.trim() && '\u0000' !in id && id.toByteArray().size <= 160

    // Only persistence is serialized. Offline network calls never lock local editing or incoming handshakes.
    @Synchronized fun update(prefs: AirClipPrefs, id: String, mask: Int?, addr: String) {
        val c = prefs.loadConfig()
        require(validPeer(c.deviceId, id) && !prefs.isRemoved(id))
        // A missing mask is an address-only edit. Never publish a masked-down
        // preference or acknowledge a conflict on the user's behalf.
        if (mask != null) require(mask in 1..7 && (mask == LAN || c.effectiveVpsEnabled))
        val row = c.routes[id] ?: PairRoute()
        val next = if (mask == null || (row.mask == mask && (row.edit == 0 || row.edit == mask) && row.conflict == null)) row
            else row.changed(c.deviceId, id, mask, System.currentTimeMillis())
        prefs.saveRoutes(c.routes + (id to next.copy(address = addr)))
    }

    // Presence, order, aliases and server acknowledgements may change during
    // editing. Only bind fields that determine identity or the user's choice.
    internal fun binding(c: AirClipConfig, id: String, fingerprint: String): String {
        val row = c.routes[id]
        fun stamp(p: RoutePolicy?) = p?.let { "${it.a}/${it.b}/${it.at}/${it.mask}/${it.source == id}" }
        return "${c.connectionEpoch}:${c.deviceRevision}:${id.length}:$id:${c.configuredMask(id)}:" +
            "${stamp(row?.policy)}:${stamp(row?.conflict)}:${fingerprint.length}:$fingerprint:${c.manual(id)}"
    }

    @Synchronized internal fun updateBound(prefs: AirClipPrefs, id: String, expected: String?, mask: Int?, address: String) {
        val targets = prefs.targetChoices()
        val peer = checkNotNull(targets.resolve(id))
        check(expected == binding(targets.config, id, peer.fingerprint))
        update(prefs, id, mask, address)
    }

    @Synchronized fun exchange(prefs: AirClipPrefs, peer: String, incoming: JSONObject?, token: String): AirClipConfig {
        val c = prefs.loadConfig()
        require(token.isNotBlank() && token == c.token && validPeer(c.deviceId, peer))
        val policy = RoutePolicy.read(incoming, c.deviceId, peer) ?: return c
        val row = c.routes[peer] ?: PairRoute(address = c.manual(peer))
        val merged = row.merge(policy, System.currentTimeMillis())
        val next = when {
            policy == row.policy && policy.source == c.deviceId -> merged.copy(edit = 0, waiting = "")
            merged.policy != row.policy && (policy.a > 0 || policy.b > 0) -> merged.copy(edit = merged.mask)
            else -> merged
        }
        if (next == row) return c
        val updated = c.routes + (peer to next)
        prefs.saveRoutes(updated)
        return c.copy(routes = updated)
    }

    internal fun request(c: AirClipConfig): JSONObject {
        val changes = JSONObject()
        val policies = JSONObject()
        c.routes.forEach { (id, row) ->
            if (!validPeer(c.deviceId, id)) return@forEach
            val edit = if (row.rev == 0L && row.policy != null) row.mask else row.edit
            changes.put(id, JSONObject().put("rev", row.rev).put("edit", edit))
            row.policy?.let { policies.put(id, it.json()) }
        }
        return JSONObject().put("device", c.deviceId).put("version", 2).put("changes", changes).put("policies", policies)
    }

    internal fun mergeServer(c: AirClipConfig, reply: JSONObject, sent: AirClipConfig = c): Map<String, PairRoute> {
        val v2 = reply.optInt("version") >= 2
        val policies = if (v2) reply.getJSONObject("policies") else JSONObject()
        val routes = reply.getJSONObject("routes")
        val updated = c.routes.toMutableMap()
        val now = System.currentTimeMillis()
        for (peer in policies.keys().asSequence().toSet() + routes.keys().asSequence().toSet()) {
            require(validPeer(c.deviceId, peer))
            // A later edit or another sync already superseded this peer's request.
            if (c.routes[peer] != sent.routes[peer]) continue
            val current = c.routes[peer] ?: PairRoute(address = c.manual(peer))
            val remote = RoutePolicy.read(policies.optJSONObject(peer), c.deviceId, peer)
            val legacy = routes.optJSONObject(peer)
            val rev = legacy?.optLong("rev") ?: 0L
            require(rev >= 0 && (!policies.has(peer) || remote != null))
            val waiting = if (legacy?.optString("waiting") == peer) peer else ""
            val row = when {
                remote != null -> {
                    val merged = current.merge(remote, now)
                    if (remote == merged.policy) merged.copy(rev = rev, edit = 0, waiting = waiting)
                    else merged.copy(rev = rev)
                }
                else -> {
                    val bits = routes.getJSONObject(peer).getInt("mask")
                    require(bits in 1..7)
                    current.legacy(c.deviceId, peer, rev, bits).copy(waiting = waiting)
                }
            }
            if (row != current) updated[peer] = row
        }
        if (!v2) for ((id, row) in c.routes) {
            if (!routes.has(id) && row.rev > 0 && row == sent.routes[id]) {
                updated[id] = row.copy(rev = 0, edit = row.mask, waiting = "")
            }
        }
        return updated
    }

    private class HttpFailure(val status: Int) : java.io.IOException()
    data class SyncResult(val ok: Boolean, val serverError: String? = null, val unreachable: Boolean = false)

    private fun post(client: OkHttpClient, url: String, token: String, body: JSONObject, timeoutMs: Long): JSONObject {
        val request = Request.Builder().url(url).header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody("application/json".toMediaType())).build()
        val call = client.newCall(request)
        call.timeout().timeout(timeoutMs, TimeUnit.MILLISECONDS)
        return call.execute().use { response ->
            if (!response.isSuccessful) throw HttpFailure(response.code)
            JSONObject(response.body!!.string())
        }
    }

    // The server control channel is also available to LAN-only file policies.
    internal fun canSyncServer(c: AirClipConfig) = c.isConfigured && !c.disconnected && c.normalizedServerUrl().isNotEmpty()

    fun syncServer(prefs: AirClipPrefs): Boolean = serverResult(prefs, 1800).ok

    // An active send must not publish pending edits for unrelated pairs or be
    // blocked by their responses. Normal foreground sync still covers every pair.
    internal fun syncSend(prefs: AirClipPrefs, peer: String, epoch: Long): SyncResult =
        serverResult(prefs, 3200, peer, epoch)

    private fun serverResult(prefs: AirClipPrefs, timeoutMs: Long, peer: String? = null, epoch: Long? = null): SyncResult {
        val sent = prefs.loadConfig()
        if (epoch != null && sent.connectionEpoch != epoch) return SyncResult(false)
        if (!canSyncServer(sent)) return SyncResult(false)
        return try {
            val scoped = if (peer == null) sent else sent.copy(routes = sent.routes.filterKeys { it == peer })
            val client = if (peer == null) AirClipNet.relayHttpClient else AirClipNet.relayHttpClient.forSend()
            val reply = post(client, sent.normalizedServerUrl() + "/api/v1/routes", sent.token, request(scoped), timeoutMs)
            if (peer != null) {
                if (reply.has("ok") && reply.opt("ok") != true) return SyncResult(false, "通道权限同步失败")
                val routes = reply.getJSONObject("routes")
                val policies = if (reply.optInt("version") >= 2) reply.getJSONObject("policies") else null
                // A default pair need not have a row. A known edit must be acknowledged.
                if (sent.routes[peer]?.policy != null && !routes.has(peer))
                    return SyncResult(false, "当前设备的通道权限尚未同步")
                for (table in listOfNotNull(routes, policies)) {
                    table.keys().asSequence().filter { it != peer }.toList().forEach { table.remove(it) }
                }
            }
            synchronized(this) {
                val c = prefs.loadConfig()
                if (!canSyncServer(c) || sent.connectionEpoch != c.connectionEpoch || sent.deviceId != c.deviceId || sent.token != c.token ||
                    sent.normalizedServerUrl() != c.normalizedServerUrl()) return SyncResult(false)
                if (peer != null && c.routes[peer] != sent.routes[peer]) return SyncResult(false, "通道权限已发生变化")
                val updated = mergeServer(c, reply, scoped)
                val merged = if (peer == null) updated else c.routes + updated.filterKeys { it == peer }
                if (merged != c.routes) prefs.saveRoutes(merged)
            }
            SyncResult(true)
        } catch (e: Exception) {
            // Never display the request URL, response body or credentials.
            val message = when (e) {
                is HttpFailure -> "公网策略同步失败（HTTP ${e.status}）"
                is java.io.InterruptedIOException -> "公网策略同步超时"
                is java.io.IOException -> if (peer != null) "服务器不可达，无法同步通道权限" else "无法连接策略同步服务"
                is IllegalStateException -> "通道策略保存失败"
                else -> "公网策略同步失败，请检查服务器地址和版本"
            }
            SyncResult(false, message, unreachable = peer != null && e is java.io.IOException && e !is HttpFailure)
        }
    }

    fun syncLan(prefs: AirClipPrefs, device: DeviceInfo, address: String, epoch: Long,
                activeSend: Boolean = false): Boolean = runCatching {
        val c = prefs.loadConfig()
        if (c.connectionEpoch != epoch) return false
        val id = device.deviceId
        if (!c.isConfigured || address.isBlank() || device.lanCertFp.length != 64 || id == c.deviceId) return false
        val body = JSONObject().put("device", c.deviceId).put("target", id).put("policy", c.routes[id]?.policy?.json())
        val client = AirClipNet.getLanHttp1Client(device.lanCertFp)
        val reply = post(if (activeSend) client.forSend() else client, "https://$address/api/v1/routes/peer", c.token, body, 900)
        check(reply.optString("target") == c.deviceId && reply.optString("device") == id)
        val policy = reply.optJSONObject("policy")
        // An Android peer without any pair edits omits the policy entirely.
        val remote = RoutePolicy.read(policy, c.deviceId, id)
        val defaults = activeSend && !reply.has("policy") && c.routes[id]?.policy == null
        check(defaults || remote != null)
        synchronized(this) {
            if (prefs.loadConfig().connectionEpoch != epoch) return false
            val merged = exchange(prefs, id, policy, c.token)
            if (activeSend && merged.routes[id]?.policy != remote) return false
        }
        true
    }.getOrDefault(false)

    fun sync(prefs: AirClipPrefs): SyncResult {
        // Foreground polls have more time than a transfer's preflight check.
        val server = serverResult(prefs, 4000)
        val lan = prefs.syncForegroundPeers { device, addr, epoch -> syncLan(prefs, device, addr, epoch) }
        return server.copy(ok = server.ok || lan)
    }
}
