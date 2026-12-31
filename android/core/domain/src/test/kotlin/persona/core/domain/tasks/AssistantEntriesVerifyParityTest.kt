package persona.core.domain.tasks

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.contracts.generated.ConversationTray
import persona.core.contracts.generated.ConversationTrayEntries
import persona.core.contracts.generated.ConversationTrayEntry
import persona.core.contracts.generated.ConversationTrayEpoch
import persona.core.contracts.generated.ConversationTrayRow
import persona.core.contracts.generated.ConversationTrayRowKey
import java.time.Instant

/**
 * Revert-to-red unit tests for PC Web v0.29.0 "Needs you" / "To verify" parity and `freshness == "recheck"`:
 * - Plain `user_check` tasks split into [AssistantEntries.verify] and are excluded from [AssistantEntries.needsYou]
 *   and [TrayNeedsYou.count].
 * - Hub `todo.view.section` is respected.
 * - `freshness == "recheck"` keeps stale owner decisions out of urgent red Needs you without demoting live agent
 *   approvals, failed starts, or owner delivery holds.
 * - Real `needs_user`, `ask_user`, open `TaskPlan` start cards, delivery holds, and unsent drafts stay in Needs you.
 */
class AssistantEntriesVerifyParityTest {
    private val at = "2026-12-30T09:00:00Z"
    private val now = Instant.parse("2026-12-30T10:00:00Z").toEpochMilli()

    private fun decodeTodo(json: String): Todo = JsonCodec.decodeFromString(Todo.serializer(), json)

    private val idleWorker = Session(
        machineId = "box",
        sessionId = "worker",
        title = "Worker",
        cwd = "/work",
        state = "idle",
        status = "idle",
        updatedAt = at,
    )

