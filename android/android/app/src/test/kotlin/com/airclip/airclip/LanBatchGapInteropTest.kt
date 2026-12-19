package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlin.io.path.createTempDirectory

/** A real HTTPS success for file 6, no connection for file 7, then a new pinned address. */
class LanBatchGapInteropTest {
    private val token = "synthetic-receipt-test"
    private val delay = if (System.getenv("AIRCLIP_BATCH_BREAK") == "1") 30000L else 0L
    private fun payload(i: Int) = "synthetic-$i".toByteArray()
    private fun temporary() = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "batch-gap-").toFile()
    private fun elapsed(start: Long) = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start)

    @Test(timeout = 105000) fun windowsWaitsAfterSix() {
        val exe = System.getenv("AIRCLIP_OUTBOX_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary()
        val identity = SelfSignedTlsIdentity.generateNew("LAN batch fixture")
        val cfg = AirClipConfig("phone","fixture","",token,"","",false,300,false,"system",0)
        val count = AtomicInteger()
        val batch = AtomicReference<String>()
        val gapAt = AtomicLong()
        val oldPush = AtomicInteger()
        val gapPolls = AtomicInteger()
        val received = File(root, "received").apply { mkdirs() }
        fun receiver(old: Boolean) = LanHttpsReceiverServer.createForTest(cfg, File(root,"incoming"), identity,
            streamReceiver = { _, _ -> error("untracked request") },
            fileCommitter = { meta, file, _ ->
                val i = count.get()
                if (i == 0) batch.set(meta.batchId)
                check(meta.batchId == batch.get() && meta.batchTotal == 100 && meta.batchIndex == i)
                check(old == (i < 6) && file.readBytes().contentEquals(payload(i)))
                if (i == 6) check(elapsed(gapAt.get()) >= delay)
                file.copyTo(File(received,"item$i"),overwrite = false)
                if (count.incrementAndGet() == 6) gapAt.set(System.nanoTime())
                AirClipReceiverSink.ReceiveOutcome(true,file.length(),meta.kind)
            }, dropBeforeRequest = { path ->
                val unavailable = old && count.get() >= 6
                if (unavailable && path.endsWith("/push")) oldPush.incrementAndGet()
                if (!old && count.get() == 6 && path.endsWith("/control")) {
                    val row = TransferTasks.snapshot().singleOrNull {
                        it["batch"] == batch.get() && it["index"] == 6 && it["gap"] == true
                    }
                    if (row != null) {
                        val ids = listOf(row["id"] as String)
                        when (gapPolls.incrementAndGet()) {
                            1 -> TransferTasks.action(ids, "paused", true)
                            2 -> {
                                check(row["gapOnline"] == true)
                                TransferTasks.action(ids, "running", true)
                            }
                        }
                    }
                }
                unavailable
            })
        val a = receiver(true)
        val b = receiver(false)
        try {
            val old = "127.0.0.1:${a.start(0)}"
            val next = "127.0.0.1:${b.start(0)}"
            val child = ProcessBuilder(exe,"-test.run=^TestWindowsOutboxInterop$","-test.timeout=95s")
                .directory(root).redirectErrorStream(true).apply {
                    environment()["AIRCLIP_JVM_OUTBOX_PHASE"] = "batchGap"
                    environment()["AIRCLIP_JVM_OUTBOX_ADDR"] = old
                    environment()["AIRCLIP_JVM_OUTBOX_NEXT"] = next
                    environment()["AIRCLIP_JVM_OUTBOX_PIN"] = identity.certFingerprintHex
                }.start()
            try {
                check(child.waitFor(98,TimeUnit.SECONDS))
                val output = child.inputStream.bufferedReader().readText()
                check(child.exitValue()==0) { output.take(600) }
                assertEquals(0,oldPush.get())
                assertTrue("missing receiver pause and continue", gapPolls.get() >= 2)
                assertEquals(100,count.get())
                assertEquals(100,received.listFiles()!!.size)
                println("windows-to-android blackoutMs=$delay sixToFinishMs=${elapsed(gapAt.get())} before=6 after=94 stalePush=0 files=100 receiverPauseResume=true")
            } finally { if (child.isAlive) child.destroyForcibly().waitFor(5,TimeUnit.SECONDS) }
        } finally { a.stop(); b.stop(); root.deleteRecursively() }
    }

    @Test(timeout = 105000) fun androidWaitsAfterSix() {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary()
        val jobs = mutableListOf<TransferTasks.Job>()
        val child = ProcessBuilder(exe,"-test.run=^TestAndroidReceiptPeer$","-test.timeout=95s").directory(root).apply {
            environment()["AIRCLIP_JVM_RECEIPT_FIXTURE"] = "1"
            environment()["AIRCLIP_BATCH_GAP"] = "1"
        }.start()
        try {
            val (old, next, pin) = child.inputStream.bufferedReader().readLine().split(' ')
            require(old.startsWith("127.0.0.1:") && next.startsWith("127.0.0.1:") && old != next)
            val config = AirClipConfig("phone","fixture","",token,"","",false,300,false,"system",0)
            val target = DeviceInfo("desk","fixture","windows",false,listOf(old),pin,0L)
            val sources = List(100) { i ->
                val req = PushItemRequest("phone","fixture","desk","b_"+"7".repeat(32),i,100,"file","item$i.bin",
                    "application/octet-stream",payload(i).size.toLong(),receiptSha256=AirClipNet.sha256Hex(payload(i)))
                LanSource(req,"content://synthetic/$i")
            }
            val ledger = LanSendLedger.create(File(root,"outbox"),config,target,sources)
            val probe = checkNotNull(AirClipNet.probeLanAddresses(listOf(old), pin, token, target.deviceId, 2000))
            check(probe.gapVersion == 1 && probe.receiptVersion == 1)
            sources.forEach { (req, _) ->
                jobs += TransferTasks.add(TransferTasks.Job(req.batchId, req.batchIndex, req.batchTotal,
                    req.filename, target.name, req.size, true)).also { it.bindLanCancellation(ledger::cancel) }
            }
            val gaps = mutableSetOf<String>()
            var previous = ""
            var gapAt = 0L
            var calls = 0
            LanBatchGate.send(ledger,old,token,rediscover = {
                if (gapAt == 0L) gapAt=System.nanoTime()
                calls++
                check(ledger.eligible() == (6..99).toList())
                check((0..5).all { ledger.state(it)==LanSendLedger.State.DELIVERED })
                if (elapsed(gapAt) < delay) emptyList() else listOf(target.copy(lanAddrs=listOf(next)))
            }, originalProbe = probe, jobs = jobs, done = { i, _ -> jobs[i].finish(true) }) { addr,req ->
                check(addr == (if (req.batchIndex < 6) old else next))
                check(req.previousGap == previous)
                if (req.batchIndex == 99) check(req.gapId.isEmpty())
                else check(req.gapId.matches(Regex("[0-9a-f]{32}")) && gaps.add(req.gapId))
                previous = req.gapId
                AirClipNet.streamPushLan(addr,pin,token,req,{payload(req.batchIndex).inputStream()}) {}
            }
            check(calls>0 && elapsed(gapAt)>=delay && gaps.size == 99)
            child.outputStream.close()
            check(child.waitFor(5,TimeUnit.SECONDS) && child.exitValue()==0)
            val saved = File(root,"received")
            assertEquals(100,saved.listFiles()!!.size)
            repeat(100) {
                assertEquals(LanSendLedger.State.DELIVERED,ledger.state(it))
                assertArrayEquals(payload(it), File(saved,"item$it.bin").readBytes())
            }
            println("android-to-windows blackoutMs=$delay firstMissToFinishMs=${elapsed(gapAt)} before=6 after=94 stalePush=0 files=100 receiverPauseResume=true")
        } finally {
            jobs.filter { it.active }.forEach { it.finish(true) }
            if (child.isAlive) child.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            root.deleteRecursively()
        }
    }
}
