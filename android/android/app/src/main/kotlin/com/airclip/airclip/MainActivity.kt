package com.airclip.airclip

import android.Manifest
import android.app.Activity
import android.content.BroadcastReceiver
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
import android.provider.OpenableColumns
import android.provider.Settings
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
    private val outbox = OutgoingSelection()
    private val mainHandler = Handler(Looper.getMainLooper())

    private var eventSink: EventChannel.EventSink? = null
    private var historyReceiver: BroadcastReceiver? = null
    private var pendingPairingUri: String? = null
    private var pendingInstallPrompt: Map<String, Any?>? = null
    private var pendingPickerResult: MethodChannel.Result? = null
    private var pendingPickerTargetId: String? = null
    private var pendingNotifResult: MethodChannel.Result? = null
    private var pendingMediaPermResult: MethodChannel.Result? = null
    private var coldStartForegroundPending = true
    private val deferredForegroundStart = Runnable {
        ForegroundReceiverManager.onAppForeground(this)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        prefs = AirClipPrefs(this)
        capturePairingDeepLink(intent)
        captureNotificationOpenFile(intent)
        // Apply exclude-from-recents asynchronously so cold start never blocks on SharedPreferences/Binder IPC
        ioExecutor.execute {
            if (prefs.isExcludeFromRecents()) {
                mainHandler.post { AirClipPrefs.applyExcludeFromRecents(this, true) }
            }
        }
    }

    private var clipboardResumed = false

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        LiveClipboardReader.focus(this, clipboardResumed && hasFocus)
    }

    override fun onPause() {
        clipboardResumed = false
        LiveClipboardReader.focus(this, false)
        SendPrompt.pause(this)
        super.onPause()
    }

    override fun onResume() {
        super.onResume()
        SendPrompt.resume(this)
        clipboardResumed = true
        LiveClipboardReader.focus(this, hasWindowFocus())
        mainHandler.removeCallbacks(deferredForegroundStart)
        if (coldStartForegroundPending) {
            coldStartForegroundPending = false
            // Defer LAN/WS startup slightly so Flutter's first frame paints with zero CPU contention
            mainHandler.postDelayed(deferredForegroundStart, 180L)
        } else {
            ForegroundReceiverManager.onAppForeground(this)
        }
        ioExecutor.execute {
            if (prefs.isExcludeFromRecents()) {
                mainHandler.post { AirClipPrefs.applyExcludeFromRecents(this, true) }
            }
        }
    }

    override fun onStop() {
        mainHandler.removeCallbacks(deferredForegroundStart)
        ForegroundReceiverManager.onAppBackground()
        super.onStop()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        capturePairingDeepLink(intent)
        captureNotificationOpenFile(intent)
    }

    private fun captureNotificationOpenFile(intent: Intent?) {
        val rawUri = intent?.getStringExtra(EXTRA_OPEN_APK_URI)?.trim().orEmpty()
        if (rawUri.isEmpty()) return
        val name = intent?.getStringExtra(EXTRA_OPEN_APK_NAME)?.trim().orEmpty()
        intent?.removeExtra(EXTRA_OPEN_APK_URI)
        intent?.removeExtra(EXTRA_OPEN_APK_NAME)
        val res = openSavedUri(rawUri, APK_MIME_TYPE, name)
        if (res["needs_install_permission"] == true) {
            val payload = mapOf(
                "type" to "open_apk_needs_permission",
                "uri" to rawUri,
                "filename" to (res["filename"] ?: name.ifBlank { "安装包.apk" })
            )
            pendingInstallPrompt = payload
            mainHandler.post {
                eventSink?.success(payload)
            }
        }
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
                    "getBootstrapState" -> {
                        val notifGranted = hasNotifPermission()
                        val installPrompt = pendingInstallPrompt
                        pendingInstallPrompt = null
                        val pairingUri = pendingPairingUri
                        pendingPairingUri = null
                        ioExecutor.execute {
                            val cfgMap = prefs.loadConfig().toMap()
                            val devicesList = prefs.getRemoteDevices().map { it.toMap() }
                            val historyList = prefs.getHistory().map { it.toMap() }
                            val payload = mapOf(
                                "config" to cfgMap,
                                "devices" to devicesList,
                                "history" to historyList,
                                "has_notification_permission" to notifGranted,
                                "receiver_state" to ForegroundReceiverManager.currentState.toMap(),
                                "active_transfer_progress" to TransferProgressBus.getCurrentSnapshotMap(),
                                "pending_install_prompt" to installPrompt,
                                "pending_pairing_uri" to pairingUri
                            )
                            mainHandler.post { result.success(payload) }
                        }
                    }
                    "getConfig" -> {
                        ioExecutor.execute {
                            val cfgMap = prefs.loadConfig().toMap()
                            mainHandler.post { result.success(cfgMap) }
                        }
                    }
                    "saveConfig" -> {
                        @Suppress("UNCHECKED_CAST")
                        val map = call.arguments as? Map<String, Any?> ?: emptyMap()
                        ioExecutor.execute {
                            val updated = prefs.saveConfig(map)
                            val updatedMap = updated.toMap()
                            if (map.containsKey("exclude_from_recents")) {
                                mainHandler.post {
                                    AirClipPrefs.applyExcludeFromRecents(this, updated.excludeFromRecents)
                                }
                            }
                            if (map.containsKey("server_url") ||
                                map.containsKey("token") ||
                                map.containsKey("device_name") ||
                                map.containsKey("allow_lan") ||
                                map.containsKey("allow_vps")
                            ) {
                                ForegroundReceiverManager.onConfigUpdated(this)
                            }
                            mainHandler.post { result.success(updatedMap) }
                        }
                    }
                    "parseAndApplyPairingUri" -> {
                        val rawUri = call.argument<String>("uri").orEmpty()
                        ioExecutor.execute {
                            val parsed = PairingPayload.parse(rawUri)
                            if (parsed?.targetId?.trim()==prefs.loadConfig().deviceId) {
                                mainHandler.post {result.success(mapOf("ok" to false,"error" to "不能与本机配对"))}
                            } else if (parsed == null) {
                                mainHandler.post {
                                    result.success(mapOf("ok" to false, "error" to "无效的配对二维码链接（需以 airclip://pair 开头并包含 token）"))
                                }
                            } else {
                                val updated = prefs.applyPairing(parsed)
                                ForegroundReceiverManager.onConfigUpdated(this)
                                val resp = mapOf(
                                    "ok" to true,
                                    "config" to updated.toMap(),
                                    "devices" to prefs.getRemoteDevices().map { it.toMap() },
                                    "paired_target_name" to parsed.targetName
                                )
                                mainHandler.post { result.success(resp) }
                            }
                        }
                    }
                    "setExcludeFromRecents" -> {
                        val enabled = call.argument<Boolean>("enabled") ?: false
                        prefs.setExcludeFromRecents(enabled)
                        AirClipPrefs.applyExcludeFromRecents(this, enabled)
                        result.success(enabled)
                    }
                    "outgoing" -> {
                        val id = call.argument<String>("transfer_id")
                        val original = prefs.loadConfig()
                        ioExecutor.execute {
                            val data = runCatching { outbox.run(original, id, prefs::loadConfig) }
                            mainHandler.post {
                                if (data.isSuccess && prefs.loadConfig().connectionEpoch == original.connectionEpoch) {
                                    result.success(data.getOrThrow())
                                } else result.error("pending", "暂存列表不可用，请刷新并检查连接", null)
                            }
                        }
                    }
                    "routes" -> ioExecutor.execute {
                        try {
                            val before=prefs.loadConfig()
                            call.argument<Boolean>("disconnect")?.let {prefs.saveConfig(mapOf("disconnected" to it))}
                            call.argument<String>("id")?.let {Routes.update(prefs,it,call.argument<Int>("mask")?:0,call.argument<String>("address").orEmpty())}
                            val localChange = call.hasArgument("id") || call.hasArgument("disconnect")
                            val sync = if (localChange) null else Routes.sync(prefs)
                            val cfg=prefs.loadConfig()
                            if(cfg!=before) ForegroundReceiverManager.onConfigUpdated(this)
                            val names=prefs.managedDevices().associate {it["device_id"] to (it["alias"]?.toString()?.takeIf{a->a.isNotBlank()} ?: it["name"])}
                            val rows=(prefs.getCachedDevices().map {it.deviceId}+cfg.routes.keys).filter{it.isNotBlank()&&it!=cfg.deviceId}.distinct().associateWith {id ->
                                val r=cfg.routes[id]?:PairRoute()
                                val name = names[id] ?: "设备 …${id.takeLast(6)}"
                                val source = when (r.policy?.source) {
                                    cfg.deviceId -> "本机"
                                    id -> name
                                    else -> null
                                }
                                mapOf("name" to name, "mask" to cfg.configuredMask(id), "source" to source,
                                    "pending" to (r.edit != 0 || r.waiting == id),
                                    "conflict" to r.conflict?.mask, "address" to cfg.manual(id))
                            }
                            val response = mapOf("rows" to rows, "ok" to (localChange || sync?.ok == true),
                                "serverError" to sync?.serverError, "disconnect" to cfg.disconnected)
                            mainHandler.post { result.success(response) }
                        } catch (_: Exception) {
                            mainHandler.post { result.error("routes", "通道设置读写失败", null) }
                        }
                    }
                    "transferTasks" -> result.success(TransferTasks.snapshot())
                    "controlTransfers" -> {
                        TransferTasks.action(
                            call.argument<List<String>>("ids").orEmpty(),
                            call.argument<String>("state").orEmpty(),
                            call.argument<Boolean>("whole") == true
                        )
                        result.success(true)
                    }
                    "managedDevices" -> result.success(prefs.managedDevices())
                    "editDevice" -> {
                        prefs.editDevice(call.argument<String>("id").orEmpty(),call.argument<String>("alias").orEmpty(),call.argument<Boolean>("keep")==true)
                        AirClipReceiverSink.broadcastHistoryUpdated(this)
                        result.success(true)
                    }
                    "getCachedDevices" -> {
                        ioExecutor.execute {
                            val devices = prefs.getRemoteDevices().map { it.toMap() }
                            mainHandler.post { result.success(devices) }
                        }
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
                        ioExecutor.execute {
                            val history = prefs.getHistory().map { it.toMap() }
                            mainHandler.post { result.success(history) }
                        }
                    }
                    "clearHistory" -> {
                        ioExecutor.execute {
                            prefs.clearHistory()
                            mainHandler.post { result.success(true) }
                        }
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
                            val outcome = UploadForegroundService.queueClipboard(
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
                            val res = AirClipNet.updateServerConfig(cfg.normalizedServerUrl(), cfg.token, maxMb,ttl=call.argument<Number>("offline_ttl_seconds")?.toLong()?:0L)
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
                        result.success(AirClipReceiverSink.copyText(this, prefs, text))
                    }
                    "openUri" -> {
                        val rawUri = call.argument<String>("uri").orEmpty().trim()
                        val mimeType = call.argument<String>("mime_type")?.trim().orEmpty()
                        val filename = call.argument<String>("filename")?.trim().orEmpty()
                        if (rawUri.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "文件路径为空"))
                        } else {
                            val opened = openSavedUri(rawUri, mimeType, filename)
                            result.success(opened)
                        }
                    }
                    "canRequestPackageInstalls" -> {
                        result.success(canInstallPackages())
                    }
                    "openInstallPermissionSettings" -> {
                        result.success(openInstallPermissionSettings())
                    }
                    "consumePendingInstallPrompt" -> {
                        val prompt = pendingInstallPrompt
                        pendingInstallPrompt = null
                        result.success(prompt)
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
                    "getActiveTransferProgress" -> {
                        result.success(TransferProgressBus.getCurrentSnapshotMap())
                    }
                    "checkMediaPermission" -> {
                        result.success(AirClipMediaLibrary.checkPermission(this))
                    }
                    "requestMediaPermission" -> {
                        val current = AirClipMediaLibrary.checkPermission(this)
                        if (current["granted"] == true && current["partial"] != true) {
                            result.success(current)
                        } else {
                            pendingMediaPermResult?.success(current)
                            pendingMediaPermResult = result
                            ActivityCompat.requestPermissions(
                                this,
                                AirClipMediaLibrary.requiredPermissions(),
                                REQ_MEDIA_PERMISSION
                            )
                        }
                    }
                    "listMediaBuckets" -> {
                        val filter = call.argument<String>("filter")?.trim().orEmpty().ifBlank { "all" }
                        ioExecutor.execute {
                            val list = runCatching {
                                AirClipMediaLibrary.listBuckets(applicationContext, filter)
                            }.getOrDefault(emptyList())
                            mainHandler.post { result.success(list) }
                        }
                    }
                    "listMediaItems" -> {
                        val bucketId = call.argument<String>("bucket_id")?.trim().orEmpty()
                            .ifBlank { AirClipMediaLibrary.ALL_BUCKET_ID }
                        val filter = call.argument<String>("filter")?.trim().orEmpty().ifBlank { "all" }
                        val offset = (call.argument<Number>("offset"))?.toInt() ?: 0
                        val limit = (call.argument<Number>("limit"))?.toInt() ?: 80
                        ioExecutor.execute {
                            val list = runCatching {
                                AirClipMediaLibrary.listMediaItems(
                                    applicationContext,
                                    bucketId,
                                    filter,
                                    offset,
                                    limit
                                )
                            }.getOrDefault(emptyList())
                            mainHandler.post { result.success(list) }
                        }
                    }
                    "getMediaThumbnail" -> {
                        val id = (call.argument<Number>("id"))?.toLong() ?: 0L
                        val kind = call.argument<String>("kind")?.trim().orEmpty().ifBlank { "image" }
                        val size = (call.argument<Number>("size"))?.toInt() ?: 256
                        if (id <= 0L) {
                            result.success(null)
                        } else {
                            ioExecutor.execute {
                                val bytes = runCatching {
                                    AirClipMediaLibrary.loadThumbnailBytes(
                                        applicationContext,
                                        id,
                                        kind,
                                        size
                                    )
                                }.getOrNull()
                                mainHandler.post { result.success(bytes) }
                            }
                        }
                    }
                    "sendMediaUris" -> {
                        val rawUris = call.argument<List<String>>("uris").orEmpty()
                        val targetId = call.argument<String>("target_device_id")
                        val uris = rawUris.mapNotNull { runCatching { Uri.parse(it) }.getOrNull() }
                        if (uris.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "未选择有效媒体文件"))
                        } else {
                            UploadForegroundService.startForUris(this, uris, targetId)
                            result.success(mapOf("ok" to true, "count" to uris.size))
                        }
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
        } else if (requestCode == REQ_MEDIA_PERMISSION) {
            val status = AirClipMediaLibrary.checkPermission(this)
            pendingMediaPermResult?.success(status)
            pendingMediaPermResult = null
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

    private fun canInstallPackages(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return true
        return try {
            packageManager.canRequestPackageInstalls()
        } catch (_: Exception) {
            false
        }
    }

    private fun openInstallPermissionSettings(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return true
        val attempts = listOf(
            Intent(
                Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                Uri.parse("package:$packageName")
            ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            Intent(
                Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                Uri.parse("package:$packageName")
            ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        )
        for (intent in attempts) {
            try {
                startActivity(intent)
                return true
            } catch (_: Exception) {
            }
        }
        return false
    }

    private fun queryDisplayName(uri: Uri): String {
        return try {
            contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { cursor ->
                if (cursor.moveToFirst()) {
                    val idx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    if (idx >= 0) cursor.getString(idx).orEmpty().trim() else ""
                } else {
                    ""
                }
            }.orEmpty()
        } catch (_: Exception) {
            ""
        }
    }

    private fun openSavedUri(rawUri: String, mimeType: String, filenameHint: String = ""): Map<String, Any?> {
        return try {
            val uri = Uri.parse(rawUri)
            val queriedMime = runCatching { contentResolver.getType(uri) }.getOrNull().orEmpty().trim()
            val resolvedMime = mimeType.ifBlank { queriedMime.ifBlank { "*/*" } }
            val displayName = filenameHint.ifBlank { queryDisplayName(uri) }
            val isApk = resolvedMime.equals(APK_MIME_TYPE, ignoreCase = true) ||
                queriedMime.equals(APK_MIME_TYPE, ignoreCase = true) ||
                displayName.endsWith(".apk", ignoreCase = true) ||
                rawUri.endsWith(".apk", ignoreCase = true)

            if (isApk) {
                if (!canInstallPackages()) {
                    return mapOf(
                        "ok" to false,
                        "needs_install_permission" to true,
                        "filename" to displayName.ifBlank { "安装包.apk" },
                        "error" to "AirClip 尚未获得「安装未知应用」权限"
                    )
                }
                val installIntent = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, APK_MIME_TYPE)
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(installIntent)
                return mapOf("ok" to true)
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
                    TransferProgressBus.ACTION_TRANSFER_PROGRESS -> {
                        val snap = TransferProgressBus.getCurrentSnapshotMap()
                        if (snap != null) {
                            mainHandler.post {
                                eventSink?.success(
                                    mapOf(
                                        "type" to "transfer_progress",
                                        "progress" to snap
                                    )
                                )
                            }
                        }
                    }
                }
            }
        }
        historyReceiver = receiver
        val filter = IntentFilter().apply {
            addAction(UploadForegroundService.ACTION_HISTORY_UPDATED)
            addAction(ForegroundReceiverManager.ACTION_RECEIVER_STATE_CHANGED)
            addAction(TransferProgressBus.ACTION_TRANSFER_PROGRESS)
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
        private const val REQ_MEDIA_PERMISSION = 9103
        const val APK_MIME_TYPE = "application/vnd.android.package-archive"
        const val EXTRA_OPEN_APK_URI = "com.airclip.EXTRA_OPEN_APK_URI"
        const val EXTRA_OPEN_APK_NAME = "com.airclip.EXTRA_OPEN_APK_NAME"
    }
}
