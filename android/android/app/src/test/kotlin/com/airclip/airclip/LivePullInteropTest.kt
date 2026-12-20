package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlin.io.path.createTempDirectory

class LivePullInteropTest {
    @Test(timeout = 30000) fun bothDirectionsUseTheRequestedPeerOnce() {
        val exe = System.getenv("AIRCLIP_OUTBOX_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val dir = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), "pull-").toFile()
        val tls = SelfSignedTlsIdentity.generateNew("Synthetic LAN pull")
        val cfg = AirClipConfig("phone", "fixture", "", "synthetic-local-clipboard", "other", "", false, 300, false, "system", 0)
        val reads = AtomicInteger()
        val windows = java.util.concurrent.atomic.AtomicReference<DeviceInfo>()
        val server = LanHttpsReceiverServer.createForTest(cfg, File(dir, "incoming"), tls,
            streamReceiver = { _, _ -> error("unexpected push") }, fileCommitter = { _, _, _ -> error("unexpected upload") },
            clipboard = { original, request, remote, out, running ->
                val requester = windows.get()
                check(LanClipboardResponse.verify(original, requester, remote))
                check(LanClipboardResponse.checkRequest(original, requester, remote, request, LivePullTicket.PENDING))
                check(request.extendedConsent)
                check(request.acceptsHints)
                request.reportPending(out, PullHint.CONFIRM)
                check(LanClipboardResponse.checkRequest(original, requester, remote, request, LivePullTicket.CONFIRM))
                check(!LanClipboardResponse.checkRequest(original, requester, remote, request, LivePullTicket.CONFIRM))
                PullResponder(request, original, { running() && request.desktop == "win" && request.phone == "phone" && request.acceptsFile }, { true }) {
                    reads.incrementAndGet()
                    PullReply.file("合成 + %.bin", byteArrayOf(0, 42, -1, 10))
                }.lan(out)
            })
        try {
            val port = server.start(0)
            val child = ProcessBuilder(exe, "-test.run=^TestWindowsLiveInterop$", "-test.timeout=22s")
                .directory(dir).redirectErrorStream(true).apply {
                    environment()["AIRCLIP_PULL_LOOPBACK"] = "127.0.0.1:$port"
                    environment()["AIRCLIP_PULL_FP"] = tls.certFingerprintHex
                }.start()
            try {
                val reader = child.inputStream.bufferedReader()
                val ready = generateSequence { reader.readLine() }.firstOrNull { it.startsWith("LISTEN ") }
                    ?: error("Go fixture did not complete Android pull")
                val (_, address, pin) = ready.split(' ')
                check(address.startsWith("127.0.0.1:"))
                val peer = DeviceInfo("win", "fixture", "windows", false, listOf(address), pin, 0)
                windows.set(peer)
                child.outputStream.write(2)
                child.outputStream.flush()
                check(generateSequence { reader.readLine() }.any { it == "READY" })
                // Authorize dispatch, then change the local clipboard before the reverse HEAD.
                val calls = AtomicInteger()
                val denied = LivePullRequest { calls.incrementAndGet() <= 2 }.execute(cfg, peer, address) { true }
                assertEquals("error", denied.kind)
                assertEquals("本次拉取未获确认，请重新发起", denied.message)
                val reply = LivePullRequest().execute(cfg, peer, address) { true }
                assertTrue(reply.error, reply.ok)
                assertEquals("file", reply.kind)
                assertEquals("回传 + %.bin", reply.filename)
                assertArrayEquals(byteArrayOf(0, 9, -6, 10), reply.body)
                assertEquals(1, reads.get())
                child.outputStream.use { it.write(1) }
                assertTrue(child.waitFor(4, TimeUnit.SECONDS))
                assertEquals(0, child.exitValue())
                println("live-pull windows-android tls=true directions=2 singleFileBytes=4 androidReads=1 windowsReads=1 deniedBeforeRead=1 replayDenied=1")
            } finally { if (child.isAlive) child.destroyForcibly() }
        } finally { server.stop(); dir.deleteRecursively() }
    }
}
