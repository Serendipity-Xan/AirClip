package com.airclip.airclip

import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import kotlin.io.path.createTempDirectory

/** Non-contiguous 80% receiver checkpoint. Compare actual PUT bodies, not UI progress. */
class LanResumeInteropTest {
    private val token = "synthetic-receipt-test"
    private val batch = "b_" + "4".repeat(32)
    private val chunk = 4 * 1024 * 1024
    private val size = if (System.getenv("AIRCLIP_LARGE_LAN_TEST") == "1") 1_000_000_000L else 20L * 1024 * 1024 + 97
    private val count = ((size + chunk - 1) / chunk).toInt()
    private val missing = (0 until count).filter { it % 5 == 2 || it == count - 1 }.toSet()
    private val delta = missing.sumOf { minOf(chunk.toLong(), size - it.toLong() * chunk) }
    private fun hash(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        file.inputStream().use { input ->
            val buf = ByteArray(256 * 1024)
            while (true) {
                val n = input.read(buf)
                if (n < 0) break
                digest.update(buf, 0, n)
            }
        }
        return AirClipNet.bytesToHex(digest.digest())
    }
    private fun fixture(block: (File, String) -> Unit) {
        val root = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "checkpoint-").toFile()
        try {
            val source = File(root, "fixture.mp4")
            source.outputStream().use { out ->
                val buf = ByteArray(chunk) { (it * 17).toByte() }
                repeat(count) { i -> buf[0] = i.toByte(); out.write(buf, 0, minOf(chunk.toLong(), size - i.toLong()*chunk).toInt()) }
            }
            block(source, hash(source))
        } finally { root.deleteRecursively() }
    }
    private fun seed(addr: String, pin: String, req: PushItemRequest, file: File) {
        val client = AirClipNet.getLanHttp1Client(pin).forSend()
        val url = "https://$addr/api/v1/lan/multipart"
        val init = LanReceiptQuery.request(addr, token, req).newBuilder().url("$url/init")
            .header("X-AirClip-Filename", file.name).header("X-AirClip-Kind", "video")
            .header("X-AirClip-Chunk-Size", "$chunk").header("X-AirClip-Chunk-Count", "$count")
            .post(byteArrayOf().toRequestBody()).build()
        val id = client.newCall(init).execute().use {
            assertEquals(200,it.code); JSONObject(it.body!!.string()).getString("transfer_id")
        }
        file.inputStream().use { input ->
            val reader = AirClipNet.fileChannelChunkReader(input.channel)
            for (i in 0 until count) {
                if (i in missing) continue
                val data = reader.readChunk(i.toLong() * chunk, chunk)
                val put = Request.Builder().url("$url/$id/$i").header("Authorization", "Bearer $token").put(data.toRequestBody()).build()
                client.newCall(put).execute().use { assertEquals(200, it.code) }
            }
        }
    }
    @Test(timeout = 180000) fun androidResumesToWindows() {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        fixture { file, sha ->
            val root = file.parentFile!!
            val child = ProcessBuilder(exe, "-test.run=^TestAndroidReceiptPeer$", "-test.timeout=160s").directory(root).apply {
                environment()["AIRCLIP_JVM_RECEIPT_FIXTURE"] = "1"
                environment()["AIRCLIP_COUNT_CHUNKS"] = "1"
            }.start()
            try {
                val (addr,pin) = child.inputStream.bufferedReader().readLine().split(' ')
                require(addr.startsWith("127.0.0.1:"))
                val req = PushItemRequest("phone", "test", "desk", batch, 0, 1, "video", file.name, "video/mp4", size, receiptSha256 = sha)
                seed(addr,pin,req,file)
                val proof = requireNotNull(AirClipNet.queryLanPartial(addr,pin,token,req))
                assertEquals(size-delta, proof.receivedBytes)
                val result = file.inputStream().use { AirClipNet.resumeLanMultipart(addr,pin,token,req,AirClipNet.fileChannelChunkReader(it.channel)) }
                assertTrue(result.errorMessage, result.ok)
                assertTrue(AirClipNet.queryLanReceipt(addr,pin,token,req))
                child.outputStream.close()
                check(child.waitFor(5, TimeUnit.SECONDS) && child.exitValue()==0)
                val counts = File(root,"counts").readText()
                assertEquals("1 1 ${size-delta} $delta", counts)
                assertEquals(sha,hash(File(root,"received").listFiles()!!.single()))
                println("android-to-windows size=$size received=${size-delta} resumed=$delta sha256=$sha copies=1")
            } finally { if(child.isAlive) child.destroyForcibly().waitFor(5,TimeUnit.SECONDS) }
        }
    }

    @Test(timeout = 180000) fun windowsResumesToAndroid() = windowsResumes(false)
    @Test(timeout = 180000) fun windowsManuallyResumesAfterAndroidRemoval() = windowsResumes(true)

    private fun windowsResumes(removed: Boolean) {
        val exe = System.getenv("AIRCLIP_OUTBOX_TEST")
        assumeTrue(!exe.isNullOrBlank())
        fixture { file, sha ->
            val root = file.parentFile!!
            val identity = SelfSignedTlsIdentity.generateNew("AirClip checkpoint fixture")
            val cfg = AirClipConfig("phone", "phone", "", token, "", "", false, 300, false, "system", 0)
            val saved = File(root,"published.mp4")
            val received = AtomicLong()
            val parts = java.util.concurrent.ConcurrentHashMap.newKeySet<Int>()
            val repeated = java.util.concurrent.atomic.AtomicBoolean()
            val server = LanHttpsReceiverServer.createForTest(cfg, File(root,"incoming"), identity,
                streamReceiver = { _, _ -> error("no single-stream fallback") },
                fileCommitter = { meta, temp, _ ->
                    check(meta.batchId == batch && temp.length() == size)
                    temp.copyTo(saved, overwrite = false)
                    AirClipReceiverSink.ReceiveOutcome(true, size, meta.kind)
                }, onChunkRead = { index, n ->
                    if (!parts.add(index)) repeated.set(true)
                    received.addAndGet(n.toLong())
                })
            val addr = "127.0.0.1:${server.start(0)}"
            val pin = identity.certFingerprintHex
            fun run(phase: String) {
                val child = ProcessBuilder(exe, "-test.run=^TestWindowsOutboxInterop$", "-test.timeout=100s")
                    .directory(root).redirectErrorStream(true).apply {
                        environment()["AIRCLIP_JVM_OUTBOX_PHASE"] = phase
                        environment()["AIRCLIP_JVM_OUTBOX_ADDR"] = addr
                        environment()["AIRCLIP_JVM_OUTBOX_PIN"] = pin
                    }.start()
                try {
                    check(child.waitFor(105,TimeUnit.SECONDS) && child.exitValue() == 0) { child.inputStream.bufferedReader().readText() }
                } finally { if (child.isAlive) child.destroyForcibly().waitFor(5, TimeUnit.SECONDS) }
            }
            try {
                run("seedPartial")
                val req = PushItemRequest("desk", "test", "phone", batch, 0, 1, "video", file.name, "video/mp4", size, receiptSha256 = sha)
                seed(addr,pin,req,file)
                assertFalse(saved.exists())
                val before = received.get()
                assertEquals(size-delta, before)
                if (removed) {
                    TransferTasks.pauseForRemoval()
                    val proof = JSONObject(AirClipNet.lanReceiptBody(addr, pin, token, req))
                    assertTrue(proof.getString("removal_pause_id").matches(Regex("[a-f0-9]{32}")))
                    assertEquals("paused", TransferTasks.get(batch, 0)?.state)
                    assertEquals(before, received.get())
                    assertFalse(saved.exists())
                }
                run("recoverPartial")
                assertEquals(delta,received.get()-before)
                assertFalse(repeated.get())
                assertEquals(count,parts.size)
                assertEquals(sha,hash(saved))
                println("windows-to-android size=$size received=$before resumed=${received.get()-before} sha256=$sha copies=1 swipe=$removed")
            } finally { server.stop() }
        }
    }
}
