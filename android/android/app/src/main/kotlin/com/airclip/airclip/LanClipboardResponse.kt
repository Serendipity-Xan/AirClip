package com.airclip.airclip

import android.content.Context
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Request
import org.json.JSONObject
import java.io.OutputStream
import java.net.InetAddress
import java.util.concurrent.TimeUnit

internal typealias LanClipboardHandler = (AirClipConfig, ClipboardPull, String, OutputStream, () -> Boolean) -> Unit

internal object LanClipboardResponse {
    fun serve(context: Context, prefs: AirClipPrefs, cfg: AirClipConfig, pull: ClipboardPull,
              remote: String, out: OutputStream, running: () -> Boolean) {
        val start = System.nanoTime()
        PullClipboardVersion(context).use { source ->
            val initialFocus = LiveClipboardReader.foreground(context)
            respond(context, prefs, cfg, pull, remote, out, running, start, initialFocus, source)
        }
    }

    private fun respond(context: Context, prefs: AirClipPrefs, cfg: AirClipConfig, pull: ClipboardPull,
                        remote: String, out: OutputStream, running: () -> Boolean, start: Long,
                        initialFocus: (() -> Boolean)?, source: PullClipboardVersion) {
        val trace = PullTrace(pull, start)
        trace.step("received", if (initialFocus == null) "background" else "foreground")
        fun peer() = prefs.getRemoteDevices().singleOrNull { it.deviceId == pull.desktop }
        val initial = peer()
        val expires = start + TimeUnit.MILLISECONDS.toNanos(pull.totalMs.toLong())
        fun remainingMs() = ((expires - System.nanoTime()) / 1_000_000).toInt()
        fun inTime() = expires - System.nanoTime() > 0
        fun allowed(): Boolean {
            if (!running() || initial == null) return false
            val current = peer() ?: return false
            return running() && current.lanCertFp == initial.lanCertFp && current.platform == initial.platform &&
                current.name == initial.name &&
                pull.allowed(cfg, prefs.loadConfig(), current)
        }
        fun refuse(stage: String, reason: String = PullReply.NOT_SENT) {
            val hint = if (inTime()) reason else PullReply.EXPIRED
            trace.step(stage, if (inTime()) "denied" else "expired", true)
            PullResponder(pull, cfg, { true }, { true }) { PullReply.error(hint) }.lan(out)
        }
        if (initial == null || !inTime() || !allowed()) return refuse("requester", PullReply.DENIED)
        val bound = PullReverse.resolve(cfg, initial, remote, expires, ::allowed, trace)
            ?: return refuse("reverse", PullReply.REVERSE_FAILED)
        if (!inTime() || !allowed()) return refuse("requester")
        if (pull.confirmId == null) {
            if (initialFocus == null || !initialFocus()) return refuse("focus", PullReply.FOCUS)
            LiveClipboardReader.responder(context, pull, cfg, source, inTime = ::inTime, trace = trace,
                allowed = { initialFocus() && allowed() }).lan(out)
            return
        }
        fun check(path: String): Boolean {
            val left = remainingMs()
            return left > 0 && checkRequest(cfg, bound, remote, pull, path, minOf(1500, left)) && inTime() && allowed()
        }
        if (!check(LivePullTicket.PENDING)) return refuse("pending")
        trace.step("pending", "verified")
        // Leave a small margin for the final HEAD and the response headers.
        var decision = PullReply.NOT_SENT
        val deadline = pull.decisionDeadline(start, expires, System.nanoTime())
        var reported = false
        val grant = PendingPulls.await(context, pull, initial, cfg.themeMode, deadline, initialFocus, trace,
            onFailure = { decision = it },
            tick = { hint ->
                if (hint != null && (!reported || pull.acceptsHints)) {
                    pull.reportPending(out, hint)
                    reported = true
                }
                true
            }, valid = { source.valid() && allowed() }) ?: return refuse("decision", decision)
        grant.use {
            if (!grant.valid() || !allowed()) return refuse("focus")
            if (!check(LivePullTicket.CONFIRM)) return refuse("confirm")
            trace.step("confirm", "verified")
            if (!grant.valid() || !inTime()) return refuse("focus")
            LiveClipboardReader.responder(context, pull, cfg, source, grant = grant, trace = trace,
                inTime = ::inTime, allowed = ::allowed).lan(out)
        }
    }

