package com.airclip.airclip

import com.airclip.airclip.RelayReadTransport.State
import okio.Buffer
import okio.ByteString
import okio.ByteString.Companion.toByteString
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

class RelayDownloadTest {
    @get:Rule val temp = TemporaryFolder()
    private val chunk = RelayDownload.CHUNK

    private open class Fake(private val count: Long) : RelayReadTransport {
        @Volatile var confirmed = 0L
        @Volatile var closed = false
        override fun status() = State(confirmed, confirmed == count)
        override fun get(index: Long, length: Int): ByteString? = ByteArray(length) { index.toByte() }.toByteString()
        override fun ack(next: Long): State {
            assertTrue(next >= confirmed)
            confirmed = next
            return status()
        }
        override fun close() { closed = true }
    }

    @Test fun metadataAndPermissions() {
        val data = JSONObject("""{"mode":"stream","transfer_id":"tr_1","batch_id":"batch","batch_index":0,
            "from_device_id":"pc","to_device_id":"phone","kind":"file","size":3}""")
        assertEquals(1, TransferMeta.fromJson(data).relayVersion)
        val meta = TransferMeta.fromJson(data.put("relay_v", 2).put("chunk_size", chunk))
        assertTrue(RelayReceiverV2.supported(meta))
        assertFalse(RelayReceiverV2.supported(meta.copy(transferId = "../bad")))
        assertFalse(RelayReceiverV2.supported(meta.copy(kind = "text")))
        assertFalse(RelayReceiverV2.supported(meta.copy(size = 0)))
        assertFalse(RelayReceiverV2.supported(meta.copy(chunkSize = Int.MAX_VALUE)))
        val cfg = AirClipConfig("phone", "Phone", "https://example.invalid", "key", "", "", false,
            300, false, "system", 0)
        fun allowed(c: AirClipConfig) = RelayReceiverV2.allowed(c, cfg.serverUrl, cfg.token, meta)
        assertTrue(allowed(cfg))
        assertFalse(allowed(cfg.copy(disconnected = true)))
        assertFalse(allowed(cfg.copy(token = "new")))
        assertFalse(allowed(cfg.copy(deviceId = "other")))
        assertFalse(allowed(cfg.copy(allowVps = false)))
        assertFalse(allowed(cfg.copy(serverUrl = "https://other.invalid")))
    }

    @Test fun lengthAndDigestMustBothMatch() {
        val bytes = byteArrayOf(1, 2, 3).toByteString()
        val hash = bytes.sha256().hex()
        assertEquals(bytes, RelayDownload.verified(Buffer().write(bytes), 3, hash))
        for (length in listOf(2, 4)) {
            assertThrows(RelayRetry::class.java) { RelayDownload.verified(Buffer().write(bytes), length, hash) }
        }
        for (bad in listOf(null, "0".repeat(64))) {
            assertThrows(RelayRetry::class.java) { RelayDownload.verified(Buffer().write(bytes), 3, bad) }
        }
    }

    @Test(timeout = 10000) fun boundedOutOfOrderFetchAndFinalReceiptAfterPublication() {
        val file = temp.newFile()
        val size = 6L * chunk + 7
        val state = RelayDownload<String>(size, file)
        val later = CountDownLatch(5)
        val published = AtomicBoolean(false)
        val first = AtomicBoolean(true)
        val peer = object : Fake(7) {
            override fun get(index: Long, length: Int): ByteString? {
                if (index == 0L) {
                    assertTrue(later.await(4, TimeUnit.SECONDS))
                    assertEquals(0L, file.length())
                    if (first.getAndSet(false)) return null // 204
                } else if (index < 6L) later.countDown()
                else assertEquals(7, length)
                return super.get(index, length)
            }
            override fun ack(next: Long): State {
                if (next == 7L) assertTrue(published.get())
                else if (!published.get()) assertTrue(file.length() >= next * chunk)
                return super.ack(next)
            }
        }
        val progress = mutableListOf<Long>()
        val result = state.attempt(peer, 6, {}, { progress.add(it) }) {
            assertEquals(size, it.length())
            assertArrayEquals(ByteArray(size.toInt()) { index -> (index / chunk).toByte() }, it.readBytes())
            published.set(true)
            "saved"
        }
        assertEquals("saved", result)
        assertEquals(size, progress.last())
        assertEquals(progress.distinct().sorted(), progress)
        assertTrue(peer.closed)
        assertFalse(file.exists())
    }

