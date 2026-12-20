package com.airclip.airclip

import android.app.Activity
import android.app.KeyguardManager
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import okio.Buffer
import java.io.IOException
import java.io.OutputStream
import java.lang.ref.WeakReference
import java.util.concurrent.atomic.AtomicBoolean

/** No clipboard queries at receipt. API 24–25 have no per-copy timestamps. */
internal class PullClipboardVersion(context: Context) : AutoCloseable {
    private val receivedAt = System.currentTimeMillis()
    private val changed = AtomicBoolean()
    private val listener = ClipboardManager.OnPrimaryClipChangedListener { changed.set(true) }
    private val legacy = if (Build.VERSION.SDK_INT < 26) context.getSystemService(ClipboardManager::class.java) else null

    init {
        if (Build.VERSION.SDK_INT < 26) {
            val manager = legacy
            if (manager == null) changed.set(true)
            else runCatching { manager.addPrimaryClipChangedListener(listener) }.onFailure { changed.set(true) }
        }
    }

    fun valid() = !changed.get()
    fun matches(description: ClipDescription): Boolean {
        return valid() && (Build.VERSION.SDK_INT < 26 || originalCopy(description.timestamp, receivedAt))
    }

    companion object {
        // A missing timestamp or a copy in the same millisecond cannot establish ordering.
        fun originalCopy(timestamp: Long, receivedAt: Long) = timestamp > 0 && timestamp < receivedAt
    }

    override fun close() {
        changed.set(true)
        runCatching { legacy?.removePrimaryClipChangedListener(listener) }
    }
}

/** A pause or focus loss permanently invalidates requests accepted by the old window. */
internal object LiveClipboardReader {
    @Volatile private var window: WeakReference<Activity>? = null
    private val busy = AtomicBoolean(false)

    // Only called from the activity's main-thread callbacks.
    fun focus(activity: Activity, active: Boolean) {
        if (active) {
            if (window?.get() !== activity) window = WeakReference(activity)
        } else if (window?.get() === activity) window = null
    }

    fun currentWindow(activity: Activity): () -> Boolean {
        val ticket = window
        return { ticket?.get() === activity && window === ticket }
    }

    fun unlocked(context: Context): Boolean {
        val power = context.getSystemService(PowerManager::class.java)
        val lock = context.getSystemService(KeyguardManager::class.java)
        return power?.isInteractive == true && lock?.isDeviceLocked == false && !lock.isKeyguardLocked
    }

    // Only MainActivity publishes a global ticket. A consent dialog is private to its grant.
    fun focusedHost(): Activity? = window?.get()?.takeIf {
        it.hasWindowFocus() && !it.isFinishing && !it.isDestroyed
    }

    fun foreground(context: Context): (() -> Boolean)? {
        if (!PendingPulls.idle()) return null
        val ticket = window ?: return null
        val focused = { ticket.get() != null && unlocked(context) && window === ticket }
        return focused.takeIf { it() }
    }

    fun responder(context: Context, pull: ClipboardPull, cfg: AirClipConfig, source: PullClipboardVersion,
                  inTime: () -> Boolean = { true }, grant: PendingPulls.Grant? = null,
                  trace: PullTrace = PullTrace(pull), allowed: () -> Boolean): PullResponder {
        val focused: () -> Boolean = when {
            grant != null && grant.claim(pull) -> grant::valid
            pull.confirmId == null && pull.requestId == null && grant == null -> foreground(context) ?: { false }
            else -> { { false } }
        }
        val once = AtomicBoolean()
        return PullResponder(pull, cfg, allowed, focused, inTime, trace, source::valid) { guard ->
            if (!once.compareAndSet(false, true) || !busy.compareAndSet(false, true)) {
                PullReply.error("手机正在读取剪贴板，请稍后重试")
            } else try {
                read(context, cfg.token, pull.acceptsFile && pull.requestId == null, source, guard)
            } catch (_: SecurityException) {
                PullReply.error(PullReply.FOCUS)
            } catch (_: Exception) {
                PullReply.error(PullReply.UNSUPPORTED)
            } catch (_: OutOfMemoryError) {
                PullReply.error(PullReply.TOO_LARGE)
            } finally {
                busy.set(false)
            }
        }
    }

    // The literal also works on API 24–32, before ClipDescription exposed the constant.
    private fun ClipDescription.sensitive() = extras?.getBoolean("android.content.extra.IS_SENSITIVE") == true

