package com.airclip.airclip

import java.io.File
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import org.json.JSONArray
import java.util.concurrent.TimeUnit
import kotlin.io.path.createTempDirectory
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

/** Windows is a separate process. Android sender state is also reopened from disk. */
class LanCancelPersistenceInteropTest {
    @Test(timeout = 40_000) fun windowsOfflineCancellationSurvivesProcessLoss() = verify(false)
    @Test(timeout = 40_000) fun activeMultipartCancellationSurvivesProcessLoss() = verify(true)

    @Test(timeout = 40_000) fun androidContinuesOnlyAfterManualHandoffToReopenedWindows() = verify(false, resume = true)

    private fun verify(active: Boolean, resume: Boolean = false) {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "cancel-reopen-").toFile()
        val token = "synthetic-receipt-test"
        val config = AirClipConfig("phone", "fixture", "", token, "", "", false, 300, false, "system", 0)
        val id = "b_" + "8".repeat(32)
        val gap = "a".repeat(32)
        val data = listOf("fixture-0".toByteArray(), "fixture-1".toByteArray())
        val requests = data.mapIndexed { index, bytes ->
            PushItemRequest("phone", "fixture", "desk", id, index, 2, "file", "item$index.bin",
                "application/octet-stream", bytes.size.toLong(), receiptSha256 = AirClipNet.sha256Hex(bytes))
        }
        fun withReceiver(test: (String, String, Process, java.io.BufferedReader) -> Unit) {
            val child = ProcessBuilder(exe, "-test.run=^TestPersistencePeer$", "-test.timeout=20s")
                .directory(root).redirectErrorStream(true).apply {
                    environment()["AIRCLIP_CANCEL_RECEIVER"] = "1"
                    environment()["AIRCLIP_VIEW_RECEIVER"] = "1"
                }.start()
            try {
                val output = child.inputStream.bufferedReader()
                val (addr, pin) = output.readLine().split(' ')
                require(addr.startsWith("127.0.0.1:") && pin.length == 64)
                val summaries = JSONArray(output.readLine())
                if (!File(root, "outbox").exists()) assertEquals(0, summaries.length()) else {
                    assertEquals(1, summaries.length())
                    val summary = summaries.getJSONObject(0)
                    assertEquals(2, summary.getInt("Total"))
                    assertEquals(if (active) 0 else 1, summary.getInt("Saved"))
                    assertEquals(if (active) 1 else 0, summary.getInt("Pending"))
                    assertEquals(!resume, summary.getBoolean("Cancelled"))
                    assertFalse(summary.getBoolean("Unconfirmed"))
                    assertTrue(summary.getString("Key").matches(Regex("[a-f0-9]{12}")))
                    assertEquals(6, summary.length())
                }
                test(addr, pin, child, output)
            } finally {
                if (child.isAlive) child.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            }
        }
        val outbox = File(root, "outbox")
        try {
            withReceiver { addr, pin, child, output ->
                val target = DeviceInfo("desk", "fixture", "windows", false, listOf(addr), pin, 0L)
                val ledger = LanSendLedger.create(outbox, config, target,
                    requests.map { LanSource(it, "content://fixture/${it.batchIndex}") })
                assertEquals(1, AirClipNet.probeLanAddresses(listOf(addr), pin, token, "desk", 2_000)?.gapVersion)
                ledger.dispatch(0)
                val first = requests[0].copy(gapId = gap)
                if (active) {
                    val client = AirClipNet.getLanHttp1Client(pin).forSend()
                    val url = "https://$addr/api/v1/lan/multipart"
                    val init = LanReceiptQuery.request(addr, token, requests[0]).newBuilder().url("$url/init")
                        .header("X-AirClip-Filename", first.filename).header("X-AirClip-Kind", "file")
                        .header("X-AirClip-Chunk-Size", "262144").header("X-AirClip-Chunk-Count", "1")
                        .header("X-AirClip-Gap-Id", gap).post(byteArrayOf().toRequestBody()).build()
                    val upload = client.newCall(init).execute().use {
                        assertEquals(200, it.code); JSONObject(it.body!!.string()).getString("transfer_id")
                    }
                    val put = Request.Builder().url("$url/$upload/0").header("Authorization", "Bearer $token")
                        .put(data[0].toRequestBody()).build()
                    client.newCall(put).execute().use { assertEquals(200, it.code) }
                    assertNotNull(AirClipNet.queryLanPartial(addr, pin, token, requests[0]))
                    val stop = Request.Builder().url("https://$addr/api/v1/lan/control")
                        .header("Authorization", "Bearer $token").header("X-AirClip-Control-Version", "1")
                        .header("X-AirClip-From-Id", "phone").header("X-AirClip-To-Id", "desk")
                        .header("X-AirClip-State", "cancelled").header("X-AirClip-Task", "$id:0")
                        .header("X-AirClip-Side", "send").header("X-AirClip-Cancel-Batch", "1")
                        .post(byteArrayOf().toRequestBody()).build()
                    client.newCall(stop).execute().use { assertEquals(200, it.code) }
                    return@withReceiver // kill Windows before complete and before checking the stop
                }
                assertTrue(AirClipNet.streamPushLan(addr, pin, token, first, { data[0].inputStream() }) {}.ok)
                ledger.confirm(0)
                if (resume) {
                    ledger.requireGap()
                    TransferTasks.pauseForRemoval()
                    return@withReceiver
                }
                // No sender control traffic during the receiver's actual cancellation.
                child.outputStream.write("gap:$gap\n".toByteArray()); child.outputStream.flush()
                assertEquals("cancel persisted", output.readLine())
            }
            withReceiver { addr, pin, child, _ ->
                val ledger = LanSendLedger.open(outbox, id)
                assertEquals(pin, ledger.cert)
                val body = AirClipNet.lanReceiptBody(addr, pin, token, requests[0])
                val proof = checkNotNull(LanReceiptQuery.exactReceipt(body, requests[0]))
                assertEquals(if (active) "unknown" else "delivered", proof.getString("state"))
                if (resume) {
                    assertFalse(proof.has("gap_id") || proof.has("gap_cancelled"))
                    assertFalse(AirClipNet.streamPushLan(addr, pin, token, requests[1], { data[1].inputStream() }) {}.ok)
                    assertEquals(listOf("item0.bin"), File(root, "received").list()!!.toList())
                    val slot = checkNotNull(LanGapSender.handoff(ledger, 1) { body })
                    val job = TransferTasks.add(TransferTasks.Job(id, 1, 2, "item1.bin", "desk", requests[1].size, true))
                    try {
                        val probe = checkNotNull(AirClipNet.probeLanAddresses(listOf(addr), pin, token, "desk", 2000))
                        LanBatchGate.send(ledger, addr, token, { error("no discovery") }, originalProbe = probe,
                            jobs = listOf(job), restartAfter = checkNotNull(slot.restart)) { endpoint, req ->
                            AirClipNet.streamPushLan(endpoint, pin, token, req, { data[1].inputStream() }) {}
                        }
                        assertEquals(LanSendLedger.State.DELIVERED, LanSendLedger.open(outbox, id).state(1))
                    } finally { job.finish(true) }
                    child.outputStream.close()
                    assertTrue(child.waitFor(5, TimeUnit.SECONDS)); assertEquals(0, child.exitValue())
                    return@withReceiver
                }
                assertEquals(true, proof.opt("gap_cancelled")); assertFalse(proof.has("gap_id"))
                assertFalse(AirClipNet.streamPushLan(addr, pin, token, requests[1], { data[1].inputStream() }) {}.ok)
                if (active) assertFalse(LanGapSender.beforeResume(ledger, 0, body))
                else assertTrue(runCatching { LanGapSender.recover(ledger, 1) { body } }.isFailure)
                val reopened = LanSendLedger.open(outbox, id)
                assertTrue(reopened.cancelled)
                assertEquals(if (active) LanSendLedger.State.UNKNOWN else LanSendLedger.State.DELIVERED, reopened.state(0))
                assertEquals(LanSendLedger.State.UNSENT, reopened.state(1))
                assertTrue(reopened.eligible().isEmpty())
                child.outputStream.close()
                assertTrue(child.waitFor(5, TimeUnit.SECONDS)); assertEquals(0, child.exitValue())
            }
            val saved = File(root, "received")
            if (resume) {
                assertEquals(2, saved.list()!!.size)
                for (i in 0..1) assertArrayEquals(data[i], File(saved, "item$i.bin").readBytes())
            } else if (active) assertTrue(saved.list()!!.isEmpty()) else {
                assertEquals(listOf("item0.bin"), saved.list()!!.toList())
                assertArrayEquals(data[0], File(saved, "item0.bin").readBytes())
            }
        } finally { root.deleteRecursively() }
    }
}
