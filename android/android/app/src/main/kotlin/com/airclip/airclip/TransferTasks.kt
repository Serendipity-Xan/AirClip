package com.airclip.airclip

import android.content.Context
import android.content.Intent
import java.io.FilterInputStream
import java.io.InputStream
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject

internal inline fun <T> okhttp3.Call.useForSend(owner: TransferTasks.Job?, block: (okhttp3.Response) -> T): T {
    val task = owner?.takeIf { it.sending }
    task?.trackSendCall(this)
    return try { execute().use(block) } finally { task?.untrackSendCall(this) }
}

/** One entry per file, independent of how many chunk workers are active. */
object TransferTasks {
    private val rows = ConcurrentHashMap<String, Job>()
    private val workers = Executors.newScheduledThreadPool(3)
    // A retry can block on I/O. Keep control polling independent.
    private val retries = Executors.newFixedThreadPool(3)
    private var receiverContext: Context? = null
    private var receiptGap = false

    // Keep the already promoted service; never start a new FGS solely for an idle gap.
    @Synchronized internal fun receiptGapChanged(waiting: Boolean) {
        if (receiptGap == waiting) return
        receiptGap = waiting
        if (!waiting && !hasActiveReceiver()) refreshService()
    }
    @Synchronized internal fun needsReceiverService() = receiptGap || hasActiveReceiver()
    // Stamp requests before Android or the single upload worker can queue them.
    @Volatile internal var removalEpoch = java.util.UUID.randomUUID().toString()
        private set

    @Synchronized fun pauseForRemoval(): Unit {
        removalEpoch = java.util.UUID.randomUUID().toString()
        LanReceiveGaps.pauseForRemoval()
        LanOutbox.clearHints()
        rows.values.forEach { it.holdForRemoval() }
    }

    // Pending selections are NOT jobs. Serialize admission with task removal so a
    // late dialog tap or discovery result cannot start a previously queued send.
    @Synchronized internal fun admitSend(epoch: String, tasks: List<Job>) {
        check(epoch == removalEpoch) { "已退出，发送选择已失效，请重新确认发送" }
        check(tasks.all { rows[it.id] == null }) { "批次已存在，请重新确认发送" }
        tasks.forEach { it.admittedEpoch = epoch; add(it) }
    }

    @Synchronized internal fun admitLanResume(epoch: String, tasks: List<Job>) {
        check(epoch == removalEpoch && tasks.all { job ->
            rows[job.id]?.let { it.sending && it.state == "failed" } ?: true
        })
        tasks.forEach { rows.remove(it.id) }
        admitSend(epoch, tasks)
    }

