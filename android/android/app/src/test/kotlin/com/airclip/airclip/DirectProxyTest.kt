package com.airclip.airclip

import java.net.Proxy
import org.junit.Assert.assertSame
import org.junit.Test

class DirectProxyTest {
    @Test fun relayAndDerivedClientsIgnoreSystemProxy() {
        val client = AirClipNet.relayHttpClient
        assertSame(Proxy.NO_PROXY, client.proxy)
        assertSame(Proxy.NO_PROXY, client.newBuilder().build().proxy)
    }
}
