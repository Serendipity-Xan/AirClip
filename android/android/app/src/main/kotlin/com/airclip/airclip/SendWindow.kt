package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okio.BufferedSink
import org.json.JSONObject
import java.io.IOException
import java.util.concurrent.TimeUnit

internal fun TargetChoices.boundSend(args: Map<*, *>?): TargetChoice? {
    val id = args?.get("target_device_id") as? String
    val choice = resolve(id) ?: return null
    if (args == null || !args.containsKey("send_fp")) return choice
    return choice.takeIf { id == it.id && it.fingerprint == args["send_fp"] &&
        it.epoch == (args["send_epoch"] as? Number)?.toLong() &&
        it.revision == (args["send_revision"] as? Number)?.toLong() }
}

internal enum class SendOption { NONE, ONLINE, STORAGE }

/** One pending choice for a frozen selection. No permission is persisted or copied into an Intent. */
internal class SendWindow(
    private val selection: List<PushItemRequest>,
    val option: SendOption,
    private val current: () -> Boolean
) {
    private val items = selection.toList()
    private val claimed = mutableSetOf<Int>()
    private enum class State { WAITING, APPROVED, CLOSED }
    private var state = if (option == SendOption.NONE) State.CLOSED else State.WAITING

    init {
        require(items.isNotEmpty() && items.withIndex().all { (i, req) ->
            req.batchIndex == i && req.batchTotal == items.size && req.batchId == items.first().batchId &&
                req.toDeviceId == items.first().toDeviceId && req.fromDeviceId == items.first().fromDeviceId
        })
    }

    private fun refresh() {
        if (state != State.CLOSED && (!current() || selection != items)) state = State.CLOSED
    }

    @Synchronized fun waiting(): Boolean {
        refresh()
        return state == State.WAITING
    }

    @Synchronized fun choose(action: SendOption): Boolean {
        if (!waiting() || (action != SendOption.NONE && action != option)) return false
        state = if (action == SendOption.NONE) State.CLOSED else State.APPROVED
        return true
    }

    @Synchronized fun permitsBatch(batch: List<PushItemRequest>): Boolean {
        refresh()
        return state == State.APPROVED && batch == items && claimed.isEmpty()
    }

    @Synchronized fun claim(item: PushItemRequest) = permits(item) && claimed.add(item.batchIndex)

    @Synchronized fun permits(item: PushItemRequest): Boolean {
        refresh()
        return state == State.APPROVED && items.getOrNull(item.batchIndex) == item
    }
}

internal fun AirClipClipboardSync.ResolvedTarget.readyFor(id: String, mask: Int, failedLan: String? = null) =
    device.deviceId == id && !address.isNullOrBlank() && address != failedLan && mask and LAN != 0

internal fun AirClipClipboardSync.ResolvedTarget.offerFor(id: String, mask: Int): SendOption = when {
    device.deviceId != id || !vpsFresh -> SendOption.NONE
    device.online && mask and (DIRECT or RELAY) != 0 -> SendOption.ONLINE
    !device.online && mask and RELAY != 0 -> SendOption.STORAGE
    else -> SendOption.NONE
}

// Only failures known to precede the first file are safe for an online relay fallback.
internal fun AirClipP2P.BatchSendResult.canTryOnlineRelay() = !ok && !targetOffline &&
    completedCount == 0 && bytesTransferred == 0L && errorCode in setOf(
        "P2P_TIMEOUT", "P2P_SOCKET_ERROR", "P2P_NO_CANDIDATES", "P2P_PUNCH_TIMEOUT", "P2P_SIGNAL_ERROR"
    )

/** Prevent automatic replay, including OkHttp's HTTP 503 Retry-After: 0 follow-up. */
internal object EmptySendBody : RequestBody() {
    override fun contentType() = null
    override fun contentLength() = 0L
    override fun isOneShot() = true
    override fun writeTo(sink: BufferedSink) = Unit
}

