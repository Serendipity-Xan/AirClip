package com.airclip.airclip

import okio.BufferedSource
import okio.ByteString
import java.io.File
import java.io.IOException
import java.io.RandomAccessFile
import java.util.concurrent.ExecutionException
import java.util.concurrent.ExecutorCompletionService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

internal class RelayRetry(message: String, cause: Throwable? = null) : IOException(message, cause)

internal interface RelayReadTransport {
    data class State(val next: Long, val done: Boolean)
    fun status(): State
    fun ack(next: Long): State
    fun get(index: Long, length: Int): ByteString?
    fun close()
}

/** One writer owns the checkpoint, including across manual retries and a lost final ACK. */
internal class RelayDownload<T : Any>(private val size: Long, private val file: File) {
    companion object {
        const val CHUNK = 524288
        private const val WINDOW = 16

        fun verified(source: BufferedSource, length: Int, hash: String?): ByteString {
            if (source.request(length + 1L) || source.buffer.size != length.toLong()) {
                throw RelayRetry("接收分块长度不符")
            }
            val bytes = source.readByteString(length.toLong())
            if (bytes.sha256().hex() != hash) throw RelayRetry("接收分块 SHA-256 校验失败")
            return bytes
        }
    }

    init { require(size > 0) }
    // The checkpoint, not the HTTP attempt, owns the server's claim. Never persist it.
    val pullId = AirClipNet.randomHex(16)
    private val count = 1 + (size - 1) / CHUNK
    private var written = 0L
    private var confirmed = 0L
    private var published: T? = null
    val hasPublished get() = published != null
    val position get() = offset(confirmed)
    private fun offset(index: Long) = if (index == count) size else index * CHUNK
    private sealed class Event {
        class Chunk(val index: Long, val bytes: ByteString?) : Event()
        class Ack(val requested: Long, val response: RelayReadTransport.State) : Event()
    }

    /** A null result is an already completed session reported on a duplicate WS notification. */
    fun attempt(
        transport: RelayReadTransport,
        concurrency: Int,
        checkActive: () -> Unit,
        progress: (Long) -> Unit,
        publish: (File) -> T
    ): T? {
        val lanes = concurrency.coerceIn(1, 6)
        val pool = Executors.newFixedThreadPool(lanes + 1)
        val events = ExecutorCompletionService<Event>(pool)
        val ready = mutableMapOf<Long, ByteString>()
        var scheduled = written
        var awaiting = true
        var output: RandomAccessFile? = null
        fun fetch(index: Long) {
            val length = (offset(index + 1) - offset(index)).toInt()
            events.submit { Event.Chunk(index, transport.get(index, length)) }
        }
        try {
            checkActive()
            events.submit { Event.Ack(confirmed, transport.status()) }
            while (true) {
                checkActive()
                val event = events.poll(200, TimeUnit.MILLISECONDS)?.get() ?: continue
                checkActive()
                when (event) {
                    is Event.Ack -> {
                        awaiting = false
                        val state = event.response
                        check(state.done == (state.next == count)) { "中转完成状态异常" }
                        if (state.done && written == 0L) return null
                        check(state.next in event.requested..written) { "本地断点与服务器不一致，请重新发送" }
                        if (state.next > confirmed) {
                            confirmed = state.next
                            progress(position)
                        }
                        if (state.done) return checkNotNull(published) { "本地文件未交付" }
                    }
                    is Event.Chunk -> {
                        if (event.bytes == null) fetch(event.index) // 204, still waiting for the sender.
                        else ready[event.index] = event.bytes
                    }
                }
                if (output == null && published == null) {
                    check(file.isFile && file.length() >= offset(written)) { "本地临时文件已丢失，请重新发送" }
                    output = RandomAccessFile(file, "rw")
                    // A failed disk write may have left an uncommitted partial block.
                    output.setLength(offset(written))
                    output.seek(offset(written))
                }
                while (true) {
                    val bytes = ready.remove(written) ?: break
                    checkActive()
                    check(bytes.size.toLong() == offset(written + 1) - offset(written)) { "接收分块长度不符" }
                    output!!.write(bytes.toByteArray())
                    written++
                }
                while (scheduled < count && scheduled - written < lanes && scheduled - confirmed < WINDOW) {
                    fetch(scheduled++)
                }
                if (written == count && published == null) {
                    output?.close()
                    output = null
                    check(file.length() == size) { "接收文件长度不符" }
                    checkActive()
                    published = publish(file)
                    file.delete()
                }
                if (!awaiting && confirmed < written) {
                    checkActive()
                    awaiting = true
                    val next = written
                    events.submit { Event.Ack(next, transport.ack(next)) }
                }
            }
        } catch (e: ExecutionException) {
            throw e.cause ?: e
        } finally {
            pool.shutdownNow()
            transport.close()
            output?.close()
        }
    }
}
