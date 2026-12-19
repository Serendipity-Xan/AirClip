package com.airclip.airclip

/** Main-thread state. Only a successful foreground promotion owns a receiver lease. */
internal class BackgroundOnlineState {
    var active = false
        private set
    var removed = false
        private set
    var pending = false
        private set
    var message = ""
        private set

    fun mainEntered() { removed = false }

    fun request(visible: Boolean, notifications: Boolean, paired: Boolean): Boolean {
        when {
            removed -> stop("请重新打开主界面")
            !notifications -> stop("请允许 AirClip 通知并开启「后台接收」通知类别")
            !paired -> stop("请先配对设备")
            active || pending -> return false
            !visible -> stop(message.ifBlank { "请在主界面开启后台接收" })
            else -> {
                message = ""
                pending = true
                return true
            }
        }
        return false
    }

    fun promoted() {
        check(pending && !removed)
        pending = false
        active = true
    }

    fun taskRemoved() {
        removed = true
        stop("请重新打开主界面")
    }

    fun stop(reason: String = "") {
        message = reason
        active = false
        pending = false
    }

    fun snapshot(enabled: Boolean): Map<String, Any> = mapOf(
        "enabled" to enabled, "active" to active, "message" to if (enabled) message else ""
    )
}
