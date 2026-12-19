package com.airclip.airclip

import android.content.Context
import android.net.Uri
import java.io.File
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap

/** All entry points run off the UI thread. Check never opens a source or starts the service. */
object LanOutbox {
    // Only a display hint: no session token or bitmap survives a restart. Recheck on every resume.
    private val hints = ConcurrentHashMap<String, Map<Int, String>>()
    private val busy = ConcurrentHashMap.newKeySet<String>()
    private fun root(context: Context) = File(context.noBackupFilesDir, "lan-outbox-v1")
    private const val REVIEW = "本批已停止，请在局域网发送记录中核对，待确认项不会重投"
    private const val CHANGED = "原配对、设备或局域网权限已变化，请检查设置后再核对"
    private const val OFFLINE = "无法确认原设备在线并支持回执，请打开对端应用，连接同一局域网后点「只核对」"
    private const val GAP = "无法确认上一项或原批次的衔接状态。请打开接收端，检查暂停状态后点「只核对」"
    private const val SOURCE = "原文件可能有变化、读取权限失效或本机空间不足，请检查原文件和权限"
    private const val PARTIAL = "无法确认断点或提交结果，请在接收端检查暂停状态，再点「只核对」。待确认项不会重发"
    private const val PAUSED = "任务已暂停，请重新打开应用并手动核对"

    internal fun recoveryHint(cancelled: Boolean, uncertain: Boolean, authorized: Boolean,
                              canResume: Boolean, unknown: Boolean, delivered: Boolean): String = when {
        uncertain -> "取消未确认，已停止发送。请核对接收结果，不要重复发送"
        cancelled -> "本批已取消，已保存的文件不会删除，待确认项只能核对"
        !authorized -> CHANGED
        delivered -> "全部已送达，无需再发送"
        unknown -> "请先点「只核对」检查收件结果和可用断点。待确认项不会重发"
        !canResume -> "当前没有可恢复项，请检查正在传输的任务或对端暂停状态"
        else -> ""
    }

    private fun peer(ledger: LanSendLedger, prefs: AirClipPrefs, config: AirClipConfig): DeviceInfo? {
        val id = ledger.target
        if (!config.isConfigured || config.allowed(id) and LAN == 0 || config.routes[id]?.conflict != null ||
            ledger.scope != LanSendLedger.scope(config, id) || prefs.isRemoved(id)) return null
        return prefs.getRemoteDevices().firstOrNull { it.deviceId == id && it.lanCertFp == ledger.cert }
    }

    fun cards(context: Context): List<Map<String, Any>> {
        val prefs = AirClipPrefs(context)
        val config = prefs.loadConfig()
        val group = LanSendLedger.group(config)
        return root(context).listFiles().orEmpty().sortedByDescending { it.lastModified() }.mapNotNull { dir ->
            val ledger = runCatching { LanSendLedger.open(root(context), dir.name) }.getOrNull() ?: return@mapNotNull null
            if (ledger.group != group) return@mapNotNull null
            val ok = peer(ledger, prefs, config) != null
            val partial = if (ok && !ledger.cancelled) hints[ledger.id].orEmpty().filterKeys {
                ledger.state(it) == LanSendLedger.State.UNKNOWN && !ledger.skipped(it) && resumableJob(ledger.id, it)
            } else emptyMap()
            val status = when {
                ledger.stopUnconfirmed -> "已停止，取消记录未确认"
                ledger.cancelled -> "已取消，不再发送"
                !ok -> "设备或许可变化"
                ledger.id in busy -> "处理中"
                else -> "局域网"
            }
            val states = ledger.sources.indices.map { ledger.state(it) }
            val unresolved = states.indices.any { states[it] == LanSendLedger.State.UNKNOWN && it !in partial }
            val canResume = ok && ledger.id !in busy && (partial.isNotEmpty() ||
                (!(ledger.controlled && unresolved) && ledger.eligible().any { resumableJob(ledger.id, it) }))
            val hint = if (ledger.id in busy) "" else recoveryHint(ledger.cancelled, ledger.stopUnconfirmed, ok,
                canResume, unresolved,
                states.all { it == LanSendLedger.State.DELIVERED })
            mapOf("id" to ledger.id, "title" to "${ledger.peer} · $status · ${ledger.id.takeLast(6)}",
                "items" to ledger.sources.mapIndexed { i, item ->
                    val state = states[i]
                    val label = if (state == LanSendLedger.State.UNSENT && ledger.skipped(i)) "已取消，未发送"
                        else partial[i] ?: state.label
                    "${i + 1}. ${item.request.filename} · $label"
                }, "hasPartial" to partial.isNotEmpty(),
                "hint" to hint, "canResume" to canResume)
        }
    }

