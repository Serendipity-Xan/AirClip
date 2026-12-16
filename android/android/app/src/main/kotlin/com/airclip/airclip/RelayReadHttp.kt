package com.airclip.airclip

import okhttp3.Call
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okio.ByteString
import org.json.JSONObject
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit

internal class RelayGone : IOException("传输已取消")
internal class RelayExpired : IOException("中转会话已失效，请让发送端重新发送")

/** One attempt. Cancelling it only interrupts its own calls, never the shared WS or another file. */
internal class RelayReadHttp(
    private val client: OkHttpClient,
    base: String,
    private val token: String,
    private val id: String,
    private val checkAllowed: () -> Unit
) : RelayReadTransport {
    private val url = "$base/api/v2/relay/$id"
    private val pending = ConcurrentHashMap.newKeySet<Call>()
    @Volatile private var closed = false

    override fun close() {
        closed = true
        pending.forEach { it.cancel() }
    }

    private fun request(path: String) = Request.Builder().url(url + path).header("Authorization", "Bearer $token")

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
                    408, 409, 425, 429, in 500..599 -> throw RelayRetry("中转暂时不可用 (HTTP $code)")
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
