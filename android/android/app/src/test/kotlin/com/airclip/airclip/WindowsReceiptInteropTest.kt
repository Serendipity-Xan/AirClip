package com.airclip.airclip

import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import kotlin.io.path.createTempDirectory

/** Real Kotlin/OkHttp -> real Windows HTTPS handlers. No device, UDP or relay. */
class WindowsReceiptInteropTest {
    private fun temporary(name: String) = createTempDirectory(File("build/tmp").apply { mkdirs() }.toPath(), name).toFile()

    @Test(timeout = 60000) fun windowsOutboxSurvivesProcessLossAtSeventhPublication() = checkWindowsOutbox(false)

    @Test(timeout = 60000) fun windowsOutboxHonorsOfflineAndroidCancelAfterBothReopen() = checkWindowsOutbox(true)

    @Test(timeout = 60000) fun cancelInsideSeventhCommitBeforeReplyAndReopen() = checkWindowsOutbox(true, duringCommit = true)

    @Test(timeout = 60000) fun explicitExitAndReceiverRestartRequireManualContinuation() = checkWindowsOutbox(false, exit = true)

    private fun checkWindowsOutbox(cancel: Boolean, duringCommit: Boolean = false, exit: Boolean = false) {
        val exe = System.getenv("AIRCLIP_OUTBOX_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary("airclip-outbox-test")
        val identity = SelfSignedTlsIdentity.generateNew("AirClip synthetic receiver")
        val cfg = AirClipConfig("phone", "phone", "", "synthetic-receipt-test", "", "", false, 300, false, "system", 0)
        val published = java.util.concurrent.ConcurrentHashMap<Int, String>()
        val interrupted = java.util.concurrent.CountDownLatch(1)
        val completed = java.util.concurrent.CountDownLatch(1)
        val process = java.util.concurrent.atomic.AtomicReference<Process>()
        val temp = File(root, "incoming").apply { mkdirs() }
        fun checkSummary(stopped: Boolean) {
            val row = LanReceiveSummary.listForTest(temp, cfg, setOf("desk")).single()
            assertEquals(10, row["total"])
            assertEquals(7, row["saved"])
            assertEquals(0, row["pending"])
            assertEquals(stopped, row["cancelled"])
            assertEquals(false, row["unconfirmed"])
            assertTrue((row["key"] as String).matches(Regex("[a-f0-9]{12}")))
            assertEquals(9, row.size)
            assertTrue((row["history_id"] as String).matches(Regex("[a-f0-9]{64}")))
            assertEquals(0, row["failed"])
            assertEquals("", row["reason"])
            assertTrue(LanReceiveSummary.listForTest(temp, cfg, emptySet()).isEmpty())
        }
        fun runPhase(phase: String) {
            val server = LanHttpsReceiverServer.createForTest(cfg, temp, identity,
                streamReceiver = { _, _ -> error("unexpected untracked upload") },
                fileCommitter = { meta, file, _ ->
                    val i = meta.batchIndex
                    check(meta.batchTotal == 10 && file.readText() == "fixture-$i")
                    check(published.putIfAbsent(i, meta.batchId) == null)
                    check(File(root, "published$i.bin").createNewFile())
                    File(root, "published$i.bin").writeBytes(file.readBytes())
                    if (i == 6) {
                        if (duringCommit) {
                            // Published bytes are visible, but neither the receipt nor the
                            // next gap exists. Only the live receiver task may stop the tail.
                            val row = TransferTasks.snapshot().single {
                                it["batch"] == meta.batchId && it["index"] == i && it["gap"] != true
                            }
                            check(TransferTasks.action(listOf(row["id"] as String), "cancelled", true))
                        }
                        if (exit) {
                            process.get().outputStream.apply { write("pause\n".toByteArray()); flush() }
                        } else process.get().destroyForcibly()
                        check(process.get().waitFor(3, TimeUnit.SECONDS))
                        interrupted.countDown()
                    }
                    AirClipReceiverSink.ReceiveOutcome(true, file.length(), meta.kind)
                }, onTransferStateChange = { active ->
                    if (!active && interrupted.count == 0L) completed.countDown()
                })
            val port = server.start(0)
            try {
                val child = ProcessBuilder(exe, "-test.run=^TestWindowsOutboxInterop$", "-test.timeout=18s")
                    .directory(root).redirectErrorStream(true).apply {
                        environment()["AIRCLIP_JVM_OUTBOX_PHASE"] = phase
                        environment()["AIRCLIP_JVM_OUTBOX_ADDR"] = "127.0.0.1:$port"
                        environment()["AIRCLIP_JVM_OUTBOX_PIN"] = identity.certFingerprintHex
                    }.start()
                process.set(child)
                check(child.waitFor(20, TimeUnit.SECONDS))
                if (phase == "send" || phase == "exitSend") {
                    if (exit) check(child.exitValue() == 0) { child.inputStream.bufferedReader().readText() }
                    check(interrupted.await(3, TimeUnit.SECONDS)) { child.inputStream.bufferedReader().readText() }
                    check(completed.await(3, TimeUnit.SECONDS))
                } else {
                    check(child.exitValue() == 0) { child.inputStream.bufferedReader().readText() }
                }
            } finally {
                process.getAndSet(null)?.let { if (it.isAlive) it.destroyForcibly().waitFor(3, TimeUnit.SECONDS) }
                server.stop()
            }
        }
        try {
            runPhase(if (exit) "exitSend" else "send")
            assertEquals(7, published.size)
            if (cancel) {
                val gaps = TransferTasks.snapshot().filter {
                    it["gap"] == true && it["batch"] == published[6] && it["index"] == 7
                }
                if (duringCommit) assertTrue(gaps.isEmpty())
                else assertTrue(TransferTasks.action(listOf(gaps.single()["id"] as String), "cancelled", true))
                // Drop process-local state as with Android restart. Only storage is shared.
                LanReceiveGaps.revokeAll()
                checkSummary(true)
                runPhase("cancelResume")
                runPhase("cancelVerify")
                assertEquals((0..6).toSet(), published.keys)
                for (i in 0..6) assertEquals("fixture-$i", File(root, "published$i.bin").readText())
                return
            }
            if (exit) {
                LanReceiveGaps.revokeAll()
                checkSummary(false)
            }
            runPhase(if (exit) "exitCheck" else "check")
            assertEquals(7, published.size)
            runPhase("resume")
            runPhase("verify")
            assertEquals((0..9).toSet(), published.keys)
            assertTrue(LanReceiveSummary.listForTest(temp, cfg, setOf("desk")).isEmpty())
            assertEquals(1, published.values.toSet().size)
            for (i in 0..9) assertEquals("fixture-$i", File(root, "published$i.bin").readText())
        } finally {
            if (cancel || exit) LanReceiveGaps.revokeAll()
            root.deleteRecursively()
        }
    }

    @Test(timeout = 40000) fun lostReceiptSurvivesWindowsReceiverRestart() {
        val exe = System.getenv("AIRCLIP_LAN_TEST")
        assumeTrue(!exe.isNullOrBlank())
        val root = temporary("airclip-receipt-test")
        val token = "synthetic-receipt-test"
        var pin = ""
        fun withReceiver(block: (String) -> Unit) {
            val process = ProcessBuilder(exe, "-test.run=^TestAndroidReceiptPeer$", "-test.timeout=20s")
                .directory(root).apply { environment()["AIRCLIP_JVM_RECEIPT_FIXTURE"] = "1" }.start()
            try {
                val (address, fp) = process.inputStream.bufferedReader().readLine().split(' ')
                check(address.startsWith("127.0.0.1:") && fp.length == 64)
                if (pin.isEmpty()) pin = fp else check(pin == fp)
                assertEquals(1, AirClipNet.probeLanAddresses(listOf(address), pin, token, "desk", 3000)?.receiptVersion)
                block(address)
                process.outputStream.close()
                assertTrue(process.waitFor(5, TimeUnit.SECONDS))
                assertEquals(0, process.exitValue())
            } finally {
                if (process.isAlive) process.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            }
        }
        fun payload(i: Int) = "fixture-$i".toByteArray()
        fun request(i: Int): PushItemRequest {
            val digest = MessageDigest.getInstance("SHA-256").digest(payload(i)).joinToString("") { "%02x".format(it) }
            return PushItemRequest("phone", "synthetic", "desk", "b_" + "1".repeat(32), i, 10, "file", "item$i.bin",
                "application/octet-stream", payload(i).size.toLong(), receiptSha256 = digest)
        }
        val outbox = File(root, "sending")
        val config = AirClipConfig("phone", "phone", "", token, "", "", false, 300, false, "system", 0)
        fun push(ledger: LanSendLedger, addr: String, i: Int): Boolean {
            ledger.dispatch(i)
            val ok = AirClipNet.streamPushLan(addr, pin, token, ledger.sources[i].request, { payload(i).inputStream() }) {}.ok
            if (ok) ledger.confirm(i)
            return ok
        }
        val saved = File(root, "received")
        try {
            withReceiver { addr ->
                val target = DeviceInfo("desk", "pc", "windows", true, listOf(addr), pin, 0L)
                val ledger = LanSendLedger.create(outbox, config, target, List(10) { LanSource(request(it), "content://fixture/$it") })
                for (i in 0..5) assertTrue(push(ledger, addr, i))
                assertFalse(push(ledger, addr, 6))
                assertEquals(7, saved.listFiles()?.size)
            }
            withReceiver { addr ->
                val ledger = LanSendLedger.open(outbox, request(0).batchId)
                assertEquals(LanSendLedger.State.UNKNOWN, ledger.state(6))
                assertEquals(listOf(7, 8, 9), ledger.eligible())
                for (i in 0..6) assertTrue(AirClipNet.queryLanReceipt(addr, pin, token, ledger.sources[i].request))
                ledger.confirm(6)
                assertFalse(AirClipNet.queryLanReceipt(addr, pin, token, request(7)))
                assertFalse(AirClipNet.queryLanReceipt(addr, pin, token, request(6).copy(receiptSha256 = "0".repeat(64))))
                for (i in ledger.eligible()) assertTrue(push(ledger, addr, i))
                val reopened = LanSendLedger.open(outbox, ledger.id)
                assertTrue((0..9).all { reopened.state(it) == LanSendLedger.State.DELIVERED })
            }
            assertEquals(10, saved.listFiles()?.size)
            for (i in 0..9) assertArrayEquals(payload(i), File(saved, "item$i.bin").readBytes())
        } finally { root.deleteRecursively() }
    }
}
