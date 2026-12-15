package com.airclip.airclip

import android.Manifest
import android.app.Activity
import android.content.BroadcastReceiver
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.core.content.pm.ShortcutInfoCompat
import androidx.core.content.pm.ShortcutManagerCompat
import androidx.core.graphics.drawable.IconCompat
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.EventChannel
import io.flutter.plugin.common.MethodChannel
import java.util.concurrent.Executors

class MainActivity : FlutterActivity() {

    private lateinit var prefs: AirClipPrefs
    private val ioExecutor = Executors.newCachedThreadPool()
    private val mainHandler = Handler(Looper.getMainLooper())

    private var eventSink: EventChannel.EventSink? = null
    private var historyReceiver: BroadcastReceiver? = null
    private var pendingPairingUri: String? = null
    private var pendingPickerResult: MethodChannel.Result? = null
    private var pendingPickerTargetId: String? = null
    private var pendingNotifResult: MethodChannel.Result? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        prefs = AirClipPrefs(this)
        AirClipPrefs.applyExcludeFromRecents(this, prefs.isExcludeFromRecents())
        capturePairingDeepLink(intent)
    }

    override fun onStart() {
        super.onStart()
        ForegroundReceiverManager.onAppForeground(this)
    }

    override fun onResume() {
        super.onResume()
        AirClipPrefs.applyExcludeFromRecents(this, prefs.isExcludeFromRecents())
        ForegroundReceiverManager.onAppForeground(this)
    }

    override fun onStop() {
        ForegroundReceiverManager.onAppBackground()
        super.onStop()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        capturePairingDeepLink(intent)
    }

    private fun capturePairingDeepLink(intent: Intent?) {
        val data = intent?.dataString ?: return
        if (data.startsWith("airclip://pair", ignoreCase = true)) {
            pendingPairingUri = data
            mainHandler.post {
                eventSink?.success(mapOf("type" to "pairing_uri", "uri" to data))
            }
        }
    }

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        if (!::prefs.isInitialized) {
            prefs = AirClipPrefs(this)
        }

        MethodChannel(flutterEngine.dartExecutor.binaryMessenger, METHOD_CHANNEL)
            .setMethodCallHandler { call, result ->
                when (call.method) {
                    "getConfig" -> {
                        result.success(prefs.loadConfig().toMap())
                    }
                    "saveConfig" -> {
                        @Suppress("UNCHECKED_CAST")
                        val map = call.arguments as? Map<String, Any?> ?: emptyMap()
                        val updated = prefs.saveConfig(map)
                        if (map.containsKey("exclude_from_recents")) {
                            AirClipPrefs.applyExcludeFromRecents(this, updated.excludeFromRecents)
                        }
                        if (map.containsKey("server_url") || map.containsKey("token") || map.containsKey("device_name")) {
                            ForegroundReceiverManager.onConfigUpdated(this)
                        }
                        result.success(updated.toMap())
                    }
                    "parseAndApplyPairingUri" -> {
                        val rawUri = call.argument<String>("uri").orEmpty()
                        val parsed = PairingPayload.parse(rawUri)
                        if (parsed == null) {
                            result.success(mapOf("ok" to false, "error" to "无效的配对二维码链接（需以 airclip://pair 开头并包含 token）"))
                        } else {
                            val updated = prefs.applyPairing(parsed)
                            ForegroundReceiverManager.onConfigUpdated(this)
                            result.success(
                                mapOf(
                                    "ok" to true,
                                    "config" to updated.toMap(),
                                    "devices" to prefs.getRemoteDevices().map { it.toMap() },
                                    "paired_target_name" to parsed.targetName
                                )
                            )
                        }
                    }
                    "setExcludeFromRecents" -> {
                        val enabled = call.argument<Boolean>("enabled") ?: false
                        prefs.setExcludeFromRecents(enabled)
                        AirClipPrefs.applyExcludeFromRecents(this, enabled)
                        result.success(enabled)
                    }
                    "getCachedDevices" -> {
                        result.success(prefs.getRemoteDevices().map { it.toMap() })
                    }
                    "probeAndRefreshDevices" -> {
                        ioExecutor.execute {
                            val summary = AirClipNet.probeAndRefreshAll(prefs)
                            mainHandler.post {
                                result.success(summary.toMap())
                            }
                        }
                    }
                    "getHistory" -> {
                        result.success(prefs.getHistory().map { it.toMap() })
                    }
                    "clearHistory" -> {
                        prefs.clearHistory()
                        result.success(true)
                    }
                    "sendText" -> {
                        val text = call.argument<String>("text").orEmpty()
                        val targetId = call.argument<String>("target_device_id")
                        val syncSource = call.argument<String>("sync_source")?.trim().orEmpty().ifBlank { "share" }
                        if (text.isBlank()) {
                            result.success(mapOf("ok" to false, "error" to "文本内容为空"))
                        } else {
                            UploadForegroundService.startForText(this, text, targetId, syncSource)
                            result.success(mapOf("ok" to true))
                        }
                    }
                    "getReceiverState" -> {
                        result.success(ForegroundReceiverManager.currentState.toMap())
                    }
                    "pullClipboardFromPc" -> {
                        val targetId = call.argument<String>("target_device_id")
                        ioExecutor.execute {
                            val outcome = AirClipClipboardSync.pullFromComputer(
                                context = applicationContext,
                                prefs = prefs,
                                preferredTargetId = targetId,
                                postNotification = false
                            )
                            mainHandler.post {
                                result.success(outcome.toMap())
                            }
                        }
                    }
                    "pushClipboardToPc" -> {
                        val suppliedText = call.argument<String>("text")
                        val targetId = call.argument<String>("target_device_id")
                        val (nativeText, nativeUri) = readNativeClipboardItem()
                        val finalText = suppliedText?.takeIf { it.isNotEmpty() } ?: nativeText
                        ioExecutor.execute {
                            val outcome = AirClipClipboardSync.pushToComputer(
                                context = applicationContext,
                                prefs = prefs,
                                localClipboardText = finalText,
                                localClipboardUri = nativeUri,
                                preferredTargetId = targetId
                            )
                            mainHandler.post {
                                result.success(outcome.toMap())
                            }
                        }
                    }
                    "isPinShortcutSupported" -> {
                        result.success(ShortcutManagerCompat.isRequestPinShortcutSupported(this))
                    }
                    "pinClipboardShortcut" -> {
                        val mode = call.argument<String>("mode")?.trim().orEmpty()
                        result.success(requestPinClipboardShortcut(mode))
                    }
                    "getServerConfig" -> {
                        ioExecutor.execute {
                            val cfg = prefs.loadConfig()
                            val res = AirClipNet.getServerConfig(cfg.normalizedServerUrl(), cfg.token)
                            mainHandler.post { result.success(res.toMap()) }
                        }
                    }
                    "updateServerConfig" -> {
                        val maxMb = (call.argument<Number>("max_offline_mb"))?.toLong() ?: 50L
                        ioExecutor.execute {
                            val cfg = prefs.loadConfig()
                            val res = AirClipNet.updateServerConfig(cfg.normalizedServerUrl(), cfg.token, maxMb)
                            mainHandler.post { result.success(res.toMap()) }
                        }
                    }
                    "pullPendingItems" -> {
                        ioExecutor.execute {
                            val summary = AirClipNet.pullPendingItems(applicationContext, prefs, postNotification = true)
                            mainHandler.post {
                                result.success(summary.toMap())
                            }
                        }
                    }
                    "copyToClipboard" -> {
                        val text = call.argument<String>("text").orEmpty()
                        if (text.isEmpty()) {
                            result.success(false)
                        } else {
                            EchoGuard.recordRemoteClipboard(text, prefs = prefs)
                            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                            cm?.setPrimaryClip(ClipData.newPlainText("AirClip", text))
                            result.success(true)
                        }
                    }
                    "openUri" -> {
                        val rawUri = call.argument<String>("uri").orEmpty().trim()
                        val mimeType = call.argument<String>("mime_type")?.trim().orEmpty()
                        if (rawUri.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "文件路径为空"))
                        } else {
                            val opened = openSavedUri(rawUri, mimeType)
                            result.success(opened)
                        }
                    }
                    "sendUris" -> {
                        val rawUris = call.argument<List<String>>("uris").orEmpty()
                        val targetId = call.argument<String>("target_device_id")
                        val uris = rawUris.mapNotNull { runCatching { Uri.parse(it) }.getOrNull() }
                        if (uris.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "未选择有效文件"))
                        } else {
                            UploadForegroundService.startForUris(this, uris, targetId)
                            result.success(mapOf("ok" to true, "count" to uris.size))
                        }
                    }
                    "pickMediaAndSend" -> {
                        val targetId = call.argument<String>("target_device_id")
                        launchDocumentPicker(
                            mimeType = "*/*",
                            extraMimeTypes = arrayOf("image/*", "video/*"),
                            targetId = targetId,
                            result = result
                        )
                    }
                    "pickFilesAndSend" -> {
                        val targetId = call.argument<String>("target_device_id")
                        launchDocumentPicker(
                            mimeType = "*/*",
                            extraMimeTypes = null,
                            targetId = targetId,
                            result = result
                        )
                    }
                    "hasNotificationPermission" -> {
                        result.success(hasNotifPermission())
                    }
                    "requestNotificationPermission" -> {
                        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU || hasNotifPermission()) {
                            result.success(true)
                        } else {
                            pendingNotifResult?.success(false)
                            pendingNotifResult = result
                            ActivityCompat.requestPermissions(
                                this,
                                arrayOf(Manifest.permission.POST_NOTIFICATIONS),
                                REQ_NOTIF_PERMISSION
                            )
                        }
                    }
                    "consumePendingPairingUri" -> {
                        val uri = pendingPairingUri
                        pendingPairingUri = null
                        result.success(uri)
                    }
                    else -> result.notImplemented()
                }
            }

        EventChannel(flutterEngine.dartExecutor.binaryMessenger, EVENT_CHANNEL)
            .setStreamHandler(object : EventChannel.StreamHandler {
                override fun onListen(arguments: Any?, events: EventChannel.EventSink?) {
                    eventSink = events
                    registerHistoryBroadcastReceiver()
                }

                override fun onCancel(arguments: Any?) {
                    unregisterHistoryBroadcastReceiver()
                    eventSink = null
                }
            })
    }

    private fun launchDocumentPicker(
        mimeType: String,
        extraMimeTypes: Array<String>?,
        targetId: String?,
        result: MethodChannel.Result
    ) {
        pendingPickerResult?.success(mapOf("ok" to false, "cancelled" to true))
        pendingPickerResult = result
        pendingPickerTargetId = targetId

        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
            addCategory(Intent.CATEGORY_OPENABLE)
            type = mimeType
            putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true)
            if (!extraMimeTypes.isNullOrEmpty()) {
                putExtra(Intent.EXTRA_MIME_TYPES, extraMimeTypes)
            }
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        @Suppress("DEPRECATION")
        startActivityForResult(intent, REQ_PICK_DOCUMENTS)
    }

    @Suppress("DEPRECATION")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == REQ_PICK_DOCUMENTS) {
            val cb = pendingPickerResult
            val targetId = pendingPickerTargetId
            pendingPickerResult = null
            pendingPickerTargetId = null

            if (resultCode != Activity.RESULT_OK || data == null) {
                cb?.success(mapOf("ok" to false, "cancelled" to true))
                return
            }

            val uris = LinkedHashSet<Uri>()
            data.data?.let { uris.add(it) }
            data.clipData?.let { clip ->
                for (i in 0 until clip.itemCount) {
                    clip.getItemAt(i)?.uri?.let { uris.add(it) }
                }
            }

            if (uris.isEmpty()) {
                cb?.success(mapOf("ok" to false, "cancelled" to true))
                return
            }

            UploadForegroundService.startForUris(this, uris.toList(), targetId)
            cb?.success(mapOf("ok" to true, "count" to uris.size))
        }
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_NOTIF_PERMISSION) {
            val granted = grantResults.isNotEmpty() && grantResults[0] == PackageManager.PERMISSION_GRANTED
            pendingNotifResult?.success(granted)
            pendingNotifResult = null
        }
    }

    private fun hasNotifPermission(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return true
        return ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.POST_NOTIFICATIONS
        ) == PackageManager.PERMISSION_GRANTED
    }

    private fun requestPinClipboardShortcut(mode: String): Map<String, Any?> {
        if (!ShortcutManagerCompat.isRequestPinShortcutSupported(this)) {
            return mapOf("ok" to false, "error" to "当前桌面启动器不支持固定快捷方式，请长按桌面 AirClip 图标使用")
        }
        val isPush = mode.equals("push", ignoreCase = true)
        val id = if (isPush) "pin_push_phone_clipboard" else "pin_pull_pc_clipboard"
        val label = if (isPush) "发手机剪贴板" else "取电脑剪贴板"
        val iconRes = if (isPush) R.drawable.ic_shortcut_push_clip else R.drawable.ic_shortcut_pull_clip
        val action = if (isPush) {
            ClipboardQuickSyncActivity.ACTION_SHORTCUT_PUSH_CLIPBOARD
        } else {
            ClipboardQuickSyncActivity.ACTION_SHORTCUT_PULL_CLIPBOARD
        }
        val shortcutIntent = Intent(this, ClipboardQuickSyncActivity::class.java).apply {
            this.action = action
        }
        val info = ShortcutInfoCompat.Builder(this, id)
            .setShortLabel(label)
            .setLongLabel(if (isPush) "将手机剪贴板发给电脑" else "从电脑拉取最新剪贴板")
            .setIcon(IconCompat.createWithResource(this, iconRes))
            .setIntent(shortcutIntent)
            .build()
        return try {
            val ok = ShortcutManagerCompat.requestPinShortcut(this, info, null)
            mapOf("ok" to ok, "label" to label)
        } catch (e: Exception) {
            mapOf("ok" to false, "error" to (e.message ?: "添加桌面快捷方式失败"))
        }
    }

    private fun readNativeClipboardItem(): Pair<String?, Uri?> {
        return try {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return Pair(null, null)
            val clip = cm.primaryClip ?: return Pair(null, null)
            if (clip.itemCount <= 0) return Pair(null, null)
            val item = clip.getItemAt(0) ?: return Pair(null, null)
            val uri = item.uri
            val text = item.coerceToText(this)?.toString()
            Pair(text, uri)
        } catch (_: Exception) {
            Pair(null, null)
        }
    }

    private fun openSavedUri(rawUri: String, mimeType: String): Map<String, Any?> {
        return try {
            val uri = Uri.parse(rawUri)
            val resolvedMime = mimeType.ifBlank {
                runCatching { contentResolver.getType(uri) }.getOrNull().orEmpty().ifBlank { "*/*" }
            }
            val intent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(uri, resolvedMime)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            try {
                startActivity(intent)
                mapOf("ok" to true)
            } catch (_: Exception) {
                val fallback = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, "*/*")
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(fallback)
                mapOf("ok" to true)
            }
        } catch (e: Exception) {
            mapOf("ok" to false, "error" to (e.message ?: "无法打开该文件，可能已被移动或删除"))
        }
    }

    private fun registerHistoryBroadcastReceiver() {
        if (historyReceiver != null) return
        val receiver = object : BroadcastReceiver() {
            override fun onReceive(context: Context?, intent: Intent?) {
                when (intent?.action) {
                    UploadForegroundService.ACTION_HISTORY_UPDATED -> {
                        mainHandler.post {
                            eventSink?.success(mapOf("type" to "history_updated"))
                        }
                    }
                    ForegroundReceiverManager.ACTION_RECEIVER_STATE_CHANGED -> {
                        mainHandler.post {
                            eventSink?.success(
                                mapOf(
                                    "type" to "receiver_state_changed",
                                    "state" to ForegroundReceiverManager.currentState.toMap()
                                )
                            )
                        }
                    }
                }
            }
        }
        historyReceiver = receiver
        val filter = IntentFilter().apply {
            addAction(UploadForegroundService.ACTION_HISTORY_UPDATED)
            addAction(ForegroundReceiverManager.ACTION_RECEIVER_STATE_CHANGED)
        }
        ContextCompat.registerReceiver(this, receiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
    }

    private fun unregisterHistoryBroadcastReceiver() {
        historyReceiver?.let {
            try {
                unregisterReceiver(it)
            } catch (_: Exception) {
            }
        }
        historyReceiver = null
    }

    override fun onDestroy() {
        unregisterHistoryBroadcastReceiver()
        ioExecutor.shutdownNow()
        super.onDestroy()
    }

    companion object {
        private const val METHOD_CHANNEL = "com.airclip/native"
        private const val EVENT_CHANNEL = "com.airclip/events"
        private const val REQ_PICK_DOCUMENTS = 9101
        private const val REQ_NOTIF_PERMISSION = 9102
    }
}
