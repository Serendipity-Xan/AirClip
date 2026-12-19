package com.airclip.airclip

import org.json.JSONObject
import java.io.File

/** One chain per authenticated receipt batch, shared across listener/port changes. The
 * TransferTasks monitor serializes local actions, removal, control and admission. Never
 * enter the lifecycle or route locks here; the change callback only posts a recheck. */
internal object LanReceiveGaps {
    private const val TIMEOUT = 120_000L
    private data class Key(val directory: File, val batch: ReceiverLifetime.Batch)
    private class Chain(var item: LanReceiveItem, val ledger: LanReceiveLedger) {
        var stillAuthorized: (() -> Boolean)? = null
        var now: (() -> Long)? = null
        var owner: TransferTasks.Job? = null // actual file; never a lease
        var job: TransferTasks.Job? = null // no slot while an actual file owns admission
        var until = 0L
        val used = mutableSetOf<String>()
    }
    private val chains = mutableMapOf<Key, Chain>()

    private fun remove(key: Key) {
        chains.remove(key)?.job?.retireGap(false)
    }

    private fun sweep(directory: File, now: Long) {
        chains.filter { (key, chain) ->
            key.directory == directory && chain.job != null && now >= chain.until
        }.keys.forEach(::remove)
    }

    // Read only: unlike next(), never sweep a lease or retire a control row.
    fun summaryActive(directory: File): Set<String> = synchronized(TransferTasks) {
        chains.values.filter { chain -> chain.ledger.directory == directory &&
            (chain.job == null || (chain.job?.active == true && (chain.now?.invoke() ?: Long.MAX_VALUE) < chain.until))
        }.mapTo(mutableSetOf()) { it.item.batchCancellation.key }
    }

    fun next(directory: File, now: Long): Long? = synchronized(TransferTasks) {
        sweep(directory, now)
        chains.filter { (key, chain) -> key.directory == directory && chain.job?.active == true }
            .values.minOfOrNull { it.until - now }
    }

    fun revokeAll() = synchronized(TransferTasks) { chains.keys.toList().forEach(::remove) }

    // Swipe is not cancellation. Invalidate gaps and pending admission, but keep
    // actual rows bound to their original claims until explicit resume or expiry.
    fun pauseForRemoval() = synchronized(TransferTasks) {
        chains.filterValues { chain ->
            val owner = chain.owner
            owner == null || !owner.active || TransferTasks.get(owner.batch, owner.index) !== owner
        }.keys.forEach(::remove)
    }

    fun hasOwner(directory: File, item: LanReceiveItem, owner: TransferTasks.Job) = synchronized(TransferTasks) {
        val chain = chains[Key(directory, item.identity)]
        chain != null && chain.item === item && chain.owner === owner
    }

    fun revokeUnless(directory: File, config: AirClipConfig, allowed: (String) -> Boolean): Boolean = synchronized(TransferTasks) {
        val revoked = chains.filter { (key, chain) -> key.directory == directory &&
            (!chain.item.authorized(config) || !allowed(chain.item.from)) }.keys
        revoked.forEach(::remove)
        revoked.isNotEmpty()
    }

    class Rejected(val code: String) : java.io.IOException(code)

    private fun requireNotCancelled(ledger: LanReceiveLedger, batch: LanReceiveItem.Cancellation?) {
        when (batch?.let(ledger::cancelled)) {
            LanReceiveLedger.CancelState.CONFIRMED, LanReceiveLedger.CancelState.BLOCKED -> throw Rejected("BATCH_CANCELLED")
            LanReceiveLedger.CancelState.UNAVAILABLE -> throw Rejected("CANCEL_UNCONFIRMED")
            else -> Unit
        }
    }

    fun permitsLegacy(ledger: LanReceiveLedger, config: AirClipConfig, from: String, batch: String,
                      now: Long): Boolean = synchronized(TransferTasks) {
        val identity = LanReceiveItem.legacyCancellation(config, from, batch)
        requireNotCancelled(ledger, identity)
        if (identity != null && ledger.tracked(identity)) return false
        sweep(ledger.directory, now)
        Key(ledger.directory, ReceiverLifetime.Batch(config.connectionEpoch, from, config.deviceId, batch)) !in chains
    }