    // LAN failed before data. Stop tracking while the user chooses another route.
    @Synchronized internal fun withdrawUnsent(epoch: String, tasks: List<Job>): Boolean {
        if (epoch != removalEpoch || tasks.any {
                rows[it.id] !== it || it.state != "running" || it.remote == "paused" || it.bytes != 0L
            }) return false
        tasks.forEach { rows.remove(it.id, it); it.disconnectControl() }
        return true
    }
    class Job(val batch:String, val index:Int, val total:Int, val name:String, @Volatile var peer:String, val size:Long, val sending:Boolean,
              internal val receiveGap: Boolean = false, val id: String = "$batch:$index") {
        val start = System.currentTimeMillis()
        @Volatile var groupCommand=""
        var lastGroup=0L
        @Volatile var route=""
        @Volatile var state="running"
            private set
        @Volatile var remote="running"
        @Volatile private var position = 0L
        val bytes get() = position
        @Volatile var speed=0L
        @Volatile var seen=start
        private var mark=start
        private var previous=0L
        private val lock=java.lang.Object()
        private var sync:java.util.concurrent.ScheduledFuture<*>?=null
        @Volatile private var exchange:(()->Unit)?=null
        private var lan: LanExplicitControl? = null
        @Volatile internal var heldForRemoval = false
            private set
        @Volatile internal var admittedEpoch: String? = null
        internal val expiredSend get() = sending && admittedEpoch?.let { it != removalEpoch } == true
        private var removalOnly = false
        private val sendCalls = mutableSetOf<okhttp3.Call>()
        internal fun trackSendCall(call: okhttp3.Call) = synchronized(lock) {
            if (expiredSend || !active) throw IOException("任务已停止")
            sendCalls.add(call)
        }
        internal fun untrackSendCall(call: okhttp3.Call) = synchronized(lock) { sendCalls.remove(call) }

        internal fun removalPauseId(): String? = synchronized(lock) {
            if (sending || !heldForRemoval || !removalOnly || state != "paused" || remote != "running" || rows[id] !== this) return null
            lan?.localPause?.takeIf { it.isNotEmpty() }
        }

        internal fun resumeRemoval(id: String): Boolean = synchronized(lock) {
            if (removalPauseId() != id) return false
            unlock(lan ?: return false)
            true
        }

        internal fun holdForRemoval() {
            synchronized(lock) {
                if (!active && state != "retrying") return
                if (!heldForRemoval) removalOnly = state == "running" && remote == "running"
                heldForRemoval = true
                if (expiredSend) {
                    // Do not use dispatcher.cancelAll(): clients/pools are shared by unrelated jobs.
                    sendCalls.forEach { it.cancel() }
                    sync?.cancel(false)
                    exchange = null
                    cancelExchange = null
                }
                if (active) {
                    state = "paused"
                    wholePause = null
                    lan?.apply { pause(); lastContact = null }
                }
                lock.notifyAll()
            }
        }
        val active get() = when (state) { "running", "paused" -> true; else -> false }
        val visible get() = active || state == "failed" || state == "retrying"
        @Volatile private var message = ""
        @Volatile internal var fallbackReason = ""
            private set
        private var failure = ""
        private var retryAction: (() -> Unit)? = null
        private var cleanup: (() -> Unit)? = null

        internal fun disconnectControl() = synchronized(lock) {
            lan = null
            sync?.cancel(false)
            exchange = null
            connectionAllowed = { true }
        }
        fun note(message: String) { this.message = message }
        fun fallback(reason: String) { fallbackReason = reason }
        @Synchronized fun setBytes(position: Long) {
            this.position = position.coerceAtLeast(0)
            previous = bytes
            speed = 0L
            mark = System.currentTimeMillis()
        }

        fun retryCleanup(clean: () -> Unit) {
            synchronized(lock) {
                if (active || state == "failed" || state == "retrying") cleanup = clean
                else if (state == "cancelled") retries.execute(clean)
            }
        }
        fun retry() {
            val run = synchronized(lock) {
                if (state != "failed") return
                val callback = retryAction ?: return
                heldForRemoval = false // explicit retry of the original checkpoint only
                state = "retrying"
                callback
            }
            retries.execute {
                synchronized(lock) {
                    if (rows[id] !== this) return@execute
                    if (heldForRemoval) {
                        state = "failed"
                        return@execute
                    }
                }
                val error = runCatching { run() }.exceptionOrNull()
                // A successful retry registers another Job with the same batch and index.
                synchronized(lock) {
                    if (rows[id] === this && state == "retrying") {
                        failure = error?.message?.takeIf { it.isNotBlank() } ?: "未能重新启动传输，请重试"
                        state = "failed"
                    }
                }
            }
        }
        private var onCancel: (() -> Unit)? = null
        private var sendLedger: LanSendLedger? = null
        private var cancelExchange: (() -> Unit)? = null
        private var wholeCancel = false
        private var batchHeader = false
        @Volatile internal var stopSaved = true
            private set

        private var allowCancel: (() -> Boolean)? = null
        internal fun bindLanSender(ledger: LanSendLedger, authorized: () -> Boolean) = synchronized(lock) {
            require(sending && batch == ledger.id && total == ledger.sources.size && index in ledger.sources.indices)
            sendLedger = ledger
            allowCancel = authorized
            if (state == "cancelled") stopSaved = ledger.stopSending(index, wholeCancel)
        }

        private fun stop(whole: Boolean, fromPeer: Boolean) {
            wholeCancel = whole || gapControl != null
            sendLedger?.let { ledger ->
                batchHeader = !fromPeer && whole && total > 1 && ledger.controlled
                stopSaved = if (wholeCancel || !ledger.cancelled) ledger.stopSending(index, wholeCancel)
                    else !ledger.stopUnconfirmed
            } ?: onCancel?.invoke()
        }
        internal fun bindLanCancellation(cancel: () -> Unit) = synchronized(lock) {
            if (state == "cancelled") cancel() else onCancel = cancel
        }
        fun dismiss(cancel: Boolean = false, whole: Boolean = false) {
            synchronized(lock) {
                if (state != "failed" || !rows.remove(id, this)) return
                if (cancel) stop(whole, false)
                state = "cancelled"
                retryAction = null
                cleanup?.let { retries.execute(it) }
                cleanup = null
            }
        }
        fun replacedBy(next: Job) {
            synchronized(lock) {
                sync?.cancel(false)
                exchange = null
                if (active) state = "cancelled"
                // The retry may still need the partial file. Transfer its cleanup ownership.
                if (state == "retrying" || state == "failed") cleanup?.let { next.retryCleanup(it) }
                cleanup = null
                retryAction = null
                lock.notifyAll()
            }
        }
        private var wholePause: Any? = null
        private var gapControl: LanExplicitControl? = null
        internal val sendingGap get() = synchronized(lock) { gapControl != null }
        fun action(value:String,fromPeer:Boolean=false, whole: Any? = null) {
            synchronized(lock){
                if(!active || (expiredSend && (fromPeer || value != "cancelled"))) return
                if (value == "paused") removalOnly = false
                val control = lan
                if (sending && !fromPeer && value == "paused") {
                    // A later batch click cannot claim a prior individual pause or removal hold.
                    if (whole != null && state == "paused" && wholePause == null) return
                    wholePause = whole
                }
                if (control != null && !fromPeer) {
                    when (value) {
                        "paused" -> control.pause()
                        "cancelled" -> control.click = null
                        "running" -> {
                            if (control.negotiated) {
                                val click = control.continueOnce(sending, LanExplicitControl.now()) ?: return
                                if (control === gapControl) control.click = click
                                else control.sendOnce?.let { send -> workers.execute { send(click) } }
                                return
                            }
                            control.localPause = ""
                        }
                    }
                }
                if(fromPeer) seen=System.currentTimeMillis()
                if(value=="cancelled") {
                    stop(whole != null, fromPeer)
                    state=value
                    if (!fromPeer) cancelExchange?.let { workers.execute(it) }
                } else if(value=="running" || value=="paused") {
                    if(fromPeer) remote=value else {
                        if (value == "running") heldForRemoval = false
                        state=value
                    }
                }
                lock.notifyAll()
            }
            if(!fromPeer) exchange?.let {workers.execute(it)}
        }
        @Volatile internal var controlled = false
            private set
        internal fun bindLanReceiver(from: String, to: String, allowed: (AirClipConfig) -> Boolean) =
            bindLanReceiver(from, to, false, allowed)

        internal fun bindLanReceiver(from: String, to: String, controlled: Boolean, allowed: (AirClipConfig) -> Boolean) = synchronized(lock) {
            if (sending || from.isBlank() || to.isBlank() || from == to) return@synchronized
            this.controlled = controlled
            lan = LanExplicitControl(from, to).also {
                it.receiverAllowed = allowed
                it.negotiated = receiveGap || controlled
                if (state == "paused") it.pause()
            }
        }

        private fun unlock(control: LanExplicitControl) {
            if (!active) return
            heldForRemoval = false
            state = "running"
            control.localPause = ""
            lock.notifyAll()
        }

        internal fun receiveControl(config: AirClipConfig, from: String, to: String,
                                    frame: LanExplicitControl.Frame, now: Long, authorized: Boolean): JSONObject? = synchronized(lock) {
            val c = lan ?: return null
            if (sending || rows[id] !== this || route != "lan" || c.from != from || c.to != to ||
                (!active && state != "cancelled")) return null
            if (!authorized || c.receiverAllowed?.invoke(config) != true) {
                c.click = null
                c.lastContact = null
                return null
            }
            c.negotiated = true
            c.lastContact = now
            val click = c.click
            c.click = null
            action(frame.state, true)
            c.peerPause = frame.pause
            var resume = ""
            if (active) {
                if (click != null && c.applies(click, frame.pause, now)) {
                    resume = click.peer
                    if (resume.isNotEmpty()) remote = "running"
                    unlock(c)
                }
                if (frame.resume.isNotEmpty() && frame.resume == c.localPause) unlock(c)
            }
            LanExplicitControl.Frame(state, if (state == "paused") c.localPause else "", resume).response(id, groupCommand)
        }

        // Called only under the registry monitor. Do not finish a control slot as a file.
        internal fun retireGap(requireRunning: Boolean): Boolean = synchronized(lock) {
            check(receiveGap)
            if (requireRunning && (state != "running" || remote != "running" || heldForRemoval ||
                    rows[id] !== this || !LanExplicitControl.fresh(lan?.lastContact, LanExplicitControl.now()))) return false
            state = "cancelled"
            lan = null
            rows.remove(id, this)
            lock.notifyAll()
            true
        }

        internal fun legacyPeer(value: String): String = synchronized(lock) {
            if (lan?.negotiated != true) action(value, true)
            state
        }

        private var connectionAllowed: () -> Boolean = { true }
        fun await(enabled: (() -> Boolean)? = null) {
            if (enabled?.invoke() == false) throw IOException("服务器已断开或配置已更改")
            while (true) {
                val allowed = synchronized(lock) {
                    if (expiredSend) throw IOException("已暂停，请重新核对原任务")
                    if (!active) throw IOException("传输已取消")
                    if (state != "paused" && remote != "paused") return
                    lock.wait(1000)
                    if (!active) throw IOException("传输已取消")
                    connectionAllowed
                }
                // A paused transfer cannot rely on the next read to notice a disconnect.
                if (!allowed() || enabled?.invoke() == false) throw IOException("服务器已断开或配置已更改")
            }
        }
        @Synchronized fun progress(n:Long) {
            position=maxOf(bytes,n);val now=System.currentTimeMillis()
            if(now-mark>=250){speed=(bytes-previous)*1000/(now-mark);previous=bytes;mark=now}
        }
        fun wrap(source:InputStream)=object:FilterInputStream(source){
            override fun read(b:ByteArray,off:Int,len:Int):Int {await();val n=super.read(b,off,len);if(n>0)progress(bytes+n);return n}
            override fun read():Int {await();val n=super.read();if(n>=0)progress(bytes+1);return n}
        }
        internal fun bindGap(c: LanExplicitControl) = synchronized(lock) {
            check(sending && rows[id] === this && active && (route.isEmpty() || route == "lan") && lan == null)
            route = "lan"
            c.negotiated = true
            if (state == "paused") c.pause()
            gapControl = c
            lan = c
        }

        internal fun unbindGap(c: LanExplicitControl) = synchronized(lock) {
            if (lan === c) lan = null
            if (gapControl === c) gapControl = null
        }

        internal fun gapRequest(c: LanExplicitControl, builder: Request.Builder): LanExplicitControl.Click? = synchronized(lock) {
            check(rows[id] === this && lan === c && route == "lan" && active)
            val click = c.click?.takeIf { c.applies(it, c.peerPause, LanExplicitControl.now()) }
            c.click = null // a failed exchange may never replay a click
            builder.header("X-AirClip-State", state)
            c.headers(builder, state, click?.peer.orEmpty())
            click
        }

        internal fun gapLost(c: LanExplicitControl) = synchronized(lock) {
            c.click = null
            c.lastContact = null
        }

        internal fun gapReply(c: LanExplicitControl, frame: LanExplicitControl.Frame,
                              click: LanExplicitControl.Click?, at: Long, epoch: String): Boolean {
            var resumeBatch: Any? = null
            val ready = synchronized(lock) {
                check(rows[id] === this && lan === c && route == "lan" && active)
                val now = LanExplicitControl.now()
                check(LanExplicitControl.fresh(at, now))
                if (expiredSend || epoch != removalEpoch) return false
                c.lastContact = now
                action(frame.state, true)
                check(active)
                val clicked = click != null && c.applies(click, c.peerPause, now) && frame.pause.isEmpty()
                c.peerPause = frame.pause
                if (clicked || (frame.resume.isNotEmpty() && frame.resume == c.localPause)) {
                    resumeBatch = wholePause
                    wholePause = null
                    unlock(c)
                    false // always publish running before handing off to a new file
                } else state == "running" && remote == "running"
            }
            // Never nest job locks. The marker, not batch identity alone, ties siblings together.
            resumeBatch?.let { marker ->
                rows.values.filter { it.sending && it.batch == batch && it.index > index }.forEach {
                    it.resumeSibling(marker)
                }
            }
            return ready
        }

        private fun resumeSibling(marker: Any) = synchronized(lock) {
            if (wholePause === marker && state == "paused" && !heldForRemoval && lan == null) {
                wholePause = null
                state = "running"
                lock.notifyAll()
            }
        }

        internal fun connectLan(client: OkHttpClient, endpoint: String, token: String, req: PushItemRequest,
                                enabled: () -> Boolean = { true }): Unit = synchronized(lock) {
            if (!active || expiredSend) return@synchronized
            require(route.isEmpty() || route == "lan")
            route = "lan"
            require(sending && req.batchId == batch && req.batchIndex == index && req.batchTotal == total)
            require(req.fromDeviceId.isNotBlank() && req.toDeviceId.isNotBlank() && req.fromDeviceId != req.toDeviceId)
            val url = Request.Builder().url(endpoint).build().url
            require(url.isHttps && url.encodedPath == "/api/v1/lan/control" && url.query == null && url.fragment == null)
            val previous = lan
            val c = LanExplicitControl(req.fromDeviceId, req.toDeviceId)
            if (previous != null) {
                require(c.from == previous.from && c.to == previous.to)
                c.negotiated = previous.negotiated
                c.peerPause = previous.peerPause
                c.localPause = previous.localPause
            }
            if (state == "paused" && c.localPause.isEmpty()) c.pause()
            lan = c // object identity is the connection generation, including an address-only rebind
            sync?.cancel(false)
            connectionAllowed = enabled
            val http = client.newBuilder().callTimeout(LanExplicitControl.TIMEOUT, TimeUnit.MILLISECONDS)
                .retryOnConnectionFailure(false).followRedirects(false).followSslRedirects(false).build()
            val serial = Any()
            val authorized = allowCancel ?: enabled
            fun send(command: LanExplicitControl.Click?, cancelling: Boolean = false) {
                val epoch = removalEpoch
                val at = command?.at ?: LanExplicitControl.now()
                if (cancelling) {
                    if (!authorized()) return
                } else if (!enabled()) return
                val request = synchronized(lock) {
                    if (expiredSend || rows[id] !== this || lan !== c || route != "lan") return
                    if (cancelling) {
                        if (state != "cancelled" && state != "done") return
                    } else if (!active) return
                    val outgoing = if (cancelling) "cancelled" else state
                    if (command != null && (!active || !c.applies(command, c.peerPause, LanExplicitControl.now()))) return
                    val builder = Request.Builder().url(url).post(ByteArray(0).toRequestBody())
                        .header("Authorization", "Bearer $token").header("X-AirClip-Task", id)
                        .header("X-AirClip-Group", groupCommand).header("X-AirClip-State", outgoing)
                        .header("X-AirClip-Side", "send")
                    if (cancelling && batchHeader) builder.header("X-AirClip-Cancel-Batch", "1")
                    c.headers(builder, outgoing, command?.peer.orEmpty())
                    builder.build()
                }
                val remaining = LanExplicitControl.TIMEOUT - (LanExplicitControl.now() - at)
                if (remaining <= 0) return
                val call = http.newCall(request)
                call.timeout().timeout(remaining, TimeUnit.MILLISECONDS)
                val json = call.execute().use { response ->
                    if (response.code != 200) return
                    val body = response.peekBody(4097).bytes()
                    if (body.size > 4096) return
                    val parser = org.json.JSONTokener(String(body, Charsets.UTF_8))
                    val obj = parser.nextValue() as? JSONObject ?: return
                    if (parser.nextClean() != '\u0000') return
                    obj
                }
                if (!enabled()) return
                val frame = LanExplicitControl.reply(json, id)
                var group = ""
                synchronized(lock) {
                    val now = LanExplicitControl.now()
                    if (expiredSend || epoch != removalEpoch || rows[id] !== this || lan !== c || !active || route != "lan" ||
                        !LanExplicitControl.fresh(at, now)) return
                    if (frame == null) {
                        if (c.negotiated || json.has("control_version") || json.has("task") || json.has("resume_id") || json.has("pause_id")) return
                        if (heldForRemoval) return
                        group = json.optString("group")
                        action(json.optString("state"), true)
                    } else {
                        c.negotiated = true
                        c.lastContact = now
                        // Only a fresh v1 reply for this exact active job may carry a
                        // durable whole-batch command. A bare cancelled is per-item.
                        val stamp = (json.opt("group") as? String)?.let { tag ->
                            if (tag.endsWith("/cancelled")) tag.removeSuffix("/cancelled").toLongOrNull() else null
                        }
                        val stopBatch = frame.state == "cancelled" && frame.resume.isEmpty() &&
                            sendLedger?.controlled == true && stamp != null && stamp > lastGroup
                        action(frame.state, true, if (stopBatch) c else null)
                        if (!active) return
                        val clicked = command != null && c.applies(command, c.peerPause, now) &&
                            (frame.pause.isEmpty() || frame.pause == command.peer)
                        c.peerPause = frame.pause
                        if (clicked || (frame.resume.isNotEmpty() && frame.resume == c.localPause)) {
                            val wasPaused = state == "paused"
                            unlock(c)
                            // Publish the acknowledged local transition before the next periodic tick.
                            if (wasPaused) exchange?.let { workers.execute(it) }
                        }
                    }
                }
                if (group.isNotEmpty()) remoteGroup(batch, group)
            }
            fun attempt(command: LanExplicitControl.Click?) {
                // Do not overlap a heartbeat and an explicit exchange. A queued click has
                // only the remainder of its original deadline, never another poll cycle.
                synchronized(serial) { runCatching { send(command) } }
            }
            cancelExchange = { synchronized(serial) { runCatching { send(null, cancelling = true) } }; Unit }
            c.sendOnce = { attempt(it) }
            val poll: () -> Unit = { attempt(null) }
            exchange = poll
            sync = workers.scheduleWithFixedDelay(poll, 350, 450, TimeUnit.MILLISECONDS)
        }

        fun connect(client:OkHttpClient, endpoint:String, token:String, enabled: () -> Boolean = { true }): Unit = synchronized(lock) {
            if(!active)return@synchronized
            sync?.cancel(false)
            connectionAllowed = enabled
            lan = null
            val http=client.newBuilder().callTimeout(2500,TimeUnit.MILLISECONDS).build()
            val poll:()->Unit={
                val epoch = removalEpoch
                if (rows[id] === this && !heldForRemoval && enabled()) runCatching {
                    val req=Request.Builder().url(endpoint).post(ByteArray(0).toRequestBody())
                        .header("Authorization","Bearer $token").header("X-AirClip-Task",id)
                        .header("X-AirClip-Group",groupCommand)
                        .header("X-AirClip-State",state).header("X-AirClip-Side",if(sending) "send" else "receive").build()
                    http.newCall(req).execute().use {response -> if(response.isSuccessful) {
                        val json=JSONObject(response.body?.string().orEmpty())
                        if (epoch == removalEpoch && rows[id] === this && !heldForRemoval && synchronized(lock) { lan == null }) {
                            if (sending) remoteGroup(batch,json.optString("group"))
                            action(json.optString("state"),true)
                        }
                    }}
                }
                Unit
            }
            exchange=poll
            sync=workers.scheduleWithFixedDelay(poll,350,450,TimeUnit.MILLISECONDS)
        }
        fun fail(reason: String, retry: (() -> Unit)? = null) = complete(false, reason, retry)
        fun finish(ok: Boolean) = complete(ok, "", null)
        private fun complete(ok: Boolean, reason: String, retry: (() -> Unit)?) {
            synchronized(lock) {
                // Cancellation stops future work, but cannot undo a verified publication.
                if (active || (ok && state == "cancelled" && sendLedger?.state(index) == LanSendLedger.State.DELIVERED)) {
                    if (ok) {
                        if (size > 0L) position = size
                        cleanup = null
                        state = "done"
                    } else {
                        failure = if (expiredSend && sendLedger != null)
                            "已暂停，请在局域网发送记录中核对后手动继续，待确认项不会重投"
                        else if (heldForRemoval && retry == null)
                            "连接已中断，无法安全续传，请核对接收结果后重新确认" else
                            reason.ifBlank { "传输中断，请检查连接后重试" }
                        retryAction = if (expiredSend) null else retry
                        state = "failed"
                    }
                } else if (state == "cancelled") {
                    exchange?.let { workers.execute(it) }
                    cleanup?.let { retries.execute(it) }
                    cleanup = null
                }
                sync?.cancel(false)
                exchange = null
                allowCancel = null
                cancelExchange = null
                connectionAllowed = { true }
                lock.notifyAll()
            }
            refreshService()
        }
        fun map(): Map<String, Any> = synchronized(lock) {
            mapOf(
                "id" to id, "batch" to batch, "index" to index, "total" to total,
                "name" to name, "peer" to peer, "sending" to sending, "size" to size, "gap" to receiveGap,
                "sendGap" to sendingGap,
                "gapOnline" to ((receiveGap || sendingGap) && LanExplicitControl.fresh(lan?.lastContact, LanExplicitControl.now())),
                "bytes" to bytes, "route" to route, "state" to state, "remote" to (remote == "paused"),
                "speed" to if (state == "running" && remote != "paused") speed else 0L,
                "note" to (if (heldForRemoval && state == "paused") "已暂停，请手动继续" else message),
                "fallback" to fallbackReason, "error" to failure,
                "canResumePeer" to (active && remote == "paused" && lan?.let {
                    it.negotiated && it.peerPause.isNotEmpty() && LanExplicitControl.fresh(it.lastContact, LanExplicitControl.now())
                } == true),
                "canRetry" to (state == "failed" && retryAction != null)
            )
        }
    }
    @Synchronized fun add(job:Job):Job {
        val previous = rows[job.id]
        if (previous !== job && previous?.heldForRemoval == true) {
            // Never silently replace a paused stream with a new incoming connection.
            // A retry already entering its callback must also inherit the hold.
            check(previous.state == "retrying") { "原任务已暂停，请先确认原任务" }
            job.holdForRemoval()
        }
        if (rows.values.none { it.active } && rows.values.none { it.batch == job.batch }) {
            val retained = rows.values.filter { it.visible }.map { it.batch }.toSet()
            rows.values.filter { it.batch !in retained }.forEach { rows.remove(it.id, it) }
        }
        rows.put(job.id, job)?.takeUnless { it === job }?.replacedBy(job)
        return job
    }
    fun get(batch:String,index:Int)=rows["$batch:$index"]
    fun get(meta:AirClipReceiverSink.IncomingMeta)=get(meta.batchId,meta.batchIndex)
    fun get(req:PushItemRequest)=get(req.batchId,req.batchIndex)
    // Legacy stream creation lives inside the sink. Scope the authenticated identity
    // to that one synchronous call, not to a global task-name lookup.
    private val streamOwner = ThreadLocal<Pair<AirClipReceiverSink.IncomingMeta, AirClipConfig>>()
    internal fun <T> withLanReceiver(meta: AirClipReceiverSink.IncomingMeta, original: AirClipConfig, block: () -> T): T {
        streamOwner.set(meta to original)
        return try { block() } finally { streamOwner.remove() }
    }
    fun receive(context:Context?,meta:AirClipReceiverSink.IncomingMeta):Job {
        val job=add(Job(meta.batchId,meta.batchIndex,meta.batchTotal,meta.filename,meta.fromDeviceName,meta.size,false))
        job.route=meta.mode
        if (meta.mode == "lan") streamOwner.get()?.takeIf { it.first === meta }?.second?.let { original ->
            job.bindLanReceiver(meta.fromDeviceId, original.deviceId) { it.allowsTransfer(original, meta.fromDeviceId, LAN) }
        }
        if(context!=null && meta.kind!="text") {
            if(meta.mode!="lan") {
                val prefs = AirClipPrefs(context)
                val cfg = prefs.loadConfig()
                val server = cfg.normalizedServerUrl()
                if (cfg.effectiveVpsEnabled && cfg.token.isNotBlank() && server.isNotBlank()) {
                    job.connect(AirClipNet.relayHttpClient, "$server/api/v1/relay/control", cfg.token) {
                        val current = prefs.loadConfig()
                        current.effectiveVpsEnabled && current.token == cfg.token &&
                            current.normalizedServerUrl() == server
                    }
                }
            }
            synchronized(this){if(receiverContext==null){receiverContext=context.applicationContext;refreshService()}}
        }
        return job
    }
    @Synchronized fun refreshService(){
        val ctx=receiverContext?:return
        val intent=Intent(ctx,ReceiveProgressService::class.java)
        if (!needsReceiverService()) { ctx.stopService(intent); receiverContext = null }
        else if (hasActiveReceiver()) runCatching {androidx.core.content.ContextCompat.startForegroundService(ctx,intent)}
    }
    fun group(id:String)=rows[id]?.groupCommand.orEmpty()
    @Synchronized fun remoteGroup(batch:String,command:String){
        val stamp=command.substringBefore('/').toLongOrNull()?:return
        val state=command.substringAfter('/')
        if (rows.values.any { it.batch == batch && it.sendingGap }) return
        rows.values.filter {it.batch==batch && it.sending && stamp>it.lastGroup}.forEach {
            it.lastGroup=stamp
            it.action(state,true)
        }
    }
    fun action(ids: List<String>, state: String, whole: Boolean = false): Boolean =
        if (state == "cancelled") synchronized(Routes) { applyActions(ids, state, whole) }
        else applyActions(ids, state, whole)

