package com.airclip.airclip

import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.concurrent.atomic.AtomicInteger

class LivePullTest {
    @get:Rule val temp = TemporaryFolder(File("."))
    private val cfg = AirClipConfig("phoneA", "same", "http://127.0.0.1", "synthetic-only", "", "phoneB",
        false, 300, false, "system", 0)
    private val peer = DeviceInfo("phoneB", "same", "android", true, emptyList(), "", 0)
    private val lan = ClipboardPull("phoneA", "phoneB")
    private val bytes = byteArrayOf(0, 1, 2, -1)

    @Test fun explicitSourceEvenWhenPinned() {
        val target = AirClipClipboardSync.ResolvedTarget(peer.copy(platform = "windows"), null, false)
        for (id in listOf(null, "", "phoneA", "other")) {
            assertEquals("error", AirClipClipboardSync.pullLive(cfg, target, id) { cfg }.kind)
        }
        assertEquals("wan_choice", AirClipClipboardSync.pullLive(cfg, target, "phoneB") { cfg }.kind)
        assertEquals("error", AirClipClipboardSync.pullLive(cfg, target.copy(device = peer), "phoneB", true) { cfg }.kind)
    }

    @Test fun parseBudgetAndFileOptInStrictly() {
        for (address in listOf("127.0.0.1:99", "[fd00::2]:18443", "169.254.2.2:1", "10.0.0.1:1")) {
            assertTrue(address, LanClipboardResponse.local(address))
        }
        for (address in listOf("host:90", "192.168.1.1:0", "127.0.0.1:80/path", "127.0.0.1:9?x",
            "[::]:1", "203.0.113.3:443", "100.64.1.1:80", "127.0.0.1:9@example.org:8")) {
            assertFalse(address, LanClipboardResponse.local(address))
        }
        assertTrue(LanClipboardResponse.local("100.64.1.1:80", "100.64.1.1:80"))
        val headers = mapOf("x-airclip-from-id" to "phoneA", "x-airclip-to-id" to "phoneB")
        assertEquals(lan, ClipboardPull.lan(headers, "phoneB"))
        for (budget in listOf("", "0", "-1", "001", "+1", "15001", "1.5")) {
            assertNull(ClipboardPull.lan(headers + ("x-airclip-pull-timeout-ms" to budget), "phoneB"))
        }
        assertNull(ClipboardPull.lan(headers + ("x-airclip-accept-file" to "true"), "phoneB"))
        assertEquals(lan.copy(timeoutMs = 9, acceptsFile = true), ClipboardPull.lan(headers + mapOf(
            "x-airclip-pull-timeout-ms" to "9", "x-airclip-accept-file" to "1"), "phoneB"))
    }

    @Test fun changedClipboardCannotReviveAndExpiredCannotStart() {
        var nanos = 0L
        var same = true
        val request = LivePullRequest({ nanos }) { same }
        assertNull(request.refusal())
        same = false
        assertEquals(LivePullRequest.CHANGED, request.refusal())
        same = true
        assertFalse(request.current())
        val consent = PullConsent()
        val choice = TargetChoice("phoneB", 1, 2, "synthetic", true)
        var closed = 0
        fun begin() = PullConsent.Action(choice, cfg, LivePullRequest({ nanos }) { same }) { closed++ }
            .also { consent.start(it); assertTrue(consent.offer(it)) }
        val old = begin()
        val next = begin()
        assertFalse(consent.offer(old))
        consent.finish(old)
        assertSame(next, consent.confirm(choice))
        assertNull(consent.confirm(choice))
        begin()
        assertNull(consent.confirm(choice.copy(fingerprint = "new")))
        begin()
        consent.dismiss()
        assertNull(consent.confirm(choice))
        begin()
        same = false
        assertNull(consent.confirm(choice))
        same = true
        begin()
        consent.cancel()
        assertNull(consent.confirm(choice))
        begin()
        val deadline = LivePullRequest({ nanos })
        nanos = 15_000_000_000L
        assertEquals(PullReply.EXPIRED, deadline.refusal())
        assertNull(consent.confirm(choice))
        assertEquals(7, closed)
        val output = ByteArrayOutputStream()
        PullResponder(lan, cfg, { true }, { true }, { deadline.remainingMs() > 0 }) { error("expired") }.lan(output)
        assertTrue(output.toString("UTF-8").contains("X-AirClip-Kind: error"))
    }

