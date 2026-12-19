package com.airclip.airclip

import android.app.Activity
import android.app.KeyguardManager
import android.content.ClipboardManager
import android.net.Uri
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.widget.Toast

/**
 * Translucent Activity launched by Home Screen pinned shortcuts
 * or launcher App Shortcuts:
 *  - ACTION_SHORTCUT_PULL_CLIPBOARD: pull from the chosen device
 *  - ACTION_SHORTCUT_PUSH_CLIPBOARD: push current phone clipboard (text or image URI) to PC
 *
 * Waits for `onWindowFocusChanged(true)` (required on Android 10+ to access clipboard),
 * snapshots before opening any dialog and never wakes Flutter.
 */
class ClipboardQuickSyncActivity : NativeTargetActivity() {
    private var started = false
    private var resumed = false
    private var pendingPull: (() -> Unit)? = null
    @Volatile private var pullActive = false
    private val mainHandler = Handler(Looper.getMainLooper())
    private val focusTimeout = Runnable {
        if (!started && !isFinishing) abort(PullReply.FOCUS)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (restoredSend) started = true
        if (!isFinishing && !started) mainHandler.postDelayed(focusTimeout, 1500L)
    }

    override fun onResume() {
        super.onResume()
        resumed = true
        if (hasWindowFocus()) dispatchNow()
    }

    override fun onPause() {
        resumed = false
        pullActive = false
        pendingPull = null
        super.onPause()
        if (!isFinishing && (intent?.action != ACTION_SHORTCUT_PUSH_CLIPBOARD || !started)) finishSilently()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus) pullActive = false else {
            dispatchNow()
            launchPendingPull()
        }
    }

    private fun launchPendingPull() {
        val pending = pendingPull ?: return
        if (!hasWindowFocus() || !resumed || isFinishing || isDestroyed) return
        pendingPull = null
        pending()
    }

    private var pullPicker: android.app.AlertDialog? = null

    private fun startPull(choices: TargetChoices) {
        if (!choices.config.isConfigured || choices.devices.isEmpty()) return abort("请先打开 AirClip 配对或刷新设备")
        val direct = choices.pullSource()
        if (direct != null) {
            val blocked = choices.config.pullRestriction(direct)
            if (blocked == null) return pull(choices, direct.deviceId, automatic = true)
            if (choices.devices.size == 1) return abort(blocked)
        }
        if (choices.devices.any { it.online || it.lanReachable }) return pickPull(choices)
        val prefs = AirClipPrefs(applicationContext)
        Thread({
            val message = runCatching { PullPreflight.checkList(prefs, choices) }.getOrDefault(PullPreflight.UNKNOWN)
            mainHandler.post {
                if (!resumed || isFinishing || isDestroyed) return@post
                if (message.isNotEmpty()) abort(message) else pickPull(choices)
            }
        }, "AirClip-CheckSources").start()
    }

    private fun pickPull(original: TargetChoices, reason: String? = null) {
        val prefs = AirClipPrefs(this)
        val choices = prefs.targetChoices()
        if (!hasWindowFocus() || !screenUnlocked()) return abort(PullReply.FOCUS)
        if (choices.config.connectionEpoch != original.config.connectionEpoch ||
            choices.config.deviceRevision != original.config.deviceRevision) return abort(LivePullRequest.REVOKED)
        if (choices.devices.none { it.online || it.lanReachable }) return abort(reason ?: PullPreflight.NONE)
        pullPicker = shortcutPullPicker(choices, reason, { finishSilently() }) { peer, remember ->
            pendingPull = { pull(choices, peer.deviceId, remember = remember) }
            mainHandler.post { launchPendingPull() }
        }.also { it.show() }
    }

    private fun pull(choices: TargetChoices, id: String, automatic: Boolean = false, remember: Boolean = false) {
        val choice = choices.resolve(id) ?: return abort(LivePullRequest.REVOKED)
        val prefs = AirClipPrefs(this)
        val current = prefs.targetChoices()
        if (!current.accepts(choice) || automatic && current.pullSource()?.deviceId != id) return abort(LivePullRequest.REVOKED)
        current.config.pullRestriction(current.devices.single { it.deviceId == id })?.let { return abort(it) }
        if (!screenUnlocked()) return abort(PullReply.FOCUS)
        pullActive = true
        val watch = PullClipboardWatch.begin(this) { pullActive } ?: return abort(PullReply.FOCUS)
        val app = applicationContext
        Thread({
            val result = try {
                watch.use {
                    if (remember && !prefs.savePullSource(choice, true)) {
                        return@use ClipboardActionOutcome(false, "pull", "error", message = "默认拉取来源未保存，请刷新后重试")
                    }
                    ForegroundReceiverManager.onSendStarted(app)
                    try {
                        AirClipClipboardSync.pullFromDevice(app, prefs, choice, choices.config,
                            watch.request, postNotification = true)
                    } finally {
                        ForegroundReceiverManager.onSendFinished()
                    }
                }
            } catch (_: Exception) { ClipboardActionOutcome(false, "pull", "error", message = "拉取未确认，请查看收件记录") }
            mainHandler.post {
                if (!resumed || isDestroyed || isFinishing) return@post
                if (automatic && id == choices.defaultPullSourceId && result.kind == PullPreflight.UNREACHABLE &&
                    prefs.targetChoices().devices.any { it.deviceId != id && (it.online || it.lanReachable) }) {
                    pickPull(choices, result.message)
                } else abort(result.message)
            }
        }, "AirClip-ShortcutPull").start()
    }

    private fun dispatchNow() {
        if (!resumed || started || isFinishing || isDestroyed) return
        started = true
        mainHandler.removeCallbacks(focusTimeout)
        if (!hasWindowFocus() || !screenUnlocked()) return abort(PullReply.FOCUS)
        val choices = AirClipPrefs(this).targetChoices()
        when (intent?.action) {
            ACTION_SHORTCUT_PUSH_CLIPBOARD -> {
                if (!choices.config.isConfigured || choices.devices.isEmpty()) return abort("请先打开 AirClip 配对或刷新设备")
                val clip = captureSendClip(choices.config.token) ?: return abort("剪贴板为空、受保护或不可读，请重新复制文本或单张图片")
                chooseTarget(choices, "发送手机剪贴板到目标设备") { target ->
                    check(resumed && screenUnlocked())
                    UploadForegroundService.startForClipboardPush(this, clip.text, clip.uri, target)
                }
            }
            ACTION_SHORTCUT_PULL_CLIPBOARD -> startPull(choices)
            else -> finishSilently()
        }
    }

    private fun abort(message: String) {
        Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
        finishSilently()
    }

    override fun onDestroy() {
        pullPicker?.dismiss()
        mainHandler.removeCallbacks(focusTimeout)
        super.onDestroy()
    }

    companion object {
        const val ACTION_SHORTCUT_PULL_CLIPBOARD = "com.airclip.ACTION_SHORTCUT_PULL_CLIPBOARD"
        const val ACTION_SHORTCUT_PUSH_CLIPBOARD = "com.airclip.ACTION_SHORTCUT_PUSH_CLIPBOARD"
    }
}

