package com.airclip.airclip

import android.app.Activity
import android.app.KeyguardManager
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.os.PowerManager
import okio.Buffer
import java.io.IOException
import java.io.OutputStream
import java.lang.ref.WeakReference
import java.util.concurrent.atomic.AtomicBoolean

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

    fun responder(context: Context, pull: ClipboardPull, cfg: AirClipConfig, allowed: () -> Boolean): PullResponder {
        val ticket = window
        val power = context.getSystemService(PowerManager::class.java)
        val lock = context.getSystemService(KeyguardManager::class.java)
        val focused = {
            ticket?.get() != null && power?.isInteractive == true && lock?.isDeviceLocked == false &&
                !lock.isKeyguardLocked && window === ticket
        }
        return PullResponder(pull, cfg, allowed, focused) { guard ->
            if (!busy.compareAndSet(false, true)) {
                PullReply.error("手机正在读取剪贴板，请稍后重试")
            } else try {
                read(context, cfg.token, guard)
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

    private fun read(context: Context, token: String, guard: () -> Boolean): PullReply {
        val manager = context.getSystemService(ClipboardManager::class.java) ?: return PullReply.error(PullReply.FOCUS)
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        if (manager.primaryClipDescription?.sensitive() == true) return PullReply.error(PullReply.PRIVATE)
        if (!guard()) return PullReply.error(PullReply.FOCUS)
        val clip = manager.primaryClip ?: return PullReply.empty()
        // Recheck the actual snapshot, since the clipboard can change between Binder calls.
        if (clip.description.sensitive()) return PullReply.error(PullReply.PRIVATE)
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
        if (uri.scheme != "content" || uri.authority.isNullOrBlank() || !clip.description.hasMimeType("image/*") ||
            item.text != null || item.htmlText != null || !guard()) return PullReply.error(PullReply.UNSUPPORTED)
        return image(context, uri, clip.description, guard)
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
