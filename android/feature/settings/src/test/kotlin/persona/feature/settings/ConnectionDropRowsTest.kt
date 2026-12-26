package persona.feature.settings

import android.content.Context
import android.content.res.Resources
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.ConnectionDrop
import persona.core.contracts.api.ConnectionDropCause

/**
 * Settings › Connection lists the connections this device saw end. Each row has to say what the hub's record
 * cannot: whether the app chose to reconnect (and whether the kind of network changed) or the link gave out, and
 * whether the app was in front.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ConnectionDropRowsTest {
    private val res: Resources get() = ApplicationProvider.getApplicationContext<Context>().resources
    private val at = "2026-12-26T03:04:40Z"

    private fun value(cause: ConnectionDropCause, networkTypeChanged: Boolean = false, foreground: Boolean = true) =
        connectionDropRows(listOf(ConnectionDrop(at, cause, networkTypeChanged, foreground)), res).single().second

    @Test fun aNetworkChangeSaysWhetherTheKindOfNetworkChanged() {
        assertEquals("The phone's network changed, so the app reconnected · app in front",
            value(ConnectionDropCause.NetworkChanged))
        assertEquals("The phone switched between Wi-Fi and mobile data, so the app reconnected · app in the background",
            value(ConnectionDropCause.NetworkChanged, networkTypeChanged = true, foreground = false))
    }

    @Test fun everyCauseHasItsOwnWords() {
        val shown = ConnectionDropCause.entries.map { value(it) }
        assertEquals(ConnectionDropCause.entries.size, shown.toSet().size)
        assertEquals("No answer in time · app in front", value(ConnectionDropCause.NoAnswer))
        assertEquals("The hub closed the connection · app in front", value(ConnectionDropCause.ClosedByHub))
        assertEquals("The connection broke · app in the background", value(ConnectionDropCause.LinkLost, foreground = false))
    }

    @Test fun rowsKeepTheOrderAndShowALocalTimeNotTheRawInstant() {
        val rows = connectionDropRows(listOf(
            ConnectionDrop("2026-12-26T03:05:10Z", ConnectionDropCause.LinkLost, false, true),
            ConnectionDrop(at, ConnectionDropCause.NoAnswer, false, true),
        ), res)
        assertEquals(listOf("The connection broke · app in front", "No answer in time · app in front"), rows.map { it.second })
        assertTrue(rows.all { it.first.isNotBlank() })
        assertNotEquals(at, rows.last().first)
    }

    @Test fun noDropsMeansNoRows() {
        assertTrue(connectionDropRows(emptyList(), res).isEmpty())
    }
}