internal fun OkHttpClient.forSend() = newBuilder().followRedirects(false).followSslRedirects(false)
    .retryOnConnectionFailure(false).build()

internal class RelayPermit private constructor(
    private val ticket: String, val storage: Boolean, private val enabled: () -> Boolean
) {
    fun verify() {
        if (!enabled()) throw IOException("发送已取消，或设备组、通道授权已变化")
    }

    fun attach(builder: Request.Builder) {
        verify()
        builder.header("X-AirClip-Permit", ticket)
    }

    companion object {
        private val format = Regex("[0-9a-f]{64}")
        fun request(client: OkHttpClient, base: String, token: String, req: PushItemRequest,
                    storage: Boolean, enabled: () -> Boolean): RelayPermit {
            val builder = Request.Builder().url("$base/api/v1/relay/authorize").post(EmptySendBody)
                .header("X-AirClip-Storage", if (storage) "allow" else "online")
            AirClipNet.applyAirClipHeaders(builder, token, req)
            val call = client.newCall(builder.build())
            call.timeout().timeout(8, TimeUnit.SECONDS)
            if (!enabled()) throw IOException("发送授权已失效")
            return call.execute().use { response ->
                val json = runCatching { JSONObject(response.body?.string().orEmpty()) }.getOrNull()
                val value = json?.opt("permit") as? String
                if (response.code == 409 && json?.opt("code") == "TARGET_OFFLINE") throw Offline()
                if (response.code != 200 || json?.opt("ok") != true || value == null || !format.matches(value) ||
                    (!storage && json.opt("online_only") != true)) throw IOException("未取得有效中转许可")
                RelayPermit(value, storage, enabled).also { it.verify() }
            }
        }
    }
    class Offline : IOException()
}

/** The progress event has one route slot. Leave it unlabelled for a mixed batch. */
internal class RelayBatchSummary(items: List<PushItemRequest>, private val receipts: Map<Int, PushItemResult>) {
    private val groups = items.filter { receipts[it.batchIndex]?.ok == true }
        .groupBy { receipts.getValue(it.batchIndex).mode }
    val route = groups.keys.singleOrNull().orEmpty()

    fun history(batch: TransferHistoryEntry): List<TransferHistoryEntry> = groups.map { (mode, group) ->
        val split = groups.size > 1
        batch.copy(
            id = if (split) "${batch.id}:$mode" else batch.id,
            route = mode,
            fileCount = group.size,
            totalBytes = group.sumOf { receipts.getValue(it.batchIndex).bytesTransferred },
            primaryKind = group.map { it.kind }.distinct().singleOrNull() ?: "file",
            summary = if (!split) batch.summary else group.singleOrNull()?.filename ?: "${group.size} 个文件",
            savedUri = if (split) null else batch.savedUri
        )
    }
}

internal fun mixedRelayMessage(history: List<TransferHistoryEntry>, formatBytes: (Long) -> String): String =
    history.sortedBy { it.route == "offline" }.joinToString("，") {
        val action = if (it.route == "offline") "已暂存" else "已转发"
        "$action ${it.fileCount} 项 · ${formatBytes(it.totalBytes)}"
    }

internal fun relayReceipt(code: Int, raw: String, bytes: Long, storage: Boolean, id: String? = null): PushItemResult {
    val json = runCatching { JSONObject(raw) }.getOrNull()
    val mode = if (code == 202) "offline" else "stream"
    val received = json?.opt("bytes")
    val transfer = json?.opt("transfer_id") as? String
    if ((code == 200 || (storage && code == 202)) && json?.opt("ok") == true && json.opt("mode") == mode &&
        !transfer.isNullOrBlank() && (id == null || transfer == id) && (received is Int || received is Long) &&
        (received as Number).toLong() == bytes) return PushItemResult(true, code, mode, bytes)
    return PushItemResult(false, code, "failed", bytes, "DELIVERY_UNCONFIRMED", "中转回执不明，请核对接收结果，未自动重投")
}
