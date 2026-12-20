package com.airclip.airclip

import okhttp3.Call
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.io.Closeable
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.Callable
import java.util.concurrent.ExecutionException
import java.util.concurrent.ExecutorCompletionService
import java.util.concurrent.Executors
import java.util.concurrent.Future
import java.util.concurrent.TimeUnit
import java.util.concurrent.TimeoutException

/** One coordinator owns the confirmation cursor. Workers never update progress or reopen the URI. */
internal class RelayV2Sender(
    base: String,
    private val token: String,
    private val req: PushItemRequest,
    streamProvider: () -> InputStream,
    maxWorkers: Int,
    private val enabled: () -> Boolean,
    private val onProgress: (Long) -> Unit,
    private val task: TransferTasks.Job?,
    controlClient: OkHttpClient,
    uploadClient: OkHttpClient,
    private val now: () -> Long = { System.nanoTime() / 1_000_000 },
    private val cleanupAllowed: () -> Boolean = enabled
) {
    private companion object {
        const val BLOCK = 524_288
        const val WINDOW = 16
        const val STALL_MS = 90_000L
        val octets = "application/octet-stream".toMediaType()
        @Volatile var oldServer: Pair<String, Long>? = null
    }

    private class Failure(val reason: String, val http: Int = -1, val code: String? = null,
                          val temporary: Boolean = false) : IOException(reason)
    private data class Chunk(val index: Long, val bytes: ByteArray)
    private val root = "$base/api/v2/relay"
    private val control = controlClient.forSend().newBuilder()
        .callTimeout(15, TimeUnit.SECONDS).build()
    private val upload = uploadClient.forSend().newBuilder()
        .callTimeout(35, TimeUnit.SECONDS).build()
    private val count = (req.size - 1) / BLOCK + 1
    private val limit = minOf(maxWorkers.coerceIn(1, AirClipNet.MULTIPART_MAX_WORKERS).toLong(), count).coerceAtLeast(1).toInt()
    private val pool = Executors.newFixedThreadPool(limit + 1)
    private val calls = mutableSetOf<Call>()
    private val source = RelaySource(streamProvider)
    private var id: String? = null
    private var next = 0L
    private var done = false
    private var lastProgress = now()
    private var delay = 250L
    private var lastIssue = "等待接收端确认超时"
    private val position get() = if (next == count) req.size else next * BLOCK

    /** null means explicit legacy negotiation, never an ambiguous upload outcome. */
    fun send(resumeId: String?, permit: RelayPermit? = null): PushItemResult? {
        try {
            if (req.size <= 0 || req.kind.equals("text", true)) throw Failure("无法恢复此中转文件")
            checkRunning()
            if (resumeId == null) {
                oldServer?.let { if (it.first == root && now() < it.second) return null }
                task?.note("正在连接中转服务器")
                val init = Request.Builder().url("$root/init").post(EmptySendBody)
                permit?.attach(init)
                AirClipNet.applyAirClipHeaders(init, token, req)
                val response = requestState(init.build(), init = true)
                if (response == null || (response.optString("mode") == "legacy" && !response.has("transfer_id"))) {
                    checkRunning()
                    task?.note("")
                    return null
                }
                // Only a status query for an existing resume ID may acknowledge a prefix.
                // A fresh init cannot possibly have received this batch's body yet.
                if ((response.opt("next") as? Number)?.toLong() != 0L || response.opt("done") != false)
                    throw Failure("新中转会话回执异常，未上传")
                id = validId(response.optString("transfer_id"))
                accept(response, initial = true)
            } else {
                id = validId(resumeId)
                accept(status(wait = false), initial = true)
            }
            if (!done) transfer()
            checkRunning()
            check(done && next == count)
            task?.note("")
            return PushItemResult(true, 200, "stream", req.size)
        } catch (e: Exception) {
            val failure = e as? Failure
            if (failure?.http == 410) task?.action("cancelled", true)
            val cancelled = task?.state == "cancelled" || failure?.http == 410
            val retry = id != null && failure?.temporary == true && !cancelled && enabled()
            if (id != null && !done) {
                if (retry && task != null) task.retryCleanup(cancelSession())
                else if (cancelled || failure?.code == "SOURCE_ERROR" || task == null) cancelSession().invoke()
            }
            val code = when {
                cancelled -> "CANCELLED"
                retry -> "RELAY_RETRY"
                id != null && failure?.code == "ROUTE_DISABLED" -> "RELAY_STOPPED"
                else -> failure?.code
            }
            return PushItemResult(false, failure?.http ?: -1, "failed", position, code,
                if (cancelled) "传输已取消" else e.message ?: "中转发送失败", retry, if (retry) id else null)
        } finally {
            pool.shutdownNow()
            synchronized(calls) { calls.forEach { it.cancel() } }
            source.close()
        }
    }

    private fun validId(value: String): String {
        if (value.isEmpty() || value.any { !it.isLetterOrDigit() && it != '-' && it != '_' })
            throw Failure("中转会话编号无效")
        return value
    }

    // Keep just the DELETE request and policy in a failed row, not its URI or outstanding buffers.
    private fun cancelSession(): () -> Unit {
        val allowed = cleanupAllowed
        val client = control
        val request = Request.Builder().url("$root/$id").header("Authorization", "Bearer $token").delete().build()
        return {
            if (allowed()) runCatching {
                val call = client.newCall(request)
                call.timeout().timeout(2, TimeUnit.SECONDS)
                call.execute().close()
            }
            Unit
        }
    }

    private fun transfer() {
        val completed = ExecutorCompletionService<JSONObject>(pool)
        val pending = mutableMapOf<Future<JSONObject>, Chunk>()
        val missing = ArrayDeque<Chunk>()
        var readIndex = next
        var interrupted: Failure? = null
        while (!done) {
            checkRunning()
            // A lost PUT response does not justify replaying other chunks. Drain the outstanding
            // responses, reconcile against status, then retry only still-unconfirmed failures.
            if (interrupted != null && pending.isEmpty()) {
                backoff(interrupted)
                accept(status(wait = false))
                interrupted = null
                continue
            }
            while (interrupted == null && pending.size < limit) {
                checkRunning()
                val chunk = if (missing.isNotEmpty()) {
                    val retry = missing.removeFirst()
                    if (retry.index < next) continue
                    retry
                } else {
                    readIndex = maxOf(readIndex, next)
                    if (readIndex >= count || readIndex >= next + WINDOW) break
                    val offset = readIndex * BLOCK
                    val size = minOf(BLOCK.toLong(), req.size - offset).toInt()
                    val bytes = await(pool.submit(Callable { source.read(offset, size, offset + size == req.size) }))
                    Chunk(readIndex++, bytes)
                }
                checkRunning()
                val future = completed.submit(Callable {
                    val put = request("chunk/${chunk.index}").header("X-AirClip-SHA256", AirClipNet.sha256Hex(chunk.bytes))
                        .put(chunk.bytes.toRequestBody(octets)).build()
                    exchange(upload, put)!!
                })
                pending[future] = chunk
            }
            if (pending.isEmpty()) {
                task?.note("等待接收端确认")
                accept(status(wait = true))
                continue
            }
            val future = completed.poll(200, TimeUnit.MILLISECONDS) ?: continue
            val chunk = pending.remove(future)!!
            try {
                accept(await(future), put = true)
            } catch (e: Failure) {
                if (!e.temporary) throw e
                if (chunk.index >= next) {
                    missing.addLast(chunk)
                    interrupted = e
                }
            }
        }
    }

    private fun accept(json: JSONObject, initial: Boolean = false, put: Boolean = false) {
        val index = json.opt("next")
        val delivered = json.opt("done")
        if ((index !is Long && index !is Int) || delivered !is Boolean) throw Failure("中转回执缺少确认位置")
        val cursor = (index as Number).toLong()
        if (cursor !in 0L..count || delivered != (cursor == count)) throw Failure("中转完成回执与文件大小不符")
        if (!put && (json.optString("transfer_id") != id || json.optString("mode") != "stream" ||
                json.optInt("chunk_size") != BLOCK || cursor < next)) throw Failure("中转会话状态不匹配")
        if (initial || cursor > next) {
            next = cursor
            done = delivered
            lastProgress = now()
            lastIssue = "等待接收端确认超时"
            delay = 250L
            task?.note("")
            if (initial) task?.setBytes(position)
            onProgress(position)
        }
    }

    private fun request(path: String) = Request.Builder().url("$root/$id/$path").header("Authorization", "Bearer $token")
    private fun status(wait: Boolean) = requestState(request(if (wait) "status?after=$next" else "status").build())!!

    private fun requestState(request: Request, init: Boolean = false): JSONObject? {
        while (true) {
            checkRunning()
            try {
                return await(pool.submit(Callable { exchange(control, request, init) }))
            } catch (e: Failure) {
                if (init || !e.temporary) throw e
                backoff(e)
            }
        }
    }

    private fun exchange(client: OkHttpClient, request: Request, init: Boolean = false): JSONObject? {
        if (!enabled() || task?.active == false) throw Failure("发送授权已失效")
        val call = client.newCall(request)
        synchronized(calls) {
            if (pool.isShutdown) throw Failure("发送已停止")
            calls.add(call)
        }
        try {
            call.execute().use { response ->
                val body = response.body?.string().orEmpty()
                val status = response.code
                val json = runCatching { JSONObject(body) }.getOrNull()
                if (status == 200) {
                    if (json == null || json.opt("ok") != true) throw Failure("中转服务器返回无效回执", status)
                    return json
                }
                if (init && (status == 404 || status == 405) && json == null &&
                    !response.header("Content-Type").orEmpty().contains("json", ignoreCase = true) &&
                    !body.trimStart().startsWith("{")) {
                    oldServer = root to (now() + 30_000L)
                    return null
                }
                val code = json?.optString("code")
                val reason = when {
                    code == "ROUTE_DISABLED" -> "对方已关闭中转"
                    status == 401 || status == 403 -> "中转鉴权失败，请核对密钥"
                    status == 404 -> if (init) "目标设备不存在" else "中转会话已失效，请核对接收结果后重发"
                    status == 410 -> "传输已取消"
                    status == 409 -> "中转文件信息冲突"
                    else -> "中转请求失败 (HTTP $status)"
                }
                throw Failure(reason, status, code, status == 408 || status == 425 || status == 429 || status in 500..599)
            }
        } catch (e: IOException) {
            if (e is Failure) throw e
            if (init) throw Failure("中转初始化回执不明，未自动重投")
            throw Failure("中转网络连接中断", temporary = true)
        } finally {
            synchronized(calls) { calls.remove(call) }
        }
    }

    private fun backoff(error: Failure) {
        lastIssue = error.reason
        task?.note("等待网络恢复，正在重试")
        var remaining = delay
        while (remaining > 0) {
            checkRunning()
            val step = minOf(remaining, 200L)
            Thread.sleep(step)
            remaining -= step
        }
        delay = minOf(delay * 2, 4_000L)
    }

    private fun checkRunning() {
        while (true) {
            if (task?.active == false || Thread.currentThread().isInterrupted) throw Failure("传输已停止")
            if (!enabled()) throw Failure("中转已关闭或连接配置已更改")
            if (task?.state != "paused" && task?.remote != "paused") break
            val start = now()
            Thread.sleep(200)
            lastProgress += now() - start
        }
        if (now() - lastProgress >= STALL_MS) throw Failure("90 秒未收到新确认，$lastIssue", temporary = true)
    }

    private fun <T> await(future: Future<T>): T {
        while (true) {
            checkRunning()
            try {
                return future.get(200, TimeUnit.MILLISECONDS)
            } catch (_: TimeoutException) {
                continue
            } catch (e: ExecutionException) {
                throw e.cause ?: e
            }
        }
    }

    /** A pipe may not support skip or seek. Read the prefix once on resume and keep the stream
     * open across temporary network failures. A wrong advertised length must fail before the last PUT. */
    private inner class RelaySource(private val open: () -> InputStream) : Closeable {
        @Volatile private var input: InputStream? = null
        @Volatile private var closed = false
        private var position = 0L

        fun read(offset: Long, size: Int, last: Boolean): ByteArray {
            try {
                checkRunning()
                val stream = input ?: open().also { input = it }
                if (closed) {
                    stream.close()
                    throw IOException("发送已停止")
                }
                val bytes = ByteArray(size)
                if (position < offset) {
                    val skipped = try { stream.skip(offset - position) } catch (_: IOException) { 0L }
                    if (skipped < 0L || skipped > offset - position) throw IOException("无法定位已确认位置")
                    position += skipped
                    val prefix = if (size < 65_536) ByteArray(65_536) else bytes
                    while (position < offset) {
                        if (closed || !enabled()) throw IOException("发送已停止")
                        val n = stream.read(prefix, 0, minOf(offset - position, prefix.size.toLong()).toInt())
                        if (n <= 0) throw IOException("无法定位已确认位置")
                        position += n
                    }
                }
                var filled = 0
                while (filled < size) {
                    if (closed || !enabled()) throw IOException("发送已停止")
                    val n = stream.read(bytes, filled, size - filled)
                    if (n <= 0) throw IOException("文件短于声明大小")
                    filled += n
                }
                position += size
                if (closed || !enabled()) throw IOException("发送已停止")
                if (last && stream.read() != -1) throw IOException("文件超过声明大小")
                return bytes
            } catch (e: Exception) {
                throw Failure("读取文件失败，${e.message.orEmpty()}", code = "SOURCE_ERROR")
            }
        }

        override fun close() {
            closed = true
            runCatching { input?.close() }
        }
    }
}
