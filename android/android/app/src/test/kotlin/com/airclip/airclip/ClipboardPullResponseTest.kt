package com.airclip.airclip

import com.sun.net.httpserver.HttpServer
import okhttp3.Request
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.net.InetSocketAddress
import java.net.URLDecoder
import java.util.concurrent.CopyOnWriteArrayList

class ClipboardPullResponseTest {
    private val cfg = AirClipConfig("phone", "手机", "http://127.0.0.1", "synthetic-group-only",
        "", "", false, 300, false, "system", 0)
    private val mac = DeviceInfo("desk", "desktop", "macos", true, emptyList(), "", 1)
    private val lan = ClipboardPull("desk", "phone")
    private val relay = lan.copy(requestId = "cp_test")

    @Test fun requireExactRequestAndExplicitPlatform() {
        val h = mapOf("x-airclip-from-id" to "desk", "x-airclip-to-id" to "phone")
        assertEquals(lan, ClipboardPull.lan(h, "phone"))
        assertNull(ClipboardPull.lan(h, "other"))
        assertNull(ClipboardPull.lan(h - "x-airclip-from-id", "phone"))
        assertNull(ClipboardPull.lan(h + ("x-airclip-from-id" to "phone"), "phone"))
        assertNull(ClipboardPull.lan(h + ("transfer-encoding" to "chunked"), "phone"))
        val ws = JSONObject("""{"type":"clipboard_pull_request","from_device_id":"desk","request_id":"cp_test"}""")
        assertEquals(relay, ClipboardPull.ws(ws, "phone"))
        for (bad in listOf("../cp_1", "cp_", "cp_1?x", "cp_1/2", "cp_1%20", "other", "cp_" + "x".repeat(126))) {
            assertNull(ClipboardPull.ws(ws.put("request_id", bad), "phone"))
        }
        assertNull(ClipboardPull.ws(ws.put("request_id", "cp_test").put("from_device_id", 123), "phone"))
        assertNull(ClipboardPull.ws(ws.put("from_device_id", "desk").put("to_device_id", "other"), "phone"))
        assertNull(ClipboardPull.ws(ws.put("to_device_id", "phone").put("type", "incoming_transfer"), "phone"))
        val row = JSONObject().put("device_id", "desk")
        assertTrue(ClipboardPull.desktops(JSONArray().put(row)).isEmpty())
        for (platform in listOf("", "android", "ios", "linux", "unknown", "windows", "macos")) {
            val expected = platform in listOf("windows", "macos")
            row.put("platform", platform)
            assertEquals(expected, "desk" in ClipboardPull.desktops(JSONArray().put(row)))
            assertEquals(expected || platform == "android", lan.allowed(cfg, cfg, mac.copy(platform = platform)))
            assertEquals(expected, relay.allowed(cfg, cfg, mac.copy(platform = platform)))
        }
        assertTrue(ClipboardPull.desktops(JSONArray().put(row).put(row)).isEmpty())
    }

    @Test fun visibilityGroupAndRouteAreRechecked() {
        assertTrue(lan.allowed(cfg, cfg, mac))
        assertTrue(relay.allowed(cfg, cfg, mac))
        assertFalse(lan.allowed(cfg, cfg, null))
        assertFalse(lan.allowed(cfg, cfg, mac.copy(deviceId = "wrong")))
        assertFalse(relay.allowed(cfg, cfg.copy(token = "rotated"), mac))
        for (pull in listOf(lan, relay)) {
            assertFalse(pull.allowed(cfg, cfg.copy(connectionEpoch = cfg.connectionEpoch + 2), mac))
        }
        assertFalse(relay.allowed(cfg, cfg.copy(deviceId = "other"), mac))
        assertFalse(relay.allowed(cfg, cfg.copy(serverUrl = "http://127.0.0.1/other"), mac))
        assertFalse(relay.allowed(cfg, cfg.copy(disconnected = true), mac))
        assertFalse(lan.allowed(cfg, cfg.copy(serverUrl = ""), mac))
        val conflict = PairRoute(mask = 7, conflict = RoutePolicy(2, 1, 1, 1, "desk"))
        assertFalse(lan.allowed(cfg, cfg.copy(routes = mapOf("desk" to conflict)), mac))
        for (mask in 1..7) {
            val changed = cfg.copy(routes = mapOf("desk" to PairRoute(mask = mask)))
            assertEquals(mask and LAN != 0, lan.allowed(cfg, changed, mac))
            assertEquals(mask and RELAY != 0, relay.allowed(cfg, changed, mac))
            assertEquals(mask and RELAY != 0, relay.allowed(changed, cfg, mac))
        }
    }

