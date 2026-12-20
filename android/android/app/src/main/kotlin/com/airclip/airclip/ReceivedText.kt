package com.airclip.airclip

import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.nio.ByteBuffer
import java.nio.charset.CharacterCodingException

// Explicit user actions must survive receiver-side clipboard coalescing.
internal fun activeSendSource(kind: String, source: String): String =
    if (kind == "text" && source == "clipboard") "share" else source

internal object ReceivedText {
    private const val LIMIT = 1024 * 1024
    private const val TOO_LARGE = "文本超过 1 MiB，请改用文件发送"
    const val HISTORY_LIMIT = 4000
    const val NOTIFICATION_LIMIT = 65536

    // Read one byte past the limit for streams without a reliable length.
    fun readBytes(input: InputStream, expected: Long): ByteArray {
        if (expected > LIMIT) throw IOException(TOO_LARGE)
        val output = ByteArrayOutputStream()
        val buffer = ByteArray(8192)
        while (true) {
            val count = input.read(buffer, 0, minOf(buffer.size, LIMIT + 1 - output.size()))
            if (count < 0) break
            if (output.size() + count > LIMIT) throw IOException(TOO_LARGE)
            output.write(buffer, 0, count)
        }
        if (expected >= 0 && output.size().toLong() != expected) throw IOException("接收文本字节数不符")
        return output.toByteArray()
    }

    fun decode(bytes: ByteArray): String = try {
        Charsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(bytes)).toString()
    } catch (e: CharacterCodingException) {
        throw IOException("接收文本不是完整的 UTF-8", e)
    }

    fun preview(text: String, limit: Int): String {
        if (text.length <= limit) return text
        val end = if (text[limit - 1].isHighSurrogate()) limit - 1 else limit
        return text.substring(0, end)
    }
}
