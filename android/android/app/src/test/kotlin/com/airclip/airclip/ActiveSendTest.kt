package com.airclip.airclip

import com.sun.net.httpserver.HttpServer
import java.net.InetSocketAddress
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import org.junit.Assert.*
import org.junit.Test

class ActiveSendTest {
    private val item = PushItemRequest("phone", "Phone", "pc", "batch", 0, 1, "text", "a.txt", "text/plain", 3, "clipboard")
    private val ticket = "ab".repeat(32)
    private val approved = """{"ok":true,"permit":"$ticket","online_only":true}"""
    private val stored = """{"ok":true,"mode":"offline","bytes":3,"transfer_id":"t"}"""
    private val streamed = """{"ok":true,"mode":"stream","bytes":3,"transfer_id":"t"}"""
    private val auth = "/api/v1/relay/authorize"
    private val push = "/api/v1/relay/push"
    private val init = "/api/v2/relay/init"
    private data class Seen(val path: String, val storage: String?, val permit: String?, val index: String?, val size: Int, val bearer: String?)
    private val requests = CopyOnWriteArrayList<Seen>()
    private val valid = AtomicBoolean(true)
    private var opens = 0

    private fun loopback(reply: (Seen) -> Pair<Int, String>, test: (String) -> Unit) {
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { exchange ->
            val h = exchange.requestHeaders
            val record = Seen(exchange.requestURI.path, h.getFirst("X-AirClip-Storage"), h.getFirst("X-AirClip-Permit"),
                h.getFirst("X-AirClip-Batch-Index"), exchange.requestBody.readBytes().size, h.getFirst("Authorization"))
            requests.add(record)
            val (status, json) = reply(record)
            val bytes = json.toByteArray()
            if (status > 0) {
                if (status == 307) exchange.responseHeaders.set("Location", "/redirected")
                exchange.sendResponseHeaders(status, bytes.size.toLong())
                exchange.responseBody.use { it.write(bytes) }
            }
            exchange.close()
        }
        server.start()
        try { test("http://127.0.0.1:${server.address.port}") } finally { server.stop(0) }
    }

    private fun send(base: String, req: PushItemRequest = item, choice: SendWindow? = null) =
        AirClipNet.streamPushRelaySmart(base, "synthetic", req, { opens++; byteArrayOf(1, 2, 3).inputStream() },
            enabled = valid::get, consent = choice) {}

    @Test fun onlineByDefaultEvenForClipboard() = loopback({
        if (it.path == auth) 200 to approved else 200 to streamed
    }) { base ->
        assertTrue(send(base).ok)
        assertEquals(listOf(Seen(auth, "online", null, "0", 0, "Bearer synthetic"),
            Seen(push, null, ticket, "0", 3, "Bearer synthetic")), requests.toList())
    }

    @Test fun unsupportedMalformedOrRedirectedPreflightNeverReads() {
        for (response in listOf(404 to "", 307 to "", 202 to approved, 200 to approved.replace(ticket, ticket.uppercase()),
            200 to approved.replace("true", "\"true\""), 200 to approved.replace(",\"online_only\":true", ""))) {
            requests.clear()
            loopback({ response }) { assertFalse(send(it).ok) }
            assertEquals(listOf(auth), requests.map { it.path })
            assertEquals(0, opens)
        }
    }

    @Test fun revokedBetweenAuthorizationAndBody() = loopback({
        valid.set(false)
        200 to approved
    }) { base ->
        assertFalse(send(base).ok)
        assertEquals(listOf(auth), requests.map { it.path })
        assertEquals(0, opens)
    }

