package com.airclip.airclip

import java.io.ByteArrayInputStream
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

/** Build the Go peer with go test -c ./internal/p2p, set AIRCLIP_P2P_TEST to its path. */
class P2PInteropTest {
    @Test(timeout = 60000)
    fun directBothWaysIncludingImmediateRetry() {
        val executable = System.getenv("AIRCLIP_P2P_TEST")
        assumeTrue("requires the Go peer", !executable.isNullOrBlank())
        repeat(2) {
            runPeer(executable!!, "send")
            runPeer(executable, "receive")
        }
    }

    private fun runPeer(executable: String, role: String) {
        val body = ByteArray(393219) { (it * 31 + 7).toByte() }
        val local = InetAddress.getByName("127.0.0.1")
        DatagramSocket(0, local).use { socket ->
            val transport = AirClipP2P.DatagramSocketTransport(socket)
            val process = ProcessBuilder(executable, "-test.run=^TestAndroidInteropPeer$", "-test.timeout=18s")
                .redirectErrorStream(true).apply {
                    environment()["AIRCLIP_TEST_ROLE"] = role
                    environment()["AIRCLIP_TEST_PEER_PORT"] = socket.localPort.toString()
                }.start()
            try {
                val reader = process.inputStream.bufferedReader()
                val greeting = reader.readLine().orEmpty()
                check(greeting.startsWith("PEER ")) { greeting }
                val (_, session, port) = greeting.split(' ')
                val remote = InetSocketAddress(local, port.toInt())
                val key = AirClipP2P.deriveSessionKey("synthetic-p2p-interop-token", session)
                if (role == "send") {
                    val copies = AtomicInteger()
                    val result = AirClipP2P.runResponderSession(transport, listOf(remote), key, session) { meta, stream ->
                        copies.incrementAndGet() == 1 && meta.filename == "互通.bin" && meta.batchTotal == 1 &&
                            stream.readBytes().contentEquals(body)
                    }
                    assertTrue(result.errorMessage, result.ok)
                    assertEquals(1, copies.get())
                    assertEquals(1, result.filesReceived)
                    assertEquals(body.size.toLong(), result.totalBytes)
                } else {
                    val peer = AirClipP2P.punchAsInitiator(transport, listOf(remote), key, session, 2000L)
                    assertEquals(remote, peer)
                    val request = PushItemRequest(fromDeviceId = "and-test", fromDeviceName = "Test",
                        toDeviceId = "win-test", batchId = "b_interop", batchIndex = 0, batchTotal = 1,
                        kind = "file", filename = "互通.bin", mimeType = "application/octet-stream",
                        size = body.size.toLong(), syncSource = "share")
                    val item = AirClipP2P.BatchItem(request) { ByteArrayInputStream(body) }
                    val result = AirClipP2P.sendBatchOnConnectedTransport(transport, peer!!, key, session, listOf(item))
                    assertTrue(result.errorMessage, result.ok)
                    assertEquals(1, result.completedCount)
                    assertEquals(body.size.toLong(), result.bytesTransferred)
                }
                assertTrue(process.waitFor(16, TimeUnit.SECONDS))
                assertEquals(reader.readText(), 0, process.exitValue())
                println("p2p windows=$role bytes=${body.size} copies=1 receipt=true")
            } finally {
                if (process.isAlive) process.destroyForcibly()
            }
        }
    }
}
