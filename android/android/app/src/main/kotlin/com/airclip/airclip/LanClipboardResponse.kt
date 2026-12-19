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
        val initialFocus = LiveClipboardReader.foreground(context)
        fun peer() = prefs.getRemoteDevices().singleOrNull { it.deviceId == pull.desktop }
        val initial = peer()
        // A QR entry can be labelled Windows even if its platform was never advertised.
        // Confirm that declaration once, with the existing SHA-256 pinned LAN client.
        val verified by lazy {
            initial != null && pull.allowed(cfg, cfg, initial) &&
                runCatching { verify(cfg, initial, remote) }.getOrDefault(false)
        }
        val expires = start + TimeUnit.MILLISECONDS.toNanos(pull.timeoutMs.toLong())
        fun inTime() = expires - System.nanoTime() > 0
        fun allowed(): Boolean {
            if (!running() || !verified) return false
            val current = peer()
            return running() && current?.lanCertFp == initial?.lanCertFp && current?.platform == initial?.platform &&
                pull.allowed(cfg, prefs.loadConfig(), current)
        }
        if (pull.confirmId == null) {
            // Keep old callers bound to the window that existed before reverse verification.
            LiveClipboardReader.responder(context, pull, cfg, inTime = ::inTime, allowed = ::allowed).lan(out)
            return
        }
        fun refuse() {
            val hint = if (inTime()) PullReply.NOT_SENT else PullReply.EXPIRED
            PullResponder(pull, cfg, { true }, { true }) { PullReply.error(hint) }.lan(out)
        }
        if (initial == null || !inTime() || !allowed() || !inTime() ||
            !checkRequest(cfg, initial, remote, pull, LivePullTicket.PENDING) || !inTime() || !allowed()) return refuse()
        val grant = PendingPulls.await(context, pull, initial, expires, initialFocus, ::allowed) ?: return refuse()
        grant.use {
            if (!grant.valid() || !allowed() || !inTime() ||
                !checkRequest(cfg, initial, remote, pull, LivePullTicket.CONFIRM) || !grant.valid() || !inTime()) return refuse()
            LiveClipboardReader.responder(context, pull, cfg, grant = grant, inTime = ::inTime, allowed = ::allowed).lan(out)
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
        if (url.host != remote || url.username.isNotEmpty() || url.password.isNotEmpty() ||
            url.encodedPath != "/" || url.query != null || url.fragment != null) return null
        return url.newBuilder().encodedPath("/api/v1/lan/ping").build().toString()
    }

    private fun address(cfg: AirClipConfig, peer: DeviceInfo, remote: String) =
        (listOf(peer.bestLanAddr, cfg.manual(peer.deviceId)) + peer.lanAddrs)
            .firstNotNullOfOrNull { endpoint(it, remote, cfg.manual(peer.deviceId)) }

    internal fun checkRequest(cfg: AirClipConfig, peer: DeviceInfo, remote: String, pull: ClipboardPull, path: String): Boolean {
        val id = pull.confirmId ?: return false
        if (path !in listOf(LivePullTicket.PENDING, LivePullTicket.CONFIRM) || peer.deviceId != pull.desktop ||
            cfg.deviceId != pull.phone || pull.requestId != null || !LivePullTicket.format.matches(id)) return false
        val url = address(cfg, peer, remote)?.toHttpUrlOrNull()?.newBuilder()?.encodedPath(path)?.build() ?: return false
        return runCatching {
            val sent = java.util.concurrent.atomic.AtomicBoolean()
            val client = AirClipNet.getLanHttp1Client(peer.lanCertFp).newBuilder()
                .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
                .callTimeout(1500, TimeUnit.MILLISECONDS).addNetworkInterceptor { chain ->
                    if (!sent.compareAndSet(false, true)) throw java.io.IOException()
                    chain.proceed(chain.request())
                }.build()
            val request = Request.Builder().url(url).head().header("Authorization", "Bearer ${cfg.token}")
                .header("X-AirClip-From-Id", pull.phone).header("X-AirClip-To-Id", pull.desktop)
                .header("Cache-Control", "no-store").header("X-AirClip-Pull-Id", id).build()
            client.newCall(request).execute().use { it.code == 204 }
        }.getOrDefault(false)
    }

    internal fun verify(cfg: AirClipConfig, peer: DeviceInfo, remote: String): Boolean {
        val url = address(cfg, peer, remote) ?: return false
        val client = AirClipNet.getLanHttp1Client(peer.lanCertFp).newBuilder()
            .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
            .callTimeout(1500, TimeUnit.MILLISECONDS).build()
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
