package com.airclip.airclip

import android.content.Context
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Request
import org.json.JSONArray
import org.json.JSONObject
import java.io.OutputStream
import java.util.concurrent.TimeUnit

internal typealias LanClipboardHandler = (AirClipConfig, ClipboardPull, String, OutputStream, () -> Boolean) -> Unit

internal object LanClipboardResponse {
    fun serve(context: Context, prefs: AirClipPrefs, cfg: AirClipConfig, pull: ClipboardPull,
              remote: String, out: OutputStream, running: () -> Boolean) {
        fun peer() = prefs.getRemoteDevices().singleOrNull { it.deviceId == pull.desktop }
        val initial = peer()
        // A QR entry can be labelled Windows even if its platform was never advertised.
        // Confirm that declaration once, with the existing SHA-256 pinned LAN client.
        val verified by lazy {
            initial != null && pull.allowed(cfg, cfg, initial) &&
                runCatching { verify(cfg, initial, remote) }.getOrDefault(false)
        }
        LiveClipboardReader.responder(context, pull, cfg) {
            if (!running() || !verified) false else {
                val current = peer()
                current?.lanCertFp == initial?.lanCertFp && pull.allowed(cfg, prefs.loadConfig(), current)
            }
        }.lan(out)
    }

    internal fun endpoint(address: String, remote: String): String? {
        val hostPort = address.removePrefix("https://").trimEnd('/')
        val url = "https://$hostPort".toHttpUrlOrNull() ?: return null
        if (url.host != remote || url.username.isNotEmpty() || url.password.isNotEmpty() ||
            url.encodedPath != "/" || url.query != null || url.fragment != null) return null
        return url.newBuilder().encodedPath("/api/v1/lan/ping").build().toString()
    }

    private fun verify(cfg: AirClipConfig, peer: DeviceInfo, remote: String): Boolean {
        val addresses = listOf(peer.bestLanAddr, cfg.manual(peer.deviceId)) + peer.lanAddrs
        val url = addresses.firstNotNullOfOrNull { endpoint(it, remote) } ?: return false
        val client = AirClipNet.getLanHttp1Client(peer.lanCertFp).newBuilder()
            .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
            .callTimeout(1500, TimeUnit.MILLISECONDS).build()
        val ping = Request.Builder().url(url).header("Authorization", "Bearer ${cfg.token}").build()
        return client.newCall(ping).execute().use { response ->
            if (response.code != 200) return false
            val raw = response.peekBody(8193).bytes()
            if (raw.size > 8192) return false
            val obj = JSONObject(String(raw, Charsets.UTF_8))
            obj.opt("ok") == true && peer.deviceId in ClipboardPull.desktops(JSONArray().put(obj))
        }
    }
}
