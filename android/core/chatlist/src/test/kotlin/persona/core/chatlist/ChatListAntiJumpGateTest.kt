package persona.core.chatlist

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Text
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeDown
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import kotlin.math.abs

/**
 * Deterministic Compose/Robolectric anti-jump gate for the shared [ChatList] engine.
 *
 * Locks the core scroll-stability invariants (mirroring the Web anti-jump E2E gate):
 * 1. Dynamic bottom inset (composer growth/shrink, attachment strip, footer chrome) while unpinned
 *    must keep the reading anchor stationary on screen (<= 1 px drift) and must never accidentally re-pin.
 * 2. Transient rows at index 0 (outbox, status bar) inserted/removed while unpinned (mid-history or near-bottom)
 *    must keep the visible reading anchor stationary (<= 1 px) and keep followsEnd == false.
 * 3. Prepending older history pages while unpinned must keep the reading anchor stationary (<= 1 px).
 * 4. Pinned-at-bottom streaming deltas and status toggles must stay smoothly anchored at index 0 with zero oscillation.
 * 5. Stable item keys must produce zero unexpected remounts across streaming, status toggles, and history prepends.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h640dp-xhdpi")
class ChatListAntiJumpGateTest {
    @get:Rule val rule = createComposeRule()

    private fun settle() {
        Snapshot.sendApplyNotifications()
        rule.waitForIdle()
    }

    private fun anchorTopPx(tag: String): Float =
        rule.onNodeWithTag(tag).fetchSemanticsNode().boundsInRoot.top

    private fun pickVisibleMidAnchor(state: ChatListState, prefix: String = "m"): String {
        val visible = state.list.layoutInfo.visibleItemsInfo
            .filter { (it.key as? String)?.startsWith(prefix) == true }
            .sortedBy { it.index }
        assertTrue("expected visible transcript items", visible.size >= 2)
        return visible[visible.size / 2].key as String
    }

    @Test fun unpinnedBottomInsetGrowthAndShrinkPreservesScreenAnchorWithinOnePixel() {
        var rows by mutableStateOf((30 downTo 1).map { "m$it" })
        var bottomInset by mutableStateOf(64.dp)
        lateinit var state: ChatListState

        rule.setContent {
            state = rememberChatListState()
            val current = rows
            ChatListEffects(state, current, ready = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = bottomInset),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    Box(Modifier.fillMaxWidth().height(72.dp).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()

        // Scroll up into history so the user is unpinned.
        rule.onNodeWithTag("list").performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        assertFalse("must be unpinned after scrolling up", state.followsEnd)

        val anchorId = pickVisibleMidAnchor(state)
        val baselineTop = anchorTopPx("row-$anchorId")

        // Simulate 6-line composer growth (+120dp bottom inset).
        rule.runOnIdle { bottomInset = 184.dp }
        settle()
        assertFalse("growing composer must not re-pin", state.followsEnd)
        val afterGrowTop = anchorTopPx("row-$anchorId")
        assertTrue(
            "composer growth shifted reading anchor $anchorId from $baselineTop to $afterGrowTop " +
                "(drift=${afterGrowTop - baselineTop}px, max=1px)",
            abs(afterGrowTop - baselineTop) <= 1f,
        )

        // Simulate post-send composer shrink (-120dp bottom inset) + new outbox row at index 0.
        rule.runOnIdle {
            bottomInset = 64.dp
            rows = listOf("outbox-1") + rows
        }
        settle()
        assertFalse("post-send shrink + outbox must stay unpinned", state.followsEnd)
        val afterShrinkTop = anchorTopPx("row-$anchorId")
        assertTrue(
            "post-send composer shrink shifted reading anchor $anchorId from $baselineTop to $afterShrinkTop " +
                "(drift=${afterShrinkTop - baselineTop}px, max=1px)",
            abs(afterShrinkTop - baselineTop) <= 1f,
        )
    }

    @Test fun nearBottomUnpinnedComposerShrinkDoesNotClampOrRepinToBottom() {
        var rows by mutableStateOf((30 downTo 1).map { "m$it" })
        var bottomInset by mutableStateOf(164.dp) // 6-line draft already open
        lateinit var state: ChatListState
        lateinit var scope: CoroutineScope

        rule.setContent {
            state = rememberChatListState()
            scope = rememberCoroutineScope()
            val current = rows
            ChatListEffects(state, current, ready = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = bottomInset),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    Box(Modifier.fillMaxWidth().height(72.dp).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()

        // Scroll up only ~40dp (near-bottom unpinned: well past 16dp leave threshold, still near newest edge).
        rule.onNodeWithTag("list").performTouchInput {
            swipeDown(startY = top + height * 0.45f, endY = top + height * 0.45f + 140f, durationMillis = 250)
        }
        settle()
        assertFalse("must be unpinned near bottom", state.followsEnd)
        val anchorId = pickVisibleMidAnchor(state)
        val baselineTop = anchorTopPx("row-$anchorId")

        // Send: composer shrinks by 100dp while outbox + status row appear at index 0.
        rule.runOnIdle {
            bottomInset = 64.dp
            rows = listOf("send-status", "outbox-1") + rows
        }
        settle()

        assertFalse("near-bottom post-send shrink must NEVER accidentally re-pin", state.followsEnd)
        val afterTop = anchorTopPx("row-$anchorId")
        assertTrue(
            "near-bottom shrink shifted anchor $anchorId from $baselineTop to $afterTop " +
                "(drift=${afterTop - baselineTop}px, max=1px)",
            abs(afterTop - baselineTop) <= 1f,
        )
    }

    @Test fun unpinnedStatusToggleAndOutboxEchoPreserveAnchorWithinOnePixel() {
        var rows by mutableStateOf((25 downTo 1).map { "m$it" })
        lateinit var state: ChatListState

        rule.setContent {
            state = rememberChatListState()
            val current = rows
            ChatListEffects(state, current, ready = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = 64.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    val h = when {
                        id == "send-status" -> 32.dp
                        id.startsWith("outbox-") -> 80.dp
                        else -> 72.dp
                    }
                    Box(Modifier.fillMaxWidth().height(h).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()

        rule.onNodeWithTag("list").performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        assertFalse(state.followsEnd)

        val anchorId = pickVisibleMidAnchor(state)
        val baselineTop = anchorTopPx("row-$anchorId")

        // Insert status row + outbox row at index 0.
        rule.runOnIdle { rows = listOf("send-status", "outbox-1") + rows }
        settle()
        assertFalse(state.followsEnd)
        assertTrue(
            "status+outbox insert drifted anchor (drift=${anchorTopPx("row-$anchorId") - baselineTop}px)",
            abs(anchorTopPx("row-$anchorId") - baselineTop) <= 1f,
        )

        // Remove outbox on echo + remove status row on completion.
        rule.runOnIdle { rows = rows.filterNot { it == "outbox-1" } }
        settle()
        rule.runOnIdle { rows = rows.filterNot { it == "send-status" } }
        settle()
        assertFalse(state.followsEnd)
        assertTrue(
            "status+outbox removal drifted anchor (drift=${anchorTopPx("row-$anchorId") - baselineTop}px)",
            abs(anchorTopPx("row-$anchorId") - baselineTop) <= 1f,
        )
    }

    @Test fun unpinnedHistoryPrependPreservesReadingAnchorWithinOnePixel() {
        var rows by mutableStateOf((30 downTo 11).map { "m$it" })
        lateinit var state: ChatListState

        rule.setContent {
            state = rememberChatListState()
            val current = rows
            ChatListEffects(state, current, ready = true, hasOlder = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = 64.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    Box(Modifier.fillMaxWidth().height(72.dp).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()

        rule.onNodeWithTag("list").performTouchInput {
            swipeDown(startY = top + height * 0.25f, endY = bottom - height * 0.15f, durationMillis = 300)
        }
        settle()
        assertFalse(state.followsEnd)

        val anchorId = pickVisibleMidAnchor(state)
        val baselineTop = anchorTopPx("row-$anchorId")

        // Prepend 10 older messages (in newest-first reversed list, older rows append at tail).
        rule.runOnIdle { rows = rows + (10 downTo 1).map { "m$it" } }
        settle()
        assertFalse("history prepend must stay unpinned", state.followsEnd)
        val afterTop = anchorTopPx("row-$anchorId")
        assertTrue(
            "history prepend shifted anchor $anchorId from $baselineTop to $afterTop (drift=${afterTop - baselineTop}px)",
            abs(afterTop - baselineTop) <= 1f,
        )
    }

    @Test fun pinnedStreamingAndStatusTransitionsKeepBottomAnchoredWithZeroOscillation() {
        var rows by mutableStateOf((20 downTo 1).map { "m$it" })
        var streamingHeightDp by mutableIntStateOf(64)
        var showStatus by mutableStateOf(false)
        lateinit var state: ChatListState

        rule.setContent {
            state = rememberChatListState()
            val current = if (showStatus) listOf("send-status") + rows else rows
            ChatListEffects(state, current, ready = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = 64.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    val h = when (id) {
                        "send-status" -> 28.dp
                        "reply-live" -> streamingHeightDp.dp
                        else -> 72.dp
                    }
                    Box(Modifier.fillMaxWidth().height(h).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()
        assertTrue(state.followsEnd)

        // New user message + streaming reply + status row + repeated streaming height deltas.
        rule.runOnIdle {
            showStatus = true
            rows = listOf("reply-live", "user-21") + rows
        }
        settle()
        for (h in listOf(96, 144, 210, 320, 440)) {
            rule.runOnIdle { streamingHeightDp = h }
            settle()
            assertTrue("must stay pinned while streaming (h=$h)", state.followsEnd)
            assertEquals("index 0 must stay anchored at bottom (h=$h)", 0, state.list.firstVisibleItemIndex)
            assertEquals("offset must stay 0 at bottom (h=$h)", 0, state.list.firstVisibleItemScrollOffset)
            assertTrue("visible items must never be blank (h=$h)", state.list.layoutInfo.visibleItemsInfo.isNotEmpty())
        }

        // Status row disappears at completion.
        rule.runOnIdle { showStatus = false }
        settle()
        assertTrue("must stay pinned after status removal", state.followsEnd)
        assertEquals(0, state.list.firstVisibleItemIndex)
        assertEquals(0, state.list.firstVisibleItemScrollOffset)
        assertEquals("reply-live", state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.index == 0 }?.key)
    }

    @Test fun stableItemKeysProduceZeroUnexpectedRemountsAcrossStreamingStatusAndHistoryPrepend() {
        var rows by mutableStateOf((25 downTo 11).map { "m$it" })
        var liveHeightDp by mutableIntStateOf(64)
        var showStatus by mutableStateOf(false)
        val mounts = mutableMapOf<String, Int>()
        val disposes = mutableMapOf<String, Int>()
        lateinit var state: ChatListState

        rule.setContent {
            state = rememberChatListState()
            val current = if (showStatus) listOf("send-status") + rows else rows
            ChatListEffects(state, current, ready = true, hasOlder = true, onFreeze = {}, onFollow = {}, loadOlder = {})
            ChatList(
                state = state,
                modifier = Modifier.width(360.dp).height(640.dp).testTag("list"),
                contentPadding = PaddingValues(top = 12.dp, bottom = 64.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(current, key = { it }) { id ->
                    DisposableEffect(id) {
                        mounts[id] = (mounts[id] ?: 0) + 1
                        onDispose { disposes[id] = (disposes[id] ?: 0) + 1 }
                    }
                    val h = when (id) {
                        "send-status" -> 28.dp
                        "m25" -> liveHeightDp.dp
                        else -> 68.dp
                    }
                    Box(Modifier.fillMaxWidth().height(h).testTag("row-$id")) { Text(id) }
                }
            }
        }
        settle()

        // Scroll up slightly so history rows m20..m23 stay visible throughout.
        rule.onNodeWithTag("list").performTouchInput {
            swipeDown(startY = top + height * 0.30f, endY = top + height * 0.65f, durationMillis = 250)
        }
        settle()
        assertFalse(state.followsEnd)

        val tracked = state.list.layoutInfo.visibleItemsInfo
            .mapNotNull { it.key as? String }
            .filter { it.startsWith("m") }
        assertTrue("must track visible history items", tracked.size >= 3)
        val baselineMounts = tracked.associateWith { mounts[it] ?: 0 }
        val baselineDisposes = tracked.associateWith { disposes[it] ?: 0 }

        // 1. Streaming height growth on m25 + status row mount/unmount.
        rule.runOnIdle { showStatus = true; liveHeightDp = 120 }
        settle()
        rule.runOnIdle { liveHeightDp = 180 }
        settle()
        rule.runOnIdle { showStatus = false }
        settle()

        // 2. Outbox insert + removal at index 0.
        rule.runOnIdle { rows = listOf("outbox-99") + rows }
        settle()
        rule.runOnIdle { rows = rows.filterNot { it == "outbox-99" } }
        settle()

        // 3. Prepend older history page.
        rule.runOnIdle { rows = rows + (10 downTo 1).map { "m$it" } }
        settle()

        for (id in tracked) {
            assertEquals("item $id must not remount across updates", baselineMounts[id], mounts[id] ?: 0)
            assertEquals("item $id must not dispose across updates", baselineDisposes[id], disposes[id] ?: 0)
        }
    }
}
