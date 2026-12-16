package com.airclip.airclip

import org.json.JSONObject
import kotlin.math.abs

/** The smaller device id owns a. A default has no edits on either device. */
data class RoutePolicy(val mask: Int, val a: Long, val b: Long, val at: Long, val source: String) {
    fun json() = JSONObject().put("mask", mask).put("a", a).put("b", b).put("at", at).put("source", source)
    fun dominates(other: RoutePolicy) = a >= other.a && b >= other.b && (a > other.a || b > other.b)

    companion object {
        fun read(obj: JSONObject?, own: String, peer: String): RoutePolicy? {
            if (obj == null) return null
            val mask = obj.optInt("mask")
            val a = obj.optLong("a", -1)
            val b = obj.optLong("b", -1)
            val source = obj.optString("source")
            val at = obj.optLong("at")
            if (mask !in 1..7 || a !in 0L until (1L shl 60) || b !in 0L until (1L shl 60) ||
                at < 0 || source != own && source != peer) return null
            return RoutePolicy(mask, a, b, at, source)
        }
    }
}

data class PairRoute(
    val rev: Long = 0,
    val mask: Int = 0,
    val edit: Int = 0,
    val waiting: String = "",
    val address: String = "",
    val policy: RoutePolicy? = null,
    val conflict: RoutePolicy? = null
) {
    fun json() = JSONObject().put("rev", rev).put("mask", mask).put("edit", edit)
        .put("waiting", waiting).put("address", address).put("policy", policy?.json()).put("conflict", conflict?.json())

    fun changed(own: String, peer: String, bits: Int, now: Long): PairRoute {
        val a = maxOf(policy?.a ?: 0L, conflict?.a ?: 0L)
        val b = maxOf(policy?.b ?: 0L, conflict?.b ?: 0L)
        val next = RoutePolicy(bits, if (own < peer) a + 1 else a, if (own < peer) b else b + 1, now, own)
        return copy(mask = bits, edit = bits, waiting = "", policy = next, conflict = null)
    }

    fun merge(incoming: RoutePolicy, now: Long): PairRoute {
        val current = policy
        if (current == incoming || current?.dominates(incoming) == true) return this
        if (conflict?.dominates(incoming) == true) return this
        if (current != null && !incoming.dominates(current)) {
            if (current.mask != incoming.mask && (current.at <= 0L || incoming.at <= 0L ||
                current.at > now + 300_000L || incoming.at > now + 300_000L || abs(current.at - incoming.at) <= 2_000L)) {
                return copy(conflict = incoming)
            }
            if (compareValuesBy(current, incoming, { it.at }, { it.source }) >= 0) return this
        }
        // Do not synthesize a third version. A later delivery must reach the same decision.
        val unresolved = conflict?.takeUnless { incoming == it || incoming.dominates(it) }
        return copy(mask = incoming.mask, edit = 0, waiting = "", policy = incoming, conflict = unresolved)
    }

    /** Legacy servers only have sequence numbers. Never discard an unacknowledged local change. */
    fun legacy(own: String, peer: String, revision: Long, bits: Int): PairRoute {
        if (bits !in 1..7) return this
        if (revision < rev || revision == rev && policy != null && bits != mask) {
            return copy(rev = revision, edit = mask, waiting = "")
        }
        if (edit != 0 && bits != edit) return copy(rev = revision)
        if (mask == bits && policy != null) return copy(rev = revision, edit = 0)
        if (policy != null && (revision == rev || conflict != null)) return this
        return changed(peer, own, bits, 0).copy(rev = revision, edit = 0)
    }

    companion object {
        fun read(v: JSONObject, own: String, peer: String): PairRoute {
            val policy = RoutePolicy.read(v.optJSONObject("policy"), own, peer)
            val edit = v.optInt("edit").takeIf { it in 1..7 } ?: 0
            val row = PairRoute(rev = v.optLong("rev"), mask = policy?.mask ?: v.optInt("mask"), edit = edit,
                waiting = v.optString("waiting"), address = v.optString("address"), policy = policy,
                conflict = RoutePolicy.read(v.optJSONObject("conflict"), own, peer))
            if (policy != null) return row
            val migrated = if (row.mask in 1..7) row.changed(own, peer, row.mask, 0).copy(edit = 0) else row
            return if (edit != 0) migrated.changed(own, peer, edit, 0) else migrated
        }
    }
}