    @Synchronized private fun applyActions(ids: List<String>, state: String, whole: Boolean): Boolean {
        var saved = true
        val command = "${System.currentTimeMillis()}/$state"
        val marker = if (whole && (state == "paused" || state == "cancelled")) Any() else null
        // A batch continue during a gap is a single click, not permission for offline siblings.
        val gaps = if (whole && state == "running") ids.mapNotNull { rows[it] }
            .filter { it.sendingGap }.associateBy { it.batch } else emptyMap()
        ids.forEach { id ->
            val job = rows[id]
            if (state == "cancelled" && id.startsWith("gap:")) {
                if (job?.receiveGap != true || !LanReceiveGaps.cancelLocal(job)) saved = false
                return@forEach
            }
            if (job == null) return@forEach
            if (whole && state == "cancelled" && !job.sending && !job.receiveGap) {
                val result = LanReceiveGaps.cancelActiveLocal(job)
                if (result != null) {
                    if (!result) saved = false else job.groupCommand = command
                    return@forEach
                }
            }
            if (job.sending && job.batch in gaps && gaps[job.batch] !== job) return@forEach
            when (state) {
                "retry" -> job.retry()
                "dismiss" -> job.dismiss()
                "running", "paused", "cancelled" -> {
                    if (state == "cancelled" && job.state == "failed") job.dismiss(cancel = true, whole = whole)
                    else if (job.active) {
                        if (whole && !job.sending) job.groupCommand = command
                        job.action(state, whole = marker)
                    }
                    if (state == "cancelled" && !job.stopSaved) saved = false
                }
            }
        }
        return saved
    }
    fun peer(id:String,value:String):String {
        val job=rows[id]?.takeUnless{it.sending || it.receiveGap}?:return "running"
        return job.legacyPeer(value)
    }
    internal fun lanPeer(config: AirClipConfig, headers: Map<String, String>, frame: LanExplicitControl.Frame,
                         authorized: Boolean, now: Long = LanExplicitControl.now()): JSONObject? {
        val job = rows[headers["x-airclip-task"] ?: return null]?.takeUnless { it.receiveGap } ?: return null
        return job.receiveControl(config, headers["x-airclip-from-id"].orEmpty(),
            headers["x-airclip-to-id"].orEmpty(), frame, now, authorized)
    }
    // Job.peer is a display name. Never infer that a transfer is unrelated from that name.
    @Synchronized internal fun blocksDeviceDeletion() = receiptGap || rows.values.any { it.active || it.state == "retrying" }
    fun hasActiveReceiver() = rows.values.any { !it.sending && !it.receiveGap && it.active }
    fun snapshot():List<Map<String,Any>> {
        val jobs = rows.values.toList()
        val live = jobs.filter { it.visible }.map { it.batch }.toSet()
        return jobs.filter { it.batch in live && (it.visible || it.state == "done") }
            .sortedWith(compareBy<Job> { it.start }.thenBy { it.index }).map { it.map() }
    }
}
