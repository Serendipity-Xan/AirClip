package com.airclip.airclip

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okio.BufferedSink
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.io.OutputStream
import java.net.Proxy
import java.net.URLEncoder
import java.util.concurrent.TimeUnit

/** desktop = original requester (including Android over LAN), phone = this source. */
internal data class ClipboardPull(val desktop: String, val phone: String, val requestId: String? = null,
                                 val timeoutMs: Int = 15000, val acceptsFile: Boolean = false,
                                 val confirmId: String? = null) {
    fun allowed(original: AirClipConfig, current: AirClipConfig, visible: DeviceInfo?): Boolean =
        visible?.deviceId == desktop && (visible.platform in platforms || requestId == null && visible.platform == "android") &&
            phone == original.deviceId && current.deviceRevision == original.deviceRevision &&
            desktop != phone && current.serverUrl == original.serverUrl &&
            original.routes[desktop]?.conflict == null && current.routes[desktop]?.conflict == null &&
            current.manual(desktop) == original.manual(desktop) &&
            current.allowsTransfer(original, desktop, if (requestId == null) LAN else RELAY)

    companion object {
        private val id = Regex("[A-Za-z0-9_-]{1,128}")
        private val platforms = setOf("windows", "macos")
        private fun valid(from: String, to: String) = from != to && id.matches(from) && id.matches(to)

        fun lan(headers: Map<String, String>, phone: String): ClipboardPull? {
            val from = headers["x-airclip-from-id"] ?: return null
            if (headers["x-airclip-to-id"] != phone || !valid(from, phone) ||
                "transfer-encoding" in headers || (headers["content-length"] ?: "0") != "0") return null
            val budget = headers["x-airclip-pull-timeout-ms"] ?: "15000"
            val ms = budget.toIntOrNull() ?: return null
            if (ms !in 1..15000 || ms.toString() != budget) return null
            val file = headers["x-airclip-accept-file"]
            val files = headers["x-airclip-accept-files"]
            if (file != null && file != "1" || files != null && (files != "1" || file != "1")) return null
            val confirm = headers["x-airclip-pull-id"]
            if (confirm != null && (!LivePullTicket.format.matches(confirm) || file != "1" ||
                    "x-airclip-pull-timeout-ms" !in headers)) return null
            return ClipboardPull(from, phone, timeoutMs = ms, acceptsFile = file == "1", confirmId = confirm)
        }

        fun ws(json: JSONObject, phone: String): ClipboardPull? {
            val from = json.opt("from_device_id") as? String ?: return null
            val request = json.opt("request_id") as? String ?: return null
            if (json.opt("type") != "clipboard_pull_request" || !valid(from, phone) ||
                (json.has("to_device_id") && json.opt("to_device_id") != phone) ||
                !request.startsWith("cp_") || request.length <= 3 || !id.matches(request)) return null
            return ClipboardPull(from, phone, request)
        }

        // DeviceInfo.fromJson defaults a missing platform to Windows for legacy UI. Never
        // use that default as proof. Read the current WS roster or the pinned LAN ping.
        fun desktops(devices: JSONArray?): Set<String> {
            if (devices == null) return emptySet()
            val seen = mutableSetOf<String>()
            val result = mutableSetOf<String>()
            for (i in 0 until devices.length()) {
                val row = devices.optJSONObject(i) ?: continue
                val peer = row.opt("device_id") as? String ?: continue
                if (!seen.add(peer)) result.remove(peer)
                else if ((row.opt("platform") as? String) in platforms) result.add(peer)
            }
            return result
        }
    }
}

