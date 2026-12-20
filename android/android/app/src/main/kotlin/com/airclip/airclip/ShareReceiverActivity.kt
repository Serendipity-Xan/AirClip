package com.airclip.airclip

import android.app.Activity
import android.app.Dialog
import android.content.Intent
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.ColorDrawable
import android.graphics.drawable.GradientDrawable
import android.net.Uri
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.ViewGroup
import android.view.Window
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.IntentCompat

/** The sensitive marker applies to both representations, including an explicit EXTRA_TEXT. */
internal fun shareText(sensitive: Boolean, token: String, extra: () -> CharSequence?,
                       clip: () -> CharSequence?): String? {
    if (sensitive) return null
    return (extra() ?: clip())?.toString()?.takeIf { sendableClipText(it, token) }
}

/** EXTRA_STREAM owns the selection. ClipData grants access and can also be the sole source. */
internal fun <T : Any> shareStreams(streams: List<T?>?, clip: List<T>, single: Boolean,
                                   explicit: Boolean = streams != null): List<T> {
    val source = if (explicit) requireNotNull(streams) else clip
    val selected = source.mapTo(LinkedHashSet()) { requireNotNull(it) }
    require(!explicit || (selected.isNotEmpty() && selected.containsAll(clip)))
    require(!single || selected.size <= 1)
    return selected.toList()
}

// Stricter than external share parsing: our own service intent must mirror
// every selected URI in ClipData so the grant outlives the sending Activity.
internal fun <T : Any> hasSendGrants(selected: List<T>, attached: List<T?>, granted: Boolean) =
    selected == attached && (selected.isEmpty() || granted)

internal fun Intent.shareUris(key: String, single: Boolean): List<Uri> {
    val explicit = hasExtra(key)
    val streams = when {
        !explicit -> null
        single -> listOf(IntentCompat.getParcelableExtra(this, key, Uri::class.java))
        else -> {
            // Older Android versions do not check individual list elements.
            val raw: List<*>? = IntentCompat.getParcelableArrayListExtra(this, key, Uri::class.java)
            raw?.map { it as? Uri }
        }
    }
    val grants = clipData?.let { clip -> (0 until clip.itemCount).mapNotNull { clip.getItemAt(it).uri } }.orEmpty()
    return shareStreams(streams, grants, single, explicit).also { uris ->
        require(uris.all { it.scheme == "content" && !it.authority.isNullOrBlank() })
    }
}

/**
 * Pure native Kotlin Share Receiver Activity.
 * Does NOT boot the Flutter engine — zero screen flash and minimal battery impact.
 */
class ShareReceiverActivity : NativeTargetActivity() {

    private sealed class SharePayload {
        data class Text(val text: String) : SharePayload()
        data class Uris(val uris: List<Uri>) : SharePayload()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        if (isFinishing || restoredSend) return
        val payload = try { extractPayload(intent) } catch (_: Exception) {
            Toast.makeText(this, "分享内容不一致或无法读取，请重新选择", Toast.LENGTH_LONG).show()
            finishSilently()
            return
        }
        if (payload == null) {
            Toast.makeText(this, "未获取到可分享的内容", Toast.LENGTH_SHORT).show()
            finishSilently()
            return
        }

        val label = when (payload) {
            is SharePayload.Text -> "发送文本到目标设备"
            is SharePayload.Uris -> "发送 ${payload.uris.size} 个文件到目标设备"
        }
        chooseTarget(AirClipPrefs(this).targetChoices(), label) { target -> dispatchPayload(payload, target) }
    }

    private fun extractPayload(intent: Intent?): SharePayload? {
        if (intent == null) return null
        val single = intent.action == Intent.ACTION_SEND
        if (!single && intent.action != Intent.ACTION_SEND_MULTIPLE) return null
        val uris = intent.shareUris(Intent.EXTRA_STREAM, single)
        if (uris.isNotEmpty()) return SharePayload.Uris(uris)
        if (!single) return null
        val clip = intent.clipData
        val sensitive = clip?.description?.extras?.getBoolean("android.content.extra.IS_SENSITIVE") == true
        val text = shareText(sensitive, AirClipPrefs(this).loadConfig().token,
            extra = { intent.getCharSequenceExtra(Intent.EXTRA_TEXT) },
            clip = { clip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.text })
        return text?.let { SharePayload.Text(it) }
    }

    private fun dispatchPayload(payload: SharePayload, target: TargetChoice) {
        when (payload) {
            is SharePayload.Text -> {
                check(sendableClipText(payload.text, AirClipPrefs(this).loadConfig().token))
                UploadForegroundService.startForText(this, payload.text, target)
            }
            is SharePayload.Uris -> UploadForegroundService.startForUris(this, payload.uris, target)
        }
    }

}

