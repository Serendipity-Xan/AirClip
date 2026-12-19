package com.airclip.airclip

import android.app.Activity
import android.app.AlertDialog
import android.content.res.Configuration
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import java.lang.ref.WeakReference
import java.util.UUID

/** Only the initiating window may present this operation. Saved state contains no payload or grant. */
internal object SendPrompt {
    private const val STATE = "airclip.send.operation"
    private val main = Handler(Looper.getMainLooper())
    private val resumed = java.util.WeakHashMap<Activity, Boolean>()
    private var current: Operation? = null
    private var dialog: AlertDialog? = null
    private var rendered: SendGate.View? = null

    class Operation(val target: TargetChoice, val config: AirClipConfig, activity: Activity) {
        val key = UUID.randomUUID().toString()
        val gate = SendGate()
        var host = WeakReference(activity)
        var claimed = false
        @Volatile var summary = ""
    }

    // All host and dialog references are confined to the main thread.
    fun open(activity: Activity, target: TargetChoice): Operation {
        check(!activity.isDestroyed && !activity.isFinishing && current == null) { "请先完成当前发送选择" }
        val choices = AirClipPrefs(activity).targetChoices()
        check(choices.accepts(target)) { "目标已变化，请重新选择" }
        val op = Operation(target, choices.config, activity)
        current = op
        op.gate.foreground(resumed[activity] == true)
        main.postDelayed({ render(op) }, 350L)
        return op
    }

    fun claim(key: String?): Operation? {
        val op = current ?: return null
        if (key != op.key || op.claimed) return null
        op.claimed = true
        return op
    }

    fun save(activity: Activity, state: Bundle) {
        current?.takeIf { it.host.get() === activity }?.let { state.putString(STATE, it.key) }
    }

    fun restore(activity: Activity, state: Bundle?): Boolean {
        val key = state?.getString(STATE) ?: return false
        val op = current
        if (op != null && op.key == key) op.host = WeakReference(activity)
        else {
            Toast.makeText(activity, "原发送已失效，请核对记录后重新选择", Toast.LENGTH_LONG).show()
            if (activity is NativeTargetActivity) activity.finish()
        }
        return true
    }

    fun resume(activity: Activity) {
        resumed[activity] = true
        val op = current?.takeIf { it.host.get() === activity } ?: return
        op.gate.foreground(true)
        if (op.gate.wasOffered()) render(op) else main.postDelayed({ render(op) }, 350L)
    }

    fun pause(activity: Activity) {
        resumed.remove(activity)
        val op = current?.takeIf { it.host.get() === activity } ?: return
        op.gate.foreground(false)
        dismiss()
    }

    fun destroy(activity: Activity) {
        pause(activity)
        val op = current?.takeIf { it.host.get() === activity } ?: return
        op.host.clear()
        if (!activity.isChangingConfigurations) {
            op.gate.cancel()
            current = null
        }
    }

    fun update(op: Operation) { main.post { render(op) } }

    fun finish(op: Operation, message: String? = null) {
        if (Looper.myLooper() != Looper.getMainLooper()) {
            main.post { finish(op, message) }
            return
        }
        if (current !== op) return
        current = null
        op.gate.cancel()
        dismiss()
        val activity = op.host.get() ?: return
        if (!message.isNullOrBlank()) Toast.makeText(activity.applicationContext, message, Toast.LENGTH_LONG).show()
        if (activity is NativeTargetActivity && !activity.isDestroyed) activity.finish()
    }

    private fun dismiss() {
        dialog?.dismiss()
        dialog = null
        rendered = null
    }

    private fun render(op: Operation) {
        if (current !== op) return
        val host = op.host.get() ?: return
        val state = op.gate.view() ?: return
        if (host.isFinishing || host.isDestroyed || rendered == state) return
        val offer = state.offer
        val action = when (offer?.option) {
            SendOption.ONLINE -> "本批改用公网"
            SendOption.STORAGE -> "本批离线暂存"
            else -> null
        }
        val title = action ?: "AirClip"
        val detail = when (offer?.option) {
            SendOption.ONLINE -> when (offer.routes and (DIRECT or RELAY)) {
                DIRECT -> "仅本批使用公网 P2P 直连。"
                RELAY -> "仅本批使用在线中转。"
                else -> "仅本批优先 P2P 直连，连接失败可使用在线中转。"
            }
            SendOption.STORAGE -> "对方离线。本批内容会暂存到服务器，对方上线后自动下载。"
            else -> ""
        }
        val body = listOf(op.summary, detail, state.message).filter { it.isNotBlank() }.joinToString("\n\n")
        // Keep the original window during setup. Replace buttons on semantic changes so a
        // pointer-down, queued key or accessibility action can never approve the new meaning.
        if (dialog != null && (state.busy || (offer == null && op.gate.wasOffered()))) {
            rendered = state
            dialog?.setMessage(body)
            dialog?.getButton(AlertDialog.BUTTON_POSITIVE)?.isEnabled = false
            return
        }
        dismiss()
        val dark = when (op.config.themeMode) {
            "dark" -> true
            "light" -> false
            else -> host.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK == Configuration.UI_MODE_NIGHT_YES
        }
        val theme = if (dark) android.R.style.Theme_Material_Dialog_Alert else android.R.style.Theme_Material_Light_Dialog_Alert
        val builder = AlertDialog.Builder(host, theme).setTitle(title).setMessage(body).setCancelable(false)
            .setNegativeButton("取消发送", null)
        if (action != null) builder.setPositiveButton(action, null)
        else if (!op.gate.wasOffered()) builder.setView(android.widget.ProgressBar(host, null,
            android.R.attr.progressBarStyleHorizontal).apply { isIndeterminate = true })
        val window = builder.create()
        window.setCanceledOnTouchOutside(false)
        window.setOnShowListener {
            window.getButton(AlertDialog.BUTTON_NEGATIVE).setOnClickListener {
                if (dialog === window && op.gate.cancel(user = true)) finish(op, "已取消发送")
            }
            if (action != null) window.getButton(AlertDialog.BUTTON_POSITIVE).apply {
                isEnabled = false
                postDelayed({ if (dialog === window && rendered == state && !state.busy) isEnabled = true }, 300L)
                setOnClickListener {
                    if (dialog === window && isEnabled && hasWindowFocus() && op.gate.choose(state)) render(op)
                }
            }
        }
        rendered = state
        dialog = window
        window.show()
    }
}
