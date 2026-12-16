package com.airclip.airclip

import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.NetworkInterface

object UsbLink {
    private val tetherName = Regex("(?:rndis|usb|ncm|ecm|usb_ncm|usb_rndis)[0-9]*", RegexOption.IGNORE_CASE)
    private val endpoint = Regex("(?:https://)?([0-9]{1,3}(?:\\.[0-9]{1,3}){3}):([0-9]{1,5})/?", RegexOption.IGNORE_CASE)

    internal fun isTetherInterface(name: String) = tetherName.matches(name)

    internal data class Route(val name: String, val source: Inet4Address, val prefix: Int)

    // UDP connect asks the kernel for this destination's source address without sending a packet.
    // Resolve it anew on every check so disconnects and route changes invalidate the preference.
    private fun routeTo(peer: Inet4Address, port: Int): Route? {
        val source = DatagramSocket().use { socket ->
            socket.connect(peer, port)
            socket.localAddress as? Inet4Address ?: return null
        }
        val iface = NetworkInterface.getByInetAddress(source) ?: return null
        if (!iface.isUp || iface.isLoopback || iface.isVirtual) return null
        val binding = iface.interfaceAddresses.firstOrNull { it.address == source } ?: return null
        return Route(iface.name, source, binding.networkPrefixLength.toInt())
    }

    fun isUsbPeer(address: String): Boolean = isUsbPeer(address, ::routeTo)

    internal fun isUsbPeer(address: String, lookup: (Inet4Address, Int) -> Route?): Boolean {
        val match = endpoint.matchEntire(address.trim()) ?: return false
        val port = match.groupValues[2].toInt()
        if (port !in 1..65535) return false
        val octets = match.groupValues[1].split('.').map {
            if (it.length > 1 && it.startsWith('0')) return false
            val value = it.toInt()
            if (value > 255) return false
            value.toByte()
        }
        val peer = InetAddress.getByAddress(octets.toByteArray()) as Inet4Address
        if (peer.isAnyLocalAddress || peer.isLoopbackAddress || peer.isMulticastAddress || peer.isLinkLocalAddress) return false
        val route = try {
            lookup(peer, port) ?: return false
        } catch (_: Exception) {
            return false
        }
        if (!isTetherInterface(route.name) || route.prefix !in 1..31 || route.source == peer) return false
        // A USB adapter could also be an upstream gateway. Require a directly attached peer.
        val mask = -1 shl (32 - route.prefix)
        val ip = peer.asInt()
        if ((ip and mask) != (route.source.asInt() and mask)) return false
        val host = ip and mask.inv()
        return route.prefix == 31 || (host != 0 && host != mask.inv())
    }

    private fun Inet4Address.asInt() = address.fold(0) { acc, byte -> (acc shl 8) or (byte.toInt() and 255) }

    // Only the completion consumer mutates this state. Keep the first ordinary success until
    // every USB probe fails or the shared deadline expires, even if Wi-Fi finished first.
    internal class ProbeOrder<T : Any>(addresses: List<String>, private val isUsb: (String) -> Boolean = ::isUsbPeer) {
        private val pendingUsb = addresses.filterTo(linkedSetOf(), isUsb)
        val ordered = (pendingUsb + addresses).toList()
        var fallback: T? = null
            private set

        fun completed(address: String, result: T?, onUsb: (T) -> T = { it }): T? {
            if (pendingUsb.remove(address)) {
                if (result != null && isUsb(address)) return onUsb(result)
            } else if (fallback == null) {
                fallback = result
            }
            return if (pendingUsb.isEmpty()) fallback else null
        }
    }
}
