package com.airclip.airclip

import java.io.IOException
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import org.junit.Assert.*
import org.junit.Test

class TransferTasksTest {
    @Test fun receiverPausesQueuedSiblings() {
        val first=TransferTasks.add(TransferTasks.Job("pending",0,2,"one","peer",100,true))
        val next=TransferTasks.add(TransferTasks.Job("pending",1,2,"two","peer",200,true))
        TransferTasks.remoteGroup("pending","10/paused")
        assertEquals("paused",next.remote)
        TransferTasks.remoteGroup("pending","12/running")
        TransferTasks.remoteGroup("pending","10/paused")
        assertEquals("running",next.remote)
        first.finish(true);next.finish(true)
    }
    @Test fun independentGatesAndCancellation() {
        val first=TransferTasks.add(TransferTasks.Job("demo",0,2,"one","peer",100,true))
        val second=TransferTasks.add(TransferTasks.Job("demo",1,2,"two","peer",900,true))
        val pool=Executors.newSingleThreadExecutor()
        try {
            first.progress(80);first.action("paused");first.action("paused",true)
            val wait=pool.submit<Boolean>{first.await();true}
            first.action("running")
            assertFalse(wait.isDone);second.await();second.progress(450)
            assertEquals(2,TransferTasks.snapshot().size)
            first.action("running",true);assertTrue(wait.get(2,TimeUnit.SECONDS))
            assertEquals(80L,first.bytes)
            TransferTasks.action(listOf(first.id),"cancelled")
            assertTrue(runCatching { first.await() }.exceptionOrNull() is IOException)
            assertEquals(second.id,TransferTasks.snapshot().single()["id"])
        } finally {first.finish(false);second.finish(true);pool.shutdownNow()}
        assertTrue(TransferTasks.snapshot().isEmpty())
    }
}
