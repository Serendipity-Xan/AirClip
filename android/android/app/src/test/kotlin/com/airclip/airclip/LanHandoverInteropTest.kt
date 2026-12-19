package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlin.io.path.createTempDirectory

/** Drop an actual loopback TLS connection mid-file, never touch the host network configuration. */
class LanHandoverInteropTest {
    private val token = "synthetic-receipt-test"
    private val data = ByteArray(24 * 1024 * 1024 + 117) { (it * 53 + (it ushr 21)).toByte() }
    private fun temporary() = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "handover-").toFile()

    @Test(timeout = 18000) fun oppositePeerExplicitlyResumesEachLocalPause() {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary()
        val child = ProcessBuilder(exe, "-test.run=^TestAndroidReceiptPeer$", "-test.timeout=15s").directory(root).apply {
            environment()["AIRCLIP_JVM_RECEIPT_FIXTURE"] = "1"
            environment()["AIRCLIP_CONTROL_TEST"] = "1"
        }.start()
        val req = PushItemRequest("phone","fixture","desk","b_"+"6".repeat(32),0,1,"file","fixture.bin","application/octet-stream",3L)
        val job = TransferTasks.add(TransferTasks.Job(req.batchId,0,1,req.filename,"desk",3L,true))
        job.route = "lan"
        try {
            val (address, pin) = child.inputStream.bufferedReader().readLine().split(' ')
            require(address.startsWith("127.0.0.1:"))
            val resumed = java.util.concurrent.CountDownLatch(1)
            val seen = java.util.concurrent.CountDownLatch(1)
            val active = java.util.concurrent.CountDownLatch(1)
            val client = AirClipNet.getLanHttp1Client(pin).newBuilder().addInterceptor { chain ->
                val reply = chain.proceed(chain.request())
                val body = org.json.JSONObject(reply.peekBody(4096).string())
                if (body.optString("pause_id").isNotEmpty()) seen.countDown()
                if (chain.request().header("X-AirClip-Resume-Id") != null && body.optString("state") == "running") active.countDown()
                if (body.optString("resume_id").isNotEmpty()) resumed.countDown()
                reply
            }.build()
            job.connectLan(client,"https://$address/api/v1/lan/control",token,req)
            check(seen.await(4,TimeUnit.SECONDS))
            // Interceptors signal just before the production parser updates job state.
            val until = System.nanoTime() + TimeUnit.SECONDS.toNanos(2)
            while (job.map()["canResumePeer"] != true && System.nanoTime() < until) Thread.yield()
            assertEquals(true,job.map()["canResumePeer"])
            TransferTasks.action(listOf(job.id),"running",true)
            check(active.await(4,TimeUnit.SECONDS))
            job.await()
            job.action("paused")
            check(resumed.await(4,TimeUnit.SECONDS))
            job.await()
            assertEquals("running",job.state)
            assertEquals("running",job.remote)
            child.outputStream.close()
            check(child.waitFor(3,TimeUnit.SECONDS) && child.exitValue()==0)
        } finally {
            job.finish(true)
            if (child.isAlive) child.destroyForcibly().waitFor(5,TimeUnit.SECONDS)
            root.deleteRecursively()
        }
    }

    @Test(timeout = 110000) fun androidRediscoversSameWindowsReceiver() {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary()
        val child = ProcessBuilder(exe, "-test.run=^TestAndroidReceiptPeer$", "-test.timeout=100s").directory(root).apply {
            environment()["AIRCLIP_JVM_RECEIPT_FIXTURE"] = "1"
            environment()["AIRCLIP_HANDOVER"] = "1"
        }.start()
        try {
            val lines = child.inputStream.bufferedReader()
            val (old, next, pin) = lines.readLine().split(' ')
            require(old.startsWith("127.0.0.1:") && next.startsWith("127.0.0.1:") && next != old)
            val req = PushItemRequest("phone", "fixture", "desk", "b_" + "5".repeat(32), 0, 1, "video", "handover.mp4", "video/mp4", data.size.toLong(), receiptSha256 = AirClipNet.sha256Hex(data))
            val calls = AtomicInteger()
            val firstMiss = AtomicLong()
            val blackoutMs = if (System.getenv("AIRCLIP_SHORT_BREAK") == "1") 30000L else 0L
            val result = AirClipNet.streamPushLanMultipart(old, pin, token, req,
                chunkReader = AirClipNet.RandomAccessChunkReader { offset, length -> data.copyOfRange(offset.toInt(), offset.toInt()+length) },
                fallbackStreamProvider = { error("unexpected fallback") }, onProgress = {}, rediscover = {
                    calls.incrementAndGet()
                    firstMiss.compareAndSet(0L, System.nanoTime())
                    if (TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - firstMiss.get()) < blackoutMs) emptyList()
                    else listOf(DeviceInfo("desk", "fixture", "windows", false, listOf(next), pin, 0L))
                })
            assertTrue(result.errorMessage, result.ok)
            assertTrue(calls.get() > 0)
            val elapsed = TimeUnit.NANOSECONDS.toMillis(System.nanoTime()-firstMiss.get())
            assertTrue(elapsed >= blackoutMs)
            child.outputStream.close()
            assertTrue(child.waitFor(5,TimeUnit.SECONDS))
            val counts = lines.readLine()
            assertEquals(0,child.exitValue())
            assertEquals("7 ${data.size} 1 1",counts)
            assertArrayEquals(data, File(root,"received").listFiles()!!.single().readBytes())
            println("android-to-windows blackoutMs=$blackoutMs recoveredMs=$elapsed discoveries=${calls.get()} parts=7 bytes=${data.size} init=1 complete=1 copies=1")
        } finally {
            if (child.isAlive) child.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            root.deleteRecursively()
        }
    }

    // Old endpoint is a transparent, test-only loopback pipe. TLS stays end-to-end.
    private class OldEndpoint(port: Int) : AutoCloseable {
        private val addr = InetAddress.getByName("127.0.0.1")
        private val listener = ServerSocket(0,16,addr)
        private val connections = ConcurrentHashMap.newKeySet<Socket>()
        private val workers = Executors.newCachedThreadPool()
        val address = "127.0.0.1:${listener.localPort}"
        init {
            workers.execute {
                while (!listener.isClosed) {
                    val client = runCatching { listener.accept() }.getOrNull() ?: break
                    val server = Socket(addr, port)
                    connections.add(client); connections.add(server)
                    if (listener.isClosed) { client.close(); server.close(); break }
                    for ((src,dst) in listOf(client to server,server to client)) {
                        workers.execute {
                            runCatching { src.getInputStream().copyTo(dst.getOutputStream()) }
                            src.close(); dst.close()
                            connections.remove(src); connections.remove(dst)
                        }
                    }
                }
            }
        }
        override fun close() {
            listener.close()
            connections.forEach { it.close() }
            workers.shutdownNow()
        }
    }

    @Test(timeout = 85000) fun windowsRediscoversSameAndroidReceiver() {
        val exe = System.getenv("AIRCLIP_OUTBOX_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary()
        val identity = SelfSignedTlsIdentity.generateNew("LAN handover fixture")
        val cfg = AirClipConfig("phone","phone","",token,"","",false,300,false,"system",0)
        val saved = File(root,"saved.mp4")
        File(root,"handover.mp4").writeBytes(data)
        val read = AtomicLong()
        val dropped = AtomicLong()
        lateinit var old: OldEndpoint
        val server = LanHttpsReceiverServer.createForTest(cfg,File(root,"incoming"),identity,
            streamReceiver = { _, _ -> error("unexpected single stream") },
            fileCommitter = { meta,file,_ ->
                file.copyTo(saved,overwrite=false)
                AirClipReceiverSink.ReceiveOutcome(true,file.length(),meta.kind)
            }, onChunkRead = { _, n ->
                read.addAndGet(n.toLong())
                if (dropped.compareAndSet(0L,System.nanoTime())) old.close()
            })
        val port = server.start(0)
        old = OldEndpoint(port)
        try {
            val child = ProcessBuilder(exe,"-test.run=^TestWindowsOutboxInterop$","-test.timeout=75s")
                .directory(root).redirectErrorStream(true).apply {
                    environment()["AIRCLIP_JVM_OUTBOX_PHASE"] = "handover"
                    environment()["AIRCLIP_JVM_OUTBOX_ADDR"] = old.address
                    environment()["AIRCLIP_JVM_OUTBOX_NEXT"] = "127.0.0.1:$port"
                    environment()["AIRCLIP_JVM_OUTBOX_PIN"] = identity.certFingerprintHex
                }.start()
            try {
                check(child.waitFor(78,TimeUnit.SECONDS))
                check(child.exitValue()==0) { child.inputStream.bufferedReader().readText() }
                assertTrue(dropped.get()!=0L)
                assertEquals(data.size.toLong(), read.get())
                assertArrayEquals(data,saved.readBytes())
                println("windows-to-android droppedOldEndpoint=true recoveredMs=${TimeUnit.NANOSECONDS.toMillis(System.nanoTime()-dropped.get())} completeChunkBytes=${read.get()} copies=1")
            } finally { if (child.isAlive) child.destroyForcibly().waitFor(5,TimeUnit.SECONDS) }
        } finally { old.close();server.stop();root.deleteRecursively() }
    }
}
