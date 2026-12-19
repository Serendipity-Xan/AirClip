package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONObject
import org.json.JSONTokener
import java.io.IOException
import java.util.concurrent.TimeUnit

/** One confirmed predecessor, controlled through its successor's visible sending Job.
 * All network operations run on the batch worker, including checkpoints while pinning the URI. */
internal class LanGapSender(
    private val job: TransferTasks.Job, private val request: PushItemRequest,
    private val client: OkHttpClient, private val token: String, private val valid: () -> Boolean
) : AutoCloseable {
    private val control = LanExplicitControl(request.fromDeviceId, request.toDeviceId)
    private val task = "gap:${request.previousGap}"
    var endpoint: String? = null
        private set
    var pausedMillis = 0L
        private set
    private var lastPoll: Long? = null
    private var readyAt: Long? = null

    init {
        require(nonce.matches(request.previousGap) && job.id == "${request.batchId}:${request.batchIndex}" &&
            job.total == request.batchTotal && request.batchIndex > 0)
        job.bindGap(control)
    }

    override fun close() = job.unbindGap(control)

    fun lost() {
        job.gapLost(control)
        readyAt = null
    }

    fun guard() {
        check(!Thread.currentThread().isInterrupted && valid() && job.active && TransferTasks.get(request) === job && job.route == "lan")
    }

    fun ready() {
        guard()
        check(job.state == "running" && job.remote == "running" &&
            LanExplicitControl.fresh(readyAt, LanExplicitControl.now())) { "批间确认已过期，未发送" }
    }

    class Offline : IOException()

    fun checkpoint(address: String) {
        guard()
        val at = lastPoll
        if (at == null || LanExplicitControl.now() - at >= 450L || job.state == "paused" || job.remote == "paused") {
            if (!awaitRunning(address)) throw Offline()
        }
    }

    // Only a transport failure can return false. A peer rejection or malformed frame stops the batch.
    fun awaitRunning(address: String): Boolean {
        readyAt = null
        while (true) {
            guard()
            val epoch = TransferTasks.removalEpoch
            val builder = base(address, token, task)
            val click = job.gapRequest(control, builder)
            val at = click?.at ?: LanExplicitControl.now()
            val remaining = LanExplicitControl.TIMEOUT - (LanExplicitControl.now() - at)
            if (remaining <= 0) continue
            val call = client.newCall(builder.build())
            call.timeout().timeout(remaining, TimeUnit.MILLISECONDS)
            val bytes = try {
                call.execute().use { response ->
                    check(response.code == 200) { "对端未确认批间状态" }
                    response.peekBody(4097).bytes()
                }
            } catch (_: IOException) {
                lost()
                return false
            }
            check(bytes.size <= 4096 && 0.toByte() !in bytes)
            val parser = JSONTokener(bytes.decodeToString(throwOnInvalidSequence = true))
            val obj = parser.nextValue() as JSONObject
            check(parser.nextClean() == '\u0000')
            val frame = checkNotNull(LanExplicitControl.reply(obj, task))
            guard()
            if (!LanExplicitControl.fresh(at, LanExplicitControl.now())) {
                lost()
                return false
            }
            endpoint = address
            lastPoll = at
            if (job.gapReply(control, frame, click, at, epoch)) {
                readyAt = at
                return true
            }
            Thread.sleep(250)
            pausedMillis += LanExplicitControl.now() - at
        }
    }

    companion object {
        private val nonce = Regex("[0-9a-f]{32}")

        // A multipart reconnect/rotation may see the only available receipt before the
        // peer goes offline. Consume it here, not just in the outer lost-ack query.
        fun track(ledger: LanSendLedger, req: PushItemRequest, authorized: () -> Boolean) {
            req.requireGap = ledger.controlled
            req.observeReceipt = { body ->
                check(authorized())
                recordDelivered(ledger, req.batchIndex, body)
            }
        }

        // An exact receipt can prove a stop independently of publication. Persist a proven
        // stop first so a crash between the markers cannot reopen the cancelled tail.
        fun recordDelivered(ledger: LanSendLedger, index: Int, body: String): JSONObject? {
            val state = ledger.state(index)
            check(state != LanSendLedger.State.UNSENT)
            val receipt = LanReceiptQuery.exactReceipt(body, ledger.sources[index].request) ?: return null
            val delivered = receipt.opt("state") == "delivered"
            val uncertain = (receipt.has("gap_cancel_unconfirmed") && receipt.opt("gap_cancel_unconfirmed") != false) ||
                (receipt.has("gap_cancelled") && receipt.opt("gap_cancelled") !is Boolean)
            if (!uncertain && receipt.opt("gap_cancelled") == true && ledger.sources.size > 1) ledger.cancel()
            if (delivered && state == LanSendLedger.State.UNKNOWN) ledger.confirm(index)
            check(!uncertain) { "对端取消状态不明，未继续发送" }
            return receipt.takeIf { delivered }
        }

        // Unknown without metadata is the legacy negative answer. Never let an outage,
        // mismatched stop or malformed answer authorize dispatch of a later file.
        fun beforeResume(ledger: LanSendLedger, index: Int, body: String): Boolean {
            val req = ledger.sources[index].request
            if (recordDelivered(ledger, index, body) != null) return true
            check(ledger.cancelled || LanReceiptQuery.plainUnknown(body) ||
                LanReceiptQuery.exactReceipt(body, req)?.opt("state") == "unknown" ||
                LanReceiptQuery.partial(body, req, manual = true) != null) { "待确认项核对失败，未继续发送" }
            return false
        }

        // Find the nearest proven publication, even if the plan skipped an unresolved item
        // or the next operation is a partial resume. Neither case may skip the batch stop proof.
        fun recover(ledger: LanSendLedger, index: Int, query: (PushItemRequest) -> String): String? =
            handoff(ledger, index, query)?.let { checkNotNull(it.gap) }

        data class Handoff(val gap: String?, val restart: String?)

        fun handoff(ledger: LanSendLedger, index: Int, query: (PushItemRequest) -> String): Handoff? {
            check(!ledger.cancelled && index in ledger.sources.indices &&
                ledger.state(index) != LanSendLedger.State.DELIVERED)
            val latest = ledger.sources.indices.lastOrNull { ledger.state(it) == LanSendLedger.State.DELIVERED }
            if (latest == null) {
                // An earlier pending item might have been published before contact was lost.
                check((0 until index).none { ledger.state(it) == LanSendLedger.State.UNKNOWN }) {
                    "前项送达状态不明，未继续发送"
                }
                return null
            }
            fun exact(i: Int): JSONObject {
                val receipt = checkNotNull(recordDelivered(ledger, i, query(ledger.sources[i].request)))
                check(!ledger.cancelled) { "本批已取消，不再发送" }
                check(!receipt.has("gap_cancelled") || receipt.opt("gap_cancelled") == false)
                return receipt
            }
            val latestReceipt = exact(latest)
            val prior = if (latest < index) latest else
                (index - 1 downTo 0).firstOrNull { ledger.state(it) == LanSendLedger.State.DELIVERED }
            val receipt = if (prior == null || prior == latest) latestReceipt else {
                check(!latestReceipt.has("gap_id") && !latestReceipt.has("restart_id")) { "批间任务不能逆序恢复" }
                exact(prior)
            }
            if (!receipt.has("gap_id") && !receipt.has("restart_id")) return null
            check(!(receipt.has("gap_id") && receipt.has("restart_id")))
            // An already-dispatched partial must use its own transfer ID, never re-init.
            if (ledger.state(index) == LanSendLedger.State.UNKNOWN && receipt.has("restart_id")) return null
            check(prior != null && prior + 1 == index && ledger.state(index) == LanSendLedger.State.UNSENT) {
                "批间任务不能跳过原顺序或被断点续传替代"
            }
            fun required(key: String) = checkNotNull((receipt.opt(key) as? String)?.takeIf(nonce::matches))
            return if (receipt.has("restart_id")) Handoff(null, required("restart_id"))
                else Handoff(required("gap_id"), null)
        }

        fun headers(builder: Request.Builder, request: PushItemRequest) {
            val restart = request.restartAfter
            if (request.gapId.isEmpty() && request.previousGap.isEmpty() && restart.isEmpty()) return
            if (restart.isNotEmpty()) {
                require(nonce.matches(restart) && request.previousGap.isEmpty() && request.batchIndex > 0 && restart != request.gapId)
            }
            require(request.receiptSha256.isNotEmpty() && request.batchTotal > 1 &&
                request.batchIndex in 0 until request.batchTotal && (restart.isNotEmpty() || request.previousGap != request.gapId))
            require(if (request.batchIndex == 0) request.previousGap.isEmpty() else restart.isNotEmpty() || nonce.matches(request.previousGap))
            if (restart.isNotEmpty()) builder.header("X-AirClip-Restart-After", restart)
            require(if (request.batchIndex == request.batchTotal - 1) request.gapId.isEmpty() else nonce.matches(request.gapId))
            if (request.gapId.isNotEmpty()) builder.header("X-AirClip-Gap-Id", request.gapId)
            if (request.previousGap.isNotEmpty()) builder.header("X-AirClip-Previous-Gap", request.previousGap)
        }

        private fun base(address: String, token: String, task: String): Request.Builder {
            require(LanPutReconnect.local(address))
            return Request.Builder().url("https://$address/api/v1/lan/control").post(EmptySendBody)
                .header("Authorization", "Bearer $token").header("X-AirClip-Task", task)
                .header("X-AirClip-Group", "").header("X-AirClip-Side", "send")
        }

        // A best-effort release is never a receipt or permission to send another file.
        fun end(client: OkHttpClient, address: String, token: String, request: PushItemRequest,
                id: String, cancelled: Boolean) {
            require(nonce.matches(id))
            val state = if (cancelled) "cancelled" else "running"
            val builder = base(address, token, "gap:$id").header("X-AirClip-State", state)
                .header("X-AirClip-Gap-End", "1")
            LanExplicitControl(request.fromDeviceId, request.toDeviceId).headers(builder, state, "")
            val call = client.newCall(builder.build())
            call.timeout().timeout(LanExplicitControl.TIMEOUT, TimeUnit.MILLISECONDS)
            call.execute().close()
        }
    }
}