    @Test fun strictConfirmationHeadersAndSingleUse() {
        val ip = java.net.InetAddress.getByName("127.0.0.1")
        val headers = mapOf("x-airclip-from-id" to "phoneB", "x-airclip-to-id" to "phoneA",
            "x-airclip-accept-file" to "1", "x-airclip-pull-timeout-ms" to "123")
        val key = "x-airclip-pull-id"
        for (id in listOf("", "A".repeat(32), "1".repeat(31), "1".repeat(33), "g".repeat(32))) {
            assertNull(ClipboardPull.lan(headers + (key to id), cfg.deviceId))
        }
        var valid = true
        fun ticket() = LivePullTicket(cfg, peer.deviceId, "127.0.0.1:1") { valid }
        fun accept(t: LivePullTicket, path: String = LivePullTicket.CONFIRM) =
            LivePullTicket.accept(path, cfg, ip, headers + (key to t.id))
        ticket().use { t ->
            val exact = headers + (key to t.id)
            assertEquals(t.id, ClipboardPull.lan(exact, cfg.deviceId)?.confirmId)
            assertNull(ClipboardPull.lan(exact - "x-airclip-accept-file", cfg.deviceId))
            assertNull(ClipboardPull.lan(exact - "x-airclip-pull-timeout-ms", cfg.deviceId))
            for (k in listOf("x-airclip-from-id", "x-airclip-to-id", "content-length", "transfer-encoding", key)) {
                assertFalse(LivePullTicket.accept(LivePullTicket.CONFIRM, cfg, ip, exact + (k to "other")))
            }
            assertFalse(LivePullTicket.accept(LivePullTicket.CONFIRM, cfg, java.net.InetAddress.getByName("127.0.0.2"), exact))
            assertFalse(LivePullTicket.accept(LivePullTicket.CONFIRM, cfg.copy(token = "different"), ip, exact))
            assertTrue(accept(t, LivePullTicket.PENDING))
            assertFalse(accept(t, LivePullTicket.PENDING))
            assertTrue(accept(t))
            assertFalse(t.cancelIfPending { true })
            assertFalse(accept(t))
        }
        ticket().use { t ->
            assertTrue(accept(t, LivePullTicket.PENDING))
            valid = false
            assertFalse(accept(t))
            valid = true
            assertFalse(accept(t))
        }
        val old = ticket()
        old.close()
        assertFalse(accept(old))
    }

    @Test(timeout = 15000) fun pendingCopyDisconnectsWithoutReading() {
        val certA = SelfSignedTlsIdentity.generateNew("Synthetic requester")
        val certB = SelfSignedTlsIdentity.generateNew("Synthetic source")
        val changed = java.util.concurrent.atomic.AtomicBoolean()
        val stopped = java.util.concurrent.CountDownLatch(1)
        val requester = LanHttpsReceiverServer.createForTest(cfg, temp.newFolder(), certA,
            streamReceiver = { _, _ -> error("no push") }, fileCommitter = { _, _, _ -> error("no files") })
        val a = peer.copy(deviceId = cfg.deviceId, lanCertFp = certA.certFingerprintHex,
            bestLanAddr = "127.0.0.1:${requester.start(0)}")
        val receiver = LanHttpsReceiverServer.createForTest(cfg.copy(deviceId = peer.deviceId), temp.newFolder(), certB,
            streamReceiver = { _, _ -> error("no push") }, fileCommitter = { _, _, _ -> error("no files") },
            clipboard = { original, request, remote, _, running ->
                check(LanClipboardResponse.checkRequest(original, a, remote, request, LivePullTicket.PENDING))
                changed.set(true)
                val end = System.nanoTime() + 4_000_000_000L
                while (running() && System.nanoTime() < end) Thread.sleep(10)
                if (!running() && !LanClipboardResponse.checkRequest(original, a, remote, request, LivePullTicket.CONFIRM)) stopped.countDown()
            })
        try {
            val address = "127.0.0.1:${receiver.start(0)}"
            val target = AirClipClipboardSync.ResolvedTarget(peer.copy(lanCertFp = certB.certFingerprintHex), address, false)
            val result = AirClipClipboardSync.pullLive(cfg, target, peer.deviceId, false,
                LivePullRequest { !changed.get() }, { true }) { cfg }
            assertEquals(LivePullRequest.CHANGED, result.error)
            assertTrue(stopped.await(5, java.util.concurrent.TimeUnit.SECONDS))
        } finally { receiver.stop(); requester.stop() }
    }

    @Test fun onlySimplePublicFileNames() {
        for (name in listOf("", ".", "..", "../x", "a\\x", "NUL.txt", "a.lnk", "x.url", "file:stream", "x. ",
            "a\n", "x\u202Etxt", ".private", "a".repeat(241))) assertFalse(name, LivePullFile.validName(name))
        for (path in listOf("/data/user/0/app/a", "/storage/emulated/0/Android/data/pkg/a", "/storage/1234-2345/.private/a")) {
            assertFalse(LivePullFile.sharedFile(path, "a"))
        }
        assertTrue(LivePullFile.sharedFile("/storage/emulated/0/Download/合成+.bin", "合成+.bin"))
        for (path in listOf("file:///tmp/synthetic", "content://synthetic/1", "  /storage/test", "a\nC:\\private", "\\\\share\\x")) {
            assertEquals("error", PullReply.text(path, cfg.token).kind)
        }
        assertEquals("text", PullReply.text("https://example.invalid", cfg.token).kind)
    }

    @Test fun providerMustMatchSizeAndRemainAuthorized() {
        for (size in listOf(-1L, 3L, 5L, PullReply.LIMIT + 1L)) {
            assertNull(LivePullFile.readExact(bytes.inputStream(), size) { true })
        }
        var calls = 0
        assertNull(LivePullFile.readExact(bytes.inputStream(), 4) { ++calls < 3 })
        assertArrayEquals(bytes, LivePullFile.readExact(bytes.inputStream(), 4) { true })
    }

