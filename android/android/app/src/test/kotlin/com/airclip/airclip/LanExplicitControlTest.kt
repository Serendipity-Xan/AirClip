package com.airclip.airclip

import java.io.File
import java.nio.file.Files
import java.util.concurrent.atomic.AtomicReference
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class LanExplicitControlTest {
    private val cfg = AirClipConfig("android-full", "same", "", "Synthetic-Control", "", "", true, 300, false, "system", 0)
    private val batch = "b_${AirClipNet.randomHex(16)}"
    private val peer = "desktop-full"
    private val pause = "a".repeat(32)

    @Test(timeout = 20000) fun pinnedReceiverExplicitlyContinuesPausedSenderOnceAndRejectsStaleCommands() {
        val identity = SelfSignedTlsIdentity.generateNew("Synthetic LAN control")
        val root = Files.createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "lan-control").toFile()
        val current = AtomicReference(cfg)
        val server = LanHttpsReceiverServer.createForTest(cfg, root, identity,
            streamReceiver = { _, _ -> error("unexpected push") }, fileCommitter = { _, _, _ -> error("unexpected commit") },
            currentConfig = current::get)
        val client = AirClipNet.getLanHttp1Client(identity.certFingerprintHex).newBuilder().retryOnConnectionFailure(false).build()
        val port = server.start(0)
        val task = "$batch:0"
        fun post(path: String, fields: Map<String, String>, status: Int = 200): JSONObject {
            val req = Request.Builder().url("https://127.0.0.1:$port/api/v1/lan/$path")
                .header("Authorization", "Bearer ${cfg.token}").post(byteArrayOf().toRequestBody())
            fields.forEach { (k, v) -> req.header("X-AirClip-$k", v) }
            return client.newCall(req.build()).execute().use {
                assertEquals(status, it.code)
                JSONObject(it.body!!.string())
            }
        }
        val ids = mapOf("From-Id" to peer, "To-Id" to cfg.deviceId)
        val control = ids + mapOf("Control-Version" to "1", "Task" to task, "State" to "running", "Side" to "send")
        try {
            post("multipart/init", ids + mapOf("Batch-Id" to batch, "Batch-Index" to "0", "Batch-Total" to "1",
                "Size" to "1", "Receipt" to "1", "SHA256" to AirClipNet.sha256Hex(byteArrayOf(1))))
            val job = checkNotNull(TransferTasks.get(batch, 0))
            val paused = control + mapOf("State" to "paused", "Pause-Id" to pause)
            val initial = post("control", paused)
            assertEquals(1, initial.getInt("control_version"))
            assertEquals(task, initial.getString("task"))
            assertEquals("paused", job.remote)
            assertEquals(true, job.map()["canResumePeer"])
            assertFalse(initial.has("resume_id"))
            TransferTasks.action(listOf(task), "running")
            assertEquals(pause, post("control", paused).getString("resume_id"))
            assertFalse(post("control", paused).has("resume_id"))
            post("control", control)
            assertEquals(false, job.map()["canResumePeer"])
            job.holdForRemoval()
            val first = post("control", control).getString("pause_id")
            assertTrue(first.matches(Regex("[0-9a-f]{32}")))
            assertTrue(job.heldForRemoval)
            assertEquals(first, post("control", control).getString("pause_id"))
            job.action("paused")
            val second = post("control", control).getString("pause_id")
            assertNotEquals(first, second)
            assertEquals("paused", post("control", control + ("Resume-Id" to first)).getString("state"))
            val click = control + ("Resume-Id" to second)
            post("control", click + ("From-Id" to "desktop"), 409)
            post("control", click + ("To-Id" to "android"), 409)
            post("control", click + ("Task" to "$batch:1"), 409)
            post("control", click + ("Control-Version" to "2"), 409)
            current.set(cfg.copy(connectionEpoch = 1))
            post("control", click, 409)
            current.set(cfg.copy(routes = mapOf(peer to PairRoute(mask = DIRECT))))
            post("control", click, 409)
            current.set(cfg)
            assertTrue(job.heldForRemoval)
            assertEquals("running", post("control", click).getString("state"))
            assertFalse(job.heldForRemoval)
            job.action("paused")
            val last = post("control", control).getString("pause_id")
            val cancelled = post("control", control + mapOf("State" to "cancelled", "Resume-Id" to last))
            assertEquals("cancelled", cancelled.getString("state"))
            assertFalse(cancelled.has("resume_id"))
            assertEquals("cancelled", job.state)
        } finally {
            server.stop()
            root.deleteRecursively()
        }
    }

    @Test(timeout = 10000) fun senderAcceptsOnlyExplicitEchoOfCurrentPause() {
        val job = TransferTasks.add(TransferTasks.Job(batch, 0, 1, "file", "same", 1L, true))
        val request = PushItemRequest(cfg.deviceId, "same", peer, batch, 0, 1, "file", "file", "application/octet-stream", 1L, "share")
        val paused = CountDownLatch(2)
        val running = CountDownLatch(1)
        val first = AtomicReference<String>()
        val allow = java.util.concurrent.atomic.AtomicBoolean(false)
        // Synthetic transport only. No DNS or network access.
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            check(req.header("X-AirClip-From-Id") == cfg.deviceId && req.header("X-AirClip-To-Id") == peer)
            val nonce = req.header("X-AirClip-Pause-Id").orEmpty()
            if (nonce.isNotEmpty()) {
                first.compareAndSet(null, nonce)
                paused.countDown()
            } else if (allow.get()) running.countDown()
            val echo = if (allow.get()) nonce else ""
            val body = LanExplicitControl.Frame("running", "", echo).response(job.id, "").toString()
            Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(body.toResponseBody()).build()
        }.build()
        try {
            job.holdForRemoval()
            job.connectLan(client, "https://127.0.0.1/api/v1/lan/control", cfg.token, request)
            assertTrue(paused.await(4, TimeUnit.SECONDS))
            assertTrue(job.heldForRemoval)
            assertEquals("paused", job.state)
            assertEquals(32, first.get().length)
            allow.set(true)
            assertTrue(running.await(4, TimeUnit.SECONDS))
            assertFalse(job.heldForRemoval)
            assertEquals("running", job.state)
        } finally { job.finish(true) }
    }

    @Test fun exactWindowAndNewPauseInvalidateOneShotClick() {
        val c = LanExplicitControl(peer, cfg.deviceId)
        c.peerPause = pause
        c.negotiated = true
        assertNull(c.continueOnce(false, 1000))
        c.lastContact = 1000L
        assertNull(c.continueOnce(false, 2501))
        assertNull(c.continueOnce(true, 2501))
        assertNull(c.click)
        val accepted = checkNotNull(c.continueOnce(false, 2500))
        assertTrue(c.applies(accepted, pause, 4000))
        assertFalse(c.applies(accepted, pause, 4001))
        assertFalse(c.applies(accepted, "b".repeat(32), 2501))
        c.pause()
        assertNull(c.click)
        assertFalse(c.applies(accepted, pause, 2501))
    }

    @Test fun onlyExactVersionAndTaskCanReturnACommand() {
        val task = "$batch:0"
        val response = LanExplicitControl.Frame("running", "", pause).response(task, "")
        assertEquals(pause, LanExplicitControl.reply(response, task)?.resume)
        assertNull(LanExplicitControl.reply(response, "$batch:1"))
        assertNull(LanExplicitControl.reply(response.put("control_version", "1"), task))
        assertNull(LanExplicitControl.reply(response.put("control_version", 1).put("resume_id", pause.uppercase()), task))
        assertNull(LanExplicitControl.reply(response.put("resume_id", pause).put("state", "paused"), task))
        assertNull(LanExplicitControl.reply(JSONObject().put("state", "running"), task))
    }
}