    // Check before reserving durable receipt space. A rejected or stale request must
    // not burn the next file's claim. A successful transition is never rolled back.
    fun admit(ledger: LanReceiveLedger, item: LanReceiveItem, config: AirClipConfig, now: Long): Boolean = synchronized(TransferTasks) {
        requireNotCancelled(ledger, item.batchCancellation)
        val directory = ledger.directory
        sweep(directory, now)
        val key = Key(directory, item.identity)
        val chain = chains[key]
        if (!item.controlled) return chain == null && !ledger.tracked(item.batchCancellation)
        if (!item.authorized(config) || config.routes[item.from]?.conflict != null) return false
        if (item.gap != null && chains.values.any { item.gap in it.used }) return false
        if (chain == null) {
            if (item.previousGap != null) return false
            try {
                if (item.restartAfter != null) {
                    if (ledger.restartId(item, item.index - 1) != item.restartAfter) return false
                } else if (!ledger.begin(item)) return false
            } catch (_: java.io.IOException) { throw Rejected("RECORD_FAILED") }
        } else {
            if (item.restartAfter != null) return false
            val job = chain.job ?: return false
            val prior = chain.item
            if (!prior.authorized(config) || prior.gap != item.previousGap || prior.total != item.total ||
                prior.index + 1 != item.index || !job.retireGap(true)) return false
        }
        val next = chain ?: Chain(item, ledger)
        next.job = null
        next.owner = null
        next.stillAuthorized = null
        next.item = item
        item.gap?.let { next.used.add(it) }
        chains[key] = next
        true
    }

    // Registered with the row under Routes -> TransferTasks. Neither stale task ids
    // nor an old file's cleanup can acquire authority over another file.
    fun bindActive(directory: File, item: LanReceiveItem, create: () -> TransferTasks.Job,
                   stillAuthorized: () -> Boolean): TransferTasks.Job = synchronized(TransferTasks) {
        val chain = checkNotNull(chains[Key(directory, item.identity)])
        // Revocation during preallocation invalidates admission before a row is exposed.
        check(chain.item === item && chain.job == null && chain.owner == null && stillAuthorized())
        val owner = create()
        chain.owner = owner
        chain.stillAuthorized = stillAuthorized
        owner
    }

    private fun Chain.current(owner: TransferTasks.Job): Boolean = this.owner === owner && job == null &&
        TransferTasks.get(owner.batch, owner.index) === owner && owner.active &&
        stillAuthorized?.invoke() == true

    // Last checkpoint before making staging visible. Do not hold registry locks
    // across the provider call; a subsequent cancel must preserve any proof.
    fun beforePublish(directory: File, item: LanReceiveItem, owner: TransferTasks.Job) = synchronized(TransferTasks) {
        val chain = checkNotNull(chains[Key(directory, item.identity)])
        check(chain.item === item && chain.current(owner) && !owner.heldForRemoval)
        requireNotCancelled(chain.ledger, item.batchCancellation)
    }

    // null means that this is not an active negotiated receive.
    fun cancelActiveLocal(job: TransferTasks.Job): Boolean? = synchronized(TransferTasks) {
        if (!job.controlled || !job.active) return null
        val chain = chains.values.firstOrNull { it.owner === job } ?: return false
        if (!chain.current(job)) return false
        val saved = chain.ledger.cancelBatch(chain.item)
        job.action("cancelled")
        saved
    }

    fun cancelActivePeer(directory: File, config: AirClipConfig, headers: Map<String, String>,
                         frame: LanExplicitControl.Frame): JSONObject? = synchronized(TransferTasks) {
        val task = headers["x-airclip-task"] ?: return null
        val chain = chains.values.firstOrNull { it.ledger.directory == directory && it.owner?.id == task &&
            it.item.from == headers["x-airclip-from-id"] && it.item.identity.to == headers["x-airclip-to-id"] &&
            it.item.authorized(config) } ?: return null
        val owner = chain.owner ?: return null
        if (frame.state != "cancelled" || frame.resume.isNotEmpty() || !chain.current(owner)) return null
        val saved = chain.ledger.cancelBatch(chain.item)
        owner.action("cancelled", true)
        if (!saved) throw Rejected("CANCEL_UNCONFIRMED")
        frame.response(task, "")
    }

    // A delayed cleanup from a previous item must not release its successor.
    fun abort(directory: File, item: LanReceiveItem) = synchronized(TransferTasks) {
        val key = Key(directory, item.identity)
        val chain = chains[key] ?: return@synchronized
        if (chain.item === item && chain.job == null) remove(key)
    }

    fun confirmed(directory: File, item: LanReceiveItem, owner: TransferTasks.Job, now: Long,
                  clock: () -> Long, stillAuthorized: () -> Boolean, changed: () -> Unit): Boolean = synchronized(TransferTasks) {
        val key = Key(directory, item.identity)
        val chain = chains[key] ?: return false
        if (chain.item !== item || chain.job != null || !owner.active || owner.heldForRemoval ||
            TransferTasks.get(owner.batch, owner.index) !== owner) return false
        if (item.gap == null) {
            remove(key)
            return true
        }
        val index = item.index + 1
        val job = TransferTasks.Job(owner.batch, index, item.total, "等待第 ${index + 1} 项", owner.peer,
            0, false, receiveGap = true, id = "gap:${item.gap}")
        job.route = "lan"
        job.bindLanReceiver(item.from, item.identity.to, item::authorized)
        job.bindLanCancellation(changed)
        if (owner.state == "paused") job.action("paused")
        chain.job = TransferTasks.add(job)
        chain.owner = null
        chain.now = clock
        chain.stillAuthorized = stillAuthorized
        chain.until = now + TIMEOUT
        true
    }

