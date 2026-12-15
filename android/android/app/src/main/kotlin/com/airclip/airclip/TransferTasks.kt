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
    private var receiverContext: Context? = null
    class Job(val batch:String, val index:Int, val total:Int, val name:String, val peer:String, val size:Long, val sending:Boolean) {
        val id = "$batch:$index"
        val start = System.currentTimeMillis()
        @Volatile var groupCommand=""
        var lastGroup=0L
        @Volatile var route=""
        @Volatile var state="running"
        @Volatile var remote="running"
        @Volatile var bytes=0L
        @Volatile var speed=0L
        @Volatile var seen=start
        private var mark=start
        private var previous=0L
        private val lock=java.lang.Object()
        private var sync:java.util.concurrent.ScheduledFuture<*>?=null
        @Volatile private var exchange:(()->Unit)?=null
        val active get()=state=="running" || state=="paused"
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
        fun await() {
            synchronized(lock){
                while(state=="paused" || (state=="running" && remote=="paused")) lock.wait(1000)
                if(!active) throw IOException("传输已取消")
            }
        }
        @Synchronized fun progress(n:Long) {
            bytes=maxOf(bytes,n);val now=System.currentTimeMillis()
            if(now-mark>=250){speed=(bytes-previous)*1000/(now-mark);previous=bytes;mark=now}
        }
        fun wrap(source:InputStream)=object:FilterInputStream(source){
            override fun read(b:ByteArray,off:Int,len:Int):Int {await();val n=super.read(b,off,len);if(n>0)progress(bytes+n);return n}
            override fun read():Int {await();val n=super.read();if(n>=0)progress(bytes+1);return n}
        }
        @Synchronized fun connect(client:OkHttpClient, endpoint:String, token:String, enabled: () -> Boolean = { true }) {
            if(!active)return
            sync?.cancel(false)
            val http=client.newBuilder().callTimeout(2500,TimeUnit.MILLISECONDS).build()
            val poll:()->Unit={
                if (enabled()) runCatching {
                    val req=Request.Builder().url(endpoint).post(ByteArray(0).toRequestBody())
                        .header("Authorization","Bearer $token").header("X-AirClip-Task",id)
                        .header("X-AirClip-Group",groupCommand)
                        .header("X-AirClip-State",state).header("X-AirClip-Side",if(sending) "send" else "receive").build()
                    http.newCall(req).execute().use {response -> if(response.isSuccessful) {
                        val json=JSONObject(response.body?.string().orEmpty())
                        if(sending) remoteGroup(batch,json.optString("group"))
                        action(json.optString("state"),true)
                    }}
                }
                Unit
            }
            exchange=poll
            sync=workers.scheduleWithFixedDelay(poll,350,450,TimeUnit.MILLISECONDS)
        }
        fun finish(ok:Boolean){
            synchronized(lock){if(active)state=if(ok)"done" else "failed";lock.notifyAll()}
            sync?.cancel(false)
            if(state=="cancelled")exchange?.let {workers.execute(it)}
            exchange=null
            if(ok && size>0)bytes=size
            refreshService()
        }
        fun map()=mapOf("id" to id,"batch" to batch,"index" to index,"total" to total,"name" to name,"peer" to peer,"sending" to sending,"size" to size,"bytes" to bytes,"route" to route,"state" to state,"remote" to (remote=="paused"),"speed" to if(state=="running" && remote!="paused")speed else 0L)
    }
    @Synchronized fun add(job:Job):Job {
        if(rows.values.none {it.active} && rows.values.none{it.batch==job.batch}) rows.clear()
        rows[job.id]=job
        return job
    }
    fun get(batch:String,index:Int)=rows["$batch:$index"]
    fun get(meta:AirClipReceiverSink.IncomingMeta)=get(meta.batchId,meta.batchIndex)
    fun get(req:PushItemRequest)=get(req.batchId,req.batchIndex)
    fun receive(context:Context?,meta:AirClipReceiverSink.IncomingMeta):Job {
        val job=add(Job(meta.batchId,meta.batchIndex,meta.batchTotal,meta.filename,meta.fromDeviceName,meta.size,false))
        job.route=meta.mode
        if(context!=null && meta.kind!="text") {
            if(meta.mode!="lan") {
                val prefs = AirClipPrefs(context)
                val cfg = prefs.loadConfig()
                if(cfg.effectiveVpsEnabled) job.connect(AirClipNet.relayHttpClient,cfg.normalizedServerUrl()+"/api/v1/relay/control",cfg.token) { !prefs.loadConfig().disconnected }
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
    fun action(ids:List<String>,state:String,whole:Boolean=false){
        val command="${System.currentTimeMillis()}/$state"
        ids.forEach {id->rows[id]?.let{ if(whole && !it.sending) it.groupCommand=command;it.action(state)}}
    }
    fun peer(id:String,value:String):String {
        val job=rows[id]?.takeUnless{it.sending}?:return "running"
        job.action(value,true);return job.state
    }
    fun snapshot():List<Map<String,Any>> {
        val live=rows.values.filter{it.active}.map{it.batch}.toSet()
        return rows.values.filter{it.batch in live && (it.active || it.state=="done")}.sortedWith(compareBy<Job>{it.start}.thenBy{it.index}).map{it.map()}
    }
}
