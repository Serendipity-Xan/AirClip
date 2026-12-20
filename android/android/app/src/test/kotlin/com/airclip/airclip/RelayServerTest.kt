package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.io.IOException
import java.net.ServerSocket
import java.util.UUID
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.io.path.createTempDirectory

/** Local interoperability check using the real Go service with synthetic file bytes. */
class RelayServerTest {
    @Test(timeout = 85000) fun androidRelayWithRealServer() = runRelay(true)
    @Test(timeout = 45000) fun legacyRelayConsentInterop() = runRelay(false)

    @Test(timeout = 40000) fun dev22ConsentExpiresWithoutReading() = runRelay(true, expiry = true)
    @Test(timeout = 25000) fun legacyShortConsentExpiresWithoutReading() = runRelay(false, expiry = true)
    @Test(timeout = 35000) fun dev21RelayCarriesGenericProgress() = runRelay(true, oldServer = true)
    @Test(timeout = 35000) fun dev21DesktopGetsOneProgressUpdate() = runRelay(true, oldDesktop = true)

    private fun runRelay(extended: Boolean, expiry: Boolean = false,
                         oldServer: Boolean = false, oldDesktop: Boolean = false) {
        val exe = System.getenv(when {
            oldServer -> "AIRCLIP_DEV21_RELAY_TEST"
            extended -> "AIRCLIP_RELAY_TEST"
            else -> "AIRCLIP_LEGACY_RELAY_TEST"
        })
        val desktop = System.getenv(if (oldDesktop) "AIRCLIP_DEV21_OUTBOX_TEST" else "AIRCLIP_OUTBOX_TEST")
        if (expiry || oldServer || oldDesktop) assumeTrue(!desktop.isNullOrBlank())
        assumeTrue(!exe.isNullOrBlank())
        val root = createTempDirectory("airclip-v2-test").toFile()
        val port = ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1")).use { it.localPort }
        val token = UUID.randomUUID().toString()
        val host = "127.0.0.1:$port"
        val base = "http://$host"
        val process = ProcessBuilder(exe, "-listen", host, "-data-dir", File(root,"data").path)
            .apply { environment()["AIRCLIP_TOKEN"] = token; environment()["AIRCLIP_BASE_PATH"] = "" }.start()
        val queue = ArrayBlockingQueue<JSONObject>(8)
        val pool = Executors.newSingleThreadExecutor()
        val dropped = AtomicBoolean()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            if (request.method == "PUT" && request.url.encodedPath.endsWith("/chunk/17") && dropped.compareAndSet(false, true)) {
                throw IOException("Simulated upload disconnect")
            }
            chain.proceed(request)
        }.build()
        var ws: WebSocket? = null
        try {
            val until = System.nanoTime() + TimeUnit.SECONDS.toNanos(6)
            while (true) {
                try {
                    client.newCall(Request.Builder().url("$base/api/v1/health").build()).execute().use { check(it.isSuccessful) }
                    break
                } catch (e: IOException) {
                    if (!process.isAlive || System.nanoTime() >= until) throw e
                    Thread.sleep(50)
                }
            }
            ws = client.newWebSocket(Request.Builder().url("ws://$host/api/v1/ws")
                .header("Authorization", "Bearer $token").header("X-AirClip-Relay", "2").build(), object : WebSocketListener() {
                override fun onOpen(webSocket: WebSocket, response: Response) {
                    webSocket.send("""{"type":"hello","device_id":"receiver","name":"receiver","platform":"android"}""")
                }
                override fun onMessage(webSocket: WebSocket, text: String) { queue.offer(JSONObject(text)) }
            })
            assertEquals("welcome", queue.poll(5, TimeUnit.SECONDS)?.optString("type"))
            if (!desktop.isNullOrBlank()) {
                val cfg = AirClipConfig("receiver", "fixture", base, token, "", "", false, 300, false, "system", 0)
                val target = if (expiry) "TestWindowsLiveInteropExpired" else "TestWindowsLiveInteropRelay"
                val child = ProcessBuilder(desktop, "-test.run=^$target$", "-test.timeout=46s", "-test.v")
                    .directory(root).redirectErrorStream(true).apply {
                        environment()["AIRCLIP_CONSENT_TEST"] = host
                        environment()["AIRCLIP_CONSENT_GROUP"] = token
                        environment()["AIRCLIP_CONSENT_EXTENDED"] = extended.toString()
                        environment()["AIRCLIP_CONSENT_COMPAT"] = if (oldServer) "1" else "0"
                    }.start()
                try {
                    val received = queue.poll(5, TimeUnit.SECONDS) ?: error("missing clipboard request")
                    val pull = requireNotNull(ClipboardPull.ws(received, cfg.deviceId))
                    assertEquals(extended, pull.extendedConsent)
                    val lease = RelayPullLease(pull, cfg, PullResponder.client, { true })
                    check(lease.pending())
                    val began = System.nanoTime()
                    val decisions = PendingPullQueue(System::nanoTime)
                    val entry = requireNotNull(decisions.offer(pull.desktop, "PC", began + lease.remainingConsent(), null))
                    var reads = 0
                    if (expiry) {
                        entry.hint = PullHint.CONFIRM
                        val accepted = decisions.await(entry, lease::tick, lease::inTime)
                        if (accepted) reads++
                        assertFalse(accepted)
                        assertEquals(PullReply.EXPIRED, entry.failure)
                        assertFalse(decisions.choose(entry.key) { true })
                        assertEquals(0, reads)
                        val elapsed = (System.nanoTime() - began) / 1_000_000
                        assertTrue(elapsed in if (extended) 19_900L..22_000L else 5_800L..8_000L)
                        PullResponder(pull, cfg, { true }, { true }, lease::inTime) {
                            PullReply.error(if (extended) PullReply.EXPIRED else PullReply.LEGACY_EXPIRED)
                        }.relay(lease)
                        assertTrue(child.waitFor(5, TimeUnit.SECONDS))
                        val log = child.inputStream.bufferedReader().readText()
                        assertTrue(log, child.exitValue() == 0 && log.contains("--- PASS: $target"))
                        assertFalse(lease.pending())
                        println("relay-expired extended=$extended elapsedMs=$elapsed reads=$reads lateConsent=false")
                        return
                    }
                    if (extended) {
                        check(lease.remainingConsent() in 19_000_000_001L..20_000_000_000L)
                        // One live request across lock, foreground fallback and explicit consent.
                        for (hint in listOf(PullHint.LOCKED, PullHint.OPEN, PullHint.CONFIRM)) {
                            check(lease.tick(hint))
                            Thread.sleep(100)
                        }
                        val answerAt = began + TimeUnit.SECONDS.toNanos(19)
                        TimeUnit.NANOSECONDS.sleep(answerAt - System.nanoTime())
                        check(lease.tick(null))
                        check(lease.remainingConsent() in 1..1_000_000_000L)
                    } else check(lease.remainingConsent() in 1..6_000_000_000L)
                    check(decisions.choose(entry.key) { true })
                    check(decisions.await(entry, lease::tick, lease::inTime))
                    PullResponder(pull, cfg, { true }, { true }, lease::inTime) {
                        reads++
                        PullReply.text("synthetic live reply", token)
                    }.relay(lease)
                    assertTrue(child.waitFor(5, TimeUnit.SECONDS))
                    val log = child.inputStream.bufferedReader().readText()
                    assertTrue(log, child.exitValue() == 0 && log.contains("--- PASS: $target"))
                    assertEquals(1, reads)
                    assertFalse(lease.pending())
                    if (oldServer || oldDesktop) {
                        println("relay-mixed oldServer=$oldServer oldDesktop=$oldDesktop reads=1 replayDenied=true")
                        return
                    }
                    println("relay-consent extended=$extended elapsedMs=${(System.nanoTime()-began)/1_000_000} reads=1 replayDenied=true")
                } finally { if (child.isAlive) child.destroyForcibly() }
            }
            if (!desktop.isNullOrBlank()) {
                fun api(path: String) = Request.Builder().url("$base/api/v1/$path").header("Authorization", "Bearer $token")
                val offline = """{"device_id":"offline","name":"offline","platform":"android"}"""
                client.newCall(api("devices/register").post(offline.toRequestBody()).build()).execute().use { check(it.isSuccessful) }
                // Pair while both peers can acknowledge the same relay-only policy.
                // An unacknowledged local edit is intentionally not an eligible sender.
                for (target in listOf("receiver", "offline")) {
                    val clock = if ("pc" < target) "\"a\":1,\"b\":0" else "\"a\":0,\"b\":1"
                    for (actor in listOf("pc",target)) {
                        val other = if (actor == "pc") target else "pc"
                        val policy = """{"device":"$actor","version":2,"policies":{"$other":{"mask":4,$clock,"source":"pc","at":0}}}"""
                        client.newCall(api("routes").post(policy.toRequestBody()).build()).execute().use {
                            check(it.isSuccessful)
                            val route = JSONObject(it.body!!.string()).getJSONObject("routes").getJSONObject(other)
                            check(route.getInt("mask")==4 && (actor=="pc" || route.getString("waiting").isEmpty()))
                        }
                    }
                }
                fun waiting() = client.newCall(api("relay/pending?device_id=offline").build()).execute().use {
                    JSONObject(it.body!!.string()).getJSONArray("items")
                }
                for (online in listOf(true,false)) for (kind in listOf("text","file")) {
                    val expected = if (kind == "text") "synthetic text".toByteArray() else "test".repeat(256).toByteArray()
                    val child = ProcessBuilder(desktop,"-test.run=^TestWindowsLiveInteropSend$", "-test.timeout=20s")
                        .directory(root).redirectErrorStream(true).apply {
                            environment()["AIRCLIP_CONSENT_TEST"] = host
                            environment()["AIRCLIP_CONSENT_GROUP"] = token
                            environment()["AIRCLIP_CASE_ONLINE"] = online.toString()
                            environment()["AIRCLIP_CASE_KIND"] = kind
                        }.start()
                    try {
                        if (!online) check(child.waitFor(8,TimeUnit.SECONDS))
                        val payload = if (online) {
                            val end = System.nanoTime() + 6_000_000_000L
                            var meta: JSONObject? = null
                            while (meta == null && System.nanoTime() < end && child.isAlive) {
                                val frame = queue.poll(250,TimeUnit.MILLISECONDS) ?: continue
                                if (frame.optString("type") == "incoming_transfer") meta = frame.getJSONObject("transfer")
                            }
                            checkNotNull(meta) { if (child.isAlive) "missing offer" else child.inputStream.bufferedReader().readText().takeLast(800) }
                        } else waiting().also { check(it.length()==1) { child.inputStream.bufferedReader().readText().takeLast(800) } }.getJSONObject(0)
                        val item = TransferMeta.fromJson(payload)
                        assertEquals(kind,item.kind)
                        assertEquals(if (online) "receiver" else "offline", item.toDeviceId)
                        var saved = 0
                        if (RelayReceiverV2.supported(item)) {
                            val download = RelayDownload<Boolean>(item.size, File.createTempFile("small", ".part", root))
                            check(download.attempt(RelayReadHttp(client, base, token, item.transferId) {}, 2, {}, {}) {
                                assertArrayEquals(expected,it.readBytes()); saved++; true
                            } == true)
                        } else {
                            RelayReadV1(client, base, token, item).receive({}, { saved++ }) {
                                val bytes = it.readBytes(); assertArrayEquals(expected,bytes)
                                AirClipReceiverSink.ReceiveOutcome(true, bytes.size.toLong(), item.kind)
                            }
                        }
                        assertEquals(1, saved)
                        check(child.waitFor(8,TimeUnit.SECONDS) && child.exitValue()==0)
                        assertEquals(0, waiting().length())
                        println("win-relay extended=$extended online=$online kind=$kind bytes=${expected.size} copies=1 pending=0")
                    } finally { if (child.isAlive) child.destroyForcibly() }
                }
            }
            if (!extended) return
            val data = ByteArray(12 * 1024 * 1024 + 43) { (it * 31 + it / 128).toByte() }
            val meta = PushItemRequest("sender", "测试手机", "receiver", "batch15", 0, 1, "file", "跨端.bin", "application/octet-stream", data.size.toLong())
            val future = pool.submit<PushItemResult?> {
                RelayV2Sender(base, token, meta, { data.inputStream() }, 6, { true }, {}, null, client, client).send(null)
            }
            val incoming = queue.poll(8, TimeUnit.SECONDS) ?: error("missing incoming_transfer")
            val m = TransferMeta.fromJson(incoming.getJSONObject("transfer"))
            assertTrue(RelayReceiverV2.supported(m))
            assertEquals(meta.filename, m.filename)
            val file = File.createTempFile("test", ".part", root)
            val download = RelayDownload<Boolean>(m.size, file)
            val transport = RelayReadHttp(client, base, token, m.transferId) {}
            assertEquals(true, download.attempt(transport, 6, {}, {}) {
                assertArrayEquals(data, it.readBytes()); true
            })
            val result = future.get(10, TimeUnit.SECONDS) ?: error("unexpected legacy downgrade")
            assertTrue(result.errorMessage, result.ok)
            assertTrue(dropped.get())
            assertEquals(m.size, result.bytesTransferred)
        } finally {
            ws?.cancel()
            pool.shutdownNow()
            client.dispatcher.cancelAll()
            client.connectionPool.evictAll()
            client.dispatcher.executorService.shutdownNow()
            process.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            root.deleteRecursively()
        }
    }
}