    // Literal host:port only. Discovery cannot promote a public address into a LAN route.
    internal fun local(address: String, manual: String = ""): Boolean {
        val hostPort = address.removePrefix("https://")
        val port = hostPort.substringAfterLast(':', "")
        if (port.toIntOrNull() !in 1..65535 || !port.all { it in '0'..'9' }) return false
        val host = hostPort.substringBeforeLast(':')
        if (host.startsWith('[')) {
            if (!host.matches(Regex("\\[[0-9a-fA-F:.]+]")) || ':' !in host) return false
        } else {
            val parts = host.split('.')
            if (parts.size != 4 || parts.any { it.toIntOrNull() !in 0..255 || it.toIntOrNull().toString() != it }) return false
        }
        val ip = runCatching { InetAddress.getByName(host.removeSurrounding("[", "]")) }.getOrNull() ?: return false
        val bytes = ip.address
        if (ip.isAnyLocalAddress || ip.isMulticastAddress || bytes.all { it == (-1).toByte() }) return false
        return ip.isLoopbackAddress || ip.isLinkLocalAddress || ip.isSiteLocalAddress ||
            bytes.size == 16 && (bytes[0].toInt() and 254) == 252 ||
            hostPort == manual.trim().removePrefix("https://")
    }

    internal fun endpoint(address: String, remote: String, manual: String = ""): String? {
        if (!local(address, manual)) return null
        val hostPort = address.removePrefix("https://")
        val url = "https://$hostPort".toHttpUrlOrNull() ?: return null
        // InetAddress may expand an IPv6 literal that OkHttp compresses. Only
        // compare numeric forms, never resolve a requester-supplied hostname.
        val sameHost = url.host == remote || (':' in url.host && ':' in remote &&
            remote.matches(Regex("[0-9a-fA-F:.]+")) && runCatching {
                InetAddress.getByName(url.host) == InetAddress.getByName(remote)
            }.getOrDefault(false))
        if (!sameHost || url.username.isNotEmpty() || url.password.isNotEmpty() ||
            url.encodedPath != "/" || url.query != null || url.fragment != null) return null
        return url.newBuilder().encodedPath("/api/v1/lan/ping").build().toString()
    }

    private fun address(cfg: AirClipConfig, peer: DeviceInfo, remote: String) =
        (listOf(peer.bestLanAddr, cfg.manual(peer.deviceId)) + peer.lanAddrs)
            .firstNotNullOfOrNull { endpoint(it, remote, cfg.manual(peer.deviceId)) }

    internal fun checkRequest(cfg: AirClipConfig, peer: DeviceInfo, remote: String, pull: ClipboardPull, path: String, timeoutMs: Int = 1500): Boolean {
        val id = pull.confirmId ?: return false
        if (path !in listOf(LivePullTicket.PENDING, LivePullTicket.CONFIRM) || peer.deviceId != pull.desktop ||
            cfg.deviceId != pull.phone || pull.requestId != null || !LivePullTicket.format.matches(id)) return false
        val url = address(cfg, peer, remote)?.toHttpUrlOrNull()?.newBuilder()?.encodedPath(path)?.build() ?: return false
        return runCatching {
            val sent = java.util.concurrent.atomic.AtomicBoolean()
            val client = AirClipNet.getLanHttp1Client(peer.lanCertFp).newBuilder()
                .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
                .callTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS).addNetworkInterceptor { chain ->
                    if (!sent.compareAndSet(false, true)) throw java.io.IOException()
                    chain.proceed(chain.request())
                }.build()
            val request = Request.Builder().url(url).head().header("Authorization", "Bearer ${cfg.token}")
                .header("X-AirClip-From-Id", pull.phone).header("X-AirClip-To-Id", pull.desktop)
                .header("Cache-Control", "no-store").header("X-AirClip-Pull-Id", id).build()
            client.newCall(request).execute().use { it.code == 204 }
        }.getOrDefault(false)
    }

    internal fun verify(cfg: AirClipConfig, peer: DeviceInfo, remote: String) = ping(cfg, peer, remote, 1500)

    internal fun ping(cfg: AirClipConfig, peer: DeviceInfo, remote: String, timeoutMs: Int): Boolean {
        val url = address(cfg, peer, remote) ?: return false
        // Only ping is repeatable when the shared LAN pool has a stale socket.
        // Both ticket HEADs above remain one-shot with redirects disabled.
        val client = AirClipNet.getLanHttp1Client(peer.lanCertFp).newBuilder()
            .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(true)
            .callTimeout(timeoutMs.toLong(), TimeUnit.MILLISECONDS).build()
        val ping = Request.Builder().url(url).header("Authorization", "Bearer ${cfg.token}").build()
        return client.newCall(ping).execute().use { response ->
            if (response.code != 200) return false
            val raw = response.peekBody(8193).bytes()
            if (raw.size > 8192) return false
            val obj = JSONObject(String(raw, Charsets.UTF_8))
            obj.opt("ok") == true && obj.opt("device_id") == peer.deviceId &&
                obj.opt("platform") == peer.platform && peer.platform in setOf("windows", "macos", "android")
        }
    }
}
