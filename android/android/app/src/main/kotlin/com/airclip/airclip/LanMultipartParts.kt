package com.airclip.airclip

import java.io.IOException
import java.nio.ByteBuffer
import java.nio.channels.FileChannel
import java.util.concurrent.atomic.AtomicInteger

internal fun acceptLanRequest(available: Boolean, method: String, path: String): Boolean =
    available || (method == "POST" && path == "/api/v1/lan/control")

// Keep retrying a single missing part through a short network outage, within
// the receiver's two-minute idle lifetime. No reset of the original timer.
internal fun lanRetryDelay(attempt: Int, elapsedMs: Long): Long? {
    val delay = 250L shl attempt.coerceIn(0, 4)
    return delay.takeIf { elapsedMs in 0 until (90_000L - delay) && attempt < 26 }
}

/** Caller holds the session's file read lock to exclude close/commit. */
internal class LanMultipartParts(count: Int) {
    enum class Result { NEW, REPLAY, CONFLICT }

    private val locks = Array(minOf(count, 32)) { Any() }
    private val received = BooleanArray(count)
    private val accepted = AtomicInteger()
    val receivedCount get() = accepted.get()

    // Session write lock excludes accept() while taking the exact wire snapshot.
    fun receivedHex(): String {
        val bits = ByteArray((received.size + 7) / 8)
        for (i in received.indices) if (received[i]) {
            val b = i / 8
            bits[b] = (bits[b].toInt() or (1 shl (i % 8))).toByte()
        }
        return AirClipNet.bytesToHex(bits)
    }

    // A previous PUT may still be finishing after its response was lost. Serialize
    // colliding indices through the write AND publication of the received bit.
    fun accept(file: FileChannel, index: Int, offset: Long, bytes: ByteArray): Result =
        synchronized(locks[index % locks.size]) {
            if (received[index]) {
                // Compare in bounded space, never rewrite a previously accepted part.
                val prior = ByteBuffer.allocate(minOf(bytes.size, 65536))
                var pos = 0
                while (pos < bytes.size) {
                    prior.clear()
                    prior.limit(minOf(prior.capacity(), bytes.size - pos))
                    val n = file.read(prior, offset + pos)
                    if (n <= 0) throw IOException("Cannot verify LAN chunk $index")
                    for (i in 0 until n) {
                        if (prior.array()[i] != bytes[pos + i]) return@synchronized Result.CONFLICT
                    }
                    pos += n
                }
                Result.REPLAY
            } else {
                val buffer = ByteBuffer.wrap(bytes)
                while (buffer.hasRemaining()) {
                    if (file.write(buffer, offset + buffer.position()) <= 0) {
                        throw IOException("Cannot write LAN chunk $index")
                    }
                }
                received[index] = true
                accepted.incrementAndGet()
                Result.NEW
            }
        }
}
