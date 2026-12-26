package persona.feature.settings

import android.content.Context
import android.content.res.Resources
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import java.time.Instant
import java.time.ZoneId

/**
 * The switcher's status line while the phone cannot reach the hub. The hub stamps a manager's `last_seen` on its
 * handshake and on its disconnect, so for a manager that was online when the roster was last read it is when that
 * manager connected to the hub, not when anything was last synced; and whether it is still up is not known.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class SwitcherHubUnreachableTest {
    private val res: Resources get() = ApplicationProvider.getApplicationContext<Context>().resources

    // The manager connected to the hub the evening before and stayed connected; the phone lost the hub overnight.
    private val connectedAt = "2026-12-24T10:31:00Z"
    private val now = Instant.parse("2026-12-25T02:17:00Z")
    private val connected = HubManager("assistant", "Assistant", online = true, isDefault = true, host = "desk",
        since = connectedAt, lastSeen = connectedAt)
    private val away = HubManager("m-8b04d2", "Home", online = false, host = "shelf", lastSeen = "2026-12-24T22:00:00Z")
    private val installing = HubManager("m-c1e9f0", "Test", installing = "2026-12-25T02:20:00Z")
    private val roster = ManagerRoster(listOf(connected, away, installing), "assistant")

    /** The line as the switcher draws it for [id], with the hub in reach or not. */
    private fun line(id: String, hubOnline: Boolean): String {
        val shown = switcherRoster(roster, hubOnline)
        return switcherLine(res, shown.manager(id)!!, now, id in switcherNotConnected(roster, hubOnline))
    }

    @Test fun aManagerOnlineAtTheLastReadSaysNotConnectedRatherThanOffline() {
        // Neither "Offline · Last synced 15 hours ago" (its handshake time) nor "Offline" (not known).
        assertEquals(res.getString(R.string.settings_connection_not_connected), line("assistant", hubOnline = false))
        // Nothing is drawn as online, and nothing is left to draw the handshake time from.
        val shown = switcherRoster(roster, hubOnline = false).manager("assistant")!!
        assertEquals(false, shown.online)
        assertEquals(null, shown.lastSeen)
    }

    @Test fun aManagerTheHubReportedOfflineKeepsWhenItWasLastSeen() {
        val ago = agoText(res, Instant.parse(away.lastSeen!!), now, ZoneId.systemDefault())
        assertEquals(res.getString(R.string.settings_managers_offline_since, ago), line("m-8b04d2", hubOnline = false))
        // The same words as with the hub in reach: a real absence is neither hidden nor restated.
        assertEquals(line("m-8b04d2", hubOnline = true), line("m-8b04d2", hubOnline = false))
        assertEquals(setOf("assistant"), switcherNotConnected(roster, hubOnline = false))
    }

    @Test fun aManagerStillInstallingKeepsItsInstallLine() {
        assertEquals(line("m-c1e9f0", hubOnline = true), line("m-c1e9f0", hubOnline = false))
    }

    @Test fun withTheHubBackTheRosterShowsAsRead() {
        assertSame(roster, switcherRoster(roster, hubOnline = true))
        assertEquals(emptySet<String>(), switcherNotConnected(roster, hubOnline = true))
        assertEquals(res.getString(R.string.settings_switcher_line, res.getString(R.string.settings_managers_online), "desk"),
            line("assistant", hubOnline = true))
    }
}
