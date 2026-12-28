package persona.android.data

import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.api.ConnectionState

class HubKickTest {
    @Test
    fun comingToTheFrontLeavesAConnectionThatIsUpAlone() {
        val kicked = ConnectionState.entries.filter { needsKick(it) }.toSet()
        // A syncing connection (Updating) is up, and incompatible connections deliberately stopped reconnecting.
        assertEquals(
            ConnectionState.entries.toSet() - setOf(
                ConnectionState.Online,
                ConnectionState.Updating,
                ConnectionState.AppTooOld,
                ConnectionState.HubTooOld,
            ),
            kicked,
        )
    }

    /** A late probe on a slow link shows Connecting over a socket that still works: it is not started over. */
    @Test
    fun comingToTheFrontLeavesASlowSocketThatIsStillOpenAlone() {
        assertEquals(emptyList<ConnectionState>(), ConnectionState.entries.filter { needsKick(it, liveSocket = true) })
        assertEquals(true, needsKick(ConnectionState.Connecting, liveSocket = false))
    }
}
