package persona.core.data

import java.io.IOException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.contracts.api.SocketHello

/**
 * The roster of managers after the phone's link to the hub dropped and came back. The hub does not replay its
 * `managers` pushes, so a roster read while a manager was away stays wrong until the app reads it again.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ManagerRosterReadsTest {
    /** A hub with one manager, and the phone's connection to it. */
    private class Link {
        val state = MutableStateFlow(ConnectionState.Connecting)
        val socket = MutableStateFlow<SocketHello?>(null)
        val pushes = MutableSharedFlow<Unit>()
        var managerOnline = true
        /** How many of the next reads fail as the network does. */
        var failures = 0
        /** How many of the next reads fail with a cancellation that is the callee's own. */
        var foreignCancellations = 0
        var unsupported = false
        /** Each of the next reads waits for its gate before it answers what the hub said when it was asked. */
        val gates = ArrayDeque<CompletableDeferred<Unit>>()
        /** A gated read that does not stop when it is cancelled, and answers afterwards. */
        var stubborn = false
        var reads = 0
        /** What was published, as whether the manager was online in it. */
        val shown = mutableListOf<Boolean>()

        suspend fun roster(): ManagerRoster {
            reads++
            val online = managerOnline
            val gate = gates.removeFirstOrNull()
            if (gate != null) {
                if (stubborn) withContext(NonCancellable) { gate.await() } else gate.await()
            }
            if (unsupported) throw ManagersUnsupported()
            if (foreignCancellations > 0) {
                foreignCancellations--
                throw CancellationException("Pairing changed")
            }
            if (failures > 0) {
                failures--
                throw IOException("timeout")
            }
            return ManagerRoster(listOf(HubManager("assistant", "Assistant", online = online)), "assistant")
        }

        fun open(generation: Long) { socket.value = SocketHello(generation, Hello()) }

        fun gate(): CompletableDeferred<Unit> {
            val gate = CompletableDeferred<Unit>()
            gates.addLast(gate)
            return gate
        }
    }

    private fun TestScope.follow(link: Link) {
        backgroundScope.launch {
            ManagerRosterReads.follow(
                reconnects = ManagerRosterReads.reconnects(link.state, link.socket),
                changes = link.pushes,
                generation = { link.socket.value?.generation },
                read = { link.roster() },
                publish = { link.shown.add(it.managers.single().online) },
            )
        }
        runCurrent()
    }

    private fun TestScope.connect(link: Link, generation: Long) {
        link.open(generation)
        runCurrent()
        link.state.value = ConnectionState.Online
        runCurrent()
    }

    /** The socket drops and another opens inside the grace window: the published state stays Online throughout. */
    private fun TestScope.reconnectUnseen(link: Link, generation: Long) {
        link.socket.value = null
        runCurrent()
        link.open(generation)
        runCurrent()
        assertEquals(ConnectionState.Online, link.state.value)
    }

    private fun TestScope.wait(millis: Long) {
        advanceTimeBy(millis)
        runCurrent()
    }

    @Test fun aDropThatReconnectsWhileStillShownOnlineReadsTheRosterOnItsNewSocket() = runTest {
        val link = Link()
        follow(link)
        connect(link, 1)
        assertEquals(1, link.reads)

        // The manager goes away and the hub says so.
        link.managerOnline = false
        link.pushes.emit(Unit)
        runCurrent()
        assertEquals(listOf(true, false), link.shown)

        // The manager comes back while the phone's socket is down: the push that says so goes to no one.
        link.socket.value = null
        runCurrent()
        link.managerOnline = true
        link.open(2)
        runCurrent()
        assertEquals(ConnectionState.Online, link.state.value)
        assertEquals(3, link.reads)
        assertEquals(listOf(true, false, true), link.shown)
    }

    @Test fun aReconnectTheUserSawReadsOnce() = runTest {
        val link = Link()
        follow(link)
        connect(link, 1)
        link.socket.value = null
        link.state.value = ConnectionState.Connecting
        runCurrent()
        connect(link, 2)
        wait(60_000)
        assertEquals(2, link.reads)
    }

    @Test fun theFirstHelloSeenAfterComingOnlineWithoutOneIsRead() = runTest {
        val link = Link()
        follow(link)
        // Online is seen before any hello: which socket the read was made on is not known.
        link.state.value = ConnectionState.Online
        runCurrent()
        assertEquals(1, link.reads)
        link.managerOnline = false
        link.open(1)
        runCurrent()
        assertEquals(2, link.reads)
        assertEquals(listOf(true, false), link.shown)
        wait(60_000)
        assertEquals(2, link.reads)
    }

    @Test fun aPushBeforeAnyConnectionIsStillRead() = runTest {
        val link = Link()
        follow(link)
        link.pushes.emit(Unit)
        runCurrent()
        assertEquals(1, link.reads)
        assertEquals(listOf(true), link.shown)
    }

    @Test fun aFailedReadIsTriedAgainOnItsSocket() = runTest {
        val link = Link()
        link.failures = 2
        follow(link)
        connect(link, 1)
        assertEquals(1, link.reads)
        assertEquals(emptyList<Boolean>(), link.shown)
        wait(60_000)
        assertEquals(3, link.reads)
        assertEquals(listOf(true), link.shown)
    }

    @Test fun aNewSocketDuringARetryWaitReadsAtOnce() = runTest {
        val link = Link()
        link.failures = 1
        follow(link)
        connect(link, 1)
        assertEquals(1, link.reads)
        wait(100)

        reconnectUnseen(link, 2)
        // Not after what is left of the old socket's wait.
        assertEquals(2, link.reads)
        assertEquals(listOf(true), link.shown)
        // And the old socket's retry is gone with it.
        wait(60_000)
        assertEquals(2, link.reads)
    }

    @Test fun aRetryDoesNotCarryOverToAnotherSocket() = runTest {
        val link = Link()
        link.failures = 1
        follow(link)
        connect(link, 1)
        assertEquals(1, link.reads)

        // A drop the user sees: the next socket is open but not caught up, so nothing has called for a read yet.
        link.socket.value = null
        link.state.value = ConnectionState.Connecting
        runCurrent()
        link.open(2)
        runCurrent()
        wait(60_000)
        assertEquals(1, link.reads)

        link.state.value = ConnectionState.Online
        runCurrent()
        assertEquals(2, link.reads)
        assertEquals(listOf(true), link.shown)
    }

    @Test fun aFailedReadWaitsForTheNextSocketOnceThisOneIsGone() = runTest {
        val link = Link()
        follow(link)
        connect(link, 1)
        link.managerOnline = false
        link.failures = Int.MAX_VALUE
        link.pushes.emit(Unit)
        runCurrent()
        link.socket.value = null
        link.state.value = ConnectionState.Connecting
        runCurrent()
        val readsAtDrop = link.reads
        wait(600_000)
        // Nothing to ask while the hub cannot be reached, and what was last read stays as it was.
        assertEquals(readsAtDrop, link.reads)
        assertEquals(listOf(true), link.shown)

        link.failures = 0
        connect(link, 2)
        assertEquals(listOf(true, false), link.shown)
    }

    @Test fun aReadTheOldSocketStartedIsNotShownAfterTheNewSocketOpened() = runTest {
        val link = Link()
        follow(link)
        // The old socket's read is asked while the manager is away, and does not stop when it is cancelled.
        link.managerOnline = false
        link.stubborn = true
        val slow = link.gate()
        connect(link, 1)
        assertEquals(1, link.reads)

        link.managerOnline = true
        reconnectUnseen(link, 2)
        slow.complete(Unit)
        runCurrent()
        // Its late answer is dropped: only the new socket's read shows.
        assertEquals(2, link.reads)
        assertEquals(listOf(true), link.shown)
    }

    @Test fun pushesDuringAReadMakeOneMoreRead() = runTest {
        val link = Link()
        follow(link)
        val slow = link.gate()
        connect(link, 1)
        assertEquals(1, link.reads)

        link.managerOnline = false
        repeat(5) { link.pushes.emit(Unit) }
        runCurrent()
        assertEquals(1, link.reads)

        slow.complete(Unit)
        runCurrent()
        // One more for all five, and it has what the last push was about.
        assertEquals(2, link.reads)
        assertEquals(listOf(true, false), link.shown)
        wait(60_000)
        assertEquals(2, link.reads)
    }

    @Test fun pushesWhileTheRosterCannotBeReadDoNotAskInALoop() = runTest {
        val link = Link()
        link.failures = Int.MAX_VALUE
        follow(link)
        connect(link, 1)
        wait(1_000)
        repeat(3) { link.pushes.emit(Unit) }
        runCurrent()
        wait(600_000)
        // The first read and its retries; the pushes during them start nothing more.
        assertEquals(1 + ManagerRosterReads.RetryDelaysMillis.size, link.reads)

        // A push after that is asked about as any other.
        link.pushes.emit(Unit)
        runCurrent()
        assertEquals(2 + ManagerRosterReads.RetryDelaysMillis.size, link.reads)
    }

    @Test fun aCalleesOwnCancellationIsAFailedReadNotTheEndOfReading() = runTest {
        val link = Link()
        link.foreignCancellations = 1
        follow(link)
        connect(link, 1)
        assertEquals(1, link.reads)
        wait(60_000)
        assertEquals(2, link.reads)
        assertEquals(listOf(true), link.shown)

        link.managerOnline = false
        link.pushes.emit(Unit)
        runCurrent()
        assertEquals(listOf(true, false), link.shown)
    }

    @Test fun aHubWithoutManagersIsNotAskedAgain() = runTest {
        val link = Link()
        link.unsupported = true
        follow(link)
        connect(link, 1)
        wait(600_000)
        assertEquals(1, link.reads)
        assertEquals(emptyList<Boolean>(), link.shown)
    }
}
