package com.airclip.airclip

import okhttp3.Request
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong

/** Immutable, validated receipt. A GET snapshot is never authority to PUT. */
class LanPartial internal constructor(
    val transferId: String, val chunkSize: Int, val chunkCount: Int, val received: String,
    private val size: Long, internal val removalPauseId: String? = null
) {
    private val bits: ByteArray
    val receivedBytes: Long
    val receivedCount: Int
    init {
        require(removalPauseId == null || removalPauseId.matches(Regex("[0-9a-f]{32}")))
        require(transferId.matches(Regex("[A-Za-z0-9_-]{1,128}")))
        require(size > 0 && chunkSize in 262144..16777216 && chunkCount in 1..65536)
        require((size - 1) / chunkSize + 1 == chunkCount.toLong())
        require(received.length == ((chunkCount + 7) / 8) * 2 && received.matches(Regex("[0-9a-f]+")))
        bits = ByteArray(received.length / 2) { received.substring(2 * it, 2 * it + 2).toInt(16).toByte() }
        if (chunkCount % 8 != 0) require((bits.last().toInt() and 255) ushr (chunkCount % 8) == 0)
        receivedCount = (0 until chunkCount).count(::has)
        receivedBytes = receivedCount.toLong() * chunkSize -
            (if (has(chunkCount - 1)) chunkCount.toLong() * chunkSize - size else 0L)
    }

    fun has(index: Int): Boolean {
        require(index in 0 until chunkCount)
        return bits[index / 8].toInt() and (1 shl (index % 8)) != 0
    }

    fun follows(previous: LanPartial): Boolean = transferId != previous.transferId &&
        size == previous.size && chunkSize == previous.chunkSize && chunkCount == previous.chunkCount &&
        (0 until chunkCount).all { !previous.has(it) || has(it) }
}

internal object LanResumeSender {
    fun resume(addr: String, cert: String, token: String, req: PushItemRequest,
               reader: AirClipNet.RandomAccessChunkReader, enabled: () -> Boolean,
               progress: (Long) -> Unit, rediscover: (() -> List<DeviceInfo>)? = null): PushItemResult {
        val sent = AtomicLong()
        val job = TransferTasks.get(req)?.takeIf { it.sending }
        fun guard() {
            check(!Thread.currentThread().isInterrupted && enabled())
            if (job != null) check(job === TransferTasks.get(req) && job.sending && job.state == "running" &&
                job.remote == "running" && !job.heldForRemoval)
        }
        return try {
            guard()
            val probe = AirClipNet.probeLanAddresses(listOf(addr), cert, token, req.toDeviceId, 2500)
            check(probe != null && probe.deviceId == req.toDeviceId && probe.receiptVersion == 1 && probe.resumeVersion == 1)
            check(!req.requireGap || probe.gapVersion == 1)
            guard()
            val receipt = AirClipNet.lanReceiptBody(probe.addr, cert, token, req)
            req.observeReceipt?.invoke(receipt)
            val old = checkNotNull(LanReceiptQuery.partial(receipt, req, manual = true))
            val client = AirClipNet.getLanHttp1Client(cert).forSend()
            val rotationClient = client.newBuilder().callTimeout(5, TimeUnit.SECONDS).build()
            val rotate = LanReceiptQuery.rotate(probe.addr, token, req, old)
            val base = "https://${probe.addr}"
            val calls = mutableSetOf<okhttp3.Call>()
            var recovery: LanPutReconnect? = null
            transfer(req, old, reader, ::guard, rotate = {
                val body = rotationClient.newCall(rotate).useForSend(job) { LanReceiptQuery.read(it) }
                req.observeReceipt?.invoke(body)
                checkNotNull(LanReceiptQuery.partial(body, req))
            }, put = { current, index, data ->
                if (rediscover != null && recovery == null) {
                    recovery = LanPutReconnect.create(probe.addr, req, cert, token, current.transferId,
                        current.chunkSize, current.chunkCount, rediscover, ::guard) { next ->
                        job?.connectLan(client, "https://$next/api/v1/lan/control", token, req, enabled)
                    }
                }
                val result = AirClipNet.uploadSingleLanMultipartChunk(client, base, current.transferId, token,
                    index, data, sent, calls, ::guard, revalidate = {
                        check(recovery != null && data.contentEquals(reader.readChunk(index.toLong() * current.chunkSize, data.size))) {
                            "分片回执不明，请重新核对"
                        }
                    }, recovery = recovery, owner = job, onProgress = { progress(current.receivedBytes + it) })
                check(result.ok)
            }, complete = { current ->
                val request = Request.Builder().url("${recovery?.baseUrl ?: base}/api/v1/lan/multipart/${current.transferId}/complete")
                    .header("Authorization", "Bearer $token").post(EmptySendBody).build()
                val body = client.newCall(request).useForSend(job) { LanReceiptQuery.read(it) }
                check(LanReceiptQuery.ack(body, req.size))
            }, progress = progress)
            PushItemResult(true, 200, "lan", req.size, verifiedLanAddr = recovery?.address)
        } catch (_: Exception) {
            LanReceiptQuery.unknown(-1, sent.get())
        }
    }

    // Verify the whole source before rotating; also compare each reread before disclosing bytes.
    internal fun transfer(req: PushItemRequest, old: LanPartial, reader: AirClipNet.RandomAccessChunkReader,
                          guard: () -> Unit, rotate: () -> LanPartial,
                          put: (LanPartial, Int, ByteArray) -> Unit, complete: (LanPartial) -> Unit,
                          progress: (Long) -> Unit) {
        val digest = MessageDigest.getInstance("SHA-256")
        val part = MessageDigest.getInstance("SHA-256")
        fun read(i: Int): ByteArray {
            guard()
            val offset = i.toLong() * old.chunkSize
            val length = minOf(old.chunkSize.toLong(), req.size - offset).toInt()
            return reader.readChunk(offset, length).also { check(it.size == length) }
        }
        val hashes = Array(old.chunkCount) { i ->
            val bytes = read(i)
            digest.update(bytes)
            part.digest(bytes)
        }
        check(AirClipNet.bytesToHex(digest.digest()) == req.receiptSha256)
        guard()
        val current = rotate()
        check(current.follows(old))
        guard()
        progress(current.receivedBytes)
        for (i in 0 until current.chunkCount) {
            if (current.has(i)) continue
            val bytes = read(i)
            check(part.digest(bytes).contentEquals(hashes[i]))
            guard()
            put(current, i, bytes)
        }
        guard()
        complete(current)
    }
}
