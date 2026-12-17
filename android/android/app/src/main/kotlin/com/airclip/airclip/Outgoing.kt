package com.airclip.airclip

import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.TimeUnit

/** Keep only revocable IDs in memory, scoped to the latest manual refresh. */
internal class OutgoingSelection {
    private var epoch: Long? = null
    private val items = mutableMapOf<String, Long>()

    @Synchronized fun run(cfg: AirClipConfig, id: String?, current: () -> AirClipConfig,
                          fetch: (AirClipConfig, String?) -> List<Map<String, Any>> = Outgoing::fetch): List<Map<String, Any>> {
        check(current().connectionEpoch == cfg.connectionEpoch)
        if (id != null) {
            check(cfg.connectionEpoch == epoch)
            val expires = checkNotNull(items.remove(id))
            check(expires > System.currentTimeMillis() / 1000L)
        } else items.clear()
        val rows = fetch(cfg, id)
        check(current().connectionEpoch == cfg.connectionEpoch)
        if (id == null) {
            epoch = cfg.connectionEpoch
            for (row in rows) {
                if (row["in_flight"] == false) items[row["id"] as String] = row["expires"] as Long
            }
        }
        return rows
    }
}

object Outgoing {
    private val client by lazy {
        AirClipNet.relayHttpClient.forSend().newBuilder().callTimeout(6, TimeUnit.SECONDS).build()
    }

    fun fetch(cfg: AirClipConfig, id: String?): List<Map<String, Any>> {
        check(cfg.isConfigured && cfg.effectiveVpsEnabled)
        val url = (cfg.normalizedServerUrl() + "/api/v1/relay/outgoing").toHttpUrl().newBuilder()
            .addQueryParameter("device_id", cfg.deviceId)
        if (id != null) {
            require(id.matches(Regex("[a-zA-Z0-9_-]+")))
            url.addPathSegment(id)
        }
        val builder = Request.Builder().url(url.build()).header("Authorization", "Bearer ${cfg.token}")
        if (id != null) builder.delete()
        return client.newCall(builder.build()).execute().use { response ->
            check(response.code == 200)
            val json = JSONObject(response.body?.string().orEmpty())
            if (id != null) {
                check(json.opt("ok") == true)
                return emptyList()
            }
            val list = json.getJSONArray("items")
            (0 until list.length()).map { i ->
                val item = list.getJSONObject(i)
                check(item.getString("from_device_id") == cfg.deviceId)
                mapOf("id" to item.getString("transfer_id"), "name" to item.optString("filename"),
                    "target" to item.getString("to_device_id"), "expires" to item.getLong("expires_at"),
                    "in_flight" to (item.opt("in_flight") != false))
            }
        }
    }
}
