package com.airclip.airclip

import android.app.Activity
import android.content.Intent
import android.os.Bundle
import android.view.WindowManager
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView

/** Native dialog, no Flutter task or clipboard access. Only its selected worker receives focus. */
class PendingPullActivity : Activity() {
    private var keys = emptyList<String>()
    private var selected: String? = null
    private var resumed = false
    private var started = false
    @Volatile private var live = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        setFinishOnTouchOutside(false)
        if (savedInstanceState != null) return finish()
        val key = intent.data?.lastPathSegment
        keys = when (intent.action) {
            CHOOSE -> intent.getStringArrayListExtra(CHOICES).orEmpty()
            PendingPullNotification.DETAILS -> listOfNotNull(key)
            PendingPullNotification.SEND -> {
                if (key == null) return finish()
                PendingPullNotification.hide(this, key)
                selected = key
                listOf(key)
            }
            else -> return finish()
        }
        val entries = PendingPulls.pending().filter { it.key in keys }
        if (entries.isEmpty()) {
            if (key != null) PendingPullNotification.hide(this, key)
            return finish()
        }
        val pad = (20 * resources.displayMetrics.density).toInt()
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(pad, pad, pad, pad)
        }
        fun label(value: String) = root.addView(TextView(this).apply {
            text = value
            textSize = 17f
            setPadding(0, 0, 0, pad / 2)
        })
        fun button(value: String, action: () -> Unit) = root.addView(Button(this).apply {
            text = value
            filterTouchesWhenObscured = true
            setOnClickListener { action() }
        })
        fun status(entry: PendingPullQueue.Entry) {
            root.removeAllViews()
            label("正在处理 ${entry.label} 的拉取请求…")
        }
        if (selected != null) {
            status(entries.single())
        } else {
            val chooser = intent.action == CHOOSE && keys.size > 1
            label(if (chooser) "选择一台设备发送当前剪贴板，其他请求将拒绝" else "请求拉取当前剪贴板")
            for (entry in entries) {
                label("${entry.label}（${entry.deviceId}）")
                button(if (chooser) "发送给 ${entry.label}" else "发送") {
                    selected = entry.key
                    status(entry)
                    startIfFocused()
                }
            }
            button(if (chooser) "全部拒绝" else "拒绝") {
                keys.forEach(PendingPulls::reject)
                finish()
            }
        }
        setContentView(ScrollView(this).apply { addView(root) })
    }

    override fun onResume() {
        super.onResume()
        if (isFinishing) return
        resumed = true
        PendingPulls.observe(this)
        refresh()
        startIfFocused()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) startIfFocused() else if (started) {
            live = false
            finish()
        }
    }

    private fun startIfFocused() {
        val key = selected ?: return
        if (started || !resumed || !hasWindowFocus() || isFinishing) return
        started = true
        live = true
        PendingPullNotification.hide(this, key)
        if (!PendingPulls.select(key) { live && LiveClipboardReader.unlocked(applicationContext) }) {
            live = false
            PendingPulls.reject(key)
            finish()
        }
    }

    internal fun refresh() {
        if (isFinishing || isDestroyed) return
        val key = selected
        if (started && key != null) {
            if (!PendingPulls.sending(key)) finish()
        } else if (PendingPulls.pending().none { it.key in keys }) finish()
    }

    override fun onPause() {
        live = false
        resumed = false
        selected?.let(PendingPulls::reject)
        if (isFinishing && selected == null && intent.action == CHOOSE) keys.forEach(PendingPulls::reject)
        if (!isFinishing) finish()
        super.onPause()
    }

    companion object {
        private const val CHOOSE = "com.airclip.PULL_CHOOSE"
        private const val CHOICES = "choices"

        internal fun choose(activity: Activity, choices: List<PendingPullQueue.Entry>) {
            val intent = Intent(activity, PendingPullActivity::class.java).setAction(CHOOSE)
                .putStringArrayListExtra(CHOICES, ArrayList(choices.map { it.key }))
            activity.startActivity(intent)
        }
    }
}