    @Test fun legacyPeerDoesNotReceiveFiles() {
        val out = ByteArrayOutputStream()
        PullResponder(lan, cfg, { true }, { true }) { PullReply.file("hidden.bin", bytes) }.lan(out)
        val wire = out.toString("UTF-8")
        assertFalse(wire.contains("hidden.bin"))
        assertTrue(wire.contains("X-AirClip-Kind: error"))
    }

    private fun reply(kind: String = "file") = Response.Builder().code(200).protocol(Protocol.HTTP_1_1).message("OK")
        .request(Request.Builder().url("https://127.0.0.1/").build())
        .header("X-AirClip-From-Id", "phoneB").header("X-AirClip-To-Id", "phoneA")
        .header("X-AirClip-Kind", kind).header("X-AirClip-Mime", "application/octet-stream")
        .header("X-AirClip-Filename", "test.bin").header("Content-Length", "4").body(bytes.toResponseBody())

    @Test fun rejectWrongDestinationSizePathAndAmbiguousSource() {
        for (bad in listOf(reply().removeHeader("X-AirClip-To-Id"), reply().header("X-AirClip-To-Id", "other"),
            reply().header("Content-Length", "3"), reply().header("X-AirClip-Filename", "..%2Fprivate"),
            reply().addHeader("X-AirClip-From-Id", "phoneB"), reply().header("X-AirClip-From-Id", "other"))) {
            assertThrows(IllegalArgumentException::class.java) {
                LivePullRequest().decode(bad.build(), "phoneA", "phoneB", "lan") { true }
            }
        }
    }

    @Test fun lateFileStillSavesWhileLateTextIsDiscarded() {
        val request = LivePullRequest { false }
        val result = request.decode(reply().build(), "phoneA", "phoneB", "lan") { true }
        assertArrayEquals(bytes, result.body)
        assertThrows(IllegalArgumentException::class.java) {
            request.decode(reply("text").build(), "phoneA", "phoneB", "lan") { true }
        }
    }

    @Test fun unknownCapabilityIsNotFalse() {
        val obj = JSONObject().put("device_id", "phoneB")
        assertNull(DeviceInfo.fromJson(obj).clipboardPullSupported)
        assertNull(DeviceInfo.fromJson(obj.put("clipboard_pull_supported", "false")).clipboardPullSupported)
        for (value in listOf(true, false)) {
            assertEquals(value, DeviceInfo.fromJson(peer.copy(clipboardPullSupported = value).toJson())
                .toMap()["clipboard_pull_supported"])
        }
    }

    @Test(timeout = 30000) fun androidToAndroidPinnedLanWithReversePingAndOneShotErrors() {
        val certA = SelfSignedTlsIdentity.generateNew("Synthetic A")
        val certB = SelfSignedTlsIdentity.generateNew("Synthetic B")
        val source = cfg.copy(deviceId = "phoneB")
        val requester = LanHttpsReceiverServer.createForTest(cfg, temp.newFolder(), certA,
            streamReceiver = { _, _ -> error("no push") }, fileCommitter = { _, _, _ -> error("no files") })
        val addrA = "127.0.0.1:${requester.start(0)}"
        val a = peer.copy(deviceId = cfg.deviceId, lanCertFp = certA.certFingerprintHex, bestLanAddr = addrA)
        val calls = AtomicInteger()
        val receiver = LanHttpsReceiverServer.createForTest(source, temp.newFolder(), certB,
            streamReceiver = { _, _ -> error("no push") }, fileCommitter = { _, _, _ -> error("no files") },
            clipboard = { original, request, remote, out, running ->
                val n = calls.incrementAndGet()
                if (n == 3) {
                    out.write("HTTP/1.1 503 Unavailable\r\nRetry-After: 0\r\nContent-Length: 0\r\n\r\n".toByteArray())
                } else {
                    val verified = LanClipboardResponse.verify(original, a, remote) &&
                        LanClipboardResponse.checkRequest(original, a, remote, request, LivePullTicket.PENDING) &&
                        LanClipboardResponse.checkRequest(original, a, remote, request, LivePullTicket.CONFIRM)
                    PullResponder(request, original, { verified && running() && request.allowed(original, original, a) }, { true }) {
                        if (n == 1) PullReply.text("合成", cfg.token) else PullReply.file("合成 +%.bin", bytes)
                    }.lan(out)
                }
            })
        try {
            val addr = "127.0.0.1:${receiver.start(0)}"
            val target = AirClipClipboardSync.ResolvedTarget(peer.copy(lanCertFp = certB.certFingerprintHex), addr, false)
            fun pull() = AirClipClipboardSync.pullLive(cfg, target, peer.deviceId, true) { cfg }
            assertEquals("合成", pull().body.toString(Charsets.UTF_8))
            val file = pull()
            assertEquals("合成 +%.bin", file.filename)
            assertArrayEquals(bytes, file.body)
            assertFalse(pull().ok)
            assertEquals(3, calls.get())
        } finally {
            receiver.stop()
            requester.stop()
        }
    }
}
