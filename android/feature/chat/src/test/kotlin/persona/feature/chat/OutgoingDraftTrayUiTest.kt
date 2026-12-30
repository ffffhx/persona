package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.ByteArrayOutputStream
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.MessageDraftDismissal
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AssistantTrayTokens
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

/**
 * Regression test for standalone outgoing drafts (`ref == null`, `chat_id`/`tool` present) inside the expanded
 * Needs-you tray: ensures all 5 drafts render text, image previews, and Send/Discard buttons, scroll smoothly
 * inside the tray without overlapping the composer below, and dispatch through outgoing draft APIs.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w412dp-h915dp-xhdpi", application = QuestionTestApplication::class)
class OutgoingDraftTrayUiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private fun samplePngBytes(): ByteArray {
        val bitmap = Bitmap.createBitmap(16, 16, Bitmap.Config.ARGB_8888)
        bitmap.eraseColor(android.graphics.Color.BLUE)
        val out = ByteArrayOutputStream()
        bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)
        return out.toByteArray()
    }

    private fun outgoingDraft(index: Int, withImage: Boolean = false): FeedItem {
        val imagesJson = if (withImage) {
            ""","images":[{"id":"img-$index","name":"capture-$index.png","width":16,"height":16,"size":256}]"""
        } else {
            ""
        }
        return FeedItem(
            id = "out-$index",
            conversation = "main",
            at = "2026-12-21T12:0$index:00Z",
            kind = "message",
            ref = null,
            body = JsonCodec.parseToJsonElement(
                """{"source":"larkx","chat":"Group $index","chat_id":"oc_$index","tool":"larkx_send","note":"Context note $index","mentions":[{"id":"ou_$index","name":"User$index"}],"draft":"Outgoing message body #$index"$imagesJson}""",
            ),
        )
    }

    private class FakeTasksApi(
        var items: List<FeedItem>,
        private val mediaBytes: ByteArray,
    ) : TasksApi {
        val outgoingSends = mutableListOf<Pair<String, String>>()
        val dismissals = mutableListOf<Pair<String, String>>()
        val mediaRequests = mutableListOf<Pair<String, Int>>()
        override suspend fun todos() = emptyList<Todo>()
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(items)
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String = "main"
        override suspend fun inboxReply(itemId: String, text: String, card: String?): Unit =
            error("standalone outgoing draft must not call inboxReply")

        override suspend fun sendOutgoingDraft(cardId: String, text: String): FeedItem {
            outgoingSends += cardId to text
            val old = items.single { it.id == cardId }
            val updated = old.copy(
                body = JsonObject((old.body as JsonObject) + mapOf(
                    "sent_at" to JsonPrimitive("2026-12-21T12:30:00Z"),
                    "sent" to JsonPrimitive(text),
                )),
            )
            items = items.map { if (it.id == cardId) updated else it }
            return updated
        }

        override suspend fun draftMediaBytes(cardId: String, index: Int): ByteArray {
            mediaRequests += cardId to index
            return mediaBytes
        }

        override suspend fun dismissMessage(cardId: String, draft: String): MessageDraftDismissal {
            dismissals += cardId to draft
            val old = items.single { it.id == cardId }
            val updated = old.copy(
                body = JsonObject((old.body as JsonObject) + mapOf(
                    "dismissed_at" to JsonPrimitive("2026-12-21T12:31:00Z"),
                    "dismissal_id" to JsonPrimitive("dec-$cardId"),
                )),
            )
            items = items.map { if (it.id == cardId) updated else it }
            return MessageDraftDismissal(updated, "dec-$cardId")
        }
    }

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeFeedback : AppFeedback {
        var lastNotice: String? = null
        override fun failure(error: Throwable, operation: Boolean) = false
        override fun notice(message: String): Boolean { lastNotice = message; return true }
        override fun notice(message: String, action: FeedbackAction): Boolean { lastNotice = message; return true }
    }

    @Test fun expandedNeedsYouTrayRendersAllFiveOutgoingDraftsWithImagePreviewAndScrollsCleanly() {
        val drafts = listOf(
            outgoingDraft(1, withImage = true),
            outgoingDraft(2),
            outgoingDraft(3),
            outgoingDraft(4),
            outgoingDraft(5),
        )
        val api = FakeTasksApi(drafts, samplePngBytes())
        val store = TasksStore(api, FakeConnection(), scope)
        store.load("main")
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.NeedsYou }
        val feedback = FakeFeedback()
        val host = AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})

        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides feedback) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                    Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        Spacer(Modifier.weight(1f))
                        AssistantTrays(
                            host = host,
                            state = trayState,
                            requests = emptyList(),
                            inbox = emptyList(),
                            maximumHeight = { AssistantTrayTokens.maximumHeight },
                            busy = false,
                            enabled = true,
                            onApprove = {},
                            onReview = {},
                            onSend = {},
                            groupByOrigin = true,
                        )
                        Box(Modifier.fillMaxWidth().height(64.dp).testTag("mock-composer")) {
                            Text("Composer")
                        }
                    }
                }
            }
        }

        rule.waitForIdle()
        // Header, section subtitle, and first outgoing draft card (text + image preview + buttons) are visible.
        rule.onNodeWithTag("assistant-tray-needs").assertIsDisplayed()
        rule.onNodeWithText("以你名义发出的 · 点了才发").assertIsDisplayed()
        rule.onNodeWithTag("message-card-out-1").assertIsDisplayed()
        rule.onNodeWithText("Outgoing message body #1").assertIsDisplayed()
        rule.onNodeWithTag("message-card-images-out-1").assertIsDisplayed()
        rule.onNodeWithTag("message-card-image-out-1-0").assertIsDisplayed()
        rule.onNodeWithTag("assistant-draft-send-out-1").assertIsDisplayed()
        rule.onNodeWithTag("assistant-draft-dismiss-out-1").assertIsDisplayed()
        assertTrue(api.mediaRequests.contains("out-1" to 0))

        // Tray stays strictly above the bottom composer.
        val trayBounds = rule.onNodeWithTag("assistant-tray-needs").getUnclippedBoundsInRoot()
        val entryBarBounds = rule.onNodeWithTag("assistant-tray-bar").getUnclippedBoundsInRoot()
        val composerBounds = rule.onNodeWithTag("mock-composer").getUnclippedBoundsInRoot()
        assertTrue("expanded tray must stay above entry bar", trayBounds.bottom <= entryBarBounds.top + 1.dp)
        assertTrue("entry bar must stay above composer", entryBarBounds.bottom <= composerBounds.top + 1.dp)

        // Scrolling inside the tray reaches the 5th draft card and its Discard / Send buttons work cleanly.
        rule.onNodeWithTag("assistant-tray-list").performScrollToNode(hasTestTag("assistant-draft-out-5"))
        rule.onNodeWithTag("message-card-out-5").assertIsDisplayed()
        rule.onNodeWithText("Outgoing message body #5").assertIsDisplayed()
        rule.onNodeWithTag("assistant-draft-dismiss-out-5").performClick()
        rule.waitForIdle()
        assertEquals(listOf("out-5" to "Outgoing message body #5"), api.dismissals)

        // Scroll back to draft 4 and verify Send opens full-body confirmation (U1-V2/V5) then dispatches via sendOutgoingDraft (never inboxReply).
        rule.onNodeWithTag("assistant-tray-list").performScrollToNode(hasTestTag("assistant-draft-out-4"))
        rule.onNodeWithTag("assistant-draft-send-out-4").performClick()
        rule.waitForIdle()
        assertEquals(emptyList<Pair<String, String>>(), api.outgoingSends)
        rule.onNodeWithTag("send-as-you-dialog").assertExists()
        rule.onNode(hasText("发送") and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(listOf("out-4" to "Outgoing message body #4"), api.outgoingSends)
    }
}
