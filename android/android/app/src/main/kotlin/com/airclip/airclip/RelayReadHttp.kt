package com.airclip.airclip

import com.airclip.airclip.AirClipReceiverSink.ReceiveOutcome
import okhttp3.Call
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okio.ByteString
import org.json.JSONObject
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit

/** V1 receipts belong to this exact GET. No caller may ACK by transfer id alone. */
internal class RelayReadV1(client: OkHttpClient, base: String, private val token: String,
                           private val meta: TransferMeta) {
    private val http = client.newBuilder().followRedirects(false).retryOnConnectionFailure(false).build()
    private val url = "$base/api/v1/relay"
    private val safeId = Regex("[A-Za-z0-9_-]{1,128}")

    private fun request(action: String) = Request.Builder().url("$url/$action/${meta.transferId}")
        .header("Authorization", "Bearer $token")

    private fun verify(response: Response) {
        val expected = mapOf(
            "Transfer-Id" to meta.transferId, "Mode" to meta.mode,
            "From-Id" to meta.fromDeviceId, "To-Id" to meta.toDeviceId,
            "Batch-Id" to meta.batchId, "Batch-Index" to meta.batchIndex.toString(),
            "Batch-Total" to meta.batchTotal.toString(), "Size" to meta.size.toString(),
            "Kind" to meta.kind, "Filename" to meta.filename, "From-Name" to meta.fromDeviceName,
            "Mime" to meta.mimeType.ifBlank { "application/octet-stream" }, "Sync-Source" to meta.syncSource
        )
        for ((name, value) in expected) {
            val raw = response.headers("X-AirClip-$name").singleOrNull()
            val decoded = if (raw != null && (name == "Filename" || name == "From-Name")) {
                AirClipNet.urlDecodeHeader(raw)
            } else raw
            check(decoded == value) { "中转响应与所选项目不符 ($name)" }
        }
    }

    fun receive(checkAllowed: () -> Unit, onSaved: () -> Unit, save: (InputStream) -> ReceiveOutcome): ReceiveOutcome {
        require(safeId.matches(meta.transferId) && meta.relayVersion == 1 && meta.mode in setOf("stream", "offline") &&
            meta.batchId.isNotBlank() && meta.batchIndex in 0 until meta.batchTotal && meta.size >= -1 &&
            meta.kind in setOf("file", "image", "video", "text") && (meta.mode != "offline" || meta.size >= 0) &&
            meta.fromDeviceId.isNotBlank() && meta.toDeviceId.isNotBlank() && meta.toDeviceId != meta.fromDeviceId) {
            "中转项目无效"
        }
        checkAllowed()
        val get = request("pull").header("X-AirClip-Receipt", "commit-v1").build()
        return http.newCall(get).execute().use { response ->
            check(response.code == 200) { "中转领取失败 (HTTP ${response.code})" }
            verify(response)
            val receipts = response.headers("X-AirClip-Receipt")
            val negotiated = receipts == listOf("commit-v1")
            check(negotiated || receipts.isEmpty()) { "中转回执协商无效" }
            val claims = response.headers("X-AirClip-Receipt-Id")
            val claim = if (negotiated && meta.mode == "offline") {
                claims.singleOrNull()?.takeIf { safeId.matches(it) } ?: error("暂存领取凭据无效")
            } else {
                check(claims.isEmpty()) { "中转领取凭据与模式不匹配" }
                null
            }
            val body = checkNotNull(response.body) { "中转响应体为空" }
            check(meta.size < 0 || body.contentLength() < 0 || body.contentLength() == meta.size) { "中转长度不符" }
            checkAllowed()
            val source = SelectedBody(body.byteStream(), meta.size, meta.kind == "text", checkAllowed)
            val result = save(source)
            check(result.ok && !result.skipped) { result.error ?: "写入本地失败" }
            check(source.complete && result.bytesReceived == source.count) { "中转正文未完整保存" }
            // Remember publication even if the reply to the commit is lost.
            onSaved()
            if (negotiated || meta.mode == "offline") {
                checkAllowed()
                confirm(negotiated, claim, source.count)
            }
            result
        }
    }

    private fun confirm(negotiated: Boolean, claim: String?, size: Long) {
        val req = if (negotiated) {
            request("commit").post(ByteArray(0).toRequestBody())
                .header("X-AirClip-From-Id", meta.toDeviceId).header("X-AirClip-To-Id", meta.fromDeviceId)
                .header("X-AirClip-Batch-Id", meta.batchId).header("X-AirClip-Batch-Index", meta.batchIndex.toString())
                .header("X-AirClip-Batch-Total", meta.batchTotal.toString()).header("X-AirClip-Size", size.toString())
                .apply { if (claim != null) header("X-AirClip-Receipt-Id", claim) }
        } else request("ack").delete()
        val call = http.newCall(req.build())
        call.timeout().timeout(6, TimeUnit.SECONDS)
        call.execute().use { response ->
            check(response.code == 200 && JSONObject(response.body?.string().orEmpty()).opt("ok") == true) {
                "已保存，中转回执未确认 (HTTP ${response.code})"
            }
        }
    }

    // Fail before the sink sees a clean EOF or truncates oversized text to its 1 MiB limit.
    private class SelectedBody(val source: InputStream, val size: Long, val text: Boolean,
                               val checkAllowed: () -> Unit) : InputStream() {
        var count = 0L
        var complete = false
        override fun read(): Int {
            val one = ByteArray(1)
            return if (read(one, 0, 1) == -1) -1 else one[0].toInt() and 255
        }
        override fun read(b: ByteArray, off: Int, len: Int): Int {
            val n = source.read(b, off, len)
            checkAllowed()
            if (n < 0) {
                if (size >= 0 && count != size) throw IOException("中转正文不完整")
                complete = true
            } else {
                count += n
                if (size >= 0 && count > size || text && count > 1024 * 1024) throw IOException("中转正文超长")
            }
            return n
        }
    }
}

