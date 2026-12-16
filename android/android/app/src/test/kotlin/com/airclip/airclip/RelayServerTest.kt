package com.airclip.airclip

import okhttp3.OkHttpClient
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
    @Test(timeout = 45000) fun androidRelayWithRealServer() {
        val exe = System.getenv("AIRCLIP_RELAY_TEST")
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