    internal fun clearHints() = hints.clear()

    internal fun resumableJob(id: String, i: Int): Boolean {
        val job = TransferTasks.get(id, i) ?: return true
        return job.sending && job.state == "failed" && job.remote != "paused" && (!job.heldForRemoval || job.expiredSend)
    }

    private fun address(ledger: LanSendLedger, config: AirClipConfig, device: DeviceInfo): LanProbeResult? {
        val addresses = listOf(device.bestLanAddr, config.manual(device.deviceId)) + device.lanAddrs
        val probe = AirClipNet.probeLanAddresses(addresses, ledger.cert, config.token, ledger.target,
            config.lanProbeTimeoutMs.coerceAtLeast(1200)) ?: return null
        return probe.takeIf { probe.receiptVersion == 1 && probe.deviceId == ledger.target }
    }

    fun action(context: Context, id: String, action: String, epoch: String): String {
        if (epoch != TransferTasks.removalEpoch) return CHANGED
        if (!busy.add(id)) return "正在处理此批次"
        var released = false
        try {
            val ledger = LanSendLedger.open(root(context), id)
            val prefs = AirClipPrefs(context)
            val config = prefs.loadConfig()
            if (ledger.group != LanSendLedger.group(config)) return CHANGED
            if (action == "remove") {
                hints.remove(id)
                if (!ledger.remove()) return "移除失败，请检查存储"
                ledger.sources.indices.forEach { TransferTasks.get(id, it)?.dismiss() }
                return "已移除本机记录，不影响对端文件"
            }
            if (action == "check") hints.remove(id)
            val device = peer(ledger, prefs, config) ?: return CHANGED
            if (action == "resume" || action == "resumePartial") {
                val requested = if (action == "resumePartial") hints[id].orEmpty().keys.filter {
                    resumableJob(id, it) && ledger.state(it) == LanSendLedger.State.UNKNOWN
                } else emptyList()
                if (ledger.cancelled) return stopped(ledger)
                if (action == "resume" && ledger.controlled && ledger.sources.indices.any {
                        ledger.state(it) == LanSendLedger.State.UNKNOWN
                    }) return "请先点「只核对」确认前项，未确认前不能继续后续文件"
                if ((action == "resumePartial" && requested.isEmpty()) ||
                    (action == "resume" && ledger.eligible().isEmpty())) return "请先核对原断点，未重投"
                if (address(ledger, config, device) == null) {
                    hints.remove(id)
                    return OFFLINE
                }
                if (epoch != TransferTasks.removalEpoch) return CHANGED
                released = true
                busy.remove(id)
                UploadForegroundService.resumeLan(context, id, epoch, requested.toIntArray())
                return "正在复核原文件和断点，不重投结果不明项"
            }
            require(action == "check")
            val unknown = ledger.sources.indices.filter { ledger.state(it) == LanSendLedger.State.UNKNOWN }
            val lastDelivered = ledger.sources.indices.lastOrNull { ledger.state(it) == LanSendLedger.State.DELIVERED }
            if (unknown.isEmpty() && (lastDelivered == null || ledger.cancelled || ledger.eligible().isEmpty())) return "没有待确认项"
            val probe = address(ledger, config, device) ?: return OFFLINE
            if (epoch != TransferTasks.removalEpoch || peer(ledger, prefs, prefs.loadConfig()) == null) return CHANGED
            if (probe.gapVersion == 1 && lastDelivered != null && !ledger.cancelled && LanPutReconnect.local(probe.addr)) {
                val body = AirClipNet.lanReceiptBody(probe.addr, ledger.cert, config.token, ledger.sources[lastDelivered].request)
                if (epoch != TransferTasks.removalEpoch || peer(ledger, prefs, prefs.loadConfig()) == null) return CHANGED
                val published = LanGapSender.recordDelivered(ledger, lastDelivered, body)
                if (ledger.cancelled && unknown.isEmpty()) return stopped(ledger)
                if (published == null && unknown.isEmpty()) return OFFLINE
            }
            if (unknown.isEmpty()) return "没有待确认项"
            val partial = mutableMapOf<Int, String>()
            var confirmed = 0
            for (i in unknown) {
                if (epoch != TransferTasks.removalEpoch || peer(ledger, prefs, prefs.loadConfig()) == null) return CHANGED
                val req = ledger.sources[i].request
                val body = AirClipNet.lanReceiptBody(probe.addr, ledger.cert, config.token, req)
                if (epoch != TransferTasks.removalEpoch || peer(ledger, prefs, prefs.loadConfig()) == null) return CHANGED
                if (LanGapSender.recordDelivered(ledger, i, body) != null) {
                    TransferTasks.get(id, i)?.dismiss()
                    confirmed++
                } else if (probe.resumeVersion == 1 && !ledger.cancelled && !ledger.skipped(i) && resumableJob(id, i)) {
                    val p = LanReceiptQuery.partial(body, req, manual = true) ?: continue
                    partial[i] = "已收 ${p.receivedCount}/${p.chunkCount} 块（${p.receivedBytes * 100 / req.size}%）· 尚未提交"
                }
            }
            if (ledger.cancelled) return "${stopped(ledger)}；确认送达 $confirmed 项，仍待确认 ${unknown.size - confirmed} 项"
            if (partial.isNotEmpty()) hints[id] = partial
            return "确认送达 $confirmed 项，找到断点 ${partial.size} 项，仍待确认 ${unknown.size - confirmed - partial.size} 项。未重投"
        } catch (_: Exception) {
            return "记录不可用或操作中断，请重新核对"
        } finally { if (!released) busy.remove(id) }
    }