    @Test fun explicitChoiceBindsAllItemsAndLegacyUsesSamePermit() {
        val batch = List(2) { item.copy(batchIndex = it, batchTotal = 2, kind = "image") }
        loopback({ r -> when (r.path) {
            auth -> 200 to """{"ok":true,"permit":"${r.index!!.repeat(64)}"}"""
            init -> 200 to """{"ok":true,"mode":"legacy"}"""
            else -> 202 to stored
        } }) { base ->
            val choice = SendWindow(batch, SendOption.STORAGE, valid::get)
            assertTrue(choice.choose(SendOption.STORAGE))
            batch.forEach { assertEquals("offline", send(base, it, choice).mode) }
            assertEquals(listOf(auth, init, push, auth, init, push), requests.map { it.path })
            assertTrue(requests.all { if (it.path == auth) it.storage == "allow" else it.permit == it.index!!.repeat(64) })
            assertFalse(send(base, batch.first().copy(batchTotal = 3), choice).ok)
            assertEquals(6, requests.size)
        }
    }

    @Test fun approvedBatchKeepsStreamAndStorageReceiptsSeparate() = loopback({ r -> when (r.path) {
        auth -> 200 to """{"ok":true,"permit":"${r.index!!.repeat(64)}"}"""
        init -> 200 to """{"ok":true,"mode":"legacy"}"""
        else -> if (r.index == "0") 200 to streamed else 202 to
            """{"ok":true,"mode":"offline","bytes":5,"transfer_id":"other"}"""
    } }) { base ->
        val batch = List(2) { i -> item.copy(batchIndex = i, batchTotal = 2, kind = "file", filename = "$i.bin",
            mimeType = "application/octet-stream", size = 3L + 2 * i, syncSource = "share") }
        val choice = SendWindow(batch, SendOption.STORAGE, valid::get)
        assertTrue(choice.choose(SendOption.STORAGE))
        val receipts = batch.map { req ->
            AirClipNet.streamPushRelaySmart(base, "synthetic", req, { ByteArray(req.size.toInt()).inputStream() },
                consent = choice) {}
        }
        assertEquals(listOf(200 to "stream", 202 to "offline"), receipts.map { it.httpCode to it.mode })
        assertTrue(receipts.all { it.ok })
        assertEquals(listOf(3, 5), requests.filter { it.path == push }.map { it.size })
        assertEquals(listOf("allow", "allow"), requests.filter { it.path == auth }.map { it.storage })

        val summary = RelayBatchSummary(batch, mapOf(1 to receipts[1], 0 to receipts[0]))
        assertEquals("", summary.route)
        val entry = TransferHistoryEntry(id = item.batchId, timestamp = 1, targetId = "pc", targetName = "PC",
            route = summary.route, fileCount = 2, totalBytes = 8, primaryKind = "file",
            summary = "2 个文件", error = null, durationMs = 1)
        val history = summary.history(entry).map { TransferHistoryEntry.fromJson(it.toJson()) }
        assertEquals(2, history.map { it.id }.distinct().size)
        assertEquals(mapOf("stream" to "0.bin", "offline" to "1.bin"), history.associate { it.route to it.summary })
        val message = mixedRelayMessage(history) { "$it B" }
        assertEquals(message, mapOf("stream" to (1 to 3L), "offline" to (1 to 5L)),
            history.associate { it.route to (it.fileCount to it.totalBytes) })
        assertEquals("已转发 1 项 · 3 B，已暂存 1 项 · 5 B", message)
    }

    @Test fun uniformRelayReceiptsKeepOneBatchAndUseActualBytes() {
        val batch = List(2) { item.copy(batchIndex = it, batchTotal = 2, size = -1L) }
        for (result in listOf(relayReceipt(200, streamed, 3, true), relayReceipt(202, stored, 3, true))) {
            val summary = RelayBatchSummary(batch, mapOf(0 to result, 1 to result))
            assertEquals(result.mode, summary.route)
            val entry = TransferHistoryEntry(item.batchId, 1, "pc", "PC", summary.route, 2, 6, "text", "原摘要", null, 1)
            assertEquals(listOf(entry), summary.history(entry))
        }
    }

