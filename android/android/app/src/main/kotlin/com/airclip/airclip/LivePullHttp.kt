package com.airclip.airclip

import com.airclip.airclip.AirClipNet.ClipboardPullHttpResult
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import org.json.JSONObject
import java.io.IOException
import java.net.Proxy
import java.net.URLDecoder
import java.util.Timer
import java.util.TimerTask
import java.util.concurrent.atomic.AtomicBoolean

/** One attempt per explicit action. The clock starts before discovery and stops at response headers. */
internal class LivePullRequest(
    private val now: () -> Long = System::nanoTime,
    private val unchanged: () -> Boolean = { true }
) {
    private val start = now()
    private val invalid = AtomicBoolean()
    fun remainingMs(): Long = (15_000L - (now() - start) / 1_000_000L).coerceIn(0, 15_000)
    fun current(): Boolean {
        if (!unchanged()) invalid.set(true)
        return !invalid.get()
    }
    fun refusal(): String? = when {
        !current() -> CHANGED
        remainingMs() == 0L -> PullReply.EXPIRED
        else -> null
    }

    fun execute(cfg: AirClipConfig, peer: DeviceInfo, address: String?, valid: () -> Boolean): ClipboardPullHttpResult {
        val lan = address != null
        val mode = if (lan) "lan" else "stream"
        fun failed(message: String, offline: Boolean = false) = ClipboardPullHttpResult(false,
            mode = mode, kind = "error", error = message, targetOffline = offline)
        val sent = AtomicBoolean()
        val waiting = AtomicBoolean(true)
        val timer = Timer("LivePullStart", true)
        val id = peer.deviceId
        var ticket: LivePullTicket? = null
        try {
            if (address != null && !LanClipboardResponse.local(address, cfg.manual(id))) return failed(REVOKED)
            val base = if (lan) AirClipNet.getLanHttp1Client(peer.lanCertFp) else relay
            val http = base.newBuilder().followRedirects(false).followSslRedirects(false)
                .retryOnConnectionFailure(false).addNetworkInterceptor { chain ->
                    // OkHttp may otherwise follow a 503 Retry-After: 0 even with connection retries disabled.
                    if (!sent.compareAndSet(false, true) || !valid() || refusal() != null) throw IOException()
                    val builder = chain.request().newBuilder()
                    if (lan) builder.header("X-AirClip-Pull-Timeout-Ms", remainingMs().toString())
                    chain.proceed(builder.build())
                }.build()
            val request = Request.Builder().header("Authorization", "Bearer ${cfg.token}")
                .header("X-AirClip-From-Id", cfg.deviceId).header("X-AirClip-To-Id", id)
                .header("Accept-Encoding", "identity").header("Cache-Control", "no-store")
            if (address != null) {
                ticket = LivePullTicket(cfg, id, address) { sent.get() && waiting.get() && valid() && refusal() == null }
                request.header("X-AirClip-Pull-Id", ticket.id)
                request.url("https://$address/api/v1/lan/clipboard").header("X-AirClip-Accept-File", "1")
            } else {
                val body = JSONObject().put("from_device_id", cfg.deviceId).put("to_device_id", id).toString()
                request.url("${cfg.normalizedServerUrl()}/api/v1/clipboard/pull")
                    .post(body.toRequestBody("application/json; charset=utf-8".toMediaType()))
            }
            val call = http.newCall(request.build())
            refusal()?.let { return failed(it) }
            timer.schedule(object : TimerTask() {
                override fun run() { if (waiting.compareAndSet(true, false)) call.cancel() }
            }, remainingMs())
            ticket?.let { active ->
                timer.schedule(object : TimerTask() {
                    override fun run() {
                        if (active.cancelIfPending { !current() } && waiting.compareAndSet(true, false)) call.cancel()
                    }
                }, 100, 100)
            }
            call.execute().use { response ->
                ticket?.close()
                if (!waiting.compareAndSet(true, false) || remainingMs() == 0L) return failed(PullReply.EXPIRED)
                timer.cancel()
                if (!valid()) return failed(REVOKED)
                if (response.code != 200) {
                    val offline = response.code == 409 && runCatching {
                        JSONObject(response.peekBody(4096).string()).optString("code") == "TARGET_OFFLINE"
                    }.getOrDefault(false)
                    if (lan && response.code in listOf(404, 405)) {
                        return failed(UNSUPPORTED).copy(kind = "unsupported")
                    }
                    return failed(when (response.code) {
                        404, 405 -> "当前服务端不支持此操作，请升级后重试"
                        else -> "拉取请求未成功，请检查来源设备与通道设置（HTTP ${response.code}）"
                    }, offline)
                }
                return decode(response, cfg.deviceId, id, mode, valid)
            }
        } catch (_: Exception) {
            return failed(if (sent.get()) "拉取未确认，文件可能已开始传输，请查看收件记录" else refusal() ?: "无法连接来源设备")
        } finally {
            ticket?.close()
            timer.cancel()
        }
    }

    internal fun decode(response: Response, self: String, id: String, mode: String, valid: () -> Boolean): ClipboardPullHttpResult {
        fun one(key: String): String? = response.headers(key).let { require(it.size <= 1); it.singleOrNull() }
        val kind = one("X-AirClip-Kind")
        require(kind != null && kind in listOf("text", "image", "file", "queued", "error", "files", "empty"))
        val to = one("X-AirClip-To-Id")
        require(one("X-AirClip-From-Id") == id && (to == self || to == null && kind != "file"))
        require(one("Content-Encoding").let { it == null || it == "identity" })
        val body = requireNotNull(response.body)
        val size = body.contentLength()
        val mime = one("X-AirClip-Mime").orEmpty()
        val name = one("X-AirClip-Filename").orEmpty()
        val filename = if (kind == "file") {
            require(mode == "lan" && mime == "application/octet-stream" && one("Transfer-Encoding") == null &&
                one("Content-Length") == size.toString() && size in 0..PullReply.LIMIT.toLong())
            URLDecoder.decode(name.replace("+", "%2B"), "UTF-8").also { require(LivePullFile.validName(it)) }
        } else AirClipNet.urlDecodeHeader(name)
        val data = when (kind) {
            "text" -> {
                require(current() && valid())
                ReceivedText.readBytes(body.byteStream(), size).also { require(!PullReply.pathText(ReceivedText.decode(it))) }
            }
            "file" -> requireNotNull(LivePullFile.readExact(body.byteStream(), size, valid))
            "image" -> {
                require(mime.substringBefore(';').trim().equals("image/png", ignoreCase = true))
                require(size <= PullReply.LIMIT && !body.source().request(PullReply.LIMIT + 1L))
                body.bytes().also { require(it.size >= 8 && it.copyOfRange(0, 8).contentEquals(png)) }
            }
            else -> { require(!body.source().request(1)); ByteArray(0) }
        }
        val notice = when (kind) {
            "queued" -> "已请求来源设备回传，请查看传输和收件记录"
            "files" -> PullReply.FILE_UNAVAILABLE
            "error" -> AirClipNet.urlDecodeHeader(one("X-AirClip-Message").orEmpty()).takeIf { it in hints }
                ?: "来源设备未发送，请在来源设备检查剪贴板和传输权限"
            else -> null
        }
        return ClipboardPullHttpResult(true, kind, mime, filename, id, mode = mode, body = data, message = notice)
    }

    companion object {
        const val UNSUPPORTED = "当前版本不支持拉取，请升级来源设备"
        private val hints = setOf(PullReply.NOT_SENT, PullReply.FILE_DENIED, PullReply.FILE_UNAVAILABLE, PullReply.EXPIRED,
            PullReply.PRIVATE, PullReply.FOCUS, PullReply.TOO_LARGE, PullReply.UNSUPPORTED, PullReply.DENIED,
            "请求设备仅支持拉取 25 MiB 以内的单个文件，请在电脑上主动发送", "本次拉取未获确认，请重新发起",
            "手机正在读取剪贴板，请稍后重试", "文件超过 25 MiB，请通过系统分享发送")
        const val CHANGED = "本机剪贴板已变化或无法核对，本次未写入"
        const val REVOKED = "配对、设备或通道已更改，请重新拉取"
        private val png = byteArrayOf(-119, 80, 78, 71, 13, 10, 26, 10)
        private val relay by lazy { OkHttpClient.Builder().proxy(Proxy.NO_PROXY).build() }
    }
}
