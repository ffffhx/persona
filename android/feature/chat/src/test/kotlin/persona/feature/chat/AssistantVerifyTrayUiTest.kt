package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performSemanticsAction
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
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
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RoutedAnswerResult
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.InWindowLayerHost
import persona.core.designsystem.InWindowLayers
import persona.core.designsystem.LocalInWindowLayers
import persona.core.designsystem.PersonaTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.remember
import persona.core.domain.tasks.TasksStore
import java.time.Instant

/**
 * UI tests for the standalone orange "To verify" ("待验收") capsule and tray panel:
 * - Hidden when there are zero `user_check` tasks.
 * - Shown beside Needs you / In progress with accurate separate counts when `user_check` tasks exist.
 * - Supports opening task detail, one-tap Pass, and Return with rework reason across Glass/Brief/Board light/dark.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi", application = QuestionTestApplication::class)
class AssistantVerifyTrayUiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    @After fun close() { scope.cancel() }

    private val round = Instant.now().minusSeconds(120).toString()
    private val mainSession = Session("hub", "main", title = "Persona", assistant = true, state = "idle", status = "idle")

    private fun verifyTodoWithAsk(id: String = "v1", title: String = "Verify homepage banner") = Todo(
        id = id,
        title = title,
        origin = "main",
        createdAt = round,
        updatedAt = round,
        supervision = Supervision(
            supervisor = "main",
            state = "user_check",
            reviews = listOf(TaskReview(at = round, verdict = "accepted", note = "Banner updated")),
        ),
        ask = TodoAsk(outcome = "done", verdict = "Deployed and ready to check", askedAt = round),
    )

    private fun verifyTodoNoAsk(id: String = "v2", title: String = "Verify email digest") = Todo(
        id = id,
        title = title,
        origin = "main",
        createdAt = round,
        updatedAt = round,
        supervision = Supervision(
            supervisor = "main",
            state = "user_check",
            reviews = listOf(TaskReview(at = round, verdict = "accepted", note = "Digest sent")),
        ),
    )

    private fun needsUserTodo(id: String = "n1", title: String = "Approve launch date") = Todo(
        id = id,
        title = title,
        origin = "main",
        createdAt = round,
        updatedAt = round,
        supervision = Supervision(supervisor = "main", state = "needs_user"),
        ask = TodoAsk(outcome = "decide", verdict = "Ship today or tomorrow?", askedAt = round),
    )

    private inner class Fixture(initialTodos: List<Todo>) {
        var todos = initialTodos
        val accepted = mutableListOf<Pair<String, String>>()
        val patchedDone = mutableListOf<Pair<String, Boolean?>>()
        val routed = mutableListOf<Triple<String, String, String>>()
        val api = object : TasksApi {
            override suspend fun todos(): List<Todo> = todos
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun acceptTask(todoId: String, askedAt: String) {
                accepted += todoId to askedAt
                todos = todos.map { if (it.id == todoId) it.copy(doneAt = round, ask = null) else it }
            }
            override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo {
                patchedDone += id to done
                val updated = todos.first { it.id == id }.copy(doneAt = round, ask = null)
                todos = todos.map { if (it.id == id) updated else it }
                return updated
            }
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem {
                routed += Triple(conversation, todoId, text)
                return FeedItem("r-1", conversation, round, "routed", ref = todoId)
            }
            override suspend fun routeWithDelivery(
                conversation: String,
                todoId: String,
                text: String,
                askedAt: String?,
                operationId: String?,
            ): RoutedAnswerResult {
                routed += Triple(conversation, todoId, text)
                return RoutedAnswerResult(
                    item = FeedItem("r-2", conversation, round, "routed", ref = todoId),
                    delivery = TaskAnswerDelivery.Delivered,
                )
            }
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val conn = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val store = TasksStore(api, conn, scope).also {
            it.reloadTodos()
            it.loadTodayIfMain("other")
        }
        val host = AssistantTaskHost(store, "main", listOf(mainSession), { "Workstation" }, {}, { throw it }, {})
        val tray = AssistantTrayState()
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        repeat(6) { rule.mainClock.advanceTimeByFrame() }
        rule.mainClock.advanceTimeBy(300)
        rule.waitForIdle()
    }

    @Test
    fun hidesVerifyCapsuleWhenZeroUserCheckTasks() {
        val fixture = Fixture(listOf(needsUserTodo()))
        rule.mainClock.autoAdvance = false
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                AssistantTrays(
                    fixture.host, fixture.tray, emptyList(), emptyList(), { 600.dp },
                    busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                )
            }
        }
        settle()
        rule.onNodeWithTag("assistant-entry-needs").assertIsDisplayed().assert(hasText("1"))
        rule.onAllNodesWithTag("assistant-entry-verify").assertCountEquals(0)
    }

    @Test
    fun splitsCountsOpensVerifyTrayAndSupportsDetailPassAndReturn() {
        val v1 = verifyTodoWithAsk()
        val v2 = verifyTodoNoAsk()
        val n1 = needsUserTodo()
        val fixture = Fixture(listOf(v1, v2, n1))
        rule.mainClock.autoAdvance = false
        rule.setContent {
            val layers = remember { InWindowLayers() }
            CompositionLocalProvider(LocalInWindowLayers provides layers) {
                PersonaTheme(reduceMotion = true) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        Column(Modifier.fillMaxSize()) {
                            AssistantTrays(
                                fixture.host, fixture.tray, emptyList(), emptyList(), { 600.dp },
                                busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                            )
                            AssistantTaskSheets(fixture.host)
                        }
                        InWindowLayerHost(layers)
                    }
                }
            }
        }
        settle()

        // Needs you counts ONLY n1 (1), while To verify shows 2.
        rule.onNodeWithTag("assistant-entry-needs").assertIsDisplayed().assert(hasText("1"))
        rule.onNodeWithTag("assistant-entry-verify").assertIsDisplayed().assert(hasText("To verify")).assert(hasText("2"))

        // Tap To verify capsule -> opens Verify tray panel with both rows, NOT n1.
        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        rule.onNodeWithTag("assistant-tray-verify").assertIsDisplayed()
        rule.onNodeWithTag("assistant-verify-task-v1").assertIsDisplayed()
        rule.onNodeWithTag("assistant-verify-task-v2").assertIsDisplayed()
        rule.onNodeWithText(n1.title).assertDoesNotExist()

        // Open detail sheet from Verify tray.
        rule.onNodeWithTag("assistant-open-v1").performClick()
        settle()
        rule.runOnIdle { assertEquals(TaskSheet.Task("v1"), fixture.host.sheet.value) }
        rule.runOnIdle { fixture.host.sheet.value = null }
        settle()

        // Return v1 with a reason -> routes feedback message.
        rule.onNodeWithTag("assistant-return-v1").performClick()
        settle()
        rule.onNodeWithTag("in-window-dialog").assertExists()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("in-window-dialog")))
            .performSemanticsAction(SemanticsActions.SetText) { assertTrue(it(AnnotatedString("Padding is misaligned"))) }
        settle()
        rule.onNode(hasText("Return") and hasAnyAncestor(hasTestTag("in-window-dialog"))).performClick()
        settle()
        assertEquals(1, fixture.routed.size)
        assertEquals("main", fixture.routed[0].first)
        assertEquals("v1", fixture.routed[0].second)
        assertTrue(fixture.routed[0].third.contains("Padding is misaligned"))

        // Pass v2 (no ask -> marks done via patchTodo).
        rule.onNodeWithTag("assistant-accept-v2").performClick()
        settle()
        assertEquals(listOf("v2" to true), fixture.patchedDone)
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w400dp-h900dp-xhdpi", application = QuestionTestApplication::class)
    fun rendersChineseLabelAndAllStylesLightAndDark() {
        val fixture = Fixture(listOf(verifyTodoWithAsk(), needsUserTodo()))
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        rule.mainClock.autoAdvance = false
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("verify-root")) {
                    AssistantTrays(
                        fixture.host, fixture.tray, emptyList(), emptyList(), { 600.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s
            dark = d
            settle()
            rule.onNodeWithTag("assistant-entry-verify")
                .assertIsDisplayed()
                .assert(hasText("待验收")) // i18n-ignore: localized test assertion
                .assert(hasText("1"))
        }
    }
}