internal class PullReply private constructor(val kind: String, val body: ByteArray, val message: String,
                                            private val filename: String = if (kind == "image") "clipboard.png" else "clipboard.txt") {
    val mime = when (kind) {
        "image" -> "image/png"
        "file" -> "application/octet-stream"
        else -> "text/plain; charset=utf-8"
    }

    fun headers(request: ClipboardPull) = mapOf(
        "X-AirClip-From-Id" to request.phone, "X-AirClip-To-Id" to request.desktop,
        "X-AirClip-Kind" to kind, "X-AirClip-Mime" to mime,
        "X-AirClip-Message" to URLEncoder.encode(message, "UTF-8").replace("+", "%20"),
        "X-AirClip-Filename" to AirClipNet.urlEncodeHeader(filename),
        "Cache-Control" to "no-store"
    )

    fun writeBody(allowed: () -> Boolean, write: (ByteArray, Int, Int) -> Unit) {
        var offset = 0
        while (offset < body.size) {
            if (!allowed()) throw IOException("剪贴板请求已失效")
            val n = minOf(65536, body.size - offset)
            write(body, offset, n)
            offset += n
        }
    }

    companion object {
        const val LIMIT = 25 * 1024 * 1024
        const val FOCUS = "请解锁手机，将 AirClip 保持在前台并点按应用窗口后重试"
        const val TOO_LARGE = "请复制不超过 25 MiB 的文本或更小的图片后重试"
        const val UNSUPPORTED = "请在手机重新复制单段纯文本或单张图片，文件请用分享发送"
        const val PRIVATE = "已保护敏感内容，请在手机复制非敏感内容后重试"
        const val DENIED = "请在来源设备刷新设备列表，确认请求方可见并开启对应传输通道后重试"
        const val FILE_DENIED = "无法安全读取此文件，请在来源设备通过系统分享发送"
        const val NOT_SENT = "本次未发送"
        const val EXPIRED = "拉取请求已过期，请重新拉取"
        const val FILE_UNAVAILABLE = "本次拉取不支持该文件，请在来源设备通过系统分享发送"
        fun file(name: String, bytes: ByteArray): PullReply =
            if (LivePullFile.validName(name) && bytes.size <= LIMIT) PullReply("file", bytes, "", name)
            else error(FILE_DENIED)
        private val material = Regex("""(?i)airclip(?::|%3a)(?:/|%2f){2}pair|(?:airclip[_-]?)?token["']?\s*(?::|=|%3d)|\bbearer\s+\S""")
        private val imageTypes = setOf("image/png", "image/jpeg", "image/webp", "image/heic", "image/heif", "image/avif", "image/bmp")

        fun error(hint: String) = PullReply("error", ByteArray(0), hint)
        fun empty() = PullReply("empty", ByteArray(0), "请在手机复制文本或图片后重试")
        private val path = Regex("""(?i)^(?:[a-z]:[/\\]|[/\\]|(?:file|content)://)""")
        fun pathText(value: String) = value.lineSequence().any { path.containsMatchIn(it.trim()) }

        fun text(value: String, token: String, sensitive: Boolean = false): PullReply {
            if (sensitive) return error(PRIVATE)
            if (value.isEmpty()) return empty()
            if (value.length > LIMIT) return error(TOO_LARGE)
            if ('\u0000' in value) return error(UNSUPPORTED)
            val bytes = value.toByteArray(Charsets.UTF_8)
            if (bytes.size > LIMIT) return error(TOO_LARGE)
            if (value.contains(token) || material.containsMatchIn(value)) return error(PRIVATE)
            if (pathText(value)) return error(FILE_DENIED)
            return PullReply("text", bytes, "")
        }

        fun imageAllowed(scheme: String?, mime: String?, sensitive: Boolean) =
            !sensitive && scheme == "content" && mime in imageTypes

        fun png(encoded: ByteArray) = if (encoded.size in 1..LIMIT) PullReply("image", encoded, "") else error(TOO_LARGE)
    }
}

/** The transport owns no clipboard cache. `read` receives a live guard for slow providers. */
internal class PullResponder(
    private val request: ClipboardPull,
    private val config: AirClipConfig,
    private val authorized: () -> Boolean,
    private val focused: () -> Boolean,
    private val inTime: () -> Boolean = { true },
    private val read: (() -> Boolean) -> PullReply
) {
    private fun canRead() = authorized() && focused()

    private fun capture(): PullReply {
        if (!inTime()) return PullReply.error(PullReply.EXPIRED)
        if (!authorized()) return PullReply.error(PullReply.DENIED)
        if (!focused()) return PullReply.error(PullReply.FOCUS)
        if (!inTime()) return PullReply.error(PullReply.EXPIRED)
        val result = read { inTime() && canRead() }
        return when {
            !authorized() -> PullReply.error(PullReply.DENIED)
            !inTime() -> PullReply.error(PullReply.EXPIRED)
            result.kind == "file" && (!request.acceptsFile || request.requestId != null) -> PullReply.error(PullReply.FILE_UNAVAILABLE)
            !focused() -> PullReply.error(PullReply.FOCUS)
            else -> result
        }
    }

    fun lan(out: OutputStream) {
        val reply = capture()
        val head = buildString {
            append("HTTP/1.1 200 OK\r\nConnection: close\r\n")
            reply.headers(request).forEach { (k, v) -> append("$k: $v\r\n") }
            append("Content-Type: ${reply.mime}\r\nContent-Length: ${reply.body.size}\r\n\r\n")
        }
        out.write(head.toByteArray(Charsets.US_ASCII))
        reply.writeBody(::canRead, out::write)
        out.flush()
    }

    fun relay() {
        val id = request.requestId ?: return
        if (!authorized()) return
        val url = "${config.normalizedServerUrl()}/api/v1/clipboard/pull/$id"
        fun builder() = Request.Builder().url(url).header("Authorization", "Bearer ${config.token}")
        fun pending(): Boolean {
            val head = builder().head().header("X-AirClip-From-Id", request.desktop)
                .header("X-AirClip-To-Id", request.phone).build()
            return client.newCall(head).execute().use { it.code == 204 }
        }
        if (!pending() || !authorized()) return
        val result = capture()
        if (!authorized() || !pending() || !authorized()) return
        val reply = if (focused()) result else PullReply.error(PullReply.FOCUS)
        val post = builder()
        reply.headers(request).forEach { (name, value) -> post.header(name, value) }
        post.post(object : RequestBody() {
            override fun isOneShot() = true
            override fun contentType() = reply.mime.toMediaType()
            override fun contentLength() = reply.body.size.toLong()
            override fun writeTo(sink: BufferedSink) {
                if (!authorized()) throw IOException("剪贴板请求已失效")
                reply.writeBody(::canRead) { data, start, n -> sink.write(data, start, n) }
            }
        })
        client.newCall(post.build()).execute().close()
    }

    companion object {
        private val client by lazy {
            OkHttpClient.Builder().proxy(Proxy.NO_PROXY).followRedirects(false).followSslRedirects(false)
                .retryOnConnectionFailure(false).callTimeout(8, TimeUnit.SECONDS).build()
        }
    }
}
