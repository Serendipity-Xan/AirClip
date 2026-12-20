package com.airclip.airclip

import android.app.Activity
import android.app.Dialog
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
    private var dialog: Dialog? = null
    private var rendered: SendGate.View? = null

    class Operation(val target: TargetChoice, val config: AirClipConfig, activity: Activity) {
        val key = UUID.randomUUID().toString()
        val gate = SendGate()
        val openedItems = java.util.concurrent.ConcurrentHashMap.newKeySet<Int>()
        var host = WeakReference(activity)
        var claimed = false
        @Volatile var summary = ""
        @Volatile var name = target.id
        @Volatile var mobile = false
    }

    // All host and dialog references are confined to the main thread.
    fun open(activity: Activity, target: TargetChoice): Operation {
        check(!activity.isDestroyed && !activity.isFinishing && current == null) { "请先完成当前发送选择" }
        val choices = AirClipPrefs(activity).targetChoices()
        check(choices.accepts(target)) { "目标已变化，请重新选择" }
        val op = Operation(target, choices.config, activity)
        current = op
        op.gate.foreground(resumed[activity] == true)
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
        dismiss()
        if (state.busy || !op.claimed || !op.gate.wasOffered() ||
            (state.offer == null && state.message.isBlank())) return
        // Rebuild on semantic changes so an old pointer-down cannot authorize new text.
        val window = sendConfirmation(host, op, state,
            cancel = {
                if (current === op && rendered == state && op.gate.cancel(user = true)) finish(op, "已取消发送")
            },
            confirm = {
                if (current === op && rendered == state && resumed[host] == true &&
                    !host.isFinishing && !host.isDestroyed && op.gate.handoff(state)) {
                    // The service already holds the batch and all ClipData grants. Its worker
                    // alone can consume this ticket. No Activity or saved-state grant survives.
                    current = null
                    op.host.clear()
                    dismiss()
                    if (host is NativeTargetActivity) host.finish()
                }
            })
        rendered = state
        dialog = window
        window.show()
    }
}