    @Test fun uncertainInitCannotReplayOrOpenSource() = loopback({
        if (it.path == auth) 200 to approved else 0 to ""
    }) { base ->
        val result = send(base, item.copy(kind = "file"))
        assertFalse(result.ok)
        assertNull(result.relayResumeId)
        assertNotEquals("RELAY_RETRY", result.errorCode)
        assertEquals(listOf(auth, init), requests.map { it.path })
        assertEquals(0, opens)
    }

    @Test fun abnormalPushReceiptsAreTerminal() {
        for (reply in listOf(0 to "", 200 to "{}", 202 to stored, 200 to streamed.replace(":3", ":4"))) {
            requests.clear()
            loopback({ if (it.path == auth) 200 to approved else reply }) { assertFalse(send(it).ok) }
            assertEquals(listOf(auth, push), requests.map { it.path })
        }
    }

    @Test fun multipartInitUsesTicketAndCannotReopenShortSource() = loopback({ r -> when (r.path) {
        auth -> 200 to approved
        init -> 200 to """{"ok":true,"mode":"legacy"}"""
        "/api/v1/relay/multipart/init" -> 200 to
            """{"ok":true,"mode":"stream","transfer_id":"t","chunk_size":524288,"chunk_count":6}"""
        else -> 200 to """{"ok":true,"chunk_index":0,"bytes":3}"""
    } }) { base ->
        assertFalse(send(base, item.copy(kind = "file", size = 3145728)).ok)
        assertEquals(ticket, requests.first { it.path.endsWith("multipart/init") }.permit)
        assertFalse(requests.any { it.path == push || it.path.endsWith("complete") })
        assertEquals(1, opens)
    }

    @Test fun authorizedMultipartUsesOnlyOriginalTransferAndNeverRepostsComplete() {
        val data = ByteArray(3 * 1024 * 1024)
        val req = item.copy(kind = "file", size = data.size.toLong())
        val root = "/api/v1/relay/multipart"
        val choice = SendWindow(listOf(req), SendOption.STORAGE, valid::get)
        assertTrue(choice.choose(SendOption.STORAGE))
        loopback({ r -> when (r.path) {
            auth -> 200 to """{"ok":true,"permit":"$ticket"}"""
            init -> 200 to """{"ok":true,"mode":"legacy"}"""
            "$root/init" -> 200 to
                """{"ok":true,"mode":"offline","transfer_id":"t","chunk_size":524288,"chunk_count":6}"""
            "$root/t/complete" -> 0 to ""
            else -> 200 to """{"ok":true,"chunk_index":${r.path.substringAfterLast('/')},"bytes":${r.size}}"""
        } }) { base ->
            val result = AirClipNet.streamPushRelaySmart(base, "synthetic", req, { data.inputStream() }, consent = choice) {}
            assertFalse(result.ok)
            assertEquals(listOf(auth, init, "$root/init"), requests.take(3).map { it.path })
            assertEquals(10, requests.size)
            assertEquals("$root/t/complete", requests.last().path)
            assertTrue(requests.drop(3).all { it.permit == null })
            assertEquals(data.size, requests.sumOf { it.size })
        }
    }

    @Test fun onlyExplicitOfflinePreflightMayRestartWaiting() = loopback({
        409 to """{"ok":false,"code":"TARGET_OFFLINE"}"""
    }) { base ->
        assertEquals("PREFLIGHT_OFFLINE", send(base).errorCode)
        assertEquals(listOf(auth), requests.map { it.path })
        assertEquals(0, opens)
    }

    @Test fun cancelledSessionCanBeDeletedWithoutReopeningOrRequestingAnotherPermit() {
        val req = item.copy(batchId = "stop-batch", kind = "file")
        val task = TransferTasks.add(TransferTasks.Job(req.batchId, 0, 1, "sample", "PC", 3L, true))
        val state = """{"ok":true,"transfer_id":"t","mode":"stream","chunk_size":524288,"next":0,"done":false}"""
        loopback({ r -> when (r.path) {
            auth -> 200 to approved
            init -> 200 to state
            "/api/v2/relay/t/chunk/0" -> {
                task.action("cancelled")
                200 to state
            }
            else -> 200 to "{}"
        } }) { base ->
            assertFalse(send(base, req).ok)
            assertEquals(listOf(auth, init, "/api/v2/relay/t/chunk/0", "/api/v2/relay/t"), requests.map { it.path })
            assertEquals(1, opens)
            assertTrue(requests.drop(2).all { it.permit == null })
        }
    }

