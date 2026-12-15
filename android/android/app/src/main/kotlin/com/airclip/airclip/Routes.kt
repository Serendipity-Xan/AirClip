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

object Routes {
    private val batches = mutableMapOf<Triple<String, String, Int>, Long>()

    fun canPull(c: AirClipConfig, meta: TransferMeta) = accept(c, meta.fromDeviceId, meta.batchId, meta.batchTotal, RELAY, false)

    fun accept(c: AirClipConfig, peer: String, batch: String, total: Int, via: Int, start: Boolean = true): Boolean = synchronized(batches) {
        if (c.disconnected && via != LAN) return false
        val ok = c.allowed(peer) and via != 0
        if (total <= 1 || batch.isEmpty()) return ok
        val key = Triple(peer, batch, via)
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

    // Only persistence is serialized. Offline network calls never lock local editing or incoming handshakes.
    @Synchronized fun update(prefs: AirClipPrefs, id: String, mask: Int, addr: String) {
        val c = prefs.loadConfig()
        require(id.isNotBlank() && id != c.deviceId && mask in 1..7)
        val row = c.routes[id] ?: PairRoute()
        val next = if (row.mask == mask && row.conflict == null) row
            else row.changed(c.deviceId, id, mask, System.currentTimeMillis())
        prefs.saveRoutes(c.routes + (id to next.copy(address = addr)))
    }

    @Synchronized fun exchange(prefs: AirClipPrefs, peer: String, incoming: JSONObject?, token: String): AirClipConfig {
        val c = prefs.loadConfig()
        require(token.isNotBlank() && token == c.token && peer.isNotBlank() && peer != c.deviceId)
        val policy = RoutePolicy.read(incoming, c.deviceId, peer) ?: return c
        val row = c.routes[peer] ?: PairRoute(address = c.manual(peer))
        val merged = row.merge(policy, System.currentTimeMillis())
        val next = if (merged.policy != row.policy && (policy.a > 0 || policy.b > 0)) merged.copy(edit = merged.mask) else merged
        if (next == row) return c
        val updated = c.routes + (peer to next)
        prefs.saveRoutes(updated)
        return c.copy(routes = updated)
    }

    internal fun request(c: AirClipConfig): JSONObject {
        val changes = JSONObject()
        val policies = JSONObject()
        c.routes.forEach { (id, row) ->
            changes.put(id, JSONObject().put("rev", row.rev).put("edit", row.edit))
            row.policy?.let { policies.put(id, it.json()) }
        }
        return JSONObject().put("device", c.deviceId).put("version", 2).put("changes", changes).put("policies", policies)
    }

    internal fun mergeServer(c: AirClipConfig, reply: JSONObject): Map<String, PairRoute> {
        val policies = reply.optJSONObject("policies") ?: JSONObject()
        val routes = reply.optJSONObject("routes") ?: JSONObject()
        val updated = c.routes.toMutableMap()
        val now = System.currentTimeMillis()
        for (peer in policies.keys().asSequence().toSet() + routes.keys().asSequence().toSet()) {
            if (peer.isBlank() || peer == c.deviceId) continue
            val current = c.routes[peer] ?: PairRoute(address = c.manual(peer))
            val remote = RoutePolicy.read(policies.optJSONObject(peer), c.deviceId, peer)
            val legacy = routes.optJSONObject(peer)
            val rev = legacy?.optLong("rev") ?: 0L
            val row = when {
                remote != null -> {
                    val merged = current.merge(remote, now)
                    merged.copy(rev = maxOf(current.rev, rev), edit = if (remote == merged.policy) 0 else merged.edit)
                }
                legacy != null -> current.legacy(c.deviceId, peer, rev, legacy.optInt("mask"))
                else -> continue
            }
            if (row != current) updated[peer] = row
        }
        return updated
    }

    private fun post(client: OkHttpClient, url: String, token: String, body: JSONObject, timeoutMs: Long): JSONObject {
        val request = Request.Builder().url(url).header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody("application/json".toMediaType())).build()
        val call = client.newCall(request)
        call.timeout().timeout(timeoutMs, TimeUnit.MILLISECONDS)
        return call.execute().use { response ->
            check(response.isSuccessful)
            JSONObject(response.body!!.string())
        }
    }

