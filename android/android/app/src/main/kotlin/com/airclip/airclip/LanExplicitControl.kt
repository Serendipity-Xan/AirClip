package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.TimeUnit

/** All mutable state is scoped to one Job and accessed under that Job's lock. */
internal class LanExplicitControl(val from: String, val to: String) {
    var negotiated = false
    var localPause = ""
    var peerPause = ""
    var lastContact: Long? = null
    var click: Click? = null
    var sendOnce: ((Click) -> Unit)? = null
    var receiverAllowed: ((AirClipConfig) -> Boolean)? = null

    data class Click(val at: Long, val local: String, val peer: String)
    data class Frame(val state: String, val pause: String, val resume: String) {
        fun response(task: String, group: String): JSONObject = JSONObject().apply {
            put("control_version", 1)
            put("task", task)
            put("state", state)
            put("group", group)
            if (pause.isNotEmpty()) put("pause_id", pause)
            if (resume.isNotEmpty()) put("resume_id", resume)
        }
    }

    fun pause() {
        localPause = AirClipNet.randomHex(16)
        click = null
    }

    fun continueOnce(sender: Boolean, now: Long): Click? {
        if (!negotiated || (localPause.isEmpty() && peerPause.isEmpty())) return null
        if (!fresh(lastContact, now)) return null
        return Click(now, localPause, peerPause).also { if (!sender) click = it }
    }

    fun applies(command: Click, peer: String, now: Long) = fresh(command.at, now) &&
        command.local == localPause && command.peer == peer

    fun headers(builder: Request.Builder, state: String, resume: String) {
        builder.header("X-AirClip-Control-Version", "1").header("X-AirClip-From-Id", from)
            .header("X-AirClip-To-Id", to)
        if (state == "paused") builder.header("X-AirClip-Pause-Id", localPause)
        if (resume.isNotEmpty()) builder.header("X-AirClip-Resume-Id", resume)
    }

    companion object {
        const val TIMEOUT = 1500L
        private val nonce = Regex("[0-9a-f]{32}")
        fun now() = TimeUnit.NANOSECONDS.toMillis(System.nanoTime())
        fun fresh(at: Long?, now: Long) = at != null && now - at in 0..TIMEOUT

        private fun parse(state: Any?, pause: Any?, resume: Any?): Frame? {
            if (state !is String || state !in setOf("running", "paused", "cancelled")) return null
            if (pause !is String || resume !is String) return null
            if (state == "paused") {
                if (!nonce.matches(pause)) return null
            } else if (pause.isNotEmpty()) return null
            if (resume.isNotEmpty() && !nonce.matches(resume)) return null
            return Frame(state, pause, resume)
        }

        fun request(h: Map<String, String>): Frame? {
            if (h["x-airclip-control-version"] != "1" || h["x-airclip-side"] != "send" ||
                "transfer-encoding" in h || (h["content-length"] ?: "0") != "0") return null
            return parse(h["x-airclip-state"], h["x-airclip-pause-id"].orEmpty(), h["x-airclip-resume-id"].orEmpty())
        }

        fun reply(json: JSONObject, task: String): Frame? {
            val version = json.opt("control_version")
            if ((version != 1 && version != 1L) || json.opt("task") != task) return null
            return parse(json.opt("state"), json.opt("pause_id") ?: "", json.opt("resume_id") ?: "")
        }
    }
}