    @Test fun staleLanDoesNotEndDirectWaitOrRetarget() {
        val peer = DeviceInfo("pc", "PC", "macos", true, emptyList(), "", 0L)
        val stale = AirClipClipboardSync.ResolvedTarget(peer, "old", false)
        assertFalse(stale.readyFor("pc", DIRECT))
        assertFalse(stale.readyFor("pc", LAN or DIRECT, "old"))
        assertFalse(stale.readyFor("other", LAN or DIRECT))
        assertTrue(stale.readyFor("pc", LAN))
        assertFalse(stale.copy(vpsFresh = true).readyFor("pc", DIRECT, "old"))
        assertFalse(stale.copy(vpsFresh = true, address = null).readyFor("pc", RELAY))
        assertFalse(stale.copy(vpsFresh = true).readyFor("pc", LAN or RELAY, "old"))
        assertFalse(stale.copy(vpsFresh = true, address = null).readyFor("pc", LAN))
    }

    @Test fun presenceOnlyChangesWhatCanBeOffered() {
        val peer = DeviceInfo("pc", "PC", "macos", true, emptyList(), "", 0L)
        val online = AirClipClipboardSync.ResolvedTarget(peer, null, true)
        val offline = online.copy(device = peer.copy(online = false))
        for (mask in 0..7) {
            assertFalse(online.readyFor("pc", mask))
            assertFalse(offline.readyFor("pc", mask))
            assertEquals(SendOption.NONE, online.offerFor("other", mask))
            assertEquals(SendOption.NONE, online.copy(vpsFresh = false).offerFor("pc", mask))
            assertEquals(SendOption.NONE, offline.copy(vpsFresh = false).offerFor("pc", mask))
            assertEquals(if (mask and (DIRECT or RELAY) != 0) SendOption.ONLINE else SendOption.NONE,
                online.offerFor("pc", mask))
            assertEquals(if (mask and RELAY != 0) SendOption.STORAGE else SendOption.NONE,
                offline.offerFor("pc", mask))
        }
    }

    @Test fun onlineChoiceCannotAuthorizeStorageOrReplay() = loopback({
        if (it.path == auth) 200 to approved else 202 to stored
    }) { base ->
        val choice = SendWindow(listOf(item), SendOption.ONLINE, valid::get)
        assertFalse(choice.choose(SendOption.STORAGE))
        assertFalse(choice.permitsBatch(listOf(item)))
        assertFalse(send(base, choice = choice).ok)
        assertTrue(requests.isEmpty())
        assertTrue(choice.choose(SendOption.ONLINE))
        assertFalse(choice.choose(SendOption.STORAGE))
        assertTrue(choice.permitsBatch(listOf(item)))
        assertFalse(choice.permitsBatch(listOf(item.copy(batchId = "new"))))
        assertEquals("DELIVERY_UNCONFIRMED", send(base, choice = choice).errorCode)
        assertFalse(choice.permitsBatch(listOf(item)))
        assertFalse(send(base, choice = choice).ok)
        assertEquals(listOf(auth, push), requests.map { it.path })
        assertEquals("online", requests.first().storage)
        assertEquals(1, opens)
    }

    @Test fun onlineChoiceRejectsMissingGuaranteeBeforeReading() = loopback({
        200 to """{"ok":true,"permit":"$ticket"}"""
    }) { base ->
        val choice = SendWindow(listOf(item), SendOption.ONLINE, valid::get)
        assertTrue(choice.choose(SendOption.ONLINE))
        assertEquals("PERMIT_REQUIRED", send(base, choice = choice).errorCode)
        assertEquals(listOf(auth), requests.map { it.path })
        assertEquals("online", requests.single().storage)
        assertEquals(0, opens)
    }

