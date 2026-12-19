package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import org.json.JSONTokener

internal object LanReceiptQuery {
    val batchPattern = Regex("b_[0-9a-f]{32}")
    val hashPattern = Regex("[0-9a-f]{64}")

    fun headers(builder: Request.Builder, req: PushItemRequest) {
        require(batchPattern.matches(req.batchId) && hashPattern.matches(req.receiptSha256))
        require(req.kind != "text" && req.size >= 0 && req.batchIndex in 0 until req.batchTotal)
        require(req.fromDeviceId.isNotBlank() && req.toDeviceId.isNotBlank() && req.fromDeviceId != req.toDeviceId)
        builder.header("X-AirClip-Receipt", "1").header("X-AirClip-SHA256", req.receiptSha256)
    }

    // Deliberate allow-list, not a copy of the push headers. No source access.
    fun request(addr: String, token: String, req: PushItemRequest): Request {
        val host = addr.removePrefix("https://").trimEnd('/')
        require(host.isNotBlank() && host.none { it in "/\\?#@" } && token.isNotBlank())
        val builder = Request.Builder().url("https://$host/api/v1/lan/receipt").get()
            .header("Authorization", "Bearer $token")
            .header("X-AirClip-From-Id", req.fromDeviceId).header("X-AirClip-To-Id", req.toDeviceId)
            .header("X-AirClip-Batch-Id", req.batchId).header("X-AirClip-Batch-Index", req.batchIndex.toString())
            .header("X-AirClip-Batch-Total", req.batchTotal.toString()).header("X-AirClip-Size", req.size.toString())
        headers(builder, req)
        return builder.build()
    }

    private fun JSONObject.number(key: String, expected: Long): Boolean {
        val value = opt(key)
        return (value is Int || value is Long) && (value as Number).toLong() == expected
    }

    private fun parse(body: String, size: Long, verify: (JSONObject) -> Boolean): Boolean = runCatching {
        if (body.isEmpty() || '\u0000' in body || body.toByteArray().size > 65536) return false
        val tokener = JSONTokener(body)
        val json = tokener.nextValue() as JSONObject
        tokener.nextClean() == '\u0000' && json.opt("ok") == true && json.number("bytes", size) &&
            (!json.has("mode") || json.opt("mode") == "lan") && verify(json)
    }.getOrDefault(false)

    fun chunkAck(body: String, index: Int, size: Long) = parse(body, size) { it.number("chunk_index", index.toLong()) }

    fun ack(body: String, size: Long) = parse(body, size) { !it.has("state") || it.opt("state") == "delivered" }

    fun read(response: okhttp3.Response): String {
        if (response.code != 200) return ""
        val bytes = response.peekBody(65537).bytes()
        if (bytes.size > 65536) return ""
        return bytes.decodeToString(throwOnInvalidSequence = true)
    }

    private fun matches(it: JSONObject, req: PushItemRequest) =
        it.opt("from_id") == req.fromDeviceId && it.opt("to_id") == req.toDeviceId &&
            it.opt("batch_id") == req.batchId && it.number("batch_index", req.batchIndex.toLong()) &&
            it.number("batch_total", req.batchTotal.toLong()) && it.opt("sha256") == req.receiptSha256

    fun delivered(body: String, req: PushItemRequest) = deliveredReceipt(body, req) != null

    fun deliveredReceipt(body: String, req: PushItemRequest) = exactReceipt(body, req)?.takeIf { it.opt("state") == "delivered" }

    fun exactReceipt(body: String, req: PushItemRequest): JSONObject? {
        var receipt: JSONObject? = null
        parse(body, req.size) {
            if (it.opt("state") !in listOf("delivered", "unknown", "partial") || !matches(it, req)) return@parse false
            receipt = it
            true
        }
        return receipt
    }

    fun plainUnknown(body: String): Boolean = runCatching {
        if ('\u0000' in body || body.toByteArray().size > 65536) return false
        val tokener = JSONTokener(body)
        val obj = tokener.nextValue() as JSONObject
        tokener.nextClean() == '\u0000' && obj.length() == 2 && obj.opt("ok") == true && obj.opt("state") == "unknown"
    }.getOrDefault(false)

    fun partial(body: String, req: PushItemRequest, manual: Boolean = false): LanPartial? {
        var result: LanPartial? = null
        val ok = parse(body, req.size) {
            if (it.opt("state") != "partial" || !matches(it, req) ||
                (it.has("gap_cancelled") && it.opt("gap_cancelled") != false) ||
                (it.has("gap_cancel_unconfirmed") && it.opt("gap_cancel_unconfirmed") != false)) return@parse false
            val size = it.getInt("chunk_size")
            val count = it.getInt("chunk_count")
            if (!it.number("chunk_size", size.toLong()) || !it.number("chunk_count", count.toLong())) return@parse false
            val removal = if (it.has("removal_pause_id")) {
                if (!manual) return@parse false
                it.opt("removal_pause_id") as String
            } else null
            result = LanPartial(it.opt("transfer_id") as String, size, count, it.opt("received") as String, req.size, removal)
            true
        }
        return if (ok) result else null
    }

    fun rotate(addr: String, token: String, req: PushItemRequest, old: LanPartial): Request {
        val query = request(addr, token, req)
        val builder = query.newBuilder()
        old.removalPauseId?.let { builder.header("X-AirClip-Removal-Pause", it) }
        return builder.url(query.url.newBuilder()
            .encodedPath("/api/v1/lan/multipart/${old.transferId}/resume").build()).post(EmptySendBody).build()
    }

    fun unknown(code: Int, bytes: Long) = PushItemResult(false, code, "failed", bytes,
        errorMessage = "局域网回执不明，请核对接收结果，未自动重投")
}