internal class SendClip(val text: String?, val uri: Uri?)

private fun Activity.screenUnlocked(): Boolean {
    val lock = getSystemService(KeyguardManager::class.java) ?: return false
    return !lock.isDeviceLocked && !lock.isKeyguardLocked && getSystemService(PowerManager::class.java)?.isInteractive == true
}

internal fun Activity.captureSendClip(token: String): SendClip? = runCatching {
    fun focused() = hasWindowFocus() && !isFinishing && !isDestroyed && screenUnlocked()
    val manager = getSystemService(ClipboardManager::class.java) ?: return null
    val sensitive = "android.content.extra.IS_SENSITIVE"
    if (!focused() || manager.primaryClipDescription?.extras?.getBoolean(sensitive) == true || !focused()) return null
    val clip = manager.primaryClip ?: return null
    if (clip.itemCount != 1 || clip.description.extras?.getBoolean(sensitive) == true || !focused()) return null
    val item = clip.getItemAt(0)
    if (item.intent != null) return null
    val uri = item.uri
    if (uri != null) {
        if (uri.scheme != "content" || uri.authority.isNullOrBlank() || !clip.description.hasMimeType("image/*") ||
            item.text != null || item.htmlText != null) return null
        SendClip(null, uri)
    } else {
        val text = item.text?.toString() ?: return null
        if (!clip.description.hasMimeType("text/plain") && !clip.description.hasMimeType("text/html")) return null
        if (!sendableClipText(text, token) || !focused()) return null
        SendClip(text, null)
    }
}.getOrNull()

internal fun sendableClipText(text: String, token: String): Boolean =
    text.isNotBlank() && PullReply.text(text, token).kind == "text"
