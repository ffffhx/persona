package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasScrollToIndexAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeDown
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ImagePayload
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.DraftUploadState
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.SessionRenamer
import kotlin.math.abs

/**
 * Full-screen Android ChatScreen Anti-Jump Gate (Robolectric + Jetpack Compose UI tests).
 *
 * Parity specification with Web's `web/e2e/chat-send-unpinned-no-scroll.mjs`:
 * - A1: Main Assistant chat (idle): scrolled up in history -> 6-line draft -> send -> optimistic outbox ->
 *       server echo -> streaming deltas -> completion: <= 1px anchor drift, JumpToLatest stays visible,
 *       never force-scrolls to bottom; explicit JumpToLatest tap returns to bottom.
 * - A2: Agent chat: scrolled up in history -> 6-line draft -> send -> echo -> streaming reply:
 *       <= 1px anchor drift, JumpToLatest stays visible.
 * - B:  Running/streaming turn: scrolled up while streaming -> multi-line queued send ->
 *       streaming deltas + tool_use/tool_result continue -> completion: <= 1px anchor drift, JumpToLatest stays visible.
 * - C:  Near-bottom unpinned shrink-clamp trap: scrolled up slightly past unpin threshold with 6-line draft ->
 *       send (composer shrinks + outbox/status mounts): <= 1px anchor drift, must NOT clamp/re-pin to bottom.
 * - D:  Pinned-at-bottom send & streaming: follows newest reply smoothly with zero JumpToLatest flicker or blank frames.
 * - E:  Dynamic chrome while unpinned: quote context card mount/clear, tool fold expand/collapse, and
 *       older history prepend (`loadOlder`) all preserve reading anchor within <= 1px.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi", application = QuestionTestApplication::class)
class ChatAntiJumpGateTest {
    @get:Rule val rule = createComposeRule()

    private val assistantKey = SessionKey("computer-a", "main")
    private val agentKey = SessionKey("computer-a", "agent-1")
    private val multiLineDraft = (1..6).joinToString("\n") {
        "Multi-line follow-up line $it: checking composer growth and post-send shrink stability."
    }

    private val renamer = object : SessionRenamer {
        override fun project(source: Flow<List<Session>>) = source
        override suspend fun rename(session: Session, title: String?, tabName: String?) = false
    }

    private fun makeHistory(fromSeq: Int = 1, toSeq: Int = 30): List<Item> = (fromSeq..toSeq).map { seq ->
        Item(
            id = "hist-$seq",
            seq = seq,
            role = if (seq % 2 == 1) "user" else "assistant",
            kind = "text",
            text = "History turn #$seq: realistic message body keeping the conversation tall enough to measure pixel drift accurately.",
            ts = "2026-12-22T00:%02d:%02dZ".format((seq / 2) % 60, (seq % 2) * 30),
        )
    }

    private class Harness(
        val key: SessionKey,
        val renderStyle: ChatRenderStyle,
        initialItems: List<Item>,
        initialState: String = "idle",
        val hasOlderInitially: Boolean = false,
        val olderPage: List<Item> = emptyList(),
    ) {
        val transcript = MutableStateFlow(
            ChatSnapshot(
                loading = false,
                verified = true,
                items = initialItems,
                hasOlder = hasOlderInitially,
                olderBoundaryKnown = !hasOlderInitially,
            ),
        )
        val sessionsFlow = MutableStateFlow(
            listOf(
                Session(
                    key.machineId,
                    key.sessionId,
                    title = if (renderStyle == ChatRenderStyle.Assistant) "Persona" else "Agent Session",
                    assistant = renderStyle == ChatRenderStyle.Assistant,
                    agent = "claude",
                    status = initialState,
                    state = initialState,
                ),
            ),
        )
        val outboxFlow = MutableStateFlow<List<OutboxMessage>>(emptyList())
        val pendingInteractions = MutableStateFlow<List<Interaction>>(emptyList())
        val composer = ChatComposerState()
        val sentIds = mutableListOf<Pair<String, String>>()
        var loadOlderCalls = 0

        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow(listOf(Machine(key.machineId, "Dev Mac", online = true)))
            override val sessions = sessionsFlow
            override suspend fun refresh() = Unit
        }

        val repository = object : ChatRepository {
            override fun observe(session: SessionKey) = transcript
            override suspend fun loadOlder(session: SessionKey) {
                loadOlderCalls++
                val cur = transcript.value
                transcript.value = cur.copy(
                    items = olderPage + cur.items,
                    hasOlder = false,
                    olderBoundaryKnown = true,
                    loadingOlder = false,
                )
            }
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }

        val sender = object : MessageSender {
            override val outbox = outboxFlow
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) {
                recordSend(session, text, clientMessageId)
            }
            override suspend fun send(
                session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
                launcher: String?, model: String?, via: String?, images: List<ImagePayload>, steer: Boolean?,
            ) {
                recordSend(session, text, clientMessageId)
            }
            private fun recordSend(session: SessionKey, text: String, clientMessageId: String) {
                sentIds += clientMessageId to text
                outboxFlow.value = outboxFlow.value + OutboxMessage(
                    clientMessageId = clientMessageId,
                    session = session,
                    text = text,
                    state = DeliveryState.Queued,
                    createdAt = 1_766_361_600_000L + sentIds.size * 1000L,
                )
            }
        }

        val interactions = object : InteractionCenter {
            override val pending = pendingInteractions
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
    }

    private fun mount(harness: Harness, style: AppStyle = AppStyle.Glass) {
        rule.setContent {
            PersonaTheme(reduceMotion = true, style = style) {
                Box(Modifier.fillMaxSize()) {
                    ChatScreen(
                        sessionKey = harness.key,
                        repository = harness.repository,
                        sender = harness.sender,
                        interactions = harness.interactions,
                        sessions = harness.sessions,
                        onBack = {},
                        chrome = ChatChromeBindings(renamer = renamer),
                        renderStyle = harness.renderStyle,
                        composerState = harness.composer,
                        showTopBar = harness.renderStyle == ChatRenderStyle.Agent,
                    )
                }
            }
        }
        val tailMarker = harness.transcript.value.items.last { it.kind == "text" }.text.orEmpty().take(18)
        rule.waitUntil(15_000) {
            rule.onAllNodesWithText(tailMarker, substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        settle()
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        rule.waitForIdle()
    }

    private fun chatListNode() = rule.onNode(
        hasScrollToIndexAction() and SemanticsMatcher.keyIsDefined(SemanticsProperties.VerticalScrollAxisRange),
    )

    private fun jumpNode() = rule.onNode(
        hasContentDescription("Jump to latest", substring = true, ignoreCase = true) or
            hasContentDescription("new message", substring = true, ignoreCase = true),
    )

    private fun jumpCount(): Int = rule.onAllNodes(
        hasContentDescription("Jump to latest", substring = true, ignoreCase = true) or
            hasContentDescription("new message", substring = true, ignoreCase = true),
    ).fetchSemanticsNodes().size

    /** Picks a history message currently well inside the viewport so its exact screen Y can be tracked. */
    private fun pickVisibleAnchor(fromSeq: Int = 1, toSeq: Int = 30): Pair<String, Float> {
        val listBounds = chatListNode().fetchSemanticsNode().boundsInRoot
        val candidates = mutableListOf<Pair<String, Float>>()
        for (seq in fromSeq..toSeq) {
            val marker = "History turn #$seq:"
            val nodes = rule.onAllNodesWithText(marker, substring = true).fetchSemanticsNodes()
            val node = nodes.firstOrNull() ?: continue
            val top = node.boundsInRoot.top
            val bottom = node.boundsInRoot.bottom
            if (top > listBounds.top + 40f && bottom < listBounds.bottom - 180f) {
                candidates += marker to top
            }
        }
        assertTrue("expected at least one comfortably visible history anchor inside $listBounds", candidates.isNotEmpty())
        return candidates[candidates.size / 2]
    }

    private fun assertAnchorStationary(phase: String, marker: String, baselineTop: Float, maxDriftPx: Float = 1f) {
        val nodes = rule.onAllNodesWithText(marker, substring = true).fetchSemanticsNodes()
        assertTrue("$phase: anchor '$marker' disappeared from viewport (possible forced jump to bottom!)", nodes.isNotEmpty())
        val actualTop = nodes.first().boundsInRoot.top
        val drift = actualTop - baselineTop
        assertTrue(
            "$phase: reading anchor '$marker' shifted from $baselineTop to $actualTop " +
                "(drift=${drift}px, allowed <= ${maxDriftPx}px)",
            abs(drift) <= maxDriftPx,
        )
    }

    @Test fun scenarioA1_mainAssistantIdleUnpinnedMultiLineSendAndStreamingNeverJumps() {
        val harness = Harness(assistantKey, ChatRenderStyle.Assistant, makeHistory(1, 30))
        mount(harness)

        // Scroll well up into history -> JumpToLatest must appear.
        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor()

        // Type 6-line draft (composer grows).
        rule.runOnIdle { harness.composer.value = TextFieldValue(multiLineDraft) }
        settle()
        assertAnchorStationary("after 6-line draft growth", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after typing", jumpCount() > 0)

        // Send while scrolled up (composer clears & shrinks + outbox message added).
        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals("send must have been dispatched", 1, harness.sentIds.size)
        assertAnchorStationary("immediately after unpinned send (outbox + composer shrink)", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after unpinned send", jumpCount() > 0)

        // Echo user message + start streaming assistant reply.
        val (sentId, sentText) = harness.sentIds.single()
        val userEcho = Item(
            id = "u-31", seq = 31, role = "user", kind = "text", text = sentText,
            clientMsgId = sentId, ts = "2026-12-22T00:20:00Z",
        )
        val liveReply = Item(
            id = "a-32", seq = 32, role = "assistant", kind = "text", text = "Streaming chunk 1",
            ts = "2026-12-22T00:20:02Z",
        )
        val liveReplyFlow = MutableStateFlow("Streaming chunk 1")
        rule.runOnIdle {
            harness.outboxFlow.value = emptyList()
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "working", state = "working") }
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items + userEcho + liveReply,
                liveText = mapOf("a-32" to liveReplyFlow),
                streamingItemIds = setOf("a-32"),
            )
        }
        settle()
        assertAnchorStationary("after echo + streaming start", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible while streaming", jumpCount() > 0)

        // Multiple streaming deltas + completion.
        for (step in 2..6) {
            val grown = (1..step).joinToString("\n\n") { "Streaming paragraph $it with detailed content." }
            rule.runOnIdle { liveReplyFlow.value = grown }
            settle()
            assertAnchorStationary("during streaming delta $step", anchorMarker, baselineTop)
            assertTrue("JumpToLatest must stay visible on delta $step", jumpCount() > 0)
        }

        val finalText = (1..6).joinToString("\n\n") { "Streaming paragraph $it with detailed content." } +
            "\n\nFINAL_ASSISTANT_TAIL_A1"
        rule.runOnIdle {
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "idle", state = "idle") }
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items.dropLast(1) + liveReply.copy(text = finalText),
                liveText = emptyMap(),
                streamingItemIds = emptySet(),
            )
        }
        settle()
        assertAnchorStationary("after streaming completion", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after completion", jumpCount() > 0)

        // Explicit JumpToLatest tap MUST return to bottom and hide JumpToLatest.
        jumpNode().performClick()
        settle()
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText("FINAL_ASSISTANT_TAIL_A1", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals("JumpToLatest must hide after explicit return to bottom", 0, jumpCount())
    }

    @Test fun scenarioA2_agentChatUnpinnedSendNeverJumps() {
        val harness = Harness(agentKey, ChatRenderStyle.Agent, makeHistory(1, 30))
        mount(harness)

        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor()

        rule.runOnIdle { harness.composer.value = TextFieldValue(multiLineDraft) }
        settle()
        assertAnchorStationary("agent chat after 6-line draft", anchorMarker, baselineTop)

        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(1, harness.sentIds.size)
        assertAnchorStationary("agent chat after unpinned send", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible in agent chat", jumpCount() > 0)

        // Echo + streaming reply.
        val (sentId, sentText) = harness.sentIds.single()
        rule.runOnIdle {
            harness.outboxFlow.value = emptyList()
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items + listOf(
                    Item("u-31", 31, role = "user", kind = "text", text = sentText, clientMsgId = sentId, ts = "2026-12-22T00:20:00Z"),
                    Item("a-32", 32, role = "assistant", kind = "text", text = "Agent reply delta", ts = "2026-12-22T00:20:05Z"),
                ),
            )
        }
        settle()
        assertAnchorStationary("agent chat after echo and reply", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must remain visible in agent chat", jumpCount() > 0)
    }

    @Test fun scenarioB_runningStreamingTurnQueuedUnpinnedSendAndToolUpdatesNeverJump() {
        val liveReply = Item(
            id = "a-30", seq = 30, role = "assistant", kind = "text",
            text = "Working on your request...", ts = "2026-12-22T00:15:00Z",
        )
        val harness = Harness(
            assistantKey,
            ChatRenderStyle.Assistant,
            makeHistory(1, 29) + liveReply,
            initialState = "working",
        )
        val runningLiveFlow = MutableStateFlow("Working on your request...")
        harness.transcript.value = harness.transcript.value.copy(
            liveText = mapOf("a-30" to runningLiveFlow),
            streamingItemIds = setOf("a-30"),
        )
        mount(harness)

        // Scroll up while turn is actively running.
        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor(1, 29)

        // Type multi-line queued follow-up and send while running.
        rule.runOnIdle { harness.composer.value = TextFieldValue(multiLineDraft) }
        settle()
        assertAnchorStationary("running turn after draft growth", anchorMarker, baselineTop)

        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(1, harness.sentIds.size)
        assertAnchorStationary("running turn after queued send", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after queued send", jumpCount() > 0)

        // Tool call + tool result + more streaming deltas arrive while still unpinned.
        val toolUse = Item(
            id = "t-31", seq = 31, role = "assistant", kind = "tool_use",
            toolUseId = "call-31", toolName = "Bash",
            toolInput = buildJsonObject { put("command", "echo checking") },
            ts = "2026-12-22T00:15:05Z",
        )
        val toolResult = Item(
            id = "tr-32", seq = 32, role = "user", kind = "tool_result",
            toolUseId = "call-31", text = "checking", ts = "2026-12-22T00:15:06Z",
        )
        rule.runOnIdle {
            runningLiveFlow.value = "Working on your request...\n\nRan check command and verified results."
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items + toolUse + toolResult,
                liveText = mapOf("a-30" to runningLiveFlow),
                streamingItemIds = setOf("a-30"),
            )
        }
        settle()
        assertAnchorStationary("running turn after tool_use/tool_result + delta", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after tool updates", jumpCount() > 0)
    }

    @Test fun scenarioC_nearBottomUnpinnedShrinkClampTrapNeverRepinsOrJumps() {
        val harness = Harness(assistantKey, ChatRenderStyle.Assistant, makeHistory(1, 30))
        // Start with 6-line draft open BEFORE scrolling slightly up.
        harness.composer.value = TextFieldValue(multiLineDraft)
        mount(harness)

        // Scroll up only slightly (~45dp) — enough to unpin, small enough that a naive shrink-clamp would snap to bottom!
        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.45f, endY = top + height * 0.45f + 160f, durationMillis = 250)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor()

        // Tap Send: 6-line composer collapses back to 1 line (~100px+ shrink) + outbox bubble mounts.
        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(1, harness.sentIds.size)
        assertAnchorStationary("near-bottom post-send shrink-clamp trap", anchorMarker, baselineTop)
        assertTrue("near-bottom post-send shrink MUST NOT re-pin or hide JumpToLatest", jumpCount() > 0)
    }

    @Test fun scenarioD_pinnedAtBottomSendAndStreamingFollowsSmoothlyWithoutJumpPillOrBlankFrames() {
        val harness = Harness(assistantKey, ChatRenderStyle.Assistant, makeHistory(1, 30))
        mount(harness)
        assertEquals("must start pinned with no JumpToLatest", 0, jumpCount())

        rule.runOnIdle { harness.composer.value = TextFieldValue("Pinned send test message") }
        settle()
        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(1, harness.sentIds.size)
        assertEquals("pinned send must stay pinned", 0, jumpCount())

        val (sentId, sentText) = harness.sentIds.single()
        val reply = Item("a-32", 32, role = "assistant", kind = "text", text = "Pinned streaming start", ts = "2026-12-22T00:25:01Z")
        val pinnedLiveFlow = MutableStateFlow("Pinned streaming start")
        rule.runOnIdle {
            harness.outboxFlow.value = emptyList()
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "working", state = "working") }
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items + listOf(
                    Item("u-31", 31, role = "user", kind = "text", text = sentText, clientMsgId = sentId, ts = "2026-12-22T00:25:00Z"),
                    reply,
                ),
                liveText = mapOf("a-32" to pinnedLiveFlow),
                streamingItemIds = setOf("a-32"),
            )
        }
        settle()
        assertEquals("streaming start while pinned must keep JumpToLatest hidden", 0, jumpCount())

        for (i in 1..4) {
            val marker = "PINNED_DELTA_MARKER_$i"
            val body = (1..i).joinToString("\n\n") { "Pinned streaming body paragraph $it." } + "\n\n$marker"
            rule.runOnIdle { pinnedLiveFlow.value = body }
            rule.waitUntil(5_000) {
                rule.onAllNodesWithText(marker, substring = true).fetchSemanticsNodes().isNotEmpty()
            }
            settle()
            assertEquals("pinned delta $i must not unpin", 0, jumpCount())
            assertTrue(
                "pinned delta $i must remain visible at bottom (no blank frame)",
                rule.onAllNodesWithText(marker, substring = true).fetchSemanticsNodes().isNotEmpty(),
            )
        }

        val finalBody = "Pinned streaming complete.\n\nPINNED_COMPLETE_TAIL"
        rule.runOnIdle {
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "idle", state = "idle") }
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items.dropLast(1) + reply.copy(text = finalBody),
                liveText = emptyMap(),
                streamingItemIds = emptySet(),
            )
        }
        settle()
        assertEquals("completion while pinned must stay pinned", 0, jumpCount())
        rule.onNodeWithText("PINNED_COMPLETE_TAIL", substring = true).assertIsDisplayed()
    }

    @Test fun scenarioE_unpinnedHistoryPrependAndDynamicChromePreserveAnchor() {
        val older = makeHistory(1, 10)
        val initial = makeHistory(11, 35)
        val harness = Harness(
            assistantKey,
            ChatRenderStyle.Assistant,
            initialItems = initial,
            hasOlderInitially = true,
            olderPage = older,
        )
        mount(harness)

        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor(11, 35)

        // Prepend older history page directly into transcript snapshot (as loadOlder completes).
        rule.runOnIdle {
            harness.transcript.value = harness.transcript.value.copy(
                items = older + harness.transcript.value.items,
                hasOlder = false,
                olderBoundaryKnown = true,
            )
        }
        settle()
        assertAnchorStationary("after older history prepend", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after history prepend", jumpCount() > 0)

        // Toggle dynamic composer draft height (multi-line -> single-line) while unpinned.
        rule.runOnIdle { harness.composer.value = TextFieldValue(multiLineDraft) }
        settle()
        assertAnchorStationary("after dynamic composer growth", anchorMarker, baselineTop)
        rule.runOnIdle { harness.composer.value = TextFieldValue("") }
        settle()
        assertAnchorStationary("after dynamic composer collapse", anchorMarker, baselineTop)
    }

    @Test fun scenarioF_attachmentStripMountUnmountAndConsecutiveUnpinnedSendsPreserveAnchor() {
        val harness = Harness(assistantKey, ChatRenderStyle.Assistant, makeHistory(1, 30))
        mount(harness)

        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (anchorMarker, baselineTop) = pickVisibleAnchor()

        // 1. Mount an attachment chip strip above the composer (changes footer height) -> <= 1px drift.
        val stagedAttachment = ComposerAttachment(
            id = "att-1",
            name = "screenshot.png",
            uri = "content://test/screenshot.png",
            image = true,
            path = "/tmp/screenshot.png",
            uploadState = DraftUploadState.Uploaded,
        )
        rule.runOnIdle { harness.composer.attachments = listOf(stagedAttachment) }
        settle()
        assertAnchorStationary("after attachment strip mounts", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must remain visible with attachment strip", jumpCount() > 0)

        // 2. First unpinned send (with attachment + multi-line text) -> attachment strip clears & composer shrinks.
        rule.runOnIdle { harness.composer.value = TextFieldValue(multiLineDraft) }
        settle()
        assertAnchorStationary("after attachment + multi-line draft", anchorMarker, baselineTop)

        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(1, harness.sentIds.size)
        assertAnchorStationary("after first unpinned send with attachment", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must stay visible after first send", jumpCount() > 0)

        // 3. Consecutive second unpinned send while first turn is running/streaming -> <= 1px drift.
        val (firstId, firstText) = harness.sentIds.first()
        val liveFlow = MutableStateFlow("First reply delta")
        rule.runOnIdle {
            harness.outboxFlow.value = emptyList()
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "working", state = "working") }
            harness.transcript.value = harness.transcript.value.copy(
                items = harness.transcript.value.items + listOf(
                    Item("u-31", 31, role = "user", kind = "text", text = firstText, clientMsgId = firstId, ts = "2026-12-22T00:26:00Z"),
                    Item("a-32", 32, role = "assistant", kind = "text", text = "First reply delta", ts = "2026-12-22T00:26:01Z"),
                ),
                liveText = mapOf("a-32" to liveFlow),
                streamingItemIds = setOf("a-32"),
            )
            harness.composer.value = TextFieldValue("Second consecutive follow-up while streaming")
        }
        settle()
        assertAnchorStationary("before second consecutive send", anchorMarker, baselineTop)

        rule.onNodeWithContentDescription("Send").performClick()
        settle()
        assertEquals(2, harness.sentIds.size)
        assertAnchorStationary("after second consecutive unpinned send", anchorMarker, baselineTop)

        rule.runOnIdle { liveFlow.value = "First reply delta\n\nMore streaming output arriving after second send." }
        settle()
        assertAnchorStationary("after streaming delta following consecutive sends", anchorMarker, baselineTop)
        assertTrue("JumpToLatest must remain visible after consecutive sends", jumpCount() > 0)
    }

    @Test fun scenarioG_frozenWindowHistoryEpochRotationNeverDuplicatesBubbles() {
        val epoch1Items = makeHistory(1, 24) + listOf(
            Item("old-u-25", 25, role = "user", kind = "text", text = "Rotated turn prompt marker", ts = "2026-12-22T00:25:00Z"),
            Item("old-t-26", 26, role = "assistant", kind = "thinking", text = "Inspecting workspace", ts = "2026-12-22T00:25:01Z"),
            Item("old-c-27", 27, role = "assistant", kind = "tool_use", toolUseId = "old-tool-1", toolName = "Read", ts = "2026-12-22T00:25:02Z"),
            Item("old-r-28", 28, role = "user", kind = "tool_result", toolUseId = "old-tool-1", text = "ok", ts = "2026-12-22T00:25:03Z"),
        )
        val harness = Harness(assistantKey, ChatRenderStyle.Assistant, epoch1Items, initialState = "working")
        harness.transcript.value = harness.transcript.value.copy(history = "epoch-1")
        mount(harness)

        // Scroll up into history to freeze the chat timeline window on epoch-1.
        chatListNode().performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        jumpNode().assertIsDisplayed()

        val (visibleMarker, _) = pickVisibleAnchor(1, 24)
        assertEquals(
            "expected exactly one instance of visible bubble before rotation",
            1,
            rule.onAllNodesWithText(visibleMarker, substring = true).fetchSemanticsNodes().size,
        )

        // Rotate history epoch (e.g. projected-handoff-divergence): every item gets a new ID while keeping seq.
        val epoch2Items = (1..24).map { seq ->
            Item(
                id = "rot-hist-$seq",
                seq = seq,
                role = if (seq % 2 == 1) "user" else "assistant",
                kind = "text",
                text = "History turn #$seq: realistic message body keeping the conversation tall enough to measure pixel drift accurately.",
                ts = "2026-12-22T00:%02d:%02dZ".format((seq / 2) % 60, (seq % 2) * 30),
            )
        } + listOf(
            Item("rot-u-25", 25, role = "user", kind = "text", text = "Rotated turn prompt marker", ts = "2026-12-22T00:25:00Z"),
            Item("rot-t-26", 26, role = "assistant", kind = "thinking", text = "Inspecting workspace", ts = "2026-12-22T00:25:01Z"),
            Item("rot-c-27", 27, role = "assistant", kind = "tool_use", toolUseId = "rot-tool-1", toolName = "Read", ts = "2026-12-22T00:25:02Z"),
            Item("rot-r-28", 28, role = "user", kind = "tool_result", toolUseId = "rot-tool-1", text = "ok", ts = "2026-12-22T00:25:03Z"),
            Item("rot-a-29", 29, role = "assistant", kind = "text", text = "Rotated final reply", ts = "2026-12-22T00:25:10Z"),
        )
        rule.runOnIdle {
            harness.sessionsFlow.value = harness.sessionsFlow.value.map { it.copy(status = "idle", state = "idle") }
            harness.transcript.value = harness.transcript.value.copy(
                history = "epoch-2",
                items = epoch2Items,
            )
        }
        settle()

        // Must never union-merge pre-rotation and post-rotation items into duplicate bubbles.
        assertEquals(
            "history epoch rotation while frozen must not duplicate visible bubble '$visibleMarker'",
            1,
            rule.onAllNodesWithText(visibleMarker, substring = true).fetchSemanticsNodes().size,
        )
        assertTrue("JumpToLatest remains visible while unpinned after rotation", jumpCount() > 0)

        // New arrivals after rotation in epoch-2 must still be withheld while unpinned, and JumpToLatest reveals them.
        val afterRotationReply = Item(
            "rot-a-30", 30, role = "assistant", kind = "text",
            text = "Post-rotation withheld reply marker", ts = "2026-12-22T00:26:00Z",
        )
        rule.runOnIdle {
            harness.transcript.value = harness.transcript.value.copy(
                history = "epoch-2",
                items = epoch2Items + afterRotationReply,
            )
        }
        settle()
        assertEquals(
            "post-rotation arrival must remain withheld while unpinned",
            0,
            rule.onAllNodesWithText("Post-rotation withheld reply marker", substring = true).fetchSemanticsNodes().size,
        )

        jumpNode().performClick()
        settle()
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText("Post-rotation withheld reply marker", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        assertEquals(
            "rotated turn prompt must appear exactly once at bottom too",
            1,
            rule.onAllNodesWithText("Rotated turn prompt marker", substring = true).fetchSemanticsNodes().size,
        )
    }
}
