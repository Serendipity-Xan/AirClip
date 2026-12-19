package com.airclip.airclip

import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.os.Process
import android.provider.OpenableColumns
import android.system.Os
import android.system.OsConstants
import java.io.InputStream

/** Only a single granted, local, regular shared-storage file. Never serialize the URI or path. */
internal object LivePullFile {
    private val reserved = Regex("(?i)CON|PRN|AUX|NUL|COM[1-9¹²³]|LPT[1-9¹²³]")
    private val unsafe = setOf("lnk", "url", "webloc", "desktop", "alias", "scf", "library-ms", "search-ms")
    private val providers = setOf("media", "downloads", "com.android.externalstorage.documents",
        "com.android.providers.downloads.documents", "com.android.providers.media.documents")

    fun validName(name: String): Boolean = name.isNotBlank() && name == name.trim() &&
        name.toByteArray().size <= 240 && !name.startsWith('.') && !name.endsWith('.') &&
        name.none { it.isISOControl() || it in "<>:\"/\\|?*\uFFFD" || Character.getType(it) == Character.FORMAT.toInt() } &&
        !reserved.matches(name.substringBefore('.').trimEnd()) && name.substringAfterLast('.').lowercase() !in unsafe

    fun sharedFile(path: String, name: String): Boolean {
        if (!validName(name) || path.substringAfterLast('/') != name || !path.startsWith("/storage/")) return false
        val parts = path.removePrefix("/storage/").split('/')
        if (parts.any { it.isBlank() || it.startsWith('.') || it.equals("Android", true) }) return false
        return if (parts.first() == "emulated") parts.size >= 3 && parts[1].toIntOrNull() != null
        else parts.size >= 2 && Regex("[a-fA-F0-9]{4}-[a-fA-F0-9]{4}").matches(parts.first())
    }

    fun read(context: Context, uri: Uri, token: String, guard: () -> Boolean): PullReply {
        fun denied() = PullReply.error(PullReply.FILE_DENIED)
        if (uri.scheme != "content" || uri.authority !in providers || !guard() ||
            context.checkUriPermission(uri, Process.myPid(), Process.myUid(), Intent.FLAG_GRANT_READ_URI_PERMISSION) !=
            PackageManager.PERMISSION_GRANTED) return denied()
        val resolver = context.contentResolver
        val projection = arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE)
        val (name, size) = resolver.query(uri, projection, null, null, null)?.use { cursor ->
            if (cursor.count != 1 || !cursor.moveToFirst()) return denied()
            val index = cursor.getColumnIndexOrThrow(OpenableColumns.SIZE)
            if (cursor.isNull(index)) return denied()
            val name = cursor.getString(cursor.getColumnIndexOrThrow(OpenableColumns.DISPLAY_NAME)) ?: return denied()
            name to cursor.getLong(index)
        } ?: return denied()
        if (!validName(name) || name.contains(token) || !guard()) return denied()
        if (size !in 0..PullReply.LIMIT.toLong()) return PullReply.error("文件超过 25 MiB，请通过系统分享发送")
        val descriptor = resolver.openFileDescriptor(uri, "r") ?: return denied()
        // Inspect the already-open descriptor. Never reopen a provider-supplied path for reading.
        ParcelFileDescriptor.AutoCloseInputStream(descriptor).use { input ->
            val fd = descriptor.fileDescriptor
            val stat = Os.fstat(fd)
            if (!OsConstants.S_ISREG(stat.st_mode) || stat.st_size != size || !guard()) return denied()
            val path = Os.readlink("/proc/self/fd/${descriptor.fd}")
            if (!sharedFile(path, name)) return denied()
            val link = Os.lstat(path)
            if (!OsConstants.S_ISREG(link.st_mode) || link.st_dev != stat.st_dev || link.st_ino != stat.st_ino) return denied()
            val bytes = readExact(input, size, guard) ?: return denied()
            val end = Os.fstat(fd)
            if (end.st_size != size || end.st_mtime != stat.st_mtime || !guard()) return denied()
            return PullReply.file(name, bytes)
        }
    }

    fun readExact(input: InputStream, size: Long, guard: () -> Boolean): ByteArray? {
        if (size !in 0..PullReply.LIMIT.toLong() || !guard()) return null
        val bytes = ByteArray(size.toInt())
        var offset = 0
        while (offset < bytes.size) {
            if (!guard()) return null
            val n = input.read(bytes, offset, minOf(65536, bytes.size - offset))
            if (n <= 0) return null
            offset += n
        }
        return bytes.takeIf { guard() && input.read() < 0 }
    }
}
