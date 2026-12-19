package com.airclip.airclip

import android.app.Activity
import android.app.AlertDialog
import android.widget.CheckBox
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView

internal fun Activity.shortcutPullPicker(choices: TargetChoices, reason: String?, cancel: () -> Unit,
                                         select: (DeviceInfo, Boolean) -> Unit): AlertDialog {
    val dialog = AlertDialog.Builder(this).setTitle(reason ?: "选择剪贴板来源")
        .setNegativeButton("取消") { _, _ -> cancel() }.setOnCancelListener { cancel() }.create()
    val body = LinearLayout(dialog.context).apply { orientation = LinearLayout.VERTICAL }
    val remember = CheckBox(dialog.context).apply { text = "本次选择设置为默认拉取来源" }
    body.addView(remember)
    val pad = (resources.displayMetrics.density * 16).toInt()
    val prefs = AirClipPrefs(this)
    for (peer in choices.devices) {
        val choice = choices.resolve(peer.deviceId) ?: continue
        val row = TextView(dialog.context).apply {
            setPadding(pad, pad, pad, pad)
            textSize = 16f
            setOnClickListener {
                if (!dialog.isShowing || !hasWindowFocus() || !isEnabled) return@setOnClickListener
                dialog.dismiss()
                select(peer, remember.isChecked)
            }
        }
        body.addView(row)
        fun update() {
            if (!dialog.isShowing) return
            val latest = prefs.targetChoices()
            val current = latest.devices.singleOrNull { it.deviceId == peer.deviceId }
            val blocked = if (current == null || !latest.accepts(choice)) LivePullRequest.REVOKED
                else latest.config.pullRestriction(current)
            val status = if (current?.online == true || current?.lanReachable == true) "在线" else "离线"
            val label = if (latest.defaultPullSourceId == peer.deviceId) " · 默认拉取来源" else ""
            row.text = "${peer.name} · ${blocked ?: status}$label\nID：${peer.deviceId}"
            row.isEnabled = blocked == null
            row.alpha = if (row.isEnabled) 1f else 0.55f
            row.postDelayed({ update() }, 2000L)
        }
        row.post { update() }
    }
    dialog.setView(ScrollView(dialog.context).apply { addView(body) })
    return dialog
}
