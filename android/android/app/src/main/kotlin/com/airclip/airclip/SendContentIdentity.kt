package com.airclip.airclip

import java.io.File
import java.io.FileInputStream
import java.io.InputStream
import java.io.OutputStream
import java.security.MessageDigest

/** Bind a URI to its contents even when a provider reuses its name, URI and length. */
internal class SendContentIdentity {
    @Volatile var hash: String? = null
        private set

    fun verify(stream: InputStream, size: Long, copy: OutputStream? = null, valid: () -> Boolean) {
        val digest = MessageDigest.getInstance("SHA-256")
        val block = ByteArray(256 * 1024)
        var count = 0L
        while (true) {
            check(valid())
            val n = stream.read(block)
            if (n == -1) break
            check(n > 0 && (size < 0 || n <= size - count))
            count += n
            digest.update(block, 0, n)
            copy?.write(block, 0, n)
        }
        // A provider can block in the final read while the Activity loses its grant.
        check(valid() && (size < 0 || count == size))
        val actual = AirClipNet.bytesToHex(digest.digest())
        check(hash == null || hash == actual) { "原文件内容已变化，请重新选择" }
        hash = actual
    }

    // Never expose unverified bytes to a public channel, including after reopening for retry.
    // Unlink while both descriptors are open so process death cannot leave a payload on disk.
    fun pinned(dir: File, stream: InputStream, size: Long, valid: () -> Boolean): FileInputStream = stream.use { original ->
        val temp = File.createTempFile("airclip-send-", ".part", dir)
        try {
            temp.outputStream().use { out ->
                val input = FileInputStream(temp)
                try {
                    check(temp.delete() && hash != null)
                    verify(original, size, out, valid)
                    input
                } catch (e: Throwable) {
                    input.close()
                    throw e
                }
            }
        } finally { temp.delete() }
    }
}
