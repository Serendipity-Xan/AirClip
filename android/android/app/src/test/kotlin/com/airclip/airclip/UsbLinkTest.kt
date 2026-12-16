package com.airclip.airclip

import java.net.Inet4Address
import java.net.InetAddress
import java.net.SocketException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class UsbLinkTest {
    private val source = InetAddress.getByAddress(byteArrayOf(10, 8, 5, 65)) as Inet4Address
    private val usb = UsbLink.Route("rndis0", source, 26)
    private val peer = "10.8.5.70:18443"
    private val wifi = "192.168.42.2:18443"

    @Test fun parsesNumericEndpointsAndLooksUpTheSpecificPeer() {
        for (address in listOf(peer, " https://$peer/ ")) {
            assertTrue(UsbLink.isUsbPeer(address) { ip, port ->
                assertEquals("10.8.5.70", ip.hostAddress)
                assertEquals(18443, port)
                usb
            })
        }
    }

    @Test fun invalidEndpointsNeverTriggerLookup() {
        for (address in listOf("", "host:80", "http://$peer", "https://user@$peer", "$peer/path",
            "10.8.5.70", "10.8.5.70:0", "10.8.5.70:65536", "10.8.5.256:80", "010.8.5.70:80",
            "127.0.0.1:80", "0.0.0.0:80", "[::1]:80", "224.0.0.1:80")) {
            assertFalse(address, UsbLink.isUsbPeer(address) { _, _ -> throw AssertionError(address) })
        }
    }

    @Test fun requiresTetherEvidenceOnSelectedInterface() {
        for (name in listOf("rndis0", "usb0", "ncm1", "ecm0", "usb_ncm0")) {
            assertTrue(name, UsbLink.isUsbPeer(peer) { _, _ -> usb.copy(name = name) })
        }
        for (name in listOf("wlan0", "ap0", "tun0", "eth0", "rmnet0", "notusb0", "usbdebug")) {
            assertFalse(name, UsbLink.isUsbPeer(peer) { _, _ -> usb.copy(name = name) })
        }
        assertFalse(UsbLink.isUsbPeer(wifi) { _, _ ->
            UsbLink.Route("wlan0", InetAddress.getByAddress(byteArrayOf(-64, -88, 42, 1)) as Inet4Address, 24)
        })
    }

    @Test fun requiresDirectPeerWithinActualPrefix() {
        for (last in listOf(64, 65, 127, 128)) {
            assertFalse(UsbLink.isUsbPeer("10.8.5.$last:80") { _, _ -> usb })
        }
        assertFalse(UsbLink.isUsbPeer(peer) { _, _ -> usb.copy(prefix = 0) })
        assertFalse(UsbLink.isUsbPeer(peer) { _, _ -> usb.copy(prefix = 32) })
        assertTrue(UsbLink.isUsbPeer("10.8.5.64:80") { _, _ -> usb.copy(prefix = 31) })
    }

    @Test fun routeIsReevaluatedAndErrorsFailClosed() {
        var route: UsbLink.Route? = usb
        fun check() = UsbLink.isUsbPeer(peer) { _, _ -> route }
        assertTrue(check())
        route = null
        assertFalse(check())
        route = usb.copy(name = "wlan0")
        assertFalse(check())
        assertFalse(UsbLink.isUsbPeer(peer) { _, _ -> throw SocketException() })
        assertFalse(UsbLink.isUsbPeer(peer) { _, _ -> throw SecurityException() })
    }

    @Test fun keepsBothAddressesAndPrefersUsbEvenIfWifiWinsRace() {
        val order = UsbLink.ProbeOrder<String>(listOf(wifi, peer, wifi, peer)) { it == peer }
        assertEquals(listOf(peer, wifi), order.ordered)
        assertNull(order.completed(wifi, "fast"))
        assertEquals("fast", order.fallback)
        assertEquals("USB", order.completed(peer, "usb") { it.uppercase() })
    }

    @Test fun unplugDuringProbeDiscardsStaleUsbSuccess() {
        var connected = true
        val order = UsbLink.ProbeOrder<String>(listOf(peer, wifi)) { it == peer && connected }
        assertNull(order.completed(wifi, wifi))
        connected = false
        assertEquals(wifi, order.completed(peer, peer) { error("USB disconnected") })
    }

    @Test fun cachedUsbStatusRequiresAReachableProbedAddress() {
        val device = DeviceInfo("pc", "PC", "windows", true, listOf(peer), "", 0L,
            lanReachable = true, bestLanAddr = peer, bestLanUsb = true)
        val cached = DeviceInfo.fromJson(device.toJson())
        assertEquals(true, cached.toMap()["usb_reachable"])
        assertEquals(false, cached.copy(lanReachable = false).toMap()["usb_reachable"])
        assertEquals(false, cached.copy(bestLanAddr = "").toMap()["usb_reachable"])
        val legacy = device.toJson().apply { remove("usb_reachable") }
        assertEquals(false, DeviceInfo.fromJson(legacy).toMap()["usb_reachable"])
    }

    @Test fun failedUsbProbesReleaseFirstSuccessAndOrdinaryLanReturnsImmediately() {
        val order = UsbLink.ProbeOrder<String>(listOf(peer, "usb2", wifi, "lan2")) { it == peer || it == "usb2" }
        assertNull(order.completed(wifi, wifi))
        assertNull(order.completed("lan2", "lan2"))
        assertNull(order.completed(peer, null))
        assertEquals(wifi, order.completed("usb2", null))
        val ordinary = UsbLink.ProbeOrder<String>(listOf(wifi, "lan2")) { false }
        assertEquals(wifi, ordinary.completed(wifi, wifi))
    }
}