    private fun read(context: Context, token: String, acceptsFile: Boolean, source: PullClipboardVersion,
                     guard: () -> Boolean): PullReply {
        val manager = context.getSystemService(ClipboardManager::class.java) ?: return PullReply.error(PullReply.FOCUS)
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        manager.primaryClipDescription?.let {
            if (it.sensitive()) return PullReply.error(PullReply.PRIVATE)
            if (!source.matches(it)) return PullReply.error(PullReply.NOT_SENT)
        }
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        val clip = manager.primaryClip ?: return PullReply.empty()
        // Recheck the actual snapshot, since the clipboard can change between Binder calls.
        if (clip.description.sensitive()) return PullReply.error(PullReply.PRIVATE)
        if (!source.matches(clip.description)) return PullReply.error(PullReply.NOT_SENT)
        if (clip.itemCount != 1) return PullReply.error(PullReply.UNSUPPORTED)
        val item = clip.getItemAt(0)
        if (item.intent != null) return PullReply.error(PullReply.UNSUPPORTED)
        val uri = item.uri
        if (uri == null) {
            // Never coerce a URI or intent into text (that can read a file/provider).
            val text = item.text ?: return PullReply.error(PullReply.UNSUPPORTED)
            if (!clip.description.hasMimeType("text/plain") && !clip.description.hasMimeType("text/html")) {
                return PullReply.error(PullReply.UNSUPPORTED)
            }
            return PullReply.text(text.toString(), token, clip.description.sensitive())
        }
        if (uri.scheme != "content" || uri.authority.isNullOrBlank() || item.text != null ||
            item.htmlText != null || !guard()) return PullReply.error(PullReply.FILE_DENIED)
        return try {
            when {
                clip.description.hasMimeType("image/*") -> image(context, uri, clip.description, guard)
                !acceptsFile -> PullReply.error(PullReply.FILE_UNAVAILABLE)
                else -> LivePullFile.read(context, uri, token, guard)
            }
        } catch (_: Exception) {
            PullReply.error(PullReply.FILE_DENIED)
        }
    }

    private fun image(context: Context, uri: Uri, description: ClipDescription, guard: () -> Boolean): PullReply {
        val resolver = context.contentResolver
        val mime = resolver.getType(uri)?.lowercase()
        if (!PullReply.imageAllowed(uri.scheme, mime, description.sensitive()) || !guard()) {
            return PullReply.error(PullReply.UNSUPPORTED)
        }
        // Single open prevents the provider swapping the source between bounds and decode.
        val source = Buffer()
        resolver.openInputStream(uri)?.use { input ->
            val chunk = ByteArray(65536)
            while (true) {
                if (!guard()) return PullReply.error(PullReply.FOCUS)
                val n = input.read(chunk)
                if (n < 0) break
                if (n == 0 || source.size + n > PullReply.LIMIT) return PullReply.error(PullReply.TOO_LARGE)
                source.write(chunk, 0, n)
            }
        } ?: return PullReply.error(PullReply.UNSUPPORTED)
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        val encoded = source.readByteArray()
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(encoded, 0, encoded.size, bounds)
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0 || bounds.outMimeType != mime) {
            return PullReply.error(PullReply.UNSUPPORTED)
        }
        // Limit expanded pixels independently of the wire limit to avoid oversized bitmaps.
        if (bounds.outWidth.toLong() * bounds.outHeight > 16_777_216L) return PullReply.error(PullReply.TOO_LARGE)
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        val bitmap = BitmapFactory.decodeByteArray(encoded, 0, encoded.size) ?: return PullReply.error(PullReply.UNSUPPORTED)
        try {
            val png = Buffer()
            val capped = object : OutputStream() {
                override fun write(b: Int) = write(byteArrayOf(b.toByte()), 0, 1)
                override fun write(b: ByteArray, off: Int, len: Int) {
                    if (png.size + len > PullReply.LIMIT || !guard()) throw IOException("停止编码")
                    png.write(b, off, len)
                }
            }
            if (!bitmap.compress(Bitmap.CompressFormat.PNG, 100, capped)) return PullReply.error(PullReply.TOO_LARGE)
            return PullReply.png(png.readByteArray())
        } finally {
            bitmap.recycle()
        }
    }
}
