package com.airclip.airclip

import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONObject
import java.net.Proxy
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.TimeUnit

/** JVM half of TestDesktopToAndroid. No Android services, device data or real clipboard. */
object DesktopPullPeer {
    @JvmStatic fun main(args: Array<String>) {
        val base = args.single()
        require(Regex("http://127\\.0\\.0\\.1:[0-9]+/test/mac").matches(base))
        val cfg = AirClipConfig("and-chosen", "same", base, requireNotNull(readLine()),
            "", "", false, 300, false, "system", 0)
        val client = OkHttpClient.Builder().proxy(Proxy.NO_PROXY).followRedirects(false).build()
        val events = ArrayBlockingQueue<JSONObject>(32)
        val socket = client.newWebSocket(Request.Builder().url("$base/api/v1/ws")
            .header("Authorization", "Bearer ${cfg.token}").build(), object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                webSocket.send("""{"type":"hello","device_id":"and-chosen","name":"same","platform":"android"}""")
            }
            override fun onMessage(webSocket: WebSocket, text: String) {
                events.offer(JSONObject(text))
            }
        })
        try {
            var desktops = emptySet<String>()
            var count = 0
            while (count < 3) {
                val event = events.poll(15, TimeUnit.SECONDS) ?: error("missing event")
                when (event.optString("type")) {
                    "welcome", "devices_updated" -> desktops = ClipboardPull.desktops(event.getJSONArray("devices"))
                    "clipboard_pull_request" -> {
                        val pull = requireNotNull(ClipboardPull.ws(event, cfg.deviceId))
                        check(pull.desktop in desktops)
                        val mode = count++
                        var reads = 0
                        PullResponder(pull, cfg, { true }, { mode != 2 }) {
                            reads++
                            if (mode == 0) PullReply.text("手机 + text\n", cfg.token)
                            else PullReply.png(java.util.Base64.getDecoder().decode(requireNotNull(readLine())))
                        }.relay()
                        check(reads == if (mode == 2) 0 else 1)
                    }
                }
            }
            verifyOfflineRoundTrip(client, cfg)
        } finally {
            socket.cancel()
            client.connectionPool.evictAll()
            client.dispatcher.executorService.shutdownNow()
        }
        // OkHttp also owns the responder's shared dispatcher.
        kotlin.system.exitProcess(0)
    }

    // The Go harness registers this second synthetic peer but leaves it offline.
    private fun verifyOfflineRoundTrip(client: OkHttpClient, cfg: AirClipConfig) {
        val recipient = cfg.copy(deviceId = "and-default")
        fun pending() = AirClipNet.fetchPendingItems(recipient).getOrThrow()
        check(pending().isEmpty())
        for ((index, bytes) in listOf(" 甲 + 乙 \n".toByteArray(), ByteArray(3 * 1024 * 1024 + 19) { it.toByte() }).withIndex()) {
            val text = index == 0
            val item = PushItemRequest(cfg.deviceId, "手机 + A", recipient.deviceId, "jvm-$index", 0, 1,
                if (text) "text" else "file", if (text) "clip.txt" else "文件+1.bin",
                if (text) "text/plain" else "application/octet-stream", bytes.size.toLong())
            var opens = 0
            fun send(consent: SendWindow?) = AirClipNet.streamPushRelaySmart(cfg.serverUrl, cfg.token, item,
                { opens++; bytes.inputStream() }, consent = consent) {}
            check(send(null).errorCode == "PREFLIGHT_OFFLINE" && opens == 0 && pending().isEmpty())
            val choice = SendWindow(listOf(item), SendOption.STORAGE, { true })
            check(choice.choose(SendOption.STORAGE))
            val result = send(choice)
            check(result.ok && result.mode == "offline" && opens == 1) { "offline send $index ${result.errorCode} ${result.errorMessage}" }
            val selected = pending().single()
            check(selected.batchId == item.batchId && selected.filename == item.filename && selected.toDeviceId == recipient.deviceId)
            var saved = false
            RelayReadV1(client, cfg.serverUrl, cfg.token, selected).receive({}, { saved = true }) {
                check(bytes.contentEquals(it.readBytes()))
                AirClipReceiverSink.ReceiveOutcome(true, bytes.size.toLong(), item.kind)
            }
            check(saved && pending().isEmpty())
        }
    }
}
