package com.airclip.airclip

import java.io.IOException

/** Only the current batch owns this address. A probe is never a delivery acknowledgement. */
internal class LanBatchGate(
    private val ledger: LanSendLedger, initial: String, private val token: String,
    private val rediscover: () -> List<DeviceInfo>, private val valid: () -> Boolean,
    private val now: () -> Long = { System.nanoTime() / 1_000_000 },
    private val sleep: (Long) -> Unit = { Thread.sleep(it) },
    private val probe: (String) -> LanProbeResult? = {
        AirClipNet.probeLanAddresses(listOf(it), ledger.cert, token, ledger.target, 1000)
    }
) {
    var address = initial
        private set
    private var started = ledger.sources.indices.any { ledger.state(it) == LanSendLedger.State.DELIVERED }
    private var requireResume = false
    private var gap: LanGapSender? = null

    fun retainCapability(probe: LanProbeResult) {
        check(probe.deviceId == ledger.target && probe.receiptVersion == 1)
        if (probe.resumeVersion == 1) requireResume = true
        check(!ledger.controlled || probe.gapVersion == 1)
    }

    private fun guard() {
        check(!Thread.currentThread().isInterrupted && !ledger.cancelled && valid()) { "设备、授权或任务已变化" }
    }

    fun before(index: Int, await: () -> Unit, waiting: () -> Unit, verify: () -> Unit): String {
        check(index in ledger.sources.indices && ledger.state(index) != LanSendLedger.State.DELIVERED)
        guard()
        await()
        guard()
        if (!started) {
            verify()
            await()
            guard()
            return address
        }
        var start = now()
        fun live() {
            guard()
            await()
            guard()
            if (now() - start >= 90_000L) throw IOException("局域网未恢复，后续文件仍未发送")
        }
        fun accepted(candidate: String): Boolean {
            live()
            if (!LanPutReconnect.local(candidate)) return false
            val result = probe(candidate) ?: return false
            live()
            check(result.addr == candidate && result.deviceId == ledger.target && result.receiptVersion == 1 &&
                (!ledger.controlled || result.gapVersion == 1) &&
                ((!requireResume && ledger.state(index) != LanSendLedger.State.UNKNOWN) || result.resumeVersion == 1)) {
                "设备身份或回执能力改变，未发送"
            }
            if (result.resumeVersion == 1) requireResume = true
            gap?.let {
                check(result.gapVersion == 1) { "对端不再支持批间控制" }
                val paused = it.pausedMillis
                val ready = it.awaitRunning(candidate)
                start += it.pausedMillis - paused // a connected, explicitly paused peer is not an outage
                if (!ready) return false
            }
            return true
        }
        var attempt = 0
        var prepared = false
        var discovered = false
        while (true) {
            if (discovered || accepted(address)) {
                discovered = false
                if (prepared) {
                    live()
                    return address
                }
                // A long copy or pause can invalidate the earlier probe. Pin first, then check again.
                val copyStart = now()
                try {
                    verify()
                    await()
                    guard()
                    start += now() - copyStart
                    prepared = true
                    continue
                } catch (_: LanGapSender.Offline) {
                    start += now() - copyStart
                    // Discard the partial pin and rediscover with the same predecessor.
                }
            }
            live()
            gap?.lost()
            prepared = false // the URI may be revoked or changed while the route is down
            waiting()
            val candidates = rediscover().asSequence().filter {
                it.deviceId == ledger.target && it.lanCertFp.equals(ledger.cert, true)
            }.flatMap { (listOf(it.bestLanAddr) + it.lanAddrs).asSequence() }
                .filter { it != address && LanPutReconnect.local(it) }.distinct().take(6)
            val found = candidates.firstOrNull(::accepted)
            if (found != null) {
                address = found
                discovered = true
                continue
            }
            var rest = minOf(250L shl attempt.coerceAtMost(4), 4000L)
            attempt++
            while (rest > 0) {
                live()
                val slice = rest.coerceAtMost(100L)
                sleep(slice)
                rest -= slice
            }
        }
    }

    fun confirmed(result: PushItemResult?) {
        result?.verifiedLanAddr?.takeIf { LanPutReconnect.local(it) }?.let {
            address = it
            requireResume = true // a verified multipart handover must not silently lose capability
        }
        started = true
    }

    companion object {
        fun send(ledger: LanSendLedger, initial: String, token: String, rediscover: () -> List<DeviceInfo>,
                 valid: () -> Boolean = { true }, await: (Int) -> Unit = {}, waiting: (Int) -> Unit = {},
                 verify: (Int) -> Unit = {}, done: (Int, Long) -> Unit = { _, _ -> },
                 originalProbe: LanProbeResult? = null, jobs: List<TransferTasks.Job> = emptyList(),
                 canEnd: () -> Boolean = valid,
                 recoveredGap: String? = null, senderName: String? = null, restartAfter: String? = null,
                 verifyProbe: (String) -> LanProbeResult? = {
                     AirClipNet.probeLanAddresses(listOf(it), ledger.cert, token, ledger.target, 1000)
                 },
                 query: (String, PushItemRequest) -> String = { endpoint, req ->
                     AirClipNet.lanReceiptBody(endpoint, ledger.cert, token, req)
                 },
                 release: ((String, String, Boolean) -> Unit)? = null,
                 pin: ((Int, () -> Unit) -> Unit)? = null,
                 push: (String, PushItemRequest) -> PushItemResult) {
            val epoch = TransferTasks.removalEpoch
            fun current() = epoch == TransferTasks.removalEpoch && jobs.firstOrNull()?.expiredSend != true
            fun authorized() = current() && canEnd()
            val gate = LanBatchGate(ledger, initial, token, rediscover, { current() && valid() }, probe = verifyProbe)
            originalProbe?.let { gate.retainCapability(it) }
            val controlled = originalProbe?.gapVersion == 1 && ledger.sources.size > 1
            check(recoveredGap == null || restartAfter == null)
            val handoff = recoveredGap ?: restartAfter
            val first = if (handoff == null) 0 else jobs.first().index
            if (handoff != null) {
                check(controlled && first > 0 && ledger.state(first - 1) == LanSendLedger.State.DELIVERED &&
                    handoff.matches(Regex("[0-9a-f]{32}")))
                check(jobs.map { it.index } == (first..ledger.sources.lastIndex).toList() &&
                    jobs.all { it.batch == ledger.id && ledger.state(it.index) == LanSendLedger.State.UNSENT })
            }
            val client = if (controlled) {
                check(originalProbe?.addr == initial && LanPutReconnect.local(initial) && jobs.size == ledger.sources.size - first)
                ledger.requireGap()
                AirClipNet.getLanHttp1Client(ledger.cert).forSend()
            } else null
            jobs.forEach { it.bindLanSender(ledger, ::authorized) }
            var previous = recoveredGap.orEmpty()
            var proposed = ""
            try {
                for (i in first..ledger.sources.lastIndex) {
                    val src = ledger.sources[i]
                    check(ledger.state(i) == LanSendLedger.State.UNSENT)
                    val next = if (controlled && i < ledger.sources.lastIndex) AirClipNet.randomHex(16) else ""
                    val request = src.request.copy(previousGap = previous, gapId = next,
                        fromDeviceName = senderName ?: src.request.fromDeviceName)
                    if (i == first && restartAfter != null) request.restartAfter = restartAfter
                    LanGapSender.track(ledger, request, ::authorized)
                    val gap = if (previous.isEmpty()) null else
                        LanGapSender(jobs[i - first], request, checkNotNull(client), token) { current() && valid() && !ledger.cancelled }
                    gate.gap = gap
                    val addr = try {
                        gate.before(i, { if (gap == null) await(i) else gap.guard() }, { waiting(i) }) {
                            verify(i)
                            pin?.invoke(i) {
                                if (gap == null) await(i) else gap.checkpoint(gate.address)
                            }
                        }
                    } finally {
                        // Cancellation may arrive while the new route is reachable but still paused.
                        gap?.endpoint?.let { gate.address = it }
                        gap?.close()
                        gate.gap = null
                    }
                    if (gap != null) {
                        gap.ready()
                        request.checkGap = gap::ready
                    }
                    gate.guard()
                    ledger.dispatch(i)
                    proposed = next
                    val result = runCatching { push(addr, request) }.getOrNull()
                    if (ledger.state(i) != LanSendLedger.State.DELIVERED &&
                        (result == null || !result.ok || result.mode != "lan" || result.bytesTransferred != request.size)) {
                        // A cancelled job cannot await() or authorize a new send. A bounded,
                        // separately authorized receipt read is still safe after a lost ack.
                        val endpoint = result?.verifiedLanAddr?.takeIf { LanPutReconnect.local(it) } ?: addr
                        check(LanPutReconnect.local(endpoint) && authorized())
                        val body = query(endpoint, src.request)
                        check(authorized())
                        checkNotNull(LanGapSender.recordDelivered(ledger, i, body))
                    }
                    gate.confirmed(result)
                    previous = next
                    proposed = ""
                    if (ledger.state(i) != LanSendLedger.State.DELIVERED) ledger.confirm(i)
                    done(i, request.size)
                    check(!ledger.skipped(i))
                    gate.guard()
                }
            } finally {
                if (controlled && ledger.cancelled) {
                    jobs.filter { it.active }.forEach { it.action("cancelled", fromPeer = true) }
                }
                // A missing ack leaves either side of the handoff possible. Neither end proves delivery.
                if (client != null) for (id in listOf(previous, proposed)) {
                    if (id.isNotEmpty()) runCatching {
                        if (authorized()) {
                            if (release != null) release(gate.address, id, ledger.cancelled)
                            else LanGapSender.end(client, gate.address, token, ledger.sources.first().request, id, ledger.cancelled)
                        }
                    }
                }
            }
        }
    }
}