    @Test(timeout = 10000) fun lostPartialAckResumesAtServerPositionWithoutRewriting() {
        val file = temp.newFile()
        val state = RelayDownload<String>(chunk + 1L, file)
        val stopSecond = CountDownLatch(1)
        val initial = object : Fake(2) {
            override fun get(index: Long, length: Int): ByteString? {
                if (index == 1L) stopSecond.await(4, TimeUnit.SECONDS)
                return super.get(index, length)
            }
            override fun ack(next: Long): State {
                super.ack(next)
                throw RelayRetry("ACK lost")
            }
        }
        assertThrows(RelayRetry::class.java) { state.attempt(initial, 1, {}, {}) { error("premature") } }
        assertEquals(1L, initial.confirmed)
        assertEquals(0L, state.position)
        assertEquals(chunk.toLong(), file.length())
        val resumed = object : Fake(2) {
            override fun get(index: Long, length: Int): ByteString? {
                assertEquals(1L, index)
                return super.get(index, length)
            }
        }.apply { confirmed = 1 }
        val progress = mutableListOf<Long>()
        state.attempt(resumed, 2, {}, { progress.add(it) }) {
            assertEquals(chunk + 1L, it.length())
            assertEquals(1.toByte(), it.readBytes().last())
            "saved"
        }
        assertEquals(listOf(chunk.toLong(), chunk + 1L), progress)
    }

    @Test fun failedSaveAndLostLastAckNeverDeliverTwice() {
        for (arrived in listOf(true, false)) {
            val file = temp.newFile()
            val state = RelayDownload<String>(13, file)
            val server = Fake(1)
            assertThrows(IOException::class.java) {
                state.attempt(server, 1, {}, {}) { throw IOException("storage full") }
            }
            assertEquals(0L, server.confirmed)
            assertEquals(13L, file.length())
            val publishes = AtomicInteger(0)
            val lost = object : Fake(1) {
                override fun get(index: Long, length: Int): ByteString = error("duplicate fetch")
                override fun ack(next: Long): State {
                    if (arrived) super.ack(next)
                    throw RelayRetry("network")
                }
            }
            assertThrows(RelayRetry::class.java) {
                state.attempt(lost, 1, {}, {}) { publishes.incrementAndGet(); "saved" }
            }
            val recovery = Fake(1).apply { confirmed = lost.confirmed }
            val result = state.attempt(recovery, 1, {}, {}) { error("duplicate save") }
            assertEquals("saved", result)
            assertEquals(1, publishes.get())
            assertEquals(13L, state.position)
            assertEquals(1L, recovery.confirmed)
        }
    }

    @Test fun refusesMissingPrefixAndSkipsDuplicateCompletedSession() {
        val state = RelayDownload<String>(chunk + 2L, temp.newFile())
        val peer = Fake(2).apply { confirmed = 1 }
        assertThrows(IllegalStateException::class.java) { state.attempt(peer, 2, {}, {}) { error("saved") } }
        peer.confirmed = 2
        assertNull(state.attempt(peer, 2, {}, {}) { error("duplicate") })
    }

    @Test(timeout = 5000) fun cancellationInterruptsBlockedFetchBeforeAnyWriteOrAck() {
        val file = temp.newFile()
        val state = RelayDownload<String>(1, file)
        val fetching = AtomicBoolean(false)
        val blocker = CountDownLatch(1)
        val peer = object : Fake(1) {
            override fun get(index: Long, length: Int): ByteString? {
                fetching.set(true)
                blocker.await()
                return super.get(index, length)
            }
        }
        assertThrows(IOException::class.java) {
            state.attempt(peer, 1, { if (fetching.get()) throw IOException("cancel") }, {}) { error("saved") }
        }
        assertTrue(peer.closed)
        assertEquals(0L, peer.confirmed)
        assertEquals(0L, file.length())
    }
}
