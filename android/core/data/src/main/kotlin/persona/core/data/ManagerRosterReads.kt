package persona.core.data

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.merge
import kotlinx.coroutines.flow.scan
import kotlinx.coroutines.launch
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.contracts.api.SocketHello

/**
 * When the app reads the hub's roster of managers again after its connection changed, and what a failed read does
 * (docs/assistant/managers.md "Clients").
 *
 * The hub keeps its `managers` pushes out of the event log: it counts on an app that reconnects reading the list
 * again. A drop that reconnects inside the Online grace window never leaves [ConnectionState.Online], so the state
 * alone does not say that a push may have been missed; the new socket does.
 */
object ManagerRosterReads {
    /** The waits before a failed read is tried again, on the socket it was asked on. */
    val RetryDelaysMillis: List<Long> = listOf(2_000L, 5_000L, 15_000L)

    /** [readFor] is the socket the last read was called for; null when it was called before any hello was seen. */
    private data class Seen(val online: Boolean = false, val readFor: Long? = null, val read: Boolean = false)

    /**
     * The connection changes that call for a new read: [state] coming to Online, as before, and while it is shown
     * Online a [socket] other than the one the last read was called for. Coming Online before the hello is seen
     * (the two are separate flows) reads once more on that hello: it may be a later socket's.
     */
    fun reconnects(state: Flow<ConnectionState>, socket: Flow<SocketHello?>): Flow<Unit> =
        combine(
            state.map { it == ConnectionState.Online }.distinctUntilChanged(),
            socket.map { it?.generation }.distinctUntilChanged(),
        ) { online, generation -> online to generation }
            .scan(Seen()) { seen, (online, generation) ->
                val read = online && (!seen.online || (generation != null && generation != seen.readFor))
                Seen(online, if (read) generation else seen.readFor, read)
            }
            .filter { it.read }
            .map { }

    /**
     * Keeps the roster read, handing each read to [publish].
     *
     * Each of [reconnects] starts over at once: the read or the retry wait of the connection before is dropped and
     * can no longer publish, so a new connection never waits behind an old one and never shows its answer. Each of
     * [changes] (the hub's pushes, a language change) asks for a read; any number of them during a read or a retry
     * wait make one more read, not one each.
     *
     * A read that fails is tried again after each of [retryDelaysMillis], only on the socket it was asked on
     * ([generation] still the same and not null): without a socket there is nothing to ask, and another socket reads
     * for itself. The changes that arrived during a run of failures are dropped with it, so a hub that pushes while its
     * roster cannot be read is not asked in a loop. A hub without a roster is not asked again.
     */
    suspend fun follow(
        reconnects: Flow<Unit>,
        changes: Flow<Unit>,
        generation: () -> Long?,
        read: suspend () -> ManagerRoster,
        retryDelaysMillis: List<Long> = RetryDelaysMillis,
        publish: (ManagerRoster) -> Unit,
    ): Unit = coroutineScope {
        val asked = Channel<Unit>(Channel.CONFLATED)
        fun reader(readNow: Boolean): Job = launch {
            var now = readNow
            while (true) {
                if (!now) asked.receive()
                now = false
                if (!readOnce(generation, read, retryDelaysMillis, publish)) asked.tryReceive()
            }
        }
        var reading = reader(readNow = false)
        try {
            // Conflated before they meet: a read that is slow to stop must not hold up what the connection emits.
            merge(reconnects.conflate().map { true }, changes.conflate().map { false }).collect { reconnected ->
                if (reconnected) {
                    reading.cancelAndJoin()
                    asked.tryReceive() // What was asked before this connection is covered by the read it starts with.
                    reading = reader(readNow = true)
                } else {
                    asked.send(Unit)
                }
            }
        } finally {
            reading.cancel()
        }
    }

    /** One read with its retries; false when it gave up without an answer. */
    private suspend fun readOnce(
        generation: () -> Long?,
        read: suspend () -> ManagerRoster,
        retryDelaysMillis: List<Long>,
        publish: (ManagerRoster) -> Unit,
    ): Boolean {
        val socket = generation()
        var tries = 0
        while (true) {
            val roster = try { read() }
            catch (_: CancellationException) {
                // Only this reader's own cancellation ends it: a callee throws one as well when the route it started on
                // was replaced, and that is a read that failed.
                currentCoroutineContext().ensureActive()
                null
            }
            catch (_: ManagersUnsupported) { return true }
            catch (_: Exception) { null }
            if (roster != null) {
                // A read that did not stop when its connection was replaced is not shown after it.
                currentCoroutineContext().ensureActive()
                publish(roster)
                return true
            }
            val wait = retryDelaysMillis.getOrNull(tries++) ?: return false
            delay(wait)
            if (socket == null || generation() != socket) return false
        }
    }
}
