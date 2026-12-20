package com.airclip.airclip

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.ShortcutManager
import android.os.Build
import androidx.core.content.pm.ShortcutInfoCompat
import androidx.core.content.pm.ShortcutManagerCompat
import androidx.core.graphics.drawable.IconCompat
import java.util.UUID

internal enum class ClipShortcut(
    val mode: String, val staticId: String, val label: String, val action: String, val icon: Int
) {
    PULL("pull", "pull_pc_clipboard", "拉取剪贴板",
        ClipboardQuickSyncActivity.ACTION_SHORTCUT_PULL_CLIPBOARD, R.drawable.ic_shortcut_pull_clip),
    PUSH("push", "push_phone_clipboard", "发手机剪贴板",
        ClipboardQuickSyncActivity.ACTION_SHORTCUT_PUSH_CLIPBOARD, R.drawable.ic_shortcut_push_clip);

    // Preserve existing IDs across updates. Long-press shortcuts can also be dragged onto the home screen.
    val id get() = "pin_$staticId"
    fun exists(ids: Set<String>?) = ids != null && (id in ids || staticId in ids)
    fun reply(state: String) = mapOf("mode" to mode, "state" to state, "label" to label)
}

internal data class PinAttempt(
    val shortcut: ClipShortcut, val token: String, val started: Long,
    val alreadyPinned: Boolean, val callback: Boolean
) {
    fun accepts(action: String?) = action == token
    fun expired(now: Long) = now - started !in 0L until 8000L

    fun status(ids: Set<String>?, now: Long): String = when {
        // Android reports pins across launchers. An existing entry alone cannot prove a retry succeeded.
        ids != null && shortcut.id in ids && (!alreadyPinned || callback) -> "pinned"
        !expired(now) -> "requested"
        callback -> "callback_only"
        else -> "unconfirmed"
    }
}

// MethodChannel calls and BroadcastReceiver callbacks are serialized on the main looper.
// Keep only the pending request across process death. Always query fresh OS state for a new tap.
internal class ClipboardShortcuts(private val context: Context) {
    private val store get() = context.getSharedPreferences("shortcut_pin", Context.MODE_PRIVATE)

    private fun pending(): PinAttempt? {
        val token = store.getString("token", null) ?: return null
        val mode = store.getString("mode", null)
        val shortcut = ClipShortcut.values().firstOrNull { it.mode == mode } ?: return null
        return PinAttempt(shortcut, token, store.getLong("started", 0L),
            store.getBoolean("existing", false), store.getBoolean("callback", false))
    }

    private fun pins(): Set<String>? {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.N_MR1) return null
        return runCatching {
            context.getSystemService(ShortcutManager::class.java)?.pinnedShortcuts
                ?.filter { it.isEnabled }?.map { it.id }?.toSet()
        }.getOrNull()
    }

    fun check(): Map<String, String>? {
        val attempt = pending() ?: return null
        val now = System.currentTimeMillis()
        val state = attempt.status(pins(), now)
        if (state != "requested") store.edit().clear().apply()
        // Don't present old notifications after a long absence or a clock reset.
        if (now - attempt.started !in 0L..86400000L) return null
        return attempt.shortcut.reply(state)
    }

    fun confirmed(action: String?) {
        if (pending()?.accepts(action) == true) store.edit().putBoolean("callback", true).apply()
    }

    fun request(mode: String, retry: Boolean): Map<String, String> {
        val shortcut = ClipShortcut.values().firstOrNull { it.mode == mode }
            ?: return mapOf("state" to "failed")
        val now = System.currentTimeMillis()
        val previous = pending()
        if (previous != null && !previous.expired(now)) return previous.shortcut.reply("busy")
        store.edit().clear().apply()
        return try {
            val ids = pins()
            if (!retry && shortcut.exists(ids)) return shortcut.reply("existing")
            if (!ShortcutManagerCompat.isRequestPinShortcutSupported(context)) return shortcut.reply("unsupported")
            val info = ShortcutInfoCompat.Builder(context, shortcut.id)
                .setActivity(ComponentName(context, MainActivity::class.java))
                .setShortLabel(shortcut.label)
                .setLongLabel(context.getString(if (shortcut == ClipShortcut.PUSH)
                    R.string.shortcut_push_long else R.string.shortcut_pull_long))
                .setIcon(IconCompat.createWithResource(context, shortcut.icon))
                .setIntent(Intent(context, ClipboardQuickSyncActivity::class.java).setAction(shortcut.action))
                .build()
            val token = "${context.packageName}.PIN_RESULT.${UUID.randomUUID()}"
            // Pre-O compat only reports delivery of INSTALL_SHORTCUT, not approval.
            val callback = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) PendingIntent.getBroadcast(
                context, 0, Intent(context, ShortcutPinReceiver::class.java).setAction(token),
                PendingIntent.FLAG_ONE_SHOT or PendingIntent.FLAG_IMMUTABLE
            ) else null
            if (!ShortcutManagerCompat.requestPinShortcut(context, info, callback?.intentSender)) {
                callback?.cancel()
                return shortcut.reply("not_accepted")
            }
            store.edit().putString("token", token).putString("mode", mode).putLong("started", now)
                .putBoolean("existing", ids == null || shortcut.id in ids).apply()
            shortcut.reply("requested")
        } catch (_: SecurityException) {
            shortcut.reply("denied")
        } catch (_: Exception) {
            shortcut.reply("failed")
        }
    }
}

class ShortcutPinReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        ClipboardShortcuts(context).confirmed(intent.action)
    }
}
