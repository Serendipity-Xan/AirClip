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
import android.os.Build
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.ViewGroup
import android.view.Window
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast

/**
 * Pure native Kotlin Share Receiver Activity.
 * Does NOT boot the Flutter engine — zero screen flash and minimal battery impact.
 */
class ShareReceiverActivity : Activity() {

    private sealed class SharePayload {
        data class Text(val text: String) : SharePayload()
        data class Uris(val uris: List<Uri>) : SharePayload()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        val payload = extractPayload(intent)
        if (payload == null) {
            Toast.makeText(this, "未获取到可分享的内容", Toast.LENGTH_SHORT).show()
            finishSilently()
            return
        }

        val prefs = AirClipPrefs(this)
        val config = prefs.loadConfig()
        if (!config.isConfigured) {
            Toast.makeText(this, "请先打开 AirClip 完成配对配置", Toast.LENGTH_LONG).show()
            finishSilently()
            return
        }

        val remoteDevices = prefs.getRemoteDevices()

        // 0 or 1 remote device (<= 2 total devices): dispatch immediately with zero UI flash!
        if (remoteDevices.isEmpty()) {
            dispatchPayload(payload, null)
            Toast.makeText(this, "AirClip 正在后台发送...", Toast.LENGTH_SHORT).show()
            finishSilently()
            return
        }

        if (remoteDevices.size == 1 && (config.defaultTargetId.isBlank() ||
                config.defaultTargetId == remoteDevices[0].deviceId)) {
            val target = remoteDevices[0]
            dispatchPayload(payload, target.deviceId)
            Toast.makeText(this, "AirClip 正在发送到 ${target.name}", Toast.LENGTH_SHORT).show()
            finishSilently()
            return
        }

        // >= 2 remote devices (>= 3 total devices): respect defaultTarget + askWhenMultiple
        val defaultDevice = remoteDevices.firstOrNull { it.deviceId == config.defaultTargetId }
        if (!config.askWhenMultiple && defaultDevice != null) {
            dispatchPayload(payload, defaultDevice.deviceId)
            Toast.makeText(this, "AirClip 正在发送到 ${defaultDevice.name}", Toast.LENGTH_SHORT).show()
            finishSilently()
            return
        }

        showNativeTargetPicker(config, remoteDevices, payload)
    }

    private fun extractPayload(intent: Intent?): SharePayload? {
        if (intent == null) return null
        return when (intent.action) {
            Intent.ACTION_SEND -> {
                val uri: Uri? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableExtra(Intent.EXTRA_STREAM)
                } ?: intent.clipData?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.uri

                if (uri != null) {
                    SharePayload.Uris(listOf(uri))
                } else {
                    val text = intent.getStringExtra(Intent.EXTRA_TEXT)
                        ?: intent.getCharSequenceExtra(Intent.EXTRA_TEXT)?.toString()
                        ?: intent.clipData?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(this)?.toString()
                    if (!text.isNullOrBlank()) SharePayload.Text(text) else null
                }
            }
            Intent.ACTION_SEND_MULTIPLE -> {
                val uris = LinkedHashSet<Uri>()
                val extraUris: ArrayList<Uri>? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)
                }
                if (extraUris != null) uris.addAll(extraUris)
                intent.clipData?.let { clip ->
                    for (i in 0 until clip.itemCount) {
                        clip.getItemAt(i)?.uri?.let { uris.add(it) }
                    }
                }
                if (uris.isNotEmpty()) SharePayload.Uris(uris.toList()) else null
            }
            else -> null
        }
    }

    private fun dispatchPayload(payload: SharePayload, targetDeviceId: String?) {
        when (payload) {
            is SharePayload.Text -> UploadForegroundService.startForText(this, payload.text, targetDeviceId)
            is SharePayload.Uris -> UploadForegroundService.startForUris(this, payload.uris, targetDeviceId)
        }
    }

    private fun showNativeTargetPicker(
        config: AirClipConfig,
        devices: List<DeviceInfo>,
        payload: SharePayload
    ) {
        val isDark = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES
        val surfaceBg = if (isDark) Color.parseColor("#1B1D24") else Color.parseColor("#F8F9FC")
        val cardBg = if (isDark) Color.parseColor("#252833") else Color.parseColor("#FFFFFF")
        val borderStroke = if (isDark) Color.parseColor("#353947") else Color.parseColor("#E3E6EE")
        val titleColor = if (isDark) Color.parseColor("#F1F3F9") else Color.parseColor("#181A20")
        val subColor = if (isDark) Color.parseColor("#9DA4B4") else Color.parseColor("#646B7A")
        val accentColor = config.seedColor

        val dialog = Dialog(this)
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

        val payloadLabel = when (payload) {
            is SharePayload.Text -> "发送文本到目标设备"
            is SharePayload.Uris -> if (payload.uris.size == 1) "发送 1 个文件到目标设备" else "发送 ${payload.uris.size} 个文件到目标设备"
        }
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

        val sortedDevices = devices.sortedWith(
            compareByDescending<DeviceInfo> { it.deviceId == config.defaultTargetId }
                .thenByDescending { it.lanReachable }
                .thenByDescending { it.online }
        )

        for (device in sortedDevices) {
            val isDefault = device.deviceId == config.defaultTargetId
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(16), dp(14), dp(16), dp(14))
                background = GradientDrawable().apply {
                    setColor(cardBg)
                    cornerRadius = dp(18).toFloat()
                    setStroke(dp(1), if (isDefault) accentColor else borderStroke)
                }
                layoutParams = LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT
                ).apply {
                    bottomMargin = dp(10)
                }
                setOnClickListener {
                    dialog.dismiss()
                    dispatchPayload(payload, device.deviceId)
                    Toast.makeText(this@ShareReceiverActivity, "AirClip 正在发送到 ${device.name}", Toast.LENGTH_SHORT).show()
                    finishSilently()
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
                text = if (isDefault) "${device.name} · 默认" else device.name
                setTextColor(titleColor)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
                setTypeface(null, Typeface.BOLD)
            }
            val metaText = buildString {
                append(platformLabel(device.platform))
                append(" · ")
                when {
                    device.lanReachable -> append("局域网直连 ${device.lanLatencyMs}ms")
                    device.online -> append("公网在线")
                    else -> append("离线 · 等待 15 秒，点通知查看选项")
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
                text = "发送"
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

    private fun finishSilently() {
        finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }
}
