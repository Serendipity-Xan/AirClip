package com.airclip.airclip

import android.content.SharedPreferences

/** Local preference only. The group switch and device mutation share the Routes lock. */
internal class PullSources(private val store: SharedPreferences, private val local: LocalDeviceList) {
    private val id get() = store.getString("pull_source_id", "").orEmpty()

    fun clear(edit: SharedPreferences.Editor, only: String? = null) {
        if (only == null || only == id) {
            edit.remove("pull_source_id").remove("pull_source_self").remove("pull_source_fp")
        }
    }

    fun matches(self: String, peer: DeviceInfo): Boolean = id.isNotEmpty() && id == peer.deviceId &&
        self == store.getString("pull_source_self", null) && peer.lanCertFp == store.getString("pull_source_fp", null)

    fun invalidateChanged(edit: SharedPreferences.Editor, self: String, peer: DeviceInfo) {
        if (id == peer.deviceId && !matches(self, peer)) clear(edit)
    }

    fun save(choices: TargetChoices, choice: TargetChoice, enabled: Boolean): Boolean {
        if (!choice.explicit || !choices.accepts(choice)) return false
        val peer = choices.devices.single { it.deviceId == choice.id }
        val self = choices.config.deviceId
        val edit = store.edit()
        if (enabled) {
            if (choices.config.pullRestriction(peer) != null || !local.keep(choices.config.token, choice.id)) return false
            edit.putString("pull_source_id", choice.id).putString("pull_source_self", self)
                .putString("pull_source_fp", choice.fingerprint)
        } else {
            if (!matches(self, peer)) return false
            clear(edit)
        }
        return edit.commit()
    }

    fun fields(cfg: AirClipConfig, peer: DeviceInfo) = mapOf(
        "epoch" to cfg.connectionEpoch, "revision" to cfg.deviceRevision,
        "default_pull_source" to matches(cfg.deviceId, peer),
        "can_default_pull" to local.keep(cfg.token, peer.deviceId),
        "pull_restriction" to cfg.pullRestriction(peer)
    )
}

/** A targeted check must not renew the shared roster timestamp or any other peer. */
internal class PullObservation(private val choice: TargetChoice, private val manual: String,
                               private val probe: LanProbeResult?, private val online: Boolean?, val at: Long) {
    fun applyTo(peer: DeviceInfo, cfg: AirClipConfig, now: Long): DeviceInfo {
        if (choice.id != peer.deviceId || choice.fingerprint != peer.lanCertFp || choice.epoch != cfg.connectionEpoch ||
            choice.revision != cfg.deviceRevision || manual != cfg.manual(choice.id) || now - at !in 0..15_000L) return peer
        return peer.copy(online = probe != null || online == true, lanReachable = probe != null,
            bestLanAddr = probe?.addr ?: peer.bestLanAddr, lanLatencyMs = probe?.latencyMs ?: -1L,
            lanProbeFailed = probe == null && cfg.allowed(choice.id) and LAN != 0,
            clipboardPullSupported = probe?.clipboardPullSupported ?: peer.clipboardPullSupported)
    }
}

internal fun AirClipConfig.pullRestriction(peer: DeviceInfo): String? {
    val id = peer.deviceId
    val routesAllowed = allowed(id)
    return when {
        !isConfigured || id.isBlank() || id != id.trim() || id == deviceId -> "请先完成配对"
        peer.clipboardPullSupported == false -> "当前版本不支持拉取"
        routes[id]?.conflict != null -> "通道设置有冲突，请先确认权限"
        routesAllowed and LAN != 0 -> null
        routesAllowed and RELAY == 0 -> "没有可用的拉取通道，请检查传输权限"
        peer.platform != "windows" -> "无法确认公网拉取授权，请使用局域网或升级来源设备"
        else -> null
    }
}

internal fun TargetChoices.pullSource(): DeviceInfo? = devices.singleOrNull {
    it.deviceId == defaultPullSourceId
} ?: devices.singleOrNull()

internal fun TargetChoices.boundPull(args: Map<*, *>): TargetChoice? {
    val id = args["target_device_id"] as? String ?: return null
    val choice = resolve(id) ?: return null
    return choice.takeIf {
        it.explicit && it.id == id && it.fingerprint == args["lan_cert_fp"] &&
            it.epoch == (args["epoch"] as? Number)?.toLong() && it.revision == (args["revision"] as? Number)?.toLong() &&
            (args["automatic"] != true || pullSource()?.deviceId == id)
    }
}