    private fun stopped(ledger: LanSendLedger) = if (ledger.stopUnconfirmed) "已停止，无法确认取消记录，请核对" else "本批已取消，不再发送"

    internal fun send(context: Context, config: AirClipConfig, target: DeviceInfo, addr: String, sources: List<LanSource>,
                      tasks: List<TransferTasks.Job>, valid: () -> Boolean, done: (Int, Long) -> Unit,
                      originalProbe: LanProbeResult, waiting: (Int) -> Unit,
                      push: (String, PushItemRequest, java.io.FileInputStream?) -> PushItemResult) {
        val id = sources.first().request.batchId
        check(busy.add(id))
        try {
            val ledger = LanSendLedger.create(root(context), config, target, sources)
            val prefs = AirClipPrefs(context)
            fun allowed() = valid() && peer(ledger, prefs, prefs.loadConfig()) != null
            var pinned: java.io.FileInputStream? = null
            try {
                LanBatchGate.send(ledger, addr, config.token, { AirClipNet.discoverLanViaUdp(config.token) },
                    valid = ::allowed, await = { tasks[it].await(valid) }, waiting = waiting, originalProbe = originalProbe,
                    jobs = tasks, canEnd = { peer(ledger, prefs, prefs.loadConfig()) != null },
                    pin = { i, checkpoint ->
                        if (i > 0) {
                            tasks[i].note("正在复核原文件")
                            pinned?.close()
                            pinned = pin(context, sources[i], checkpoint)
                        }
                    }, done = { i, size ->
                        pinned?.close()
                        pinned = null
                        done(i, size)
                    }) { endpoint, req -> push(endpoint, req, pinned) }
            } finally { pinned?.close() }
            runCatching { ledger.remove() }
        } catch (_: Exception) {
            throw IOException(REVIEW)
        } finally { busy.remove(id) }
    }

    // Unlink before copying: process death cannot leave a screenshot or private file in cache.
    private fun pin(context: Context, source: LanSource, guard: () -> Unit): java.io.FileInputStream {
        val temp = File.createTempFile("lan-", ".part", context.cacheDir)
        val pinned = temp.inputStream()
        try {
            temp.outputStream().use { output ->
                check(temp.delete())
                val stream = context.contentResolver.openInputStream(Uri.parse(source.uri)) ?: error("source")
                val hash = stream.use { LanSendLedger.digest(it, source.request.size, output, guard) }
                check(hash == source.request.receiptSha256)
            }
            return pinned
        } catch (e: Exception) {
            pinned.close()
            if (e is LanGapSender.Offline) throw e
            throw IOException("原文件变化、权限失效或空间不足，未派发")
        }
    }

