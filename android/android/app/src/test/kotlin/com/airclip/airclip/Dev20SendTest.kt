package com.airclip.airclip

import com.sun.net.httpserver.HttpServer
import java.net.InetSocketAddress
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

/** Only synthetic peers, fake grants, in-memory payloads and a loopback server. */
class Dev20SendTest {
    private val peer = DeviceInfo("receiver-B", "书房电脑", "windows", false, emptyList(), "ab".repeat(32), 0L)
    private val item = PushItemRequest("sender", "手机", peer.deviceId, "dev20", 0, 1,
        "text", "file.txt", "text/plain", 3L)
    private val batch = List(2) { i -> item.copy(batchTotal = 2, batchIndex = i) }
    private fun route(live: Boolean?, mask: Int = LAN or RELAY, fits: Boolean = true) =
        SendRouteCheck.decide(peer, mask, true, live, fits, null)

    private fun waiting(decision: SendRouteCheck.Decision) = SendGate().apply {
        foreground(true)
        val ticket = check()!!
        assertEquals(SendGate.Result.WAIT, resolve(ticket, false, decision.forCheck(ticket), decision.reason))
    }

    private fun handoff(decision: SendRouteCheck.Decision) = waiting(decision).apply {
        val button = view()!!
        val probe = check()!!
        assertTrue(handoff(button))
        foreground(false)
        assertFalse(cancel())
        assertFalse(handoff(button))
        assertNull(view())
        assertEquals(SendGate.Result.STALE, resolve(probe, true, null, ""))
    }

    private fun authorized(before: Boolean?, after: Boolean, items: List<PushItemRequest>): SendWindow {
        val gate = handoff(route(before))
        val ticket = gate.check()!!
        val decision = route(after)
        assertEquals(SendGate.Result.AUTHORIZED, gate.resolve(ticket, false, decision.forCheck(ticket), decision.reason))
        val window = decision.authorize(items, ticket) { !gate.cancelled() }
        assertTrue(gate.admit())
        gate.foreground(true)
        gate.foreground(false)
        assertTrue(gate.start())
        assertFalse(gate.start())
        return window
    }

    @Test fun unknownIsOnlyAnIntentWhenRelayAllowed() {
        for (mask in 0..7) {
            val d = route(null, mask)
            assertNull(d.offer)
            assertEquals(mask and RELAY != 0, d.intentOnly != null)
            assertNull(SendRouteCheck.decide(peer, mask, false, null, true, null).intentOnly)
            if (d.intentOnly != null) {
                val label = sendExplanation(d.intentOnly, d.reason)
                assertTrue(label.contains("暂时查不到对方状态"))
                assertTrue(label.contains("上线则直接送达"))
                assertFalse(label.contains("设备离线"))
            }
        }
        assertEquals(SendOption.ONLINE, route(true, DIRECT).offer?.option)
        assertFalse(sendExplanation(route(true, DIRECT).offer, "").contains("中转"))
        assertFalse(sendExplanation(route(true, RELAY).offer, "").contains("P2P"))
    }

    @Test fun unresolvedOrRevokedAfterTapStopsWithoutAdmissionOrAnotherPrompt() {
        val policy = RoutePolicy(LAN or RELAY, 1, 1, 10, peer.deviceId)
        val offline = route(false)
        val edited = offline.copy(offer = offline.offer!!.copy(policy = policy))
        for ((first, last) in listOf(route(null) to route(null), route(true) to offline,
                offline to route(false, fits = false), offline to route(true, 7), offline to edited,
                route(null) to route(false, DIRECT), route(true) to route(null))) {
            val gate = handoff(first)
            val ticket = gate.check()!!
            assertEquals(SendGate.Result.STOP, gate.resolve(ticket, false, last.forCheck(ticket), last.reason))
            assertTrue(last.rejection(ticket).isNotEmpty())
            assertFalse(gate.admit())
            assertFalse(gate.start())
            assertNull(gate.check())
            assertNull(gate.view())
            assertTrue(runCatching { last.authorize(batch, ticket) { true } }.isFailure)
        }
        assertFalse(SendRouteCheck.confirmed(PairRoute(waiting = peer.deviceId)))
        assertFalse(SendRouteCheck.confirmed(PairRoute(edit = RELAY)))
        assertFalse(SendRouteCheck.confirmed(PairRoute(conflict = policy)))
    }

