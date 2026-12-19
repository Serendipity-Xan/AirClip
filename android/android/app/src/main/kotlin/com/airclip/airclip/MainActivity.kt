package com.airclip.airclip

import android.Manifest
import android.app.Activity
import android.content.BroadcastReceiver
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
    private var pendingPickerTarget: TargetChoice? = null
    private var pendingNotifResult: MethodChannel.Result? = null
    private var pendingMediaPermResult: MethodChannel.Result? = null
    private var coldStartForegroundPending = true
    private val deferredForegroundStart = Runnable {
        if (!ForegroundReceiverManager.removed) ForegroundReceiverManager.onAppForeground(this)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        prefs = AirClipPrefs(this)
        openForPull = savedInstanceState == null && launcherOpen(intent)
        SendPrompt.restore(this, savedInstanceState)
        capturePairingDeepLink(intent)
        captureNotificationOpenFile(intent)
        // Apply exclude-from-recents asynchronously so cold start never blocks on SharedPreferences/Binder IPC
        ioExecutor.execute {
            if (prefs.isExcludeFromRecents()) {
                mainHandler.post { AirClipPrefs.applyExcludeFromRecents(this, true) }
            }
        }
    }

    private var mainResumed = false
    private var openForPull = false
    private var userLeft = false

    private var trustedLauncher = false

    private fun launcherOpen(intent: Intent): Boolean {
        trustedLauncher = false
        if (intent.action != Intent.ACTION_MAIN || !intent.hasCategory(Intent.CATEGORY_LAUNCHER) ||
            intent.data != null) return false
        // MainActivity is exported. A MAIN intent alone, or a caller-supplied referrer,
        // is never sufficient for automatic consent. Unknown launchers get an explicit choice.
        trustedLauncher = runCatching {
            if (intent.hasExtra(Intent.EXTRA_REFERRER) || intent.hasExtra(Intent.EXTRA_REFERRER_NAME)) return@runCatching false
            val source = referrer ?: return@runCatching false
            val home = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME)
            val launcher = packageManager.resolveActivity(home, PackageManager.MATCH_DEFAULT_ONLY)?.activityInfo
            source.scheme == "android-app" && launcher != null && source.host == launcher.packageName
        }.getOrDefault(false)
        return true
    }

    override fun onUserLeaveHint() {
        userLeft = true
        super.onUserLeaveHint()
    }

    override fun onStart() {
        super.onStart()
        // A return from the launcher/recents after deliberately leaving the app. Do not
        // treat merely closing a dialog, the notification shade or a lock screen as an open.
        if (userLeft && intent.action == Intent.ACTION_MAIN && intent.hasCategory(Intent.CATEGORY_LAUNCHER)) {
            openForPull = true
        }
    }

    private fun updatePullFocus(active: Boolean) {
        LiveClipboardReader.focus(this, active)
        if (active && openForPull) {
            openForPull = false
            val thisOpen = trustedLauncher
            trustedLauncher = false
            PendingPulls.opened(this, thisOpen)
        }
    }

    // A WAN choice continues the same action, including its deadline and clipboard baseline.
    private val pullConsent = PullConsent()
    private val forgetWan = Runnable { pullConsent.dismiss() }

    private fun reconcileBackgroundOnline() {
        if (mainResumed && !isFinishing && !isDestroyed) BackgroundOnlineService.restore(this)
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        updatePullFocus(mainResumed && hasFocus)
    }

    override fun onPause() {
        mainResumed = false
        openForPull = false
        trustedLauncher = false
        mainHandler.removeCallbacks(forgetWan)
        pullConsent.cancel()
        LiveClipboardReader.focus(this, false)
        SendPrompt.pause(this)
        super.onPause()
    }

    override fun onResume() {
        super.onResume()
        SendPrompt.resume(this)
        mainResumed = true
        userLeft = false
        updatePullFocus(hasWindowFocus())
        mainHandler.removeCallbacks(deferredForegroundStart)
        val deferStart = coldStartForegroundPending && !ForegroundReceiverManager.removed
        coldStartForegroundPending = false
        if (deferStart) {
            // Defer LAN/WS startup slightly so Flutter's first frame paints with zero CPU contention
            mainHandler.postDelayed(deferredForegroundStart, 180L)
        } else {
            ForegroundReceiverManager.onAppForeground(this)
        }
        BackgroundOnlineService.mainEntered(this)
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
        openForPull = launcherOpen(intent)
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
                            val devicesList = prefs.pullRows()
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
                                mainHandler.post { reconcileBackgroundOnline() }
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
                                mainHandler.post { reconcileBackgroundOnline() }
                                val resp = mapOf(
                                    "ok" to true,
                                    "config" to updated.toMap(),
                                    "devices" to prefs.pullRows(),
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
                            if (cfg != before) {
                                ForegroundReceiverManager.onConfigUpdated(this)
                                mainHandler.post { reconcileBackgroundOnline() }
                            }
                            val names=prefs.managedDevices().associate {it["device_id"] to (it["alias"]?.toString()?.takeIf{a->a.isNotBlank()} ?: it["name"])}
                            val rows=(prefs.getCachedDevices().map {it.deviceId}+cfg.routes.keys).filter { it.isNotBlank() && it != cfg.deviceId && !prefs.isRemoved(it) }.distinct().associateWith { id ->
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
                    "lanReceiveSummaries" -> ioExecutor.execute {
                        val read = runCatching {
                            val config = prefs.loadConfig()
                            config to LanReceiveSummary.list(applicationContext)
                        }
                        mainHandler.post {
                            val snapshot = read.getOrNull()
                            if (snapshot == null) result.error("lan_receive", "无法读取局域网接收记录", null)
                            else if (snapshot.first != prefs.loadConfig()) result.success(emptyList<Any>())
                            else result.success(snapshot.second)
                        }
                    }
                    "lanOutboxCards" -> ioExecutor.execute {
                        val cards = runCatching {
                            val epoch = prefs.loadConfig().connectionEpoch
                            LanOutbox.cards(applicationContext).also {
                                check(epoch == prefs.loadConfig().connectionEpoch)
                            }
                        }
                        mainHandler.post {
                            if (cards.isSuccess) result.success(cards.getOrThrow())
                            else result.error("lan_outbox", "无法读取局域网发送记录", null)
                        }
                    }
                    "lanOutboxAction" -> {
                        val id = call.argument<String>("id").orEmpty()
                        val action = call.argument<String>("action").orEmpty()
                        if (id.isBlank() || action !in setOf("check", "resume", "resumePartial", "remove")) {
                            return@setMethodCallHandler result.error("lan_outbox", "无效操作", null)
                        }
                        if (!outboxBusy.add(id)) {
                            return@setMethodCallHandler result.error("lan_outbox", "该批次正在处理", null)
                        }
                        val epoch = TransferTasks.removalEpoch
                        ioExecutor.execute {
                            val outcome = try {
                                runCatching { LanOutbox.action(applicationContext, id, action, epoch) }
                            } finally {
                                outboxBusy.remove(id)
                            }
                            mainHandler.post {
                                if (outcome.isSuccess) result.success(outcome.getOrThrow())
                                else result.error("lan_outbox", "操作结果不明，请先核对", null)
                            }
                        }
                    }
                    "transferTasks" -> result.success(TransferTasks.snapshot())
                    "controlTransfers" -> {
                        val ids = call.argument<List<String>>("ids").orEmpty()
                        val state = call.argument<String>("state").orEmpty()
                        val whole = call.argument<Boolean>("whole") == true
                        if (state == "cancelled") {
                            ioExecutor.execute {
                                val saved = runCatching { TransferTasks.action(ids, state, whole) }.getOrDefault(false)
                                mainHandler.post {
                                    if (saved) result.success(true)
                                    else result.error("cancel_unconfirmed", "无法确认批次取消，请核对传输结果", null)
                                }
                            }
                        } else {
                            TransferTasks.action(ids, state, whole)
                            result.success(true)
                        }
                    }
                    "managedDevices" -> result.success(prefs.managedDevices())
                    "removeOfflineDevice" -> {
                        val id = call.argument<String>("id").orEmpty()
                        val epoch = call.argument<Number>("epoch")?.toLong() ?: -1L
                        val revision = call.argument<Number>("revision")?.toLong() ?: -1L
                        ioExecutor.execute {
                            val removed = runCatching { prefs.removeOfflineDevice(id, epoch, revision) }
                            mainHandler.post {
                                if (removed.isFailure) result.error("device", "无法保存设备变更，请刷新后重试", null)
                                else {
                                    reconcileBackgroundOnline()
                                    result.success(removed.getOrThrow())
                                }
                            }
                        }
                    }
                    "editDevice" -> {
                        prefs.editDevice(call.argument<String>("id").orEmpty(),call.argument<String>("alias").orEmpty(),call.argument<Boolean>("keep")==true)
                        AirClipReceiverSink.broadcastHistoryUpdated(this)
                        result.success(true)
                    }
                    "getCachedDevices" -> {
                        ioExecutor.execute {
                            val devices = prefs.pullRows()
                            mainHandler.post { result.success(devices) }
                        }
                    }
                    "probeAndRefreshDevices" -> {
                        ioExecutor.execute {
                            val summary = AirClipNet.probeAndRefreshAll(prefs)
                            val rows = prefs.pullRows()
                            mainHandler.post {
                                result.success(summary.toMap() + ("devices" to rows))
                            }
                        }
                    }
                    "getHistory" -> {
                        ioExecutor.execute {
                            val history = prefs.getHistory().map { it.toMap() }
                            mainHandler.post { result.success(history) }
                        }
                    }
                    "removeHistory" -> ioExecutor.execute {
                        val removed = runCatching {
                            val received = requireNotNull(call.argument<Boolean>("received"))
                            val records = requireNotNull(call.argument<List<String>>("records")).toSet()
                            val batches = requireNotNull(call.argument<List<String>>("batches")).toSet()
                            LanReceiveSummary.remove(applicationContext, received, records, batches)
                        }.getOrDefault(false)
                        mainHandler.post {
                            if (removed) result.success(true)
                            else result.error("history", "记录已变化或未能保存，请刷新后重试", null)
                        }
                    }
                    "checkSendTargets" -> {
                        val choices = prefs.targetChoices()
                        ioExecutor.execute {
                            val reason = SendRouteCheck.checkTargets(prefs, choices)
                            mainHandler.post { result.success(reason) }
                        }
                    }
                    "sendText" -> {
                        val text = call.argument<String>("text").orEmpty()
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        val syncSource = call.argument<String>("sync_source")?.trim().orEmpty().ifBlank { "share" }
                        if (text.isBlank()) {
                            result.success(mapOf("ok" to false, "error" to "文本内容为空"))
                        } else {
                            if (!prefs.confirmTarget(choice)) return@setMethodCallHandler result.targetError()
                            try {
                                UploadForegroundService.startForText(this, text, choice, syncSource)
                                result.success(mapOf("ok" to true))
                            } catch (_: Exception) {
                                result.success(mapOf("ok" to false, "error" to "无法准备文本，请先完成当前发送选择"))
                            }
                        }
                    }
                    "getBackgroundOnline" -> BackgroundOnlineService.get(this) { result.success(it) }
                    "setBackgroundOnline" -> {
                        val enabled = (call.arguments as? Map<*, *>)?.get("enabled") as? Boolean
                        BackgroundOnlineService.set(this, enabled, mainResumed && !isFinishing) { result.success(it) }
                    }
                    "getReceiverState" -> {
                        result.success(ForegroundReceiverManager.currentState.toMap())
                    }
                    "setDefaultPullSource" -> {
                        val args = call.arguments as? Map<*, *> ?: return@setMethodCallHandler result.success(false)
                        val choice = prefs.targetChoices().boundPull(args) ?: return@setMethodCallHandler result.success(false)
                        val enabled = args["enabled"] as? Boolean ?: return@setMethodCallHandler result.success(false)
                        ioExecutor.execute {
                            val saved = runCatching { prefs.savePullSource(choice, enabled) }.getOrDefault(false)
                            mainHandler.post { result.success(saved) }
                        }
                    }
                    "checkPullSources" -> {
                        val choices = prefs.targetChoices()
                        ioExecutor.execute {
                            val message = runCatching { PullPreflight.checkList(prefs, choices) }
                                .getOrDefault(PullPreflight.UNKNOWN)
                            mainHandler.post { result.success(message) }
                        }
                    }
                    "cancelClipboardPull" -> {
                        mainHandler.removeCallbacks(forgetWan)
                        pullConsent.dismiss()
                        result.success(null)
                    }
                    "pullClipboardFromPc" -> {
                        mainHandler.removeCallbacks(forgetWan)
                        val choices = prefs.targetChoices()
                        val choice = (call.arguments as? Map<*, *>)?.let(choices::boundPull)
                        if (choice == null) {
                            pullConsent.cancel()
                            return@setMethodCallHandler result.targetError()
                        }
                        fun stopped(message: String) = ClipboardActionOutcome(false, "pull", "error", message = message, error = message)
                        val peer = choices.devices.single { it.deviceId == choice.id }
                        choices.config.pullRestriction(peer)?.let {
                            pullConsent.cancel()
                            return@setMethodCallHandler result.success(stopped(it).toMap())
                        }
                        val allowWan = call.argument<Boolean>("allow_wan") == true
                        val action = if (allowWan) {
                            pullConsent.confirm(choice)
                                ?: return@setMethodCallHandler result.success(stopped(PullReply.EXPIRED).toMap())
                        } else {
                            pullConsent.cancel()
                            val watch = PullClipboardWatch.begin(this, LiveClipboardReader.currentWindow(this))
                                ?: return@setMethodCallHandler result.success(stopped(PullReply.FOCUS).toMap())
                            PullConsent.Action(choice, choices.config, watch.request, watch::close).also(pullConsent::start)
                        }
                        ioExecutor.execute {
                            val outcome = try {
                                AirClipClipboardSync.pullFromDevice(applicationContext, prefs, choice,
                                    action.config, action.request, allowWan = allowWan)
                            } catch (_: Exception) {
                                stopped("拉取未确认，请查看收件记录")
                            }
                            mainHandler.post {
                                if (outcome.kind == "wan_choice" && !allowWan && mainResumed && pullConsent.offer(action)) {
                                    mainHandler.postDelayed(forgetWan, action.request.remainingMs())
                                    result.success(outcome.toMap())
                                } else {
                                    pullConsent.finish(action)
                                    val reply = if (outcome.kind == "wan_choice")
                                        stopped(action.request.refusal() ?: PullReply.EXPIRED) else outcome
                                    result.success(reply.toMap())
                                }
                            }
                        }
                    }
                    "pushClipboardToPc" -> {
                        val epoch = TransferTasks.removalEpoch
                        val suppliedText = call.argument<String>("text")
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        val clip = if (mainResumed) captureSendClip(choices.config.token) else null
                        if (clip == null || (!suppliedText.isNullOrEmpty() && clip.text != suppliedText)) {
                            val reason = "剪贴板已变化、受保护或不可读，请重新复制后重试"
                            return@setMethodCallHandler result.success(ClipboardActionOutcome(false, "push",
                                kind = "error", message = reason, error = reason).toMap())
                        }
                        if (!prefs.confirmTarget(choice)) return@setMethodCallHandler result.targetError()
                        val outcome = UploadForegroundService.queueClipboard(
                            context = this, prefs = prefs, localClipboardText = clip.text,
                            localClipboardUri = clip.uri, target = choice, epoch = epoch
                        )
                        result.success(outcome.toMap())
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
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        val uris = rawUris.mapNotNull { runCatching { Uri.parse(it) }.getOrNull() }
                        if (uris.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "未选择有效文件"))
                        } else {
                            if (!prefs.confirmTarget(choice)) return@setMethodCallHandler result.targetError()
                            try {
                                UploadForegroundService.startForUris(this, uris, choice)
                                result.success(mapOf("ok" to true, "count" to uris.size))
                            } catch (_: Exception) {
                                result.success(mapOf("ok" to false, "error" to "请检查文件权限或先完成当前发送选择"))
                            }
                        }
                    }
                    "pickMediaAndSend" -> {
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        launchDocumentPicker(
                            mimeType = "*/*",
                            extraMimeTypes = arrayOf("image/*", "video/*"),
                            target = choice,
                            result = result
                        )
                    }
                    "pickFilesAndSend" -> {
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        launchDocumentPicker(
                            mimeType = "*/*",
                            extraMimeTypes = null,
                            target = choice,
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
                        val choices = prefs.targetChoices()
                        val choice = choices.boundSend(call.arguments as? Map<*, *>)
                            ?: return@setMethodCallHandler result.targetError()
                        val uris = rawUris.mapNotNull { runCatching { Uri.parse(it) }.getOrNull() }
                        if (uris.isEmpty()) {
                            result.success(mapOf("ok" to false, "error" to "未选择有效媒体文件"))
                        } else {
                            if (!prefs.confirmTarget(choice)) return@setMethodCallHandler result.targetError()
                            try {
                                UploadForegroundService.startForUris(this, uris, choice)
                                result.success(mapOf("ok" to true, "count" to uris.size))
                            } catch (_: Exception) {
                                result.success(mapOf("ok" to false, "error" to "请检查文件权限或先完成当前发送选择"))
                            }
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

    private fun MethodChannel.Result.targetError() {
        val reason = "请刷新并重新选择目标设备"
        success(mapOf("ok" to false, "error" to reason, "message" to reason, "kind" to "error"))
    }

    private fun launchDocumentPicker(
        mimeType: String,
        extraMimeTypes: Array<String>?,
        target: TargetChoice,
        result: MethodChannel.Result
    ) {
        if (pendingPickerResult != null) {
            result.success(mapOf("ok" to false, "error" to "已有文件选择正在进行"))
            return
        }
        pendingPickerResult = result
        pendingPickerTarget = target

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
            val cb = pendingPickerResult ?: return
            val target = pendingPickerTarget
            pendingPickerResult = null
            pendingPickerTarget = null

            if (resultCode != Activity.RESULT_OK || data == null) {
                cb.success(mapOf("ok" to false, "cancelled" to true))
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
                cb.success(mapOf("ok" to false, "cancelled" to true))
                return
            }

            if (target == null || !prefs.confirmTarget(target)) return cb.targetError()
            try {
                UploadForegroundService.startForUris(this, uris.toList(), target)
                cb.success(mapOf("ok" to true, "count" to uris.size))
            } catch (_: Exception) {
                cb.success(mapOf("ok" to false, "error" to "请检查文件权限或先完成当前发送选择"))
            }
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
            reconcileBackgroundOnline()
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
        val label = if (isPush) "发手机剪贴板" else "拉取剪贴板"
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

    override fun onSaveInstanceState(outState: Bundle) {
        SendPrompt.save(this, outState)
        super.onSaveInstanceState(outState)
    }

    override fun onDestroy() {
        SendPrompt.destroy(this)
        unregisterHistoryBroadcastReceiver()
        ioExecutor.shutdownNow()
        super.onDestroy()
    }

    companion object {
        private val outboxBusy = java.util.Collections.synchronizedSet(mutableSetOf<String>())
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
