package com.airclip.airclip

import android.app.Activity
import android.app.Dialog
import android.content.Context
import android.content.res.Configuration
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.graphics.drawable.ColorDrawable
import android.graphics.drawable.GradientDrawable
import android.view.Gravity
import android.view.View
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.view.Window
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import kotlin.math.roundToInt

internal fun sendExplanation(offer: SendGate.Offer?, message: String): String {
    if (offer == null) return message
    val online = when (offer.routes and (DIRECT or RELAY)) {
        DIRECT -> "仅使用公网 P2P 直连。"
        RELAY -> "通过公网在线中转。"
        else -> "优先 P2P，连接失败可在线中转。"
    }
    val lan = offer.routes and LAN != 0
    return when (offer.option) {
        SendOption.ONLINE -> {
            val why = if (lan) "正在等局域网，可改用公网。" else "设备在线，可使用公网。"
            "$why\n$online\n仅限本批，不会离线暂存。"
        }
        SendOption.STORAGE -> {
            val why = message.ifBlank { "设备离线" }
            val first = if (lan) "首选局域网。" else ""
            "$why\n离线时仅本批暂存到服务器，待领取。\n上线则直接送达。$first$online"
        }
        else -> message
    }
}

internal fun sendConfirmation(host: Activity, op: SendPrompt.Operation, state: SendGate.View,
                              cancel: () -> Unit, confirm: () -> Unit): Dialog {
    val primary = when (state.offer?.option) {
        SendOption.ONLINE -> "使用公网"
        SendOption.STORAGE -> "公网暂存"
        else -> null
    }
    val card = ConfirmationCard(op.mobile, "发给${op.name}", op.summary,
        sendExplanation(state.offer, state.message), primary, cancel, confirm)
    return confirmationDialog(host, op.config.themeMode, listOf(card))
}

internal class ConfirmationCard(
    val mobile: Boolean, val title: String, val summary: String, val message: String,
    val primary: String?, val cancel: () -> Unit, val confirm: () -> Unit
) {
    lateinit var details: TextView
    lateinit var buttons: LinearLayout
}

internal fun confirmationDialog(host: Context, themeMode: String, cards: List<ConfirmationCard>): Dialog {
    val metrics = host.resources.displayMetrics
    fun dp(n: Int) = (n * metrics.density).roundToInt()
    val dark = when (themeMode) {
        "dark" -> true
        "light" -> false
        else -> host.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK == Configuration.UI_MODE_NIGHT_YES
    }
    fun tone(night: String, day: String) = Color.parseColor(if (dark) night else day)
    val surface = tone("#1B1C23", "#FFFFFF")
    val line = tone("#353742", "#E1E3EE")
    val ink = tone("#F3F3FA", "#191B26")
    val muted = tone("#B6B8C7", "#54576B")
    val accent = tone("#B5BAFF", "#494FAF")
    fun round(color: Int, radius: Int) = GradientDrawable().apply {
        setColor(color)
        cornerRadius = dp(radius).toFloat()
    }
    fun label(value: String, sp: Float, color: Int) = TextView(host).apply {
        text = value
        textSize = sp
        setTextColor(color)
    }
    val list = LinearLayout(host).apply { orientation = LinearLayout.VERTICAL }
    for (op in cards) {
        val card = LinearLayout(host).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(18), dp(18), dp(18), dp(16))
            background = round(surface, 22).apply { setStroke(dp(1), line) }
        }
        val heading = LinearLayout(host).apply { gravity = Gravity.CENTER_VERTICAL }
        val icon = object : View(host) {
            private val pen = Paint(Paint.ANTI_ALIAS_FLAG).apply {
                color = accent
                style = Paint.Style.STROKE
                strokeWidth = 1.8f
                strokeCap = Paint.Cap.ROUND
            }
            override fun onDraw(canvas: Canvas) {
                canvas.scale(width / 44f, height / 44f)
                if (op.mobile) {
                    canvas.drawRoundRect(15f, 10f, 29f, 34f, 3f, 3f, pen)
                    canvas.drawLine(21f, 30f, 23f, 30f, pen)
                } else {
                    canvas.drawRoundRect(10f, 12f, 34f, 28f, 2f, 2f, pen)
                    canvas.drawLine(22f, 28f, 22f, 32f, pen)
                    canvas.drawLine(16f, 32f, 28f, 32f, pen)
                }
            }
        }
        icon.background = round(tone("#393D61", "#E8E9FF"), 14)
        heading.addView(icon, LinearLayout.LayoutParams(dp(44), dp(44)).apply { marginEnd = dp(12) })
        heading.addView(LinearLayout(host).apply {
            orientation = LinearLayout.VERTICAL
            addView(label(op.title, 18f, ink).apply { setTypeface(null, Typeface.BOLD) })
            addView(label(op.summary, 14f, muted))
        }, LinearLayout.LayoutParams(0, WRAP_CONTENT, 1f))
        card.addView(heading)
        card.addView(View(host).apply { setBackgroundColor(line) }, LinearLayout.LayoutParams(-1, dp(1)).apply {
            topMargin = dp(14)
            bottomMargin = dp(12)
        })
        op.details = label(op.message, 15f, ink).apply {
            setLineSpacing(dp(5).toFloat(), 1f)
        }
        card.addView(op.details)
        val actions = LinearLayout(host).apply {
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(16), 0, 0)
        }
        fun action(title: String, primary: Boolean, weight: Float, click: () -> Unit) {
            actions.addView(Button(host).apply {
                text = title
                filterTouchesWhenObscured = true
                textSize = 15f
                isAllCaps = false
                setTypeface(null, Typeface.BOLD)
                setPadding(dp(4), dp(4), dp(4), dp(4))
                minHeight = dp(48)
                background = if (primary) round(accent, 26) else ColorDrawable(Color.TRANSPARENT)
                setTextColor(if (primary) tone("#20255B", "#FFFFFF") else muted)
                if (primary) {
                    isEnabled = false
                    postDelayed({ if (isAttachedToWindow) isEnabled = true }, 300L)
                }
                setOnClickListener { if (it.isEnabled && it.hasWindowFocus()) click() }
            }, LinearLayout.LayoutParams(0, WRAP_CONTENT, weight))
        }
        action("取消", false, 2f, op.cancel)
        if (op.primary != null) action(op.primary, true, 3f, op.confirm)
        else actions.addView(Button(host).apply {
            text = "暂不可用"
            isEnabled = false
            setTextColor(muted)
            background = round(line, 26)
        }, LinearLayout.LayoutParams(0, WRAP_CONTENT, 3f))
        op.buttons = actions
        card.addView(actions)
        list.addView(card, LinearLayout.LayoutParams(-1, WRAP_CONTENT).apply {
            if (list.childCount != 0) topMargin = dp(10)
        })
    }
    return Dialog(host).apply {
        requestWindowFeature(Window.FEATURE_NO_TITLE)
        setContentView(ScrollView(host).apply { addView(list) })
        setCancelable(false)
        setCanceledOnTouchOutside(false)
        window?.apply {
            setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            setGravity(Gravity.CENTER)
            setDimAmount(0.56f)
            setLayout(minOf(dp(324), (metrics.widthPixels - dp(32)).coerceAtLeast(1)), WRAP_CONTENT)
        }
    }
}