    // Caller holds Routes -> TransferTasks, the same order as network control and admission.
    fun cancelLocal(job: TransferTasks.Job): Boolean = synchronized(TransferTasks) {
        val (key, chain) = chains.entries.firstOrNull { it.value.job === job } ?: return false
        if (!job.active || (chain.now?.invoke() ?: Long.MAX_VALUE) >= chain.until || chain.stillAuthorized?.invoke() != true) {
            remove(key)
            return false
        }
        val saved = chain.ledger.cancelBatch(chain.item)
        job.action("cancelled") // stop this process's work even if the write is uncertain
        saved
    }

    // A cancellation proves only that the batch was stopped. Never invent a
    // delivery outcome or attach a proof to a missing or mismatched item.
    fun unknown(ledger: LanReceiveLedger, item: LanReceiveItem, config: AirClipConfig): JSONObject? = synchronized(TransferTasks) {
        if (item.total < 2 || !item.authorized(config) || config.routes[item.from]?.conflict != null) return null
        val field = when (ledger.cancelled(item.batchCancellation)) {
            LanReceiveLedger.CancelState.CONFIRMED -> "gap_cancelled"
            LanReceiveLedger.CancelState.UNAVAILABLE -> "gap_cancel_unconfirmed"
            else -> return null
        }
        if (!ledger.matchesClaim(item)) return null
        item.unknown().put(field, true)
    }

    // Only augment a proven delivery. A lookup is not a poll: no sweep, renewal or handshake.
    fun delivered(ledger: LanReceiveLedger, item: LanReceiveItem, config: AirClipConfig, now: Long): JSONObject = synchronized(TransferTasks) {
        val result = item.delivered()
        if (!item.authorized(config) || config.routes[item.from]?.conflict != null) return result
        when (ledger.cancelled(item.batchCancellation)) {
            LanReceiveLedger.CancelState.CONFIRMED -> result.put("gap_cancelled", true)
            LanReceiveLedger.CancelState.UNAVAILABLE -> return result.put("gap_cancel_unconfirmed", true)
            else -> Unit
        }
        val directory = ledger.directory
        val chain = chains[Key(directory, item.identity)]
        if (chain == null || (chain.job != null && now >= chain.until)) {
            if (!result.has("gap_cancelled") && item.index < item.total - 1) {
                // Read failure must not hide a proven delivery or issue a restart.
                runCatching { ledger.restartId(item, item.index) }.getOrNull()?.let { result.put("restart_id", it) }
            }
            return result
        }
        val job = chain.job ?: return result
        val id = chain.item.gap ?: return result
        if (chain.item.claim != item.claim || now >= chain.until || !chain.item.authorized(config) ||
            config.routes[item.from]?.conflict != null || (!job.active && job.state != "cancelled")) return result
        result.put("gap_id", id)
        result
    }

    fun control(ledger: LanReceiveLedger, config: AirClipConfig, headers: Map<String, String>, frame: LanExplicitControl.Frame,
                authorized: Boolean, now: Long): JSONObject? = synchronized(TransferTasks) {
        val directory = ledger.directory
        sweep(directory, now)
        val task = headers["x-airclip-task"] ?: return null
        val from = headers["x-airclip-from-id"] ?: return null
        val to = headers["x-airclip-to-id"] ?: return null
        val (key, chain) = chains.entries.firstOrNull { (key, chain) -> key.directory == directory &&
            key.batch.from == from && key.batch.to == to && chain.job?.id == task } ?: return null
        if (!authorized || !chain.item.authorized(config) || config.routes[from]?.conflict != null) {
            remove(key)
            return null
        }
        val job = chain.job ?: return null
        // A locally cancelled slot can already have disappeared from the UI. Keep a
        // negative reply only, without renewing its deadline or foreground service.
        if (job.state == "cancelled") {
            if (ledger.cancelled(chain.item.batchCancellation) != LanReceiveLedger.CancelState.CONFIRMED) {
                throw Rejected("CANCEL_UNCONFIRMED")
            }
            return LanExplicitControl.Frame("cancelled", "", "").response(task, "")
        }
        if (frame.state == "cancelled" && !ledger.cancelBatch(chain.item)) {
            job.action("cancelled", true)
            throw Rejected("CANCEL_UNCONFIRMED")
        }
        val ending = "x-airclip-gap-end" in headers
        val response = job.receiveControl(config, from, to, frame, LanExplicitControl.now(), true) ?: return null
        if (ending && job.active) remove(key)
        else if (job.active) chain.until = now + TIMEOUT
        response
    }
}