    @Test fun unavailableIsOnlyAnIntentAndCannotOverridePermissionFailure() {
        val failed = Routes.SyncResult(false, "服务器不可达", unreachable = true)
        val missing = SendRouteCheck.unavailable(peer, RELAY, null, failed)
        assertNull(missing.offer)
        assertNotNull(missing.intentOnly)
        val gate = handoff(missing)
        val ticket = gate.check()!!
        assertEquals(SendGate.Result.STOP, gate.resolve(ticket, false, missing.forCheck(ticket), missing.reason))
        assertFalse(gate.admit())
        assertNull(SendRouteCheck.unavailable(peer, RELAY, PairRoute(edit = RELAY), failed).intentOnly)
        assertNull(SendRouteCheck.unavailable(peer, RELAY, null, Routes.SyncResult(false, "HTTP 403")).intentOnly)
        assertNull(SendRouteCheck.unavailable(peer, DIRECT, null, failed).intentOnly)
    }

    @Test fun tenItemsKeepSixReceiptsOneUnknownAndThreeUnsent() {
        val jobs = List(10) { i -> TransferTasks.Job("dev20", i, 10, "same", peer.name, 3L, true) }
        repeat(6) { jobs[it].finish(true) }
        val reason = sendFailureDetail(jobs, (0..6).toSet(), "中断")
        assertTrue(reason.contains("已送达 6，待确认 1，未发送 3"))
        assertTrue(reason.contains("第 7 项"))
        jobs[0].route = "offline"
        assertTrue(sendFailureDetail(jobs, (0..6).toSet(), "中断").contains("已暂存待领取 1"))
    }

    @Test fun pausedBeforeTapMustRecheckAndCannotUseStaleControls() {
        val gate = waiting(route(null))
        val old = gate.view()!!
        val ticket = gate.check()!!
        gate.foreground(false)
        assertFalse(gate.handoff(old))
        assertNull(gate.check())
        gate.foreground(true)
        assertEquals(SendGate.Result.STALE, gate.resolve(ticket, true, null, ""))
        assertNull(gate.check()!!.requested)
        assertFalse(gate.handoff(old))
        assertTrue(gate.cancel(user = true))
        assertFalse(gate.admit())
    }

    @Test fun handoffAndCancelHaveExactlyOneWinnerAndRecoveredLanStartsOnce() {
        val pool = Executors.newFixedThreadPool(2)
        try {
            repeat(50) {
                val gate = waiting(route(null))
                val button = gate.view()!!
                val ready = CountDownLatch(1)
                val tap = pool.submit<Boolean> { ready.await(); gate.handoff(button) }
                val cancel = pool.submit<Boolean> { ready.await(); gate.cancel(user = true) }
                ready.countDown()
                val won = tap.get(2, TimeUnit.SECONDS)
                assertNotEquals(won, cancel.get(2, TimeUnit.SECONDS))
                if (won) {
                    gate.foreground(false)
                    assertEquals(SendGate.Result.LOCAL, gate.resolve(gate.check()!!, true, null, ""))
                    assertTrue(gate.admit())
                    assertTrue(gate.start())
                }
                assertFalse(gate.start())
                assertNull(gate.check())
            }
        } finally { pool.shutdownNow() }
    }

    @Test fun exactServiceGrantMirrorIsRequiredForEveryUri() {
        val selected = List(100) { "content://synthetic/$it" }
        assertTrue(hasSendGrants(selected, selected, true))
        assertFalse(hasSendGrants(selected, selected, false))
        assertFalse(hasSendGrants(selected, selected.dropLast(1), true))
        assertFalse(hasSendGrants(selected, selected.reversed(), true))
        assertFalse(hasSendGrants(selected, selected + "content://synthetic/extra", true))
        assertFalse(hasSendGrants(selected, selected.take(99) + listOf(null), true))
    }

    @Test fun sameNameMissingDuplicateAndConflictingRowsNeverStandInForOriginal() {
        fun row(id: String) = JSONObject().put("device_id", id).put("name", peer.name).put("online", true)
        fun roster(vararg rows: JSONObject) = JSONObject().put("ok", true).put("devices", JSONArray(rows.toList()))
        val a = row("receiver-A")
        val b = row(peer.deviceId).put("online", false)
        assertNull(SendRouteCheck.presence(roster(a), peer))
        assertNull(SendRouteCheck.presence(roster(a, b, b), peer))
        assertEquals(false, SendRouteCheck.presence(roster(a, a, b), peer))
        val conflict = row(peer.deviceId).put("lan_cert_fp", "cd".repeat(32))
        assertTrue(runCatching { SendRouteCheck.presence(roster(b, b, conflict), peer) }.isFailure)
        val request = handoff(route(null)).check()!!
        assertTrue(runCatching { route(true).authorize(listOf(item.copy(toDeviceId = "receiver-A")), request) { true } }.isFailure)
    }

    @Test fun storageMayOnlyNarrowToOnlineBeforeAnyItemIsClaimed() {
        val store = authorized(null, false, batch)
        val online = store.narrowToOnline(batch)
        assertFalse(store.permitsBatch(batch))
        assertEquals(SendOption.ONLINE, online.option)
        assertTrue(online.permitsBatch(batch))
        assertTrue(runCatching { online.narrowToOnline(batch) }.isFailure)
        val active = authorized(false, false, batch)
        assertTrue(active.claim(batch.first()))
        assertTrue(runCatching { active.narrowToOnline(batch) }.isFailure)
    }