    @Test fun refuseSecretsAndUnrecognizedFormats() {
        for (text in listOf("prefix ${cfg.token} suffix", "AIRCLIP://pair?token=test", "airclip%3A%2F%2Fpair",
            "{\"token\":\"synthetic\"}", "Authorization: Bearer test", "token=test&target_id=desk")) {
            val reply = PullReply.text(text, cfg.token)
            assertEquals("error", reply.kind)
            assertEquals(0, reply.body.size)
            assertFalse(reply.message.contains(text))
        }
        assertEquals("error", PullReply.text("a\u0000b", cfg.token).kind)
        assertEquals("empty", PullReply.text("", cfg.token).kind)
        assertEquals("error", PullReply.text("a", cfg.token, sensitive = true).kind)
        assertEquals("error", PullReply.text("汉".repeat(PullReply.LIMIT / 3 + 1), cfg.token).kind)
        assertFalse(PullReply.imageAllowed("file", "image/png", false))
        assertFalse(PullReply.imageAllowed("content", "application/octet-stream", false))
        assertFalse(PullReply.imageAllowed("content", "image/png", true))
        assertTrue(PullReply.imageAllowed("content", "image/jpeg", false))
    }

    @Test fun lanReturnsUtf8WithIdentityAndActionableFocusError() {
        var focused = false
        var reads = 0
        val response = PullResponder(lan, cfg, { true }, { focused }) {
            reads++
            PullReply.text(" 测试+%\n", cfg.token)
        }
        fun wire() = ByteArrayOutputStream().also { response.lan(it) }.toString("UTF-8")
        val denied = wire()
        assertTrue(denied.contains("X-AirClip-Kind: error\r\n"))
        val hint = denied.substringAfter("X-AirClip-Message: ").substringBefore("\r\n")
        assertTrue(hint.startsWith("%"))
        assertTrue(URLDecoder.decode(hint, "UTF-8").contains("前台"))
        assertEquals(0, reads)
        focused = true
        val ok = wire()
        assertTrue(ok.startsWith("HTTP/1.1 200 OK\r\n"))
        assertTrue(ok.contains("X-AirClip-From-Id: phone\r\n"))
        assertTrue(ok.contains("X-AirClip-Kind: text\r\n"))
        assertTrue(ok.contains("Content-Length: 10\r\n"))
        assertTrue(ok.endsWith("\r\n\r\n 测试+%\n"))
        assertEquals(1, reads)
    }

    @Test fun focusOrVisibilityLostDuringReadDiscardsSnapshot() {
        for (loseFocus in listOf(true, false)) {
            var focused = true
            var visible = true
            val out = ByteArrayOutputStream()
            PullResponder(lan, cfg, { visible }, { focused }) { valid ->
                assertTrue(valid())
                if (loseFocus) focused = false else visible = false
                assertFalse(valid())
                PullReply.text("discard-me", cfg.token)
            }.lan(out)
            val response = out.toString("UTF-8")
            assertTrue(response.contains("X-AirClip-Kind: error\r\n"))
            assertTrue(response.endsWith("Content-Length: 0\r\n\r\n"))
            assertFalse(response.contains("discard-me"))
        }
    }

    @Test fun pingOnlyUsesRegisteredRemoteEndpoint() {
        val remote = "127.0.0.1"
        assertEquals("https://127.0.0.1:18443/api/v1/lan/ping", LanClipboardResponse.endpoint("127.0.0.1:18443", remote))
        for (bad in listOf("", "127.0.0.2:18443", "user@127.0.0.1", "127.0.0.1/path", "127.0.0.1?a")) {
            assertNull(LanClipboardResponse.endpoint(bad, remote))
        }
    }

