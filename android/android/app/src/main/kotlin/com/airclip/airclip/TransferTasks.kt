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

/** One entry per file, independent of how many chunk workers are active. */
object TransferTasks {
    private val rows = ConcurrentHashMap<String, Job>()
    private val workers = Executors.newScheduledThreadPool(3)
    // A retry can block on I/O or consent. Keep control polling independent.
    private val retries = Executors.newFixedThreadPool(3)
    private val requests = java.util.concurrent.atomic.AtomicLong()
    private var receiverContext: Context? = null
    class Job(val batch:String, val index:Int, val total:Int, val name:String, @Volatile var peer:String, val size:Long, val sending:Boolean) {
        val id = "$batch:$index"
        val start = System.currentTimeMillis()
        @Volatile var groupCommand=""
        var lastGroup=0L
        @Volatile var route=""
        @Volatile var state="running"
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
        val active get()=state=="running" || state=="paused"
        val visible get() = active || state == "failed" || state == "retrying"
        @Volatile private var message = ""
        @Volatile private var fallbackReason = ""
        private var failure = ""
        private var retryAction: (() -> Unit)? = null
        private var cleanup: (() -> Unit)? = null
        private var wanRequest = 0L
        private var wanAnswer: Boolean? = null

        fun note(message: String) { this.message = message }
        fun fallback(reason: String) { fallbackReason = reason }
        @Synchronized fun setBytes(position: Long) {
            this.position = position.coerceAtLeast(0)
            previous = bytes
            speed = 0L
            mark = System.currentTimeMillis()
        }

