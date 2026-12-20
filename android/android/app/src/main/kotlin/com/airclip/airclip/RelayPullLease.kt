package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONArray
import java.io.IOException
import java.util.concurrent.TimeUnit

/** Only the WS reader updates the roster. Removed and restored IDs get a new identity. */
internal class RelayPullRequesters {
    private class Member(val platform: String, val name: String, val cert: String)
    @Volatile private var members = emptyMap<String, Member>()
    private val recent = linkedSetOf<String>()

    fun update(devices: JSONArray?) {
        val desktops = ClipboardPull.desktops(devices)
        val next = mutableMapOf<String, Member>()
        for (i in 0 until (devices?.length() ?: 0)) {
            val row = devices?.optJSONObject(i) ?: continue
            val id = row.optString("device_id")
            if (id !in desktops || row.has("online") && row.opt("online") != true) continue
            val platform = row.optString("platform")
            val name = row.optString("name")
            val cert = row.optString("lan_cert_fp")
            next[id] = members[id]?.takeIf { it.platform == platform && it.name == name && it.cert == cert }
                ?: Member(platform, name, cert)
        }
        members = next
    }

    fun admit(pull: ClipboardPull, peer: DeviceInfo): (() -> Boolean)? {
        val id = pull.requestId ?: return null
        val member = members[pull.desktop] ?: return null
        if (peer.deviceId != pull.desktop || peer.platform != member.platform ||
            member.name.isNotBlank() && member.name != peer.name ||
            member.cert.isNotBlank() && member.cert != peer.lanCertFp || !recent.add(id)) return null
        if (recent.size > 256) recent.remove(recent.first())
        return { members[pull.desktop] === member }
    }
}

/** One worker owns the original WS request. A failed HEAD permanently ends the lease. */
internal class RelayPullLease(
    private val pull: ClipboardPull,
    private val cfg: AirClipConfig,
    private val client: OkHttpClient,
    private val allowed: () -> Boolean,
    private val now: () -> Long = System::nanoTime,
    private val start: Long = now()
) {
    private var expires = start + TimeUnit.MILLISECONDS.toNanos(pull.totalMs.toLong())
    private var nextProbe = start
    private var consentDeadline = Long.MAX_VALUE
    private var stopped = false
    private var reported: PullHint? = null
    private val url = "${cfg.normalizedServerUrl()}/api/v1/clipboard/pull/${requireNotNull(pull.requestId)}"
    fun builder() = Request.Builder().url(url).header("Authorization", "Bearer ${cfg.token}")
        .header("Cache-Control", "no-store")

    fun inTime() = !stopped && now() < expires
    fun owns(request: ClipboardPull, original: AirClipConfig) = pull === request && cfg === original
    fun remainingConsent(): Long {
        val at = now()
        consentDeadline = minOf(consentDeadline, pull.decisionDeadline(start, expires, at))
        return consentDeadline - at
    }

    fun tick(hint: PullHint?): Boolean {
        if (!inTime()) return false
        val report = hint?.takeIf { pull.extendedConsent && it != reported }
        if (report == null && now() < nextProbe) return true
        return pending(report)
    }

    fun pending(): Boolean = pending(null)
    private fun pending(report: PullHint?): Boolean {
        if (!inTime() || !allowed()) {
            stopped = true
            return false
        }
        // The requester is always From on HEAD, the responder is From on the final POST.
        val request = builder().head().header("X-AirClip-From-Id", pull.desktop)
            .header("X-AirClip-To-Id", pull.phone)
        if (report != null) request.header("X-AirClip-Pull-State", "pending")
            .header("X-AirClip-Pull-Hint", report.wire)
        val before = now()
        val call = client.newCall(request.build())
        call.timeout().timeout((expires - before).coerceIn(1L, 2_500_000_000L), TimeUnit.NANOSECONDS)
        stopped = true
        val valid = try {
            call.execute().use { response ->
                if (response.code != 204) return@use false
                val values = response.headers.values("X-AirClip-Pull-Remaining-Ms")
                if (values.isNotEmpty() || pull.extendedConsent) {
                    val raw = values.singleOrNull() ?: return@use false
                    val ms = raw.toLongOrNull() ?: return@use false
                    if (ms !in 1..40_000L || raw != ms.toString()) return@use false
                    // A later probe may shorten the budget, never restart the user's clock.
                    expires = minOf(expires, before + TimeUnit.MILLISECONDS.toNanos(ms))
                }
                true
            }
        } catch (_: IOException) {
            false
        }
        if (!valid || now() >= expires || !allowed()) return false
        stopped = false
        if (report != null) reported = report
        nextProbe = now() + if (pull.legacyRelay) 800_000_000L else 1_500_000_000L
        return true
    }
}
