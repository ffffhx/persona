package persona.feature.chat

import androidx.activity.ComponentActivity
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.SessionKey
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ToDecideDedupeTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun interaction(
        id: String,
        sessionId: String = "main-chat",
        kind: String = "question",
        mirrorOf: String? = null,
        delegating: Boolean = false,
    ) = Interaction(
        id = id,
        machineId = "m1",
        sessionId = sessionId,
        kind = kind,
        toolName = "AskUserQuestion",
        mirrorOf = mirrorOf,
        delegating = delegating,
    )

    @Test fun mainChatHidesRedundantToDecideEntryWhenAllLiveCardsAreCollectedInNeedsYou() {
        val ownAsk = interaction("ix-own", sessionId = "main-chat")
        val taskAsk = interaction("ix-task", sessionId = "worker-1")
        val decisions = listOf(
            ToDecideCard(ownAsk, task = false),
            ToDecideCard(taskAsk, task = true, title = "Worker task"),
        )
        val trayRequests = listOf(ownAsk, taskAsk)

        assertFalse(
            "main chat should hide redundant To Decide capsule when all cards are in Needs you",
            showToDecideEntry(isMainConversation = true, decisions = decisions, trayRequests = trayRequests),
        )
        assertTrue(
            "non-main chat must retain To Decide capsule",
            showToDecideEntry(isMainConversation = false, decisions = decisions, trayRequests = trayRequests),
        )
    }

    @Test fun mainChatRetainsToDecideEntryWhenAnyCardIsNotCollectedInNeedsYou() {
        val collected = interaction("ix-collected", sessionId = "main-chat")
        val uncollected = interaction("ix-side", sessionId = "side-1")
        val mirror = interaction("ix-mirror", sessionId = "main-chat", mirrorOf = "ix-orig")
        val decisions = listOf(ToDecideCard(collected, task = false), ToDecideCard(uncollected, task = false))

        assertTrue(
            "uncollected decision must keep To Decide capsule reachable",
            showToDecideEntry(isMainConversation = true, decisions = decisions, trayRequests = listOf(collected)),
        )
        assertTrue(
            "display-mirror-only tray entry does not collect a live decision",
            showToDecideEntry(isMainConversation = true, decisions = listOf(ToDecideCard(mirror, task = false)), trayRequests = listOf(mirror)),
        )
        assertFalse(
            "empty decisions never show To Decide capsule",
            showToDecideEntry(isMainConversation = false, decisions = emptyList(), trayRequests = listOf(collected)),
        )
    }

    @Test fun mainChatOmitsToDecideCapsuleNodeWhileNonMainRendersIt() {
        val ask = interaction("ix-1", sessionId = "main-chat")
        val decisions = listOf(ToDecideCard(ask, task = false))
        val ids = decisions.map(ToDecideCard::id)
        val state = ToDecideState()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val mainOwnEntry = showToDecideEntry(isMainConversation = true, decisions = decisions, trayRequests = listOf(ask))
                if (mainOwnEntry) ToDecideEntry(ids, state, showing = false) {}
            }
        }
        rule.onNodeWithTag("assistant-entry-to-decide").assertDoesNotExist()

        val nonMainOwnEntry = showToDecideEntry(isMainConversation = false, decisions = decisions, trayRequests = listOf(ask))
        assertTrue(nonMainOwnEntry)
    }
}