        /** Called on the transfer worker. Consent only applies to this specific request. */
        fun confirmWAN(): Boolean = confirmWAN(120_000L)
        internal fun confirmWAN(timeoutMs: Long): Boolean = synchronized(lock) {
            if (!active || wanRequest != 0L) return false
            wanRequest = requests.incrementAndGet()
            val deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs)
            try {
                while (active && wanAnswer == null) {
                    val left = deadline - System.nanoTime()
                    if (left <= 0L) return false
                    TimeUnit.NANOSECONDS.timedWait(lock, left)
                }
                active && wanAnswer == true && System.nanoTime() < deadline
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                false
            } finally {
                wanRequest = 0L
                wanAnswer = null
            }
        }
        fun answerWAN(request: Long, allow: Boolean) = synchronized(lock) {
            if (active && request > 0 && request == wanRequest && wanAnswer == null) {
                wanAnswer = allow
                lock.notifyAll()
            }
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
                state = "retrying"
                callback
            }
            retries.execute {
                if (rows[id] !== this) return@execute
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
        fun dismiss() {
            synchronized(lock) {
                if (state != "failed" || !rows.remove(id, this)) return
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
        fun action(value:String,fromPeer:Boolean=false) {
            synchronized(lock){
                if(!active) return
                if(fromPeer) seen=System.currentTimeMillis()
                if(value=="cancelled") state=value else if(value=="running" || value=="paused") {
                    if(fromPeer) remote=value else state=value
                }
                lock.notifyAll()
            }
            if(!fromPeer) exchange?.let {workers.execute(it)}
        }
        private var connectionAllowed: () -> Boolean = { true }
        fun await(enabled: (() -> Boolean)? = null) {
            if (enabled?.invoke() == false) throw IOException("服务器已断开或配置已更改")
            while (true) {
                val allowed = synchronized(lock) {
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
        fun connect(client:OkHttpClient, endpoint:String, token:String, enabled: () -> Boolean = { true }): Unit = synchronized(lock) {
            if(!active)return@synchronized
            sync?.cancel(false)
            connectionAllowed = enabled
            val http=client.newBuilder().callTimeout(2500,TimeUnit.MILLISECONDS).build()
            val poll:()->Unit={
                if (rows[id] === this && enabled()) runCatching {
                    val req=Request.Builder().url(endpoint).post(ByteArray(0).toRequestBody())
                        .header("Authorization","Bearer $token").header("X-AirClip-Task",id)
                        .header("X-AirClip-Group",groupCommand)
                        .header("X-AirClip-State",state).header("X-AirClip-Side",if(sending) "send" else "receive").build()
                    http.newCall(req).execute().use {response -> if(response.isSuccessful) {
                        val json=JSONObject(response.body?.string().orEmpty())
                        if(sending && rows[id] === this) remoteGroup(batch,json.optString("group"))
                        action(json.optString("state"),true)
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
                if (active) {
                    if (ok) {
                        if (size > 0L) position = size
                        cleanup = null
                        state = "done"
                    } else {
                        failure = reason.ifBlank { "传输中断，请检查连接后重试" }
                        retryAction = retry
                        state = "failed"
                    }
                } else if (state == "cancelled") {
                    exchange?.let { workers.execute(it) }
                    cleanup?.let { retries.execute(it) }
                    cleanup = null
                }
                sync?.cancel(false)
                exchange = null
                connectionAllowed = { true }
                lock.notifyAll()
            }
            refreshService()
        }
        fun map(): Map<String, Any> = synchronized(lock) {
            mapOf(
                "id" to id, "batch" to batch, "index" to index, "total" to total,
                "name" to name, "peer" to peer, "sending" to sending, "size" to size,
                "bytes" to bytes, "route" to route, "state" to state, "remote" to (remote == "paused"),
                "speed" to if (state == "running" && remote != "paused" && wanRequest == 0L) speed else 0L,
                "note" to message, "fallback" to fallbackReason, "error" to failure,
                "canRetry" to (state == "failed" && retryAction != null),
                "wanRequest" to if (active && wanAnswer == null) wanRequest else 0L
            )
        }
    }
    @Synchronized fun add(job:Job):Job {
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
    fun receive(context:Context?,meta:AirClipReceiverSink.IncomingMeta):Job {
        val job=add(Job(meta.batchId,meta.batchIndex,meta.batchTotal,meta.filename,meta.fromDeviceName,meta.size,false))
        job.route=meta.mode
        if(context!=null && meta.kind!="text") {
            if(meta.mode!="lan" && meta.mode!="usb") {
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
        if(rows.values.none{!it.sending&&it.active}) {ctx.stopService(intent);receiverContext=null}
        else runCatching {androidx.core.content.ContextCompat.startForegroundService(ctx,intent)}
    }
    fun group(id:String)=rows[id]?.groupCommand.orEmpty()
    @Synchronized fun remoteGroup(batch:String,command:String){
        val stamp=command.substringBefore('/').toLongOrNull()?:return
        val state=command.substringAfter('/')
        rows.values.filter {it.batch==batch && it.sending && stamp>it.lastGroup}.forEach {
            it.lastGroup=stamp
            it.action(state,true)
        }
    }
    fun action(ids: List<String>, state: String, whole: Boolean = false, request: Long = 0L) {
        val command = "${System.currentTimeMillis()}/$state"
        ids.forEach { id ->
            val job = rows[id] ?: return@forEach
            when (state) {
                "allowWan", "denyWan" -> job.answerWAN(request, state == "allowWan")
                "retry" -> job.retry()
                "dismiss" -> job.dismiss()
                "running", "paused", "cancelled" -> {
                    if (state == "cancelled" && job.state == "failed") job.dismiss()
                    else if (job.active) {
                        if (whole && !job.sending) job.groupCommand = command
                        job.action(state)
                    }
                }
            }
        }
    }
    fun peer(id:String,value:String):String {
        val job=rows[id]?.takeUnless{it.sending}?:return "running"
        job.action(value,true);return job.state
    }
    fun hasActiveReceiver() = rows.values.any { !it.sending && it.active }
    fun snapshot():List<Map<String,Any>> {
        val jobs = rows.values.toList()
        val live = jobs.filter { it.visible }.map { it.batch }.toSet()
        return jobs.filter { it.batch in live && (it.visible || it.state == "done") }
            .sortedWith(compareBy<Job> { it.start }.thenBy { it.index }).map { it.map() }
    }
}