    @Test(timeout = 15000) fun pinnedLanLoopbackChecksAuthAndDestinationBeforeReading() {
        val identity = SelfSignedTlsIdentity.generateNew("Synthetic clipboard test")
        val png = java.util.Base64.getDecoder().decode(
            "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
        val reads = java.util.concurrent.atomic.AtomicInteger()
        val server = LanHttpsReceiverServer.createForTest(cfg, java.io.File("unused-${java.util.UUID.randomUUID()}"), identity,
            streamReceiver = { _, _ -> error("no uploads") }, fileCommitter = { _, _, _ -> error("no files") },
            clipboard = { original, request, _, out, running ->
                PullResponder(request, original, { running() && request.allowed(cfg, cfg, mac) }, { true }) {
                    reads.incrementAndGet()
                    PullReply.png(png)
                }.lan(out)
            })
        val client = AirClipNet.getLanHttp1Client(identity.certFingerprintHex)
        val port = server.start(0)
        try {
            fun get(token: String, to: String, from: String = "desk") = client.newCall(Request.Builder()
                .url("https://127.0.0.1:$port/api/v1/lan/clipboard").header("Authorization", "Bearer $token")
                .header("X-AirClip-From-Id", from).header("X-AirClip-To-Id", to).build()).execute()
            get("wrong", "phone").use { assertEquals(401, it.code) }
            get(cfg.token, "other").use { assertEquals(400, it.code) }
            get(cfg.token, "phone", "other").use { assertEquals("error", it.header("X-AirClip-Kind")) }
            assertEquals(0, reads.get())
            get(cfg.token, "phone").use {
                assertEquals(200, it.code)
                assertEquals("phone", it.header("X-AirClip-From-Id"))
                assertEquals("image", it.header("X-AirClip-Kind"))
                assertEquals("image/png", it.header("X-AirClip-Mime"))
                assertArrayEquals(png, it.body!!.bytes())
            }
            assertEquals(1, reads.get())
        } finally {
            server.stop()
        }
    }

    @Test fun stopStreamingWhenPermissionIsLost() {
        val bytes = PullReply.text("a".repeat(200000), cfg.token)
        var sent = 0
        assertThrows(IOException::class.java) {
            bytes.writeBody({ sent == 0 }) { _, _, count -> sent += count }
        }
        assertTrue(sent in 1..65536)
    }

    @Test(timeout = 15000) fun loopbackChecksPendingBeforeReadAndAgainBeforePost() {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        val events = CopyOnWriteArrayList<String>()
        val headers = CopyOnWriteArrayList<String>()
        val acceptedHeads = java.util.concurrent.atomic.AtomicInteger(2)
        var allowed = true
        server.createContext("/prefix/api/v1/clipboard/pull/cp_test") { exchange ->
            val h = exchange.requestHeaders
            headers.add(listOf("Authorization", "X-AirClip-From-Id", "X-AirClip-To-Id", "X-AirClip-Kind")
                .joinToString("|") { h.getFirst(it).orEmpty() })
            if (exchange.requestMethod == "HEAD") {
                events.add("HEAD")
                exchange.sendResponseHeaders(if (events.count { it == "HEAD" } <= acceptedHeads.get()) 204 else 404, -1)
            } else {
                events.add(exchange.requestMethod + ":" + exchange.requestBody.bufferedReader().readText())
                exchange.sendResponseHeaders(200, -1)
            }
            exchange.close()
        }
        server.start()
        try {
            val local = cfg.copy(serverUrl = "http://127.0.0.1:${server.address.port}/prefix")
            fun respond(revoke: Boolean = false) {
                events.clear()
                headers.clear()
                PullResponder(relay, local, { allowed }, { true }) {
                    events.add("read")
                    if (revoke) allowed = false
                    PullReply.text("合成", cfg.token)
                }.relay()
            }
            respond()
            assertEquals(listOf("HEAD", "read", "HEAD", "POST:合成"), events)
            assertEquals("Bearer ${cfg.token}|desk|phone|", headers.first())
            assertEquals("Bearer ${cfg.token}|phone|desk|text", headers.last())
            acceptedHeads.set(0)
            respond()
            assertEquals(listOf("HEAD"), events)
            acceptedHeads.set(1)
            respond()
            assertEquals(listOf("HEAD", "read", "HEAD"), events)
            acceptedHeads.set(2)
            events.clear()
            headers.clear()
            PullResponder(relay, local, { true }, { false }) { error("background read") }.relay()
            assertEquals(listOf("HEAD", "HEAD", "POST:"), events)
            assertEquals("Bearer ${cfg.token}|phone|desk|error", headers.last())
            respond(revoke = true)
            assertEquals(listOf("HEAD", "read"), events)
            respond()
            assertTrue(events.isEmpty())
        } finally {
            server.stop(0)
        }
    }
}
