package com.airclip.airclip

/** Keep the exact identity shown, not an index into the next discovery result. */
internal data class TargetChoice(
    val id: String,
    val epoch: Long,
    val revision: Long,
    val fingerprint: String,
    val explicit: Boolean
)

internal class TargetChoices(val config: AirClipConfig, candidates: List<DeviceInfo>,
                             val defaultPullSourceId: String = "") {
    val devices = candidates.filter { it.deviceId.isNotBlank() && it.deviceId != config.deviceId }
        .distinctBy { it.deviceId }
        .sortedByDescending { it.deviceId == config.defaultTargetId }

    fun resolve(requested: String? = null): TargetChoice? {
        if (!config.isConfigured) return null
        val id = requested?.trim().orEmpty()
        val peer = if (id.isNotEmpty()) {
            devices.singleOrNull { it.deviceId == id } ?: return null
        } else {
            if (config.needsTargetSelection) return null
            val only = devices.singleOrNull() ?: return null
            if (config.defaultTargetId.isNotEmpty() && config.defaultTargetId != only.deviceId) return null
            only
        }
        return TargetChoice(peer.deviceId, config.connectionEpoch, config.deviceRevision,
            peer.lanCertFp, id.isNotEmpty())
    }

    fun accepts(choice: TargetChoice): Boolean =
        resolve(if (choice.explicit) choice.id else null) == choice
}
