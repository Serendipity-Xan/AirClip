package com.airclip.airclip

import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import org.junit.Assert.*
import org.junit.Test

class RemovalPauseTest {
    private fun job(batch: String, send: Boolean = true) =
        TransferTasks.Job(batch, 0, 1, "synthetic", "peer", 8L, send)

    @Test fun onlyLocalContinueUnlocksEachDirection() {
        val send = TransferTasks.add(job("removed-send"))
        val receive = TransferTasks.add(job("removed-receive", false))
        val pool = Executors.newSingleThreadExecutor()
        try {
            send.progress(3)
            receive.action("paused")
            repeat(2) { TransferTasks.pauseForRemoval() }
            TransferTasks.remoteGroup(send.batch, "20/running")
            assertEquals("paused", TransferTasks.peer(receive.id, "running"))
            val row = TransferTasks.snapshot().single { it["id"] == send.id }
            assertEquals("paused", row["state"])
            assertEquals(3L, row["bytes"])
            assertEquals(0L, row["speed"])
            assertTrue(row["note"].toString().contains("手动继续"))
            val entered = CountDownLatch(1)
            val waiting = pool.submit<Boolean> { send.await { entered.countDown(); true }; true }
            assertTrue(entered.await(2, TimeUnit.SECONDS))
            assertFalse(waiting.isDone)
            TransferTasks.action(listOf(send.id), "running")
            assertTrue(waiting.get(2, TimeUnit.SECONDS))
            assertEquals("paused", receive.state)
            TransferTasks.action(listOf(receive.id), "cancelled")
            assertTrue(runCatching { receive.await() }.exceptionOrNull() is IOException)
        } finally {
            send.finish(true)
            receive.finish(true)
            pool.shutdownNow()
        }
    }

    @Test fun waitingAndLateApprovalCannotAdmitOldSelection() {
        val task = job("removed-waiting")
        val epoch = TransferTasks.removalEpoch
        val items = listOf(PushItemRequest("src", "source", "peer", task.batch, 0, 1,
            "file", task.name, "application/octet-stream", task.size, "share"))
        fun prompt() = SendWindow(items, SendOption.ONLINE, { epoch == TransferTasks.removalEpoch })
        val waiting = prompt()
        val approved = prompt()
        val cancelled = prompt()
        assertTrue(cancelled.choose(SendOption.NONE))
        assertFalse(cancelled.permitsBatch(items))
        assertTrue(approved.choose(SendOption.ONLINE))
        assertTrue(waiting.waiting())
        assertNull(TransferTasks.get(task.batch, 0))
        TransferTasks.pauseForRemoval()
        assertFalse(waiting.choose(SendOption.ONLINE))
        assertFalse(approved.permitsBatch(items))
        assertTrue(runCatching { TransferTasks.admitSend(epoch, listOf(task)) }.isFailure)
        assertNull(TransferTasks.get(task.batch, 0))
    }

    @Test fun noFallbackOrReplacementAfterRemovalEvenWhenProgressIsZero() {
        val epoch = TransferTasks.removalEpoch
        val task = job("removed-fallback")
        val tasks = listOf(task)
        TransferTasks.admitSend(epoch, tasks)
        try {
            assertTrue(TransferTasks.withdrawUnsent(epoch, tasks))
            assertNull(TransferTasks.get(task.batch, 0))
            TransferTasks.admitSend(epoch, tasks)
            TransferTasks.pauseForRemoval()
            assertTrue(runCatching { TransferTasks.add(job(task.batch, false)) }.isFailure)
            assertSame(task, TransferTasks.get(task.batch, 0))
            TransferTasks.action(listOf(task.id), "running")
            assertFalse(TransferTasks.withdrawUnsent(epoch, tasks))
            TransferTasks.pauseForRemoval()
            task.finish(false)
            assertEquals("failed", task.state)
            assertEquals(false, task.map()["canRetry"])
            assertTrue(task.map()["error"].toString().contains("核对"))
            TransferTasks.action(listOf(task.id), "running")
            assertEquals("failed", task.state)
        } finally {
            task.finish(true)
            task.dismiss()
        }
    }

    @Test fun retryRegisteringAfterRemovalInheritsHold() {
        val task = TransferTasks.add(job("removed-retry"))
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val registered = CountDownLatch(1)
        val next = job(task.batch)
        try {
            task.fail("temporary") {
                entered.countDown()
                resume.await(3, TimeUnit.SECONDS)
                TransferTasks.add(next)
                registered.countDown()
            }
            task.retry()
            assertTrue(entered.await(2, TimeUnit.SECONDS))
            TransferTasks.pauseForRemoval()
            resume.countDown()
            assertTrue(registered.await(2, TimeUnit.SECONDS))
            assertEquals("paused", next.state)
            TransferTasks.action(listOf(next.id), "running")
            assertEquals("running", next.state)
        } finally {
            resume.countDown()
            next.finish(true)
            task.dismiss()
        }
    }
}