    @Test
    fun plainUserCheckRoutesToVerifyAndIsExcludedFromNeedsYouCount() {
        val plainNoAsk = decodeTodo(
            """
            {
              "id": "v-no-ask",
              "title": "Verify release notes",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {
                "supervisor": "main",
                "state": "user_check",
                "reviews": [{"at": "$at", "verdict": "accepted", "user_check": true}]
              }
            }
            """.trimIndent(),
        )
        val plainDoneAsk = decodeTodo(
            """
            {
              "id": "v-done-ask",
              "title": "Verify deployed endpoint",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {
                "supervisor": "main",
                "state": "user_check",
                "reviews": [{"at": "$at", "verdict": "accepted", "user_check": true}]
              },
              "ask": {"outcome": "done", "verdict": "Done, ready to verify", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val hubViewTodoSection = decodeTodo(
            """
            {
              "id": "v-hub-view",
              "title": "Verify Hub projected task",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {
                "supervisor": "main",
                "state": "user_check",
                "reviews": [{"at": "$at", "verdict": "accepted", "user_check": true}]
              },
              "ask": {"outcome": "done", "verdict": "Check output", "asked_at": "$at"},
              "view": {"phase": "todo", "section": "todo", "reason": "finished_seen", "rank": 0}
            }
            """.trimIndent(),
        )

        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(plainNoAsk, plainDoneAsk, hubViewTodoSection),
            sessions = listOf(idleWorker),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        val tray = trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = true)

        assertTrue("Plain user_check tasks must not enter needsYou", entries.needsYou.isEmpty())
        assertEquals(0, tray.count)
        assertEquals(setOf("task:v-no-ask", "task:v-done-ask", "task:v-hub-view"), entries.verify.map { it.key }.toSet())
        assertTrue(entries.running.isEmpty())
    }

    @Test
    fun realNeedsUserAskPlanAndDraftsRemainInNeedsYouWhileUserCheckSplitsToVerify() {
        val userCheck = decodeTodo(
            """
            {
              "id": "t-verify",
              "title": "Optional verification",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "user_check"},
              "ask": {"outcome": "done", "verdict": "Ready", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val needsUser = decodeTodo(
            """
            {
              "id": "t-needs-user",
              "title": "Approve architecture choice",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "ask": {"outcome": "decide", "verdict": "Choose option A or B", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val userCheckWithDecide = decodeTodo(
            """
            {
              "id": "t-verify-decide",
              "title": "Escalated choice on user_check",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "user_check"},
              "ask": {"outcome": "decide", "verdict": "Pick rollout slot", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val askingTask = decodeTodo(
            """
            {
              "id": "t-ask",
              "title": "Run migration command",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "agents": [{"machine_id": "box", "session_id": "worker-ask", "linked_at": "$at"}]
            }
            """.trimIndent(),
        )
        val askCard = Interaction(
            id = "ix-1",
            machineId = "box",
            sessionId = "worker-ask",
            kind = "permission",
            createdAt = at,
        )
        val openPlan = TaskPlan(
            id = "plan-1",
            conversation = "main",
            tasks = listOf(PlanTask(title = "Launch migration")),
            state = "open",
            createdAt = at,
        )
        val feedDraft = FeedItem(
            id = "feed-draft-1",
            conversation = "main",
            at = at,
            kind = "message",
            body = buildJsonObject {
                put("item_id", "msg-1")
                put("title", "Reply to team")
                put("draft", "Looks good, shipping now.")
            },
        )
        val inboxDraft = AssistantInboxDraft(
            itemId = "inbox-1",
            title = "Partner thread",
            suggestion = InboxSuggestion(kind = "reply", text = "Confirmed."),
        )

        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(userCheck, needsUser, userCheckWithDecide, askingTask),
            sessions = listOf(idleWorker.copy(sessionId = "worker-ask", state = "needs_you", status = "blocked")),
            interactions = listOf(askCard),
            plans = listOf(openPlan),
            feed = listOf(feedDraft),
            now = now,
        )
        val tray = trayNeedsYou("main", entries, listOf(askCard), listOf(inboxDraft), groupByOrigin = true)

        assertEquals(listOf("task:t-verify"), entries.verify.map { it.key })
        assertEquals(
            setOf("task:t-ask", "plan:plan-1", "task:t-needs-user", "task:t-verify-decide", "message:feed-draft-1"),
            entries.needsYou.map { it.key }.toSet(),
        )
        // asking task (1) + open plan (1) + needs_user (1) + user_check with decide (1) + 2 drafts = 6
        assertEquals(6, tray.count)
        assertEquals(2, tray.drafts.size)
        assertFalse(tray.rows.any { it.key == "task:t-verify" })
    }

    @Test
    fun respectsHubTodoViewSection() {
        val hubForcesNeedsYou = decodeTodo(
            """
            {
              "id": "t-hub-needs",
              "title": "Rolling upgrade hub verify",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "user_check"},
              "view": {"phase": "needs_you", "section": "needs_you", "reason": "verify", "rank": 0}
            }
            """.trimIndent(),
        )
        val hubSaysWorking = decodeTodo(
            """
            {
              "id": "t-hub-working",
              "title": "Hub keeps task working",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "view": {"phase": "working", "section": "working", "reason": "persona_working", "rank": 1}
            }
            """.trimIndent(),
        )

        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(hubForcesNeedsYou, hubSaysWorking),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )

        assertEquals(listOf("task:t-hub-needs"), entries.needsYou.map { it.key })
        assertTrue(entries.verify.isEmpty())
        assertEquals(listOf("task:t-hub-working"), entries.running.map { it.key })
    }

    @Test
    fun recheckFreshnessSuppressesStaleOwnerDecisionsWithoutDemotingLiveApprovalsOrDelivery() {
        val currentDecision = decodeTodo(
            """
            {
              "id": "t-current",
              "title": "Current decision",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "freshness": "current",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "ask": {"outcome": "decide", "verdict": "Approve launch?", "asked_at": "$at"},
              "view": {"phase": "needs_you", "section": "needs_you", "reason": "owner_decides", "rank": 0,
                "asks": [{"id": "todo:decision@$at", "kind": "decision", "home": "todo", "round": "$at"}]}
            }
            """.trimIndent(),
        )
        val recheckWithView = decodeTodo(
            """
            {
              "id": "t-recheck-view",
              "title": "Stale decision with view",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "freshness": "recheck",
              "freshness_reason": "needs_recheck_age",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "ask": {"outcome": "decide", "verdict": "Old choice", "asked_at": "$at"},
              "view": {"phase": "needs_you", "section": "needs_you", "reason": "owner_decides", "rank": 0,
                "asks": [{"id": "todo:decision@$at", "kind": "decision", "home": "todo", "round": "$at"}]}
            }
            """.trimIndent(),
        )
        val recheckWithoutView = decodeTodo(
            """
            {
              "id": "t-recheck-legacy",
              "title": "Stale decision without view",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "freshness": "recheck",
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "ask": {"outcome": "decide", "verdict": "Expired choice", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val recheckWithToolApprovalView = decodeTodo(
            """
            {
              "id": "t-recheck-tool",
              "title": "Recheck task with tool ask",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "freshness": "recheck",
              "ask": {"outcome": "decide", "verdict": "Old choice", "asked_at": "$at"},
              "view": {"phase": "needs_you", "section": "needs_you", "reason": "agent_asks", "rank": 0,
                "asks": [{"id": "run:box/w@$at", "kind": "tool", "home": "run"}]}
            }
            """.trimIndent(),
        )
        val recheckWithDeliveryHold = decodeTodo(
            """
            {
              "id": "t-recheck-delivery",
              "title": "Recheck task with owner delivery hold",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "freshness": "recheck",
              "ask": {"outcome": "decide", "verdict": "Old choice", "asked_at": "$at"},
              "delivery": {"state": "pr", "unblock": "user", "gate": "Approve release"}
            }
            """.trimIndent(),
        )

        assertFalse(currentDecision.recheckDecision())
        assertTrue(recheckWithView.recheckDecision())
        assertTrue(recheckWithoutView.recheckDecision())
        assertFalse(recheckWithToolApprovalView.recheckDecision())

        val entries = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(
                currentDecision,
                recheckWithView,
                recheckWithoutView,
                recheckWithToolApprovalView,
                recheckWithDeliveryHold,
            ),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        val tray = trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = true)

        assertEquals(
            setOf("task:t-current", "task:t-recheck-tool", "task:t-recheck-delivery"),
            entries.needsYou.map { it.key }.toSet(),
        )
        assertEquals(3, tray.count)
    }

    @Test
    fun withTrayRunningDoesNotPullVerifyItemsBackIntoRunning() {
        val verifyTodo = decodeTodo(
            """
            {
              "id": "v1",
              "title": "Verify build output",
              "origin": "main",
              "created_at": "$at",
              "updated_at": "$at",
              "supervision": {"supervisor": "main", "state": "user_check"},
              "ask": {"outcome": "done", "verdict": "Ready", "asked_at": "$at"}
            }
            """.trimIndent(),
        )
        val own = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(verifyTodo),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now,
        )
        assertEquals(listOf("task:v1"), own.verify.map { it.key })

        val staleHubTray = ConversationTray(
            epoch = ConversationTrayEpoch("e1"),
            rev = 1,
            asOf = now,
            entries = ConversationTrayEntries(
                running = ConversationTrayEntry(
                    n = 1,
                    rows = listOf(ConversationTrayRow(key = ConversationTrayRowKey("task:v1"))),
                ),
            ),
        )
        val applied = withTrayRunning(own, staleHubTray, listOf(verifyTodo))
        assertEquals(listOf("task:v1"), applied.entries.verify.map { it.key })
        assertTrue(applied.entries.running.isEmpty())
    }
}
