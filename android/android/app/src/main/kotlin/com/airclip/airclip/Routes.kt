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

internal fun localRoute(address: String) = if (UsbLink.isUsbPeer(address)) "usb" else "lan"

internal fun AirClipConfig.allowsTransfer(original: AirClipConfig, peer: String, via: Int): Boolean =
    deviceId == original.deviceId && token == original.token && isConfigured &&
        (via == LAN || (effectiveVpsEnabled && normalizedServerUrl() == original.normalizedServerUrl())) &&
        original.allowed(peer) and via != 0 && allowed(peer) and via != 0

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

    private fun validPeer(own: String, id: String) = id.isNotEmpty() && id != own &&
        id == id.trim() && '\u0000' !in id && id.toByteArray().size <= 160

    // Only persistence is serialized. Offline network calls never lock local editing or incoming handshakes.
    @Synchronized fun update(prefs: AirClipPrefs, id: String, mask: Int, addr: String) {
        val c = prefs.loadConfig()
        require(validPeer(c.deviceId, id) && mask in 1..7)
        val row = c.routes[id] ?: PairRoute()
        val next = if (row.mask == mask && row.conflict == null) row
            else row.changed(c.deviceId, id, mask, System.currentTimeMillis())
        prefs.saveRoutes(c.routes + (id to next.copy(address = addr)))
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
    data class SyncResult(val ok: Boolean, val serverError: String? = null)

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

    private fun serverResult(prefs: AirClipPrefs, timeoutMs: Long): SyncResult {
        val sent = prefs.loadConfig()
        if (!canSyncServer(sent)) return SyncResult(false)
        return try {
            val reply = post(AirClipNet.relayHttpClient, sent.normalizedServerUrl() + "/api/v1/routes", sent.token, request(sent), timeoutMs)
            synchronized(this) {
                val c = prefs.loadConfig()
                if (!canSyncServer(c) || sent.deviceId != c.deviceId || sent.token != c.token ||
                    sent.normalizedServerUrl() != c.normalizedServerUrl()) return SyncResult(false)
                val updated = mergeServer(c, reply, sent)
                if (updated != c.routes) prefs.saveRoutes(updated)
            }
            SyncResult(true)
        } catch (e: Exception) {
            // Never display the request URL, response body or credentials.
            val message = when (e) {
                is HttpFailure -> "公网策略同步失败（HTTP ${e.status}）"
                is java.io.InterruptedIOException -> "公网策略同步超时"
                is java.io.IOException -> "无法连接策略同步服务"
                is IllegalStateException -> "通道策略保存失败"
                else -> "公网策略同步失败，请检查服务器地址和版本"
            }
            SyncResult(false, message)
        }
    }

    fun syncLan(prefs: AirClipPrefs, device: DeviceInfo, address: String): Boolean = runCatching {
        val c = prefs.loadConfig()
        val id = device.deviceId
        if (!c.isConfigured || address.isBlank() || device.lanCertFp.length != 64 || id == c.deviceId) return false
        val body = JSONObject().put("device", c.deviceId).put("target", id).put("policy", c.routes[id]?.policy?.json())
        val reply = post(AirClipNet.getLanHttp1Client(device.lanCertFp), "https://$address/api/v1/routes/peer", c.token, body, 900)
        check(reply.optString("target") == c.deviceId && reply.optString("device") == id)
        val policy = reply.optJSONObject("policy")
        check(RoutePolicy.read(policy, c.deviceId, id) != null)
        exchange(prefs, id, policy, c.token)
        true
    }.getOrDefault(false)

    fun sync(prefs: AirClipPrefs): SyncResult {
        // Foreground polls have more time than a transfer's preflight check.
        val server = serverResult(prefs, 4000)
        val c = prefs.loadConfig()
        var lan = false
        for (device in prefs.getRemoteDevices()) {
            val addr = device.bestLanAddr.ifBlank { c.manual(device.deviceId) }.ifBlank { device.lanAddrs.firstOrNull().orEmpty() }
            if (syncLan(prefs, device, addr)) lan = true
        }
        return server.copy(ok = server.ok || lan)
    }

    fun sendSingle(prefs: AirClipPrefs, target: DeviceInfo, lanAddr: String?, req: PushItemRequest,
                   source: () -> java.io.InputStream, retry: Boolean = true,
                   usb: Boolean = lanAddr != null && UsbLink.isUsbPeer(lanAddr)): PushItemResult {
        val c = prefs.loadConfig()
        val peer = target.deviceId
        val allowed = c.allowed(peer)
        if (lanAddr != null && usb) {
            // Clipboard actions have no interactive transfer row. Stay local until a new explicit action.
            if (allowed and LAN != 0) {
                val usb = AirClipNet.streamPushLan(lanAddr, target.lanCertFp, c.token, req, source) {}
                if (usb.ok || !usb.networkFailure) return usb.copy(mode = "usb")
                val other = AirClipClipboardSync.ordinaryLanAfterUsb(c, prefs, target, lanAddr)
                if (other != null && prefs.loadConfig().allowsTransfer(c, peer, LAN)) {
                    return AirClipNet.streamPushLan(other, target.lanCertFp, c.token, req, source) {}
                }
            }
            return PushItemResult(false, 409, "failed", 0, errorMessage = "USB 有线连接不可用，未切换公网，请重新发送")
        }
        val lan = if (lanAddr != null && allowed and LAN != 0)
            AirClipNet.streamPushLan(lanAddr, target.lanCertFp, c.token, req, source) {} else null
        val result = if (lan == null || (lan.networkFailure && allowed and (DIRECT or RELAY) != 0 && prefs.loadConfig().allowed(peer) == allowed))
            push(prefs, c, peer, req, source) else lan
        if (retry && result.errorCode == "ROUTE_DISABLED") {
            val fresh = AirClipClipboardSync.resolveTargetAndRoute(prefs.loadConfig(), prefs, peer) ?: return result
            return sendSingle(prefs, fresh.device, fresh.address, req, source, retry = false, usb = fresh.usb)
        }
        return result
    }

    private fun push(prefs: AirClipPrefs, c: AirClipConfig, peer: String, req: PushItemRequest, source: () -> java.io.InputStream): PushItemResult {
        val allowed = c.allowed(peer)
        if (prefs.loadConfig().allowsTransfer(c, peer, DIRECT)) {
            val result = AirClipP2P.sendBatchOverP2P(c.normalizedServerUrl(), c.token, c.deviceId, peer,
                listOf(AirClipP2P.BatchItem(req, source)), onStatus = {}, onItemProgress = { _, _ -> }, prefs = prefs)
            if (result.ok) return PushItemResult(true, 200, "p2p", result.bytesTransferred)
            if (result.errorCode == "ROUTE_DISABLED") return PushItemResult(false, 409, "failed", 0, "ROUTE_DISABLED", "对方已关闭 P2P 直连")
        }
        if (allowed and RELAY == 0 || !prefs.loadConfig().allowsTransfer(c, peer, RELAY))
            return PushItemResult(false, 409, "failed", 0, errorMessage = "直连不可用，未启用中转")
        return AirClipNet.streamPushRelaySmart(c.normalizedServerUrl(), c.token, req, source, c.relayMaxThreads,
            enabled = { prefs.loadConfig().allowsTransfer(c, peer, RELAY) }) {}
    }
}