    @Test fun onlyPreTransferFailuresCanFallBack() {
        val setup = AirClipP2P.BatchSendResult(false, 0, 0, errorCode = "P2P_PUNCH_TIMEOUT")
        assertTrue(setup.canTryOnlineRelay())
        assertFalse(setup.copy(completedCount = 1).canTryOnlineRelay())
        assertFalse(setup.copy(bytesTransferred = 1).canTryOnlineRelay())
        assertFalse(setup.copy(targetOffline = true).canTryOnlineRelay())
        for (code in listOf("P2P_TRANSFER_ERROR", "TARGET_OFFLINE", "ROUTE_DISABLED", "UNKNOWN")) {
            assertFalse(setup.copy(errorCode = code).canTryOnlineRelay())
        }
    }

    @Test fun appendAndDuplicateInvalidateStorageChoice() {
        val batch = mutableListOf(item)
        val window = SendWindow(batch, SendOption.STORAGE, valid::get)
        assertTrue(window.choose(SendOption.STORAGE))
        assertTrue(window.claim(item))
        assertFalse(window.claim(item))
        batch.add(item.copy(batchIndex = 1, batchTotal = 2))
        assertFalse(window.permits(item))
        batch.removeAt(1)
        assertFalse(window.permits(item))
    }

    @Test fun lanOnlyNeverWaitsOrOffersStorage() {
        val peer = DeviceInfo("pc", "PC", "windows", false, emptyList(), "", 0L)
        val unknown = AirClipClipboardSync.ResolvedTarget(peer, null, false)
        val window = SendWindow(listOf(item), unknown.offerFor("pc", LAN), valid::get)
        assertFalse(window.waiting())
        assertFalse(window.choose(SendOption.STORAGE))
        assertFalse(window.permits(item))
    }

    @Test fun longOnlineWaitNeverGrantsOrCarriesAuthorization() {
        val peer = DeviceInfo("pc", "PC", "macos", true, emptyList(), "", 0L)
        val online = AirClipClipboardSync.ResolvedTarget(peer, null, true)
        val choice = SendWindow(listOf(item), SendOption.ONLINE, valid::get)
        repeat(100) { assertTrue(choice.waiting()) }
        assertFalse(choice.permits(item))
        assertTrue(online.copy(address = "lan").readyFor("pc", LAN))
        assertTrue(choice.choose(SendOption.ONLINE))
        val next = item.copy(batchId = "next")
        assertFalse(choice.permits(next))
        val second = SendWindow(listOf(next), SendOption.ONLINE, valid::get)
        assertFalse(second.permits(next))
        valid.set(false)
        assertFalse(second.waiting())
        assertFalse(choice.permits(item))
    }

    @Test fun noImplicitDeadlineAndCancellationAndRevocationAreFinal() {
        fun window(option: SendOption = SendOption.STORAGE) = SendWindow(listOf(item), option, valid::get)
        val waiting = window()
        repeat(100) {
            assertTrue(waiting.waiting())
            assertFalse(waiting.permits(item))
        }
        assertTrue(waiting.choose(SendOption.STORAGE))
        assertFalse(waiting.waiting())
        val direct = window(SendOption.NONE)
        assertFalse(direct.choose(SendOption.STORAGE))
        val cancelled = window()
        assertTrue(cancelled.choose(SendOption.NONE))
        assertFalse(cancelled.choose(SendOption.STORAGE))
        val granted = window()
        assertTrue(granted.choose(SendOption.STORAGE))
        assertTrue(granted.permits(item))
        assertFalse(granted.permits(item.copy(filename = "new.txt")))
        assertFalse(granted.permits(item.copy(toDeviceId = "other")))
        assertFalse(granted.permits(item.copy(batchId = "next")))
        valid.set(false)
        assertFalse(granted.permits(item))
        valid.set(true)
        assertFalse(granted.permits(item))
    }
}
