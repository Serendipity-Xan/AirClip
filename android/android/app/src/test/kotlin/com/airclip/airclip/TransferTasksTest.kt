package com.airclip.airclip

import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit
import org.junit.Assert.*
import org.junit.Test

class TransferTasksTest {
    private fun job(batch: String) = TransferTasks.add(
        TransferTasks.Job(batch, 0, 1, "file", "peer", 100L, true)
    )

    private fun waitUntil(test: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(3)
        while (!test()) {
            if (System.nanoTime() > deadline) fail("Timed out waiting for transfer state")
            Thread.sleep(5)
        }
    }

    @Test fun retryRetainsCleanupAndReplacesOnlyTheFailedAttempt() {
        val old = job("retry")
        val cleanup = CountDownLatch(1)
        val launch = CountDownLatch(1)
        val started = CountDownLatch(1)
        val attempts = AtomicInteger()
        val caller = Thread.currentThread()
        try {
            old.progress(80)
            old.setBytes(30)
            old.progress(29)
            assertEquals(30L, old.bytes)
            old.fallback("NAT 限制")
            old.note("第 3 次尝试")
            old.retryCleanup { cleanup.countDown() }
            old.fail("连接中断") {
                assertNotSame(caller, Thread.currentThread())
                attempts.incrementAndGet()
                started.countDown()
                launch.await(2, TimeUnit.SECONDS)
                job("retry").fail("对方离线")
            }
            old.finish(false)
            job("elsewhere").finish(true)
            val row = TransferTasks.snapshot().single { it["id"] == old.id }
            assertEquals("连接中断", row["error"])
            assertEquals("NAT 限制", row["fallback"])
            assertEquals("第 3 次尝试", row["note"])
            assertEquals(true, row["canRetry"])
            TransferTasks.action(listOf(old.id), "retry")
            assertTrue(started.await(2, TimeUnit.SECONDS))
            TransferTasks.action(listOf(old.id), "retry")
            assertEquals("retrying", old.state)
            launch.countDown()
            waitUntil { TransferTasks.get("retry", 0)?.map()?.get("error") == "对方离线" }
            assertEquals(1, attempts.get())
            assertEquals(1L, cleanup.count)
            old.finish(true)
            assertEquals(false, TransferTasks.get("retry", 0)?.map()?.get("canRetry"))
            TransferTasks.action(listOf(old.id), "dismiss")
            assertTrue(cleanup.await(2, TimeUnit.SECONDS))
            assertNull(TransferTasks.get("retry", 0))
        } finally {
            launch.countDown()
            TransferTasks.action(listOf(old.id), "cancelled")
        }
    }

    @Test fun retryErrorCanBeDismissed() {
        val task = job("error")
        try {
            task.fail("失败") { throw IOException("文件不可读") }
            TransferTasks.action(listOf(task.id), "retry")
            waitUntil { task.map()["error"] == "文件不可读" }
            assertEquals(true, task.map()["canRetry"])
        } finally { TransferTasks.action(listOf(task.id), "dismiss") }
    }

    @Test fun wanRequiresCurrentExplicitConsent() {
        val task = job("wan")
        val pool = Executors.newSingleThreadExecutor()
        fun request() = task.map()["wanRequest"] as Long
        try {
            assertFalse(task.confirmWAN(1))
            val first = pool.submit<Boolean> { task.confirmWAN() }
            waitUntil { request() > 0 }
            val stale = request()
            TransferTasks.action(listOf(task.id), "denyWan", request = stale)
            assertFalse(first.get(2, TimeUnit.SECONDS))
            val second = pool.submit<Boolean> { task.confirmWAN() }
            waitUntil { request() > 0 }
            TransferTasks.action(listOf(task.id), "allowWan", request = stale)
            assertTrue(request() > stale)
            TransferTasks.action(listOf(task.id), "allowWan", request = request())
            assertTrue(second.get(2, TimeUnit.SECONDS))
            val last = pool.submit<Boolean> { task.confirmWAN() }
            waitUntil { request() > 0 }
            task.action("cancelled")
            assertFalse(last.get(2, TimeUnit.SECONDS))
        } finally { task.finish(true); pool.shutdownNow() }
    }

    @Test fun pauseExitsWhenServerBecomesUnavailable() {
        val task = job("disconnect")
        val pool = Executors.newSingleThreadExecutor()
        try {
            task.connect(OkHttpClient(), "https://example.invalid", "test") { false }
            task.action("paused")
            val waiting = pool.submit<Boolean> { runCatching { task.await() }.exceptionOrNull() is IOException }
            assertTrue(waiting.get(3, TimeUnit.SECONDS))
        } finally { task.finish(true); pool.shutdownNow() }
    }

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
        // Failed rows from unrelated transfers deliberately survive new batches.
        fun demoRows() = TransferTasks.snapshot().filter { it["batch"] == first.batch }
        val pool=Executors.newSingleThreadExecutor()
        try {
            first.progress(80);first.action("paused");first.action("paused",true)
            val wait=pool.submit<Boolean>{first.await();true}
            first.action("running")
            assertFalse(wait.isDone);second.await();second.progress(450)
            assertEquals(2, demoRows().size)
            first.action("running",true);assertTrue(wait.get(2,TimeUnit.SECONDS))
            assertEquals(80L,first.bytes)
            TransferTasks.action(listOf(first.id),"cancelled")
            assertTrue(runCatching { first.await() }.exceptionOrNull() is IOException)
            assertEquals(second.id, demoRows().single()["id"])
        } finally {first.finish(false);second.finish(true);pool.shutdownNow()}
        assertTrue(demoRows().isEmpty())
    }
}