    private data class Call(val path: String, val index: String?, val storage: String?, val permit: String?, val size: Int)
    private val calls = CopyOnWriteArrayList<Call>()
    private val auth = "/api/v1/relay/authorize"
    private fun loopback(reply: (Call) -> Pair<Int, String>, verify: (String) -> Unit) {
        calls.clear()
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { exchange ->
            val h = exchange.requestHeaders
            val call = Call(exchange.requestURI.path, h.getFirst("X-AirClip-Batch-Index"), h.getFirst("X-AirClip-Storage"),
                h.getFirst("X-AirClip-Permit"), exchange.requestBody.readBytes().size)
            calls.add(call)
            val (code, body) = reply(call)
            val bytes = body.toByteArray()
            exchange.sendResponseHeaders(code, bytes.size.toLong())
            exchange.responseBody.use { it.write(bytes) }
        }
        server.start()
        try { verify("http://127.0.0.1:${server.address.port}") } finally { server.stop(0) }
    }

    private fun permit(index: String?, online: Boolean) = 200 to
        """{"ok":true,"permit":"${index!!.repeat(64)}","online_only":$online}"""

    @Test fun actualUploadUsesOnlyTheRevalidatedPermissionAndOriginalIndices() {
        for (online in listOf(true, false)) loopback({ call ->
            if (call.path == auth) permit(call.index, online)
            else (if (online) 200 else 202) to
                """{"ok":true,"mode":"${if (online) "stream" else "offline"}","bytes":3,"transfer_id":"test"}"""
        }) { base ->
            val window = authorized(if (online) false else null, online, batch)
            window.prepareRelay(AirClipNet.relayHttpClient.forSend(), base, "synthetic") { true }
            assertEquals(2, calls.size)
            assertTrue(calls.all { it.path == auth && it.size == 0 && it.storage == (if (online) "online" else "allow") })
            for (request in batch.reversed()) {
                fun send() = AirClipNet.streamPushRelaySmart(base, "synthetic", request,
                    { byteArrayOf(1, 2, 3).inputStream() }, consent = window) {}
                val outcome = send()
                assertTrue(outcome.ok)
                assertEquals(if (online) "stream" else "offline", outcome.mode)
                assertFalse(send().ok)
            }
            assertEquals(4, calls.size)
            assertTrue(calls.drop(2).all { it.size == 3 && it.permit == it.index!!.repeat(64) })
        }
    }

    @Test fun oneRejectedPermitBlocksTheWholeBatchBeforeFirstBody() = loopback({ call ->
        if (call.index == "1") 409 to """{"ok":false,"code":"TARGET_OFFLINE"}""" else permit(call.index, true)
    }) { base ->
        val window = authorized(false, true, batch)
        assertTrue(runCatching { window.prepareRelay(AirClipNet.relayHttpClient.forSend(), base, "synthetic") { true } }.isFailure)
        assertFalse(window.permitsBatch(batch))
        batch.forEach { request ->
            assertFalse(AirClipNet.streamPushRelaySmart(base, "synthetic", request,
                { throw AssertionError("source opened") }, consent = window) {}.ok)
        }
        assertEquals(2, calls.size)
        assertTrue(calls.all { it.path == auth && it.storage == "online" && it.size == 0 })
    }

    @Test fun newSessionCannotClaimCompletionWithoutOpeningTheBody() = loopback({ call ->
        if (call.path == auth) permit(call.index, true) else 200 to
            """{"ok":true,"transfer_id":"test","mode":"stream","chunk_size":524288,"next":1,"done":true}"""
    }) { base ->
        val file = item.copy(kind = "file")
        val window = authorized(null, true, listOf(file))
        val result = AirClipNet.streamPushRelaySmart(base, "synthetic", file,
            { throw AssertionError("source opened") }, consent = window) {}
        assertFalse(result.ok)
        assertNull(result.relayResumeId)
        assertEquals(listOf(auth, "/api/v2/relay/init"), calls.map { it.path })
        assertTrue(calls.all { it.size == 0 })
    }

    @Test(timeout = 10000) fun rosterSlowerThanOldBudgetStillIdentifiesTheSelectedPeer() = loopback({
        Thread.sleep(1100)
        200 to """{"ok":true,"devices":[{"device_id":"receiver-B","online":false}]}"""
    }) { base ->
        val config = AirClipConfig("sender", "手机", base, "synthetic", "", "", true, 300, false, "system", 0)
        assertEquals(false, SendRouteCheck.presence(SendRouteCheck.get(config, "devices"), peer))
        assertEquals(listOf("/api/v1/devices"), calls.map { it.path })
    }
}