internal class RelayGone : IOException("传输已取消")
internal class RelayExpired : IOException("中转会话已失效，请让发送端重新发送")

/** One attempt. Cancelling it only interrupts its own calls, never the shared WS or another file. */
internal class RelayReadHttp(
    client: OkHttpClient,
    base: String,
    private val token: String,
    private val id: String,
    private val pullId: String = AirClipNet.randomHex(16),
    private val checkAllowed: () -> Unit
) : RelayReadTransport {
    private val client = client.newBuilder().followRedirects(false).build()
    private val url = "$base/api/v2/relay/$id"
    private val pending = ConcurrentHashMap.newKeySet<Call>()
    @Volatile private var closed = false

    override fun close() {
        closed = true
        pending.forEach { it.cancel() }
    }

    private fun request(path: String) = Request.Builder().url(url + path)
        .header("Authorization", "Bearer $token")
        .header("X-AirClip-Pull-Id", pullId)

    fun delete() {
        checkAllowed()
        val call = client.newCall(request("").delete().build())
        call.timeout().timeout(3, TimeUnit.SECONDS)
        call.execute().close()
    }

    private fun <T> execute(request: Request, parse: (Response) -> T): T {
        val call = client.newCall(request)
        call.timeout().timeout(22, TimeUnit.SECONDS)
        pending.add(call)
        try {
            checkAllowed()
            check(!closed) { "接收请求已终止" }
            return call.execute().use { response ->
                when (val code = response.code) {
                    200, 204 -> parse(response)
                    404 -> throw RelayExpired()
                    410 -> throw RelayGone()
                    409 -> error("中转领取凭据或断点不匹配，请重新发送")
                    408, 425, 429, in 500..599 -> throw RelayRetry("中转暂时不可用 (HTTP $code)")
                    else -> error("中转接收失败 (HTTP $code)")
                }
            }
        } catch (e: IOException) {
            if (e is RelayGone || e is RelayExpired || e is RelayRetry) throw e
            throw RelayRetry(e.message ?: "连接中断", e)
        } finally {
            pending.remove(call)
        }
    }

    private fun state(request: Request): RelayReadTransport.State = execute(request) { response ->
        val body = response.body ?: throw RelayRetry("中转响应为空")
        val data = JSONObject(body.string())
        check(response.code == 200 && data.optBoolean("ok") && data.optString("transfer_id") == id &&
            data.optInt("chunk_size") == RelayDownload.CHUNK && data.optString("mode") == "stream") {
            "中转会话信息不匹配"
        }
        RelayReadTransport.State(data.getLong("next"), data.getBoolean("done"))
    }

    override fun status() = state(request("/status").build())

    override fun ack(next: Long) = state(request("/ack?next=$next").post(ByteArray(0).toRequestBody()).build())

    override fun get(index: Long, length: Int): ByteString? = execute(request("/chunk/$index").build()) { response ->
        if (response.code == 204) return@execute null
        val body = response.body ?: throw RelayRetry("分块响应为空")
        RelayDownload.verified(body.source(), length, response.header("X-AirClip-SHA256"))
    }
}
