package com.airclip.airclip

import android.util.Log
import java.net.InetSocketAddress
import java.security.MessageDigest

internal enum class P2PStep {
    SKIPPED, DISCOVERY, LOCAL, OFFER, ANSWER, ANSWER_QUEUED, PEER, PUNCH, PUNCH_OK,
    FILE_START, START_ACK, BODY, FIRST_DATA_ACK, RECEIPT, RECEIVED, RECEIPT_SENT,
    PEER_ERROR, FAILURE, FALLBACK, FINAL
}

/** One trace per user selection / incoming offer. No URLs, raw errors or peer metadata. */
class P2PTrace internal constructor(
    batchId: String? = null, sessionId: String? = null,
    private val sink: (String) -> Unit = { Log.i("AirClipP2P", it) }
) {
    private val start = System.nanoTime()
    private var previous = start
    private val role = if (sessionId == null) "send" else "receive"
    private var batch = digest(batchId)
    private var session = digest(sessionId)
    private var firstAck = false
    private var attempted = false
    private var failure = "-"

    private fun digest(id: String?) = id?.takeIf { it.isNotBlank() }?.let {
        MessageDigest.getInstance("SHA-256").digest(it.toByteArray(Charsets.UTF_8))
            .take(6).joinToString("") { byte -> (byte.toInt() and 255).toString(16).padStart(2, '0') }
    } ?: "-"

    internal fun begin(sessionId: String, retry: Boolean) {
        session = digest(sessionId)
        attempted = true
        event(P2PStep.DISCOVERY, "retry=$retry stun_ms=${AirClipP2P.STUN_TIMEOUT_MS} " +
            "offer_ms=${AirClipP2P.OFFER_TIMEOUT_MS} punch_ms=${AirClipP2P.PUNCH_TIMEOUT_MS}")
    }

    internal fun bindBatch(batchId: String) {
        if (batch == "-") batch = digest(batchId)
    }

    internal fun candidates(local: Boolean, addresses: List<InetSocketAddress>) {
        val v4 = addresses.count { it.address.address.size == 4 }
        val public = AirClipP2P.publicFamilies(addresses)
        event(if (local) P2PStep.LOCAL else P2PStep.PEER,
            "count=${addresses.size} v4=$v4 v6=${addresses.size - v4} public_v4=${4 in public} public_v6=${6 in public}")
    }

    internal fun mark(step: P2PStep, budgetMs: Long? = null) {
        if (step == P2PStep.FIRST_DATA_ACK) {
            if (firstAck) return
            firstAck = true
        }
        event(step, if (budgetMs != null) "budget_ms=$budgetMs" else "")
    }

    internal fun punched(endpoint: InetSocketAddress) =
        event(P2PStep.PUNCH_OK, "family=${if (endpoint.address.address.size == 4) 4 else 6}")

    internal fun fail(code: String?) {
        failure = when (code) {
            "P2P_TIMEOUT", "P2P_SOCKET_ERROR", "P2P_NO_CANDIDATES", "P2P_NO_PEER_CANDIDATES",
            "P2P_SIGNAL_ERROR", "P2P_PUNCH_TIMEOUT", "P2P_ANSWER_REJECTED", "P2P_START_ERROR",
            "P2P_BODY_ERROR", "P2P_DATA_ERROR", "P2P_RECEIPT_ERROR", "P2P_PEER_REJECTED",
            "P2P_TRANSFER_ERROR", "P2P_RECEIVE_ERROR", "P2P_INCOMPLETE", "P2P_NOT_CONFIGURED",
            "ROUTE_DISABLED", "TARGET_OFFLINE" -> code.orEmpty()
            else -> "unknown"
        }
        event(P2PStep.FAILURE, "")
    }

    internal fun finish(route: String?, ok: Boolean) {
        val via = when (route) {
            "p2p", "stream", "offline", "lan", "mixed" -> route.orEmpty()
            else -> "none"
        }
        if (!attempted) event(P2PStep.SKIPPED, "route=$via")
        event(P2PStep.FINAL, "route=$via ok=$ok attempted=$attempted")
    }

    private fun event(step: P2PStep, fields: String) {
        val now = System.nanoTime()
        val elapsed = (now - start) / 1_000_000
        val delta = (now - previous) / 1_000_000
        previous = now
        runCatching {
            sink("p2p batch=$batch session=$session role=$role stage=${step.name.lowercase()} " +
                "elapsed_ms=$elapsed step_ms=$delta failure=$failure $fields")
        }
    }
}
