package com.airclip.airclip

import android.util.Log
import java.security.MessageDigest
import java.util.concurrent.TimeUnit

/** Only fixed local stage codes and truncated digests enter diagnostics. */
internal class PullTrace(pull: ClipboardPull, private val start: Long = System.nanoTime(),
                         private val sink: (String) -> Unit = { Log.i("AirClipPull", it) }) {
    private fun digest(value: String) = MessageDigest.getInstance("SHA-256").digest(value.toByteArray())
        .take(6).joinToString("") { (it.toInt() and 255).toString(16).padStart(2, '0') }
    private val id = (pull.confirmId ?: pull.requestId)?.let(::digest) ?: "-"
    private val target = digest(pull.phone)
    private val requester = digest(pull.desktop)
    private val via = if (pull.requestId != null) "relay" else "lan"
    private val budget = TimeUnit.MILLISECONDS.toNanos(pull.totalMs.toLong())
    private var first = "-"

    @Synchronized fun step(stage: String, result: String, failed: Boolean = false) {
        if (failed && first == "-") first = "$stage/$result"
        val elapsed = System.nanoTime() - start
        val left = (budget - elapsed).coerceAtLeast(0L)
        runCatching {
            sink("pull request=$id target=$target requester=$requester via=$via stage=$stage result=$result " +
                "elapsed_ms=${elapsed / 1_000_000} left_ms=${left / 1_000_000} first=$first")
        }
    }

    fun captured(reply: PullReply) {
        val status = when (reply.kind) {
            "empty" -> "empty"
            "error" -> when (reply.message) {
                PullReply.FOCUS -> "focus_lost"
                PullReply.EXPIRED -> "expired"
                PullReply.DENIED -> "revoked"
                PullReply.PRIVATE -> "protected"
                PullReply.TOO_LARGE -> "size"
                else -> "unavailable"
            }
            else -> "ready"
        }
        step("read", status, status != "ready")
    }
}