/** Both translucent entry points use the same immutable rows and one-shot dispatch. */
abstract class NativeTargetActivity : Activity() {
    private var picker: Dialog? = null
    protected var restoredSend = false
        private set

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        restoredSend = SendPrompt.restore(this, savedInstanceState)
        if (!restoredSend && (savedInstanceState != null ||
            intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0)) {
            Toast.makeText(this, "原操作已失效，请重新选择", Toast.LENGTH_LONG).show()
            finishSilently()
        }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        SendPrompt.save(this, outState)
        super.onSaveInstanceState(outState)
    }

    override fun onResume() {
        super.onResume()
        SendPrompt.resume(this)
    }

    override fun onPause() {
        SendPrompt.pause(this)
        super.onPause()
    }

    override fun onDestroy() {
        SendPrompt.destroy(this)
        picker?.dismiss()
        picker = null
        super.onDestroy()
    }

    internal fun chooseTarget(choices: TargetChoices, payloadLabel: String, pull: Boolean = false,
                              dispatch: (TargetChoice) -> Unit) {
        // No roster or reachability check until a specific peer owns the selection.
        showTargets(choices, payloadLabel, pull, dispatch)
    }

    private fun showTargets(choices: TargetChoices, payloadLabel: String, pull: Boolean,
                            dispatch: (TargetChoice) -> Unit, requireTap: Boolean = false) {
        val config = choices.config
        val devices = choices.devices
        if (!config.isConfigured || devices.isEmpty()) {
            if (!pull) {
                // Retain the original share and its temporary URI grants in this task.
                // A newly paired device must be picked explicitly after returning.
                picker = android.app.AlertDialog.Builder(this)
                    .setTitle("请先添加接收设备")
                    .setMessage("$payloadLabel\n已保留本次选择。请在 AirClip 添加设备后返回刷新。")
                    .setNegativeButton("取消") { _, _ -> finishSilently() }
                    .setPositiveButton("刷新设备") { dialog, _ ->
                        if (picker === dialog && !isFinishing && !isDestroyed) {
                            showTargets(AirClipPrefs(this).targetChoices(), payloadLabel, false, dispatch, requireTap = true)
                        }
                    }
                    .setOnCancelListener { finishSilently() }.show()
                return
            }
            val hint = if (!config.isConfigured) "请先打开 AirClip 完成配对配置" else "没有可选设备，请打开 AirClip 刷新设备"
            Toast.makeText(this, hint, Toast.LENGTH_LONG).show()
            finishSilently()
            return
        }
        fun submit(choice: TargetChoice) {
            if (isFinishing || isDestroyed) return
            var dispatched = false
            val prefs = AirClipPrefs(this)
            val message = if (if (pull) !prefs.targetChoices().accepts(choice) else !prefs.confirmTarget(choice)) {
                if (!pull) {
                    Toast.makeText(this, "设备已变更，请重新选择", Toast.LENGTH_SHORT).show()
                    showTargets(prefs.targetChoices(), payloadLabel, false, dispatch, requireTap = true)
                    return
                }
                "设备已变更，请重新选择"
            } else try {
                dispatch(choice)
                dispatched = true
                if (pull) "正在拉取剪贴板" else null
            } catch (_: Exception) {
                "无法启动传输，请检查内容和权限后重试"
            }
            if (message != null) Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
            if (!dispatched) finishSilently()
        }
        val single = choices.resolve()
        if (!requireTap && single != null && (!pull || devices.single().clipboardPullSupported != false)) return submit(single)

        val isDark = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES
        val surfaceBg = if (isDark) Color.parseColor("#1B1D24") else Color.parseColor("#F8F9FC")
        val cardBg = if (isDark) Color.parseColor("#252833") else Color.parseColor("#FFFFFF")
        val borderStroke = if (isDark) Color.parseColor("#353947") else Color.parseColor("#E3E6EE")
        val titleColor = if (isDark) Color.parseColor("#F1F3F9") else Color.parseColor("#181A20")
        val subColor = if (isDark) Color.parseColor("#9DA4B4") else Color.parseColor("#646B7A")
        val accentColor = config.seedColor

        val dialog = Dialog(this)
        picker = dialog
        dialog.requestWindowFeature(Window.FEATURE_NO_TITLE)
        dialog.setCanceledOnTouchOutside(true)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(20), dp(12), dp(20), dp(22))
            background = GradientDrawable().apply {
                setColor(surfaceBg)
                cornerRadii = floatArrayOf(
                    dp(24).toFloat(), dp(24).toFloat(),
                    dp(24).toFloat(), dp(24).toFloat(),
                    0f, 0f, 0f, 0f
                )
            }
        }

        // Top drag handle pill
        val handle = LinearLayout(this).apply {
            background = GradientDrawable().apply {
                setColor(borderStroke)
                cornerRadius = dp(3).toFloat()
            }
            layoutParams = LinearLayout.LayoutParams(dp(40), dp(4)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = dp(16)
            }
        }
        root.addView(handle)

        val titleView = TextView(this).apply {
            text = "AirClip"
            setTextColor(titleColor)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 19f)
            setTypeface(null, Typeface.BOLD)
        }
        val subtitleView = TextView(this).apply {
            text = payloadLabel
            setTextColor(subColor)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            setPadding(0, dp(2), 0, dp(14))
        }
        root.addView(titleView)
        root.addView(subtitleView)

        val listContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }

        for (device in devices) {
            val choice = choices.resolve(device.deviceId) ?: continue
            val isPinned = !pull && device.deviceId == config.defaultTargetId
            val unsupported = pull && device.clipboardPullSupported == false
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(16), dp(14), dp(16), dp(14))
                background = GradientDrawable().apply {
                    setColor(cardBg)
                    cornerRadius = dp(18).toFloat()
                    setStroke(dp(1), if (isPinned) accentColor else borderStroke)
                }
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    bottomMargin = dp(10)
                }
                if (unsupported) {
                    alpha = 0.55f
                    isEnabled = false
                } else setOnClickListener {
                    if (!dialog.isShowing || !it.hasWindowFocus()) return@setOnClickListener
                    dialog.dismiss()
                    submit(choice)
                }
            }

            // Status dot
            val dotColor = when {
                device.lanReachable -> Color.parseColor("#10B981")
                device.online -> Color.parseColor("#3B82F6")
                else -> Color.parseColor("#9CA3AF")
            }
            val dot = LinearLayout(this).apply {
                background = GradientDrawable().apply {
                    shape = GradientDrawable.OVAL
                    setColor(dotColor)
                }
                layoutParams = LinearLayout.LayoutParams(dp(10), dp(10)).apply {
                    marginEnd = dp(12)
                }
            }
            row.addView(dot)

            val textCol = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            }
            val nameTv = TextView(this).apply {
                text = if (isPinned) "${device.name} · 置顶" else device.name
                setTextColor(titleColor)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
                setTypeface(null, Typeface.BOLD)
            }
            val metaText = buildString {
                append(platformLabel(device.platform))
                append(" · ${device.deviceId}")
                append(" · ")
                when {
                    unsupported -> append("当前版本不支持拉取")
                    pull && device.lanProbeFailed -> append("局域网探测失败")
                    device.lanReachable -> append("局域网直连 ${device.lanLatencyMs}ms")
                    device.online -> append("公网在线")
                    else -> append("离线")
                }
            }
            val metaTv = TextView(this).apply {
                text = metaText
                setTextColor(subColor)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                setPadding(0, dp(2), 0, 0)
            }
            textCol.addView(nameTv)
            textCol.addView(metaTv)
            row.addView(textCol)

            val sendBadge = TextView(this).apply {
                text = if (pull) "拉取" else "发送"
                setTextColor(accentColor)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                setTypeface(null, Typeface.BOLD)
                setPadding(dp(12), dp(6), dp(12), dp(6))
                background = GradientDrawable().apply {
                    setColor(Color.argb(28, Color.red(accentColor), Color.green(accentColor), Color.blue(accentColor)))
                    cornerRadius = dp(12).toFloat()
                }
            }
            row.addView(sendBadge)
            listContainer.addView(row)
        }

        val scroll = ScrollView(this).apply {
            addView(listContainer)
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT
            )
        }
        root.addView(scroll)

        dialog.setContentView(root)
        dialog.setOnCancelListener { finishSilently() }
        dialog.window?.apply {
            setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            setGravity(Gravity.BOTTOM)
            setLayout(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            setDimAmount(0.42f)
        }
        dialog.show()
    }

    private fun platformLabel(platform: String): String = when (platform.lowercase()) {
        "windows" -> "Windows"
        "macos" -> "macOS"
        "linux" -> "Linux"
        "android" -> "Android"
        "ios" -> "iOS"
        else -> platform
    }

    private fun dp(value: Int): Int {
        return TypedValue.applyDimension(
            TypedValue.COMPLEX_UNIT_DIP,
            value.toFloat(),
            resources.displayMetrics
        ).toInt()
    }

    protected fun finishSilently() {
        finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }
}
