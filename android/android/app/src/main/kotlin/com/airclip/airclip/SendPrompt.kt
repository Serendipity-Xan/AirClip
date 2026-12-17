package com.airclip.airclip

import android.app.Activity
import android.app.AlertDialog
import android.os.Handler
import android.os.Looper
import java.lang.ref.WeakReference

/** Only the native dialog can grant permission. Opening a notification merely brings the app forward. */
internal object SendPrompt {
    private val main = Handler(Looper.getMainLooper())
    private var screen = WeakReference<Activity>(null)
    private var pending: SendWindow? = null
    private var dialog: AlertDialog? = null
    private var description = ""

    fun resume(activity: Activity) {
        screen = WeakReference(activity)
        show()
    }

    fun pause(activity: Activity) {
        if (screen.get() !== activity) return
        screen.clear()
        dialog?.dismiss()
        dialog = null
    }

    fun present(choice: SendWindow, peer: DeviceInfo, summary: String, count: Int) {
        main.post {
            if (!choice.waiting()) return@post
            pending = choice
            description = "${peer.name}（${peer.deviceId}）\n本批 $count 项 · $summary\n\n等待与原设备直连，最多 15 秒。超时不会上传。" +
                if (choice.canStore) "选择改用公网暂存后，服务器可保留本批内容供对方领取。" else "当前通道不允许公网暂存。"
            show()
        }
    }

    fun close(choice: SendWindow) {
        main.post {
            if (pending !== choice) return@post
            pending = null
            description = ""
            dialog?.dismiss()
            dialog = null
        }
    }

    private fun show() {
        val activity = screen.get() ?: return
        val choice = pending ?: return
        if (dialog != null || !choice.waiting() || activity.isFinishing || activity.isDestroyed) return
        val builder = AlertDialog.Builder(activity).setTitle("等待直连").setMessage(description)
            .setNegativeButton("取消发送") { _, _ -> choice.choose(false) }
            .setOnCancelListener { choice.choose(false) }
        if (choice.canStore) builder.setPositiveButton("改用公网暂存") { _, _ -> choice.choose(true) }
        dialog = builder.show()
    }
}