    internal fun resume(context: Context, id: String, epoch: String, authorized: IntArray, running: () -> Boolean): String {
        if (!busy.add(id)) return "正在处理此批次"
        try {
            val prefs = AirClipPrefs(context)
            val config = prefs.loadConfig()
            val ledger = LanSendLedger.open(root(context), id)
            val device = peer(ledger, prefs, config) ?: return CHANGED
            if (epoch != TransferTasks.removalEpoch || !running()) return CHANGED
            val requested = hints.remove(id).orEmpty().keys.intersect(authorized.toSet())
            if (ledger.cancelled) return stopped(ledger)
            val probe = address(ledger, config, device) ?: return OFFLINE
            if (ledger.controlled && probe.gapVersion != 1) return "对端不再支持原批次的衔接方式，请确认设备和版本后再核对"
            val addr = probe.addr
            val partial = mutableSetOf<Int>()
            fun authorizedNow() = running() && epoch == TransferTasks.removalEpoch && peer(ledger, prefs, prefs.loadConfig()) != null
            fun valid() = authorizedNow() && !ledger.cancelled
            for (i in ledger.sources.indices) {
                if (ledger.state(i) != LanSendLedger.State.UNKNOWN) continue
                if (!valid()) return CHANGED
                val req = ledger.sources[i].request
                val body = AirClipNet.lanReceiptBody(addr, ledger.cert, config.token, req)
                if (!authorizedNow()) return CHANGED
                val delivered = try { LanGapSender.beforeResume(ledger, i, body) } catch (_: Exception) {
                    return if (ledger.cancelled) stopped(ledger) else "第 ${i + 1} 项回执或取消状态无法确认，已停止。请点「只核对」"
                }
                if (ledger.cancelled) return stopped(ledger)
                if (delivered) {
                    TransferTasks.get(id, i)?.dismiss()
                } else if (i in requested && probe.resumeVersion == 1 && resumableJob(id, i) &&
                    LanReceiptQuery.partial(body, req, manual = true) != null) partial.add(i)
            }
            if (!valid()) return CHANGED
            val indices = ledger.plan(partial).filter { resumableJob(id, it) }
            if (indices.isEmpty()) return "没有可继续的断点或未发送项，请查看核对结果"
            val tasks = indices.map { i ->
                val req = ledger.sources[i].request
                TransferTasks.Job(id, i, req.batchTotal, req.filename, device.name, req.size, true).apply {
                    route = "lan"
                    bindLanSender(ledger, ::authorizedNow)
                }
            }
            val gate = LanBatchGate(ledger, addr, config.token, { AirClipNet.discoverLanViaUdp(config.token) }, ::valid)
            gate.retainCapability(probe)
            TransferTasks.admitLanResume(epoch, tasks)
            var reason = REVIEW
            fun pushUnsent(job: TransferTasks.Job, endpoint: String, req: PushItemRequest,
                           pinned: java.io.FileInputStream): PushItemResult {
                val sourceProvider = { job.await(::valid); pinned }
                return if (AirClipNet.shouldUseLanMultipart(req.size, req.kind)) {
                    AirClipNet.streamPushLanMultipart(endpoint, ledger.cert, config.token, req,
                        AirClipNet.fileChannelChunkReader(pinned.channel), sourceProvider,
                        onProgress = job::progress, rediscover = { AirClipNet.discoverLanViaUdp(config.token) },
                        enabled = ::valid)
                } else AirClipNet.streamPushLan(endpoint, ledger.cert, config.token, req,
                    sourceProvider) { n -> job.progress(n); job.await(::valid) }
            }
            try {
                for ((offset, job) in tasks.withIndex()) {
                    val i = job.index
                    val source = ledger.sources[i]
                    val req = source.request.copy(fromDeviceName = config.deviceName)
                    LanGapSender.track(ledger, req, ::authorizedNow)
                    var snapshot: java.io.FileInputStream? = null
                    try {
                        if (probe.gapVersion == 1) {
                            reason = GAP
                            check(valid() && LanPutReconnect.local(gate.address))
                            val previous = LanGapSender.handoff(ledger, i) { predecessor ->
                                AirClipNet.lanReceiptBody(gate.address, ledger.cert, config.token, predecessor)
                                    .also { check(valid()) }
                            }
                            check(valid())
                            if (ledger.controlled && i > 0 && i !in partial) {
                                checkNotNull(previous) { "未取得原批次的衔接凭据，请重新核对" }
                            }
                            if (previous != null || (ledger.controlled && i == 0 && i !in partial)) {
                                // Resume the entire contiguous unsent tail. Never skip a partial, resend the
                                // predecessor, or leave a live receiver slot without its successor header.
                                val tail = tasks.drop(offset)
                                fun at(index: Int) = tail[index - i]
                                val currentProbe = if (probe.addr == gate.address) probe else checkNotNull(
                                    AirClipNet.probeLanAddresses(listOf(gate.address), ledger.cert, config.token,
                                        ledger.target, 1200))
                                LanBatchGate.send(ledger, gate.address, config.token,
                                    { AirClipNet.discoverLanViaUdp(config.token) }, valid = ::valid,
                                    originalProbe = currentProbe, jobs = tail,
                                    recoveredGap = previous?.gap, restartAfter = previous?.restart, senderName = config.deviceName,
                                    canEnd = ::authorizedNow,
                                    await = { at(it).await(::valid) },
                                    waiting = { at(it).note("等待局域网恢复，尚未发送") },
                                    pin = { index, checkpoint ->
                                        at(index).note("正在核对原文件")
                                        snapshot?.close()
                                        reason = SOURCE
                                        snapshot = pin(context, ledger.sources[index], checkpoint)
                                        reason = GAP
                                    }, done = { index, _ ->
                                        at(index).finish(true)
                                        snapshot?.close()
                                        snapshot = null
                                    }) { endpoint, item ->
                                        reason = REVIEW
                                        val current = at(item.batchIndex)
                                        current.note("")
                                        current.connectLan(AirClipNet.getLanHttp1Client(ledger.cert).forSend(),
                                            "https://$endpoint/api/v1/lan/control", config.token, item, ::valid)
                                        current.await(::valid)
                                        pushUnsent(current, endpoint, item, checkNotNull(snapshot))
                                    }
                                break
                            }
                        }
                        reason = OFFLINE
                        val endpoint = gate.before(i, { job.await(::valid) }, { job.note("等待局域网恢复，尚未发送") }) {
                            reason = SOURCE
                            job.note("正在核对原文件")
                            snapshot?.close()
                            snapshot = pin(context, source) { job.await(::valid) }
                            reason = REVIEW
                        }
                        val pinned = checkNotNull(snapshot)
                        job.note("")
                        fun connect() = job.connectLan(AirClipNet.getLanHttp1Client(ledger.cert).forSend(),
                            "https://$endpoint/api/v1/lan/control", config.token, req, ::valid)
                        job.await(::valid)
                        val result = if (i in partial) {
                            reason = PARTIAL
                            check(ledger.state(i) == LanSendLedger.State.UNKNOWN && !ledger.cancelled)
                            var connected = false
                            LanResumeSender.resume(endpoint, ledger.cert, config.token, req,
                                AirClipNet.fileChannelChunkReader(pinned.channel), ::valid, progress = { position ->
                                    // Do not send running heartbeats to an old or paused session.
                                    if (!connected) {
                                        connect()
                                        connected = true
                                        job.setBytes(position)
                                    } else job.progress(position)
                                }, rediscover = {
                                    check(valid())
                                    AirClipNet.discoverLanViaUdp(config.token)
                                })
                        } else {
                            connect()
                            ledger.dispatch(i)
                            pushUnsent(job, endpoint, req, pinned)
                        }
                        if (ledger.state(i) == LanSendLedger.State.DELIVERED) {
                            // Proof was already recorded by a reconnect/rotation GET.
                        } else if (result.ok && result.mode == "lan" && result.bytesTransferred == req.size) ledger.confirm(i)
                        else {
                            val address = result.verifiedLanAddr?.takeIf { LanPutReconnect.local(it) } ?: endpoint
                            check(authorizedNow() && LanPutReconnect.local(address))
                            val proof = AirClipNet.lanReceiptBody(address, ledger.cert, config.token, req)
                            check(authorizedNow())
                            checkNotNull(LanGapSender.recordDelivered(ledger, i, proof))
                        }
                        gate.confirmed(result)
                        job.finish(true)
                        check(!ledger.cancelled && !ledger.skipped(i))
                    } finally { snapshot?.close() }
                }
                return "已继续送达 ${tasks.size} 项，未重投其他待确认项"
            } catch (_: Exception) {
                reason = when {
                    ledger.cancelled -> stopped(ledger)
                    epoch != TransferTasks.removalEpoch || !running() -> PAUSED
                    !authorizedNow() -> CHANGED
                    else -> reason
                }
                return reason
            } finally {
                tasks.forEach { if (it.active) it.fail(reason) else if (it.state == "cancelled") it.finish(false) }
            }
        } finally { busy.remove(id) }
    }
}