    fun syncServer(prefs: AirClipPrefs): Boolean {
        val sent = prefs.loadConfig()
        if (!sent.effectiveVpsEnabled || !sent.isConfigured) return false
        return runCatching {
            val reply = post(AirClipNet.relayHttpClient, sent.normalizedServerUrl() + "/api/v1/routes", sent.token, request(sent), 1800)
            check(reply.has("policies") || reply.has("routes"))
            synchronized(this) {
                val c = prefs.loadConfig()
                if (sent.token != c.token || sent.normalizedServerUrl() != c.normalizedServerUrl()) return false
                val updated = mergeServer(c, reply)
                if (updated != c.routes) prefs.saveRoutes(updated)
            }
            true
        }.getOrDefault(false)
    }

    fun syncLan(prefs: AirClipPrefs, device: DeviceInfo, address: String): Boolean = runCatching {
        val c = prefs.loadConfig()
        val id = device.deviceId
        if (!c.isConfigured || address.isBlank() || device.lanCertFp.length != 64 || id == c.deviceId) return false
        val body = JSONObject().put("device", c.deviceId).put("target", id).put("policy", c.routes[id]?.policy?.json())
        val reply = post(AirClipNet.getLanHttp1Client(device.lanCertFp), "https://$address/api/v1/routes/peer", c.token, body, 900)
        check(reply.optString("target") == c.deviceId && reply.optString("device") == id)
        exchange(prefs, id, reply.optJSONObject("policy"), c.token)
        true
    }.getOrDefault(false)

    fun sync(prefs: AirClipPrefs): Boolean {
        val server = syncServer(prefs)
        val c = prefs.loadConfig()
        var lan = false
        for (device in prefs.getRemoteDevices()) {
            val addr = device.bestLanAddr.ifBlank { c.manual(device.deviceId) }.ifBlank { device.lanAddrs.firstOrNull().orEmpty() }
            if (syncLan(prefs, device, addr)) lan = true
        }
        return server || lan
    }

    fun sendSingle(prefs: AirClipPrefs, target: DeviceInfo, lanAddr: String?, req: PushItemRequest,
                   source: () -> java.io.InputStream, retry: Boolean = true): PushItemResult {
        val c = prefs.loadConfig()
        val peer = target.deviceId
        val allowed = c.allowed(peer)
        val lan = if (lanAddr != null && allowed and LAN != 0)
            AirClipNet.streamPushLan(lanAddr, target.lanCertFp, c.token, req, source) {} else null
        val result = if (lan == null || (lan.networkFailure && allowed and (DIRECT or RELAY) != 0 && prefs.loadConfig().allowed(peer) == allowed))
            push(prefs, c, peer, req, source) else lan
        if (retry && result.errorCode == "ROUTE_DISABLED") {
            val fresh = AirClipClipboardSync.resolveTargetAndRoute(prefs.loadConfig(), prefs, peer) ?: return result
            return sendSingle(prefs, fresh.first, fresh.second, req, source, retry = false)
        }
        return result
    }

    private fun push(prefs: AirClipPrefs, c: AirClipConfig, peer: String, req: PushItemRequest, source: () -> java.io.InputStream): PushItemResult {
        val allowed = c.allowed(peer)
        if (allowed and DIRECT != 0) {
            val result = AirClipP2P.sendBatchOverP2P(c.normalizedServerUrl(), c.token, c.deviceId, peer,
                listOf(AirClipP2P.BatchItem(req, source)), onStatus = {}, onItemProgress = { _, _ -> }, prefs = prefs)
            if (result.ok) return PushItemResult(true, 200, "p2p", result.bytesTransferred)
            if (result.errorCode == "ROUTE_DISABLED") return PushItemResult(false, 409, "failed", 0, "ROUTE_DISABLED", "对方已关闭 P2P 直连")
        }
        if (allowed and RELAY == 0 || prefs.loadConfig().allowed(peer) and RELAY == 0)
            return PushItemResult(false, 409, "failed", 0, errorMessage = "直连不可用，未启用中转")
        return AirClipNet.streamPushRelay(c.normalizedServerUrl(), c.token, req, source) {}
    }
}
