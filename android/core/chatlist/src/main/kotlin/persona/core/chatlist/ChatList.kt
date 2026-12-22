package persona.core.chatlist

import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.interaction.DragInteraction
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.layout.positionInRoot
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.currentStateAsState
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.debounce
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import kotlin.math.abs
import kotlin.math.roundToInt

private const val REVEAL_COMMIT_TIMEOUT_MS = 300L

private data class ScrollEdgeSnapshot(
    val index: Int,
    val offset: Int,
    val firstVisibleKey: Any?,
    val newestKey: String?,
    val canScrollBackward: Boolean,
    val scrolling: Boolean,
    val revealing: Boolean,
)

private data class UnpinnedAnchorLock(
    /** Visible rows in newest-to-oldest order: (key, sizePx, screenTopPx). */
    val rows: List<Triple<Any, Int, Int>>,
    val baseNewestEdgePx: Int,
    val epoch: Int,
)

private data class UnpinnedLayoutFrame(
    val baseNewestEdgePx: Int,
    val actualNewestEdgePx: Int,
    val visibleItems: List<Triple<Any, Int, Int>>, // (key, offset, size)
    val followsEnd: Boolean,
    val restored: Boolean,
    val programmatic: Boolean,
    val scrolling: Boolean,
    val expanding: Boolean,
    val revealing: Boolean,
    val epoch: Int,
)

@Stable
class ChatListState internal constructor(
    val list: LazyListState,
    internal val readingKey: ChatReadingKey?,
    internal val store: ChatAnchorStore?,
    initial: ChatReadingPosition,
) {
    /**
     * A fold opened from the list. [rowId] is the header the user tapped, [offsetPx] its distance from the newest
     * edge (the reversed list's item offset), and [sizePx] its measured height. While it is set, new rows below the
     * header must not move it: [ChatListEffects] puts the item back until the rows that arrive with the fold settle.
     * [riseToTop] is set when the tap happened while following the newest end: there the header may rise to the top
     * edge, showing what opened under it, but no further.
     */
    internal data class ExpansionAnchor(
        val rowId: String,
        val offsetPx: Int,
        val sizePx: Int,
        val epoch: Int,
        val riseToTop: Boolean,
    )

    /**
     * A frozen-boundary reveal waiting for newly admitted rows to lay out without shifting the reading position.
     * [visibleAnchors] stores visible rows from bottom to top as `(key, offsetPx)` pairs so even if a transient
     * footer row at index 0 disappears during reveal, the newest surviving transcript row stays pinned in place.
     */
    internal data class RevealAnchor(
        val visibleAnchors: List<Pair<String, Int>>,
        val previousRowIds: List<String>,
        val epoch: Int,
    )

    /** The reading anchor. Scrolling writes a new offset into it every frame: composition reads [expanded] and [followsEnd]. */
    var position by mutableStateOf(initial)
        internal set
    // Derived, so a reader is invalidated only when the value changes, not by every offset written while scrolling (#4039).
    private val followsEndState = derivedStateOf { position.followsEnd }
    private val expandedState = derivedStateOf { position.expanded }
    val followsEnd: Boolean get() = followsEndState.value
    /** The open work groups. */
    val expanded: Set<String> get() = expandedState.value
    var restored by mutableStateOf(false)
        internal set
    var programmaticScroll by mutableStateOf(false)
        internal set
    internal var dragged by mutableStateOf(false)
    internal var epoch by mutableIntStateOf(0)
    internal var latestRequest by mutableIntStateOf(0)
    internal var expansionAnchor by mutableStateOf<ExpansionAnchor?>(null)
        private set
    internal var expansionLoading by mutableStateOf(false)
        private set
    internal var revealAnchor by mutableStateOf<RevealAnchor?>(null)
        private set
    internal var revealApplied by mutableStateOf(false)
        private set
    /** Measured bottom edge of the [ChatList] container in root coordinates, used to keep unpinned reading anchors stationary across footer/inset changes. */
    internal var listBottomInRootPx by mutableIntStateOf(-1)
    /** External bottom content padding passed to [ChatList] before any temporary unpinned bottom cushion is added. */
    internal var baseBottomPaddingPx by mutableIntStateOf(-1)
    /** Temporary bottom padding cushion that absorbs unconsumed post-send composer shrink when unpinned near bottom, preventing shrink-clamp jumps. */
    internal var unpinnedBottomCushionPx by mutableIntStateOf(0)
    /** A tapped fold is still being held in place. */
    val expanding: Boolean get() = expansionAnchor != null
    internal var rowIds: List<String> = emptyList()
        set(value) { if (value !== field) { field = value; rowIdSet = null } }
    /** [rowIds] as a set, built once per list: [capture] runs every frame of a scroll. */
    private var rowIdSet: Set<String>? = null
    internal val lastLineExtents = mutableMapOf<String, Int>()

    fun setExpanded(ids: Set<String>) { position = position.copy(expanded = ids) }
    fun reportLastLine(rowId: String, extentPx: Int) { lastLineExtents[rowId] = extentPx }

    /**
     * Hold [rowId]'s header where it is before opening or closing its fold. The tap stops following the newest end, as
     * a drag does, and bumps [epoch] so an in-flight restore cannot pull the list away. [riseToTop] lets an opening at
     * the newest end use the room to the top edge instead of holding the header near the composer. Returns false when
     * the row is not on screen or the list is still being placed; the fold then changes as before.
     */
    fun beginToggle(rowId: String, riseToTop: Boolean = position.followsEnd): Boolean {
        if (!restored || programmaticScroll) return false
        val info = list.layoutInfo.visibleItemsInfo.firstOrNull { it.key == rowId } ?: return false
        capture()
        epoch++
        dragged = false
        restored = true
        position = position.copy(followsEnd = false)
        clearReveal()
        expansionAnchor = ExpansionAnchor(rowId, info.offset, info.size, epoch, riseToTop)
        expansionLoading = false
        return true
    }

    internal fun beginReveal(visibleAnchors: List<Pair<String, Int>>, previousRowIds: List<String>) {
        revealAnchor = RevealAnchor(visibleAnchors, previousRowIds, epoch)
        revealApplied = false
    }

    internal fun markRevealApplied() {
        revealApplied = true
    }

    internal fun clearReveal() {
        revealAnchor = null
        revealApplied = false
    }

    /** What the opened fold is still fetching (a hub fold, another row's content): keep watching until it arrives. */
    fun noteExpansionLoading(loading: Boolean) {
        if (expansionAnchor != null) expansionLoading = loading
    }

    /** The tap opened nothing (or another toggle replaced it): stop holding the previous header. */
    fun endExpansion() {
        if (expansionAnchor == null) return
        expansionAnchor = null
        expansionLoading = false
        capture()
    }

    /** Explicit navigation invalidates any pending entry correction. */
    fun returnToLatest() {
        epoch++
        clearReveal()
        unpinnedBottomCushionPx = 0
        restored = true
        position = position.copy(rowId = null, offsetPx = 0, followsEnd = true)
        latestRequest++
    }

    internal fun capture() {
        if (!restored || programmaticScroll) return
        val rows = rowIdSet ?: rowIds.toHashSet().also { rowIdSet = it }
        val top = list.layoutInfo.visibleItemsInfo.filter { it.key in rows }.maxByOrNull { it.index }
        position = position.copy(rowId = top?.key as? String ?: position.rowId,
            offsetPx = top?.let { -it.offset } ?: position.offsetPx)
    }

    internal fun persist() {
        if (!restored) return
        capture()
        readingKey?.let { store?.write(it, position) }
    }
}

@Composable
fun rememberChatListState(readingKey: ChatReadingKey? = null, store: ChatAnchorStore? = null): ChatListState {
    val list = rememberLazyListState()
    return rememberSaveable(readingKey, store, saver = listSaver<ChatListState, Any>(
        save = { listOf(it.position.rowId.orEmpty(), it.position.offsetPx, it.followsEnd, ArrayList(it.position.expanded)) },
        restore = { saved ->
            @Suppress("UNCHECKED_CAST")
            ChatListState(list, readingKey, store, ChatReadingPosition((saved[0] as String).ifEmpty { null },
                saved[1] as Int, saved[2] as Boolean, (saved[3] as List<String>).toSet()))
        },
    )) { ChatListState(list, readingKey, store, readingKey?.let { store?.read(it) } ?: ChatReadingPosition()) }
}

/** Bind row keys in newest-first order, including local pending rows but excluding paging controls. */
@OptIn(FlowPreview::class)
@Composable
fun ChatListEffects(
    state: ChatListState,
    rowIds: List<String>,
    ready: Boolean,
    entry: ChatListEntry? = null,
    hasOlder: Boolean = false,
    loadingOlder: Boolean = false,
    prefetchRows: Int = 5,
    onFreeze: () -> Unit,
    onFollow: () -> Unit,
    loadOlder: suspend () -> Unit,
    canFollowEnd: Boolean = true,
    /** Previously persisted message keys mapped to stable presentation slots. */
    rowAliases: Map<String, String> = emptyMap(),
    /** Whether newer rows are currently withheld past the frozen boundary. */
    hasWithheld: Boolean = false,
    /** Admit withheld rows into the frozen window without resuming auto-follow. */
    onRevealWithheld: (() -> Unit)? = null,
) {
    val latestRows by rememberUpdatedState(rowIds)
    val latestRowAliases by rememberUpdatedState(rowAliases)
    val freeze by rememberUpdatedState(onFreeze)
    val follow by rememberUpdatedState(onFollow)
    val load by rememberUpdatedState(loadOlder)
    val older by rememberUpdatedState(hasOlder)
    val loading by rememberUpdatedState(loadingOlder)
    val atLatest by rememberUpdatedState(canFollowEnd)
    val withheld by rememberUpdatedState(hasWithheld)
    val revealWithheld by rememberUpdatedState(onRevealWithheld)
    val focusManager by rememberUpdatedState(LocalFocusManager.current)
    val keyboard by rememberUpdatedState(LocalSoftwareKeyboardController.current)
    val density = LocalDensity.current.density
    val leaveThreshold by rememberUpdatedState((LEAVE_BOTTOM_THRESHOLD_DP * density).roundToInt())
    val returnTolerance by rememberUpdatedState((RETURN_BOTTOM_TOLERANCE_DP * density).roundToInt())
    SideEffect { state.rowIds = rowIds }
    val owner = LocalLifecycleOwner.current
    val lifecycle by owner.lifecycle.currentStateAsState()
    val foreground = lifecycle == Lifecycle.State.RESUMED
    DisposableEffect(state, owner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_PAUSE || event == Lifecycle.Event.ON_STOP) {
                state.epoch++
                if (state.programmaticScroll) state.restored = true
                state.persist()
            }
        }
        owner.lifecycle.addObserver(observer)
        onDispose { owner.lifecycle.removeObserver(observer); state.epoch++; state.persist() }
    }
    LaunchedEffect(state) {
        val activeDrags = mutableSetOf<DragInteraction.Start>()
        var userScrollPending = false
        var settleAfterStop: Job? = null
        var handledLatestRequest = state.latestRequest

        fun scrollEdge(): ScrollEdgeSnapshot {
            val index = state.list.firstVisibleItemIndex
            return ScrollEdgeSnapshot(
                index = index,
                offset = state.list.firstVisibleItemScrollOffset,
                firstVisibleKey = state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.index == index }?.key,
                newestKey = latestRows.firstOrNull(),
                canScrollBackward = state.list.canScrollBackward,
                scrolling = state.list.isScrollInProgress,
                revealing = state.revealAnchor != null,
            )
        }
        var anchor = scrollEdge()
        var previousEdge = anchor

        fun captureVisibleAnchors(): List<Pair<String, Int>> {
            val visible = state.list.layoutInfo.visibleItemsInfo
                .sortedBy { it.index }
                .mapNotNull { info -> (info.key as? String)?.let { it to info.offset } }
            if (visible.isNotEmpty()) return visible
            return latestRows.firstOrNull()?.let { listOf(it to -state.list.firstVisibleItemScrollOffset) } ?: emptyList()
        }

        fun triggerReveal(): Boolean {
            val callback = revealWithheld ?: return false
            if (!withheld || !state.restored || state.followsEnd || !state.dragged || state.programmaticScroll) return false
            if (state.revealAnchor != null) return false
            val anchors = captureVisibleAnchors()
            if (anchors.isEmpty()) return false
            state.beginReveal(anchors, latestRows)
            callback()
            return true
        }

        fun reconcileFollow(edge: ScrollEdgeSnapshot = scrollEdge()) {
            val dragging = activeDrags.isNotEmpty()
            val priorEdge = previousEdge
            previousEdge = edge

            if (state.latestRequest != handledLatestRequest) {
                handledLatestRequest = state.latestRequest
                userScrollPending = false
                anchor = edge
            }
            if (state.programmaticScroll) {
                if (!dragging) userScrollPending = false
                anchor = edge
                return
            }

            val newestChanged = edge.newestKey != anchor.newestKey
            val leftBottom = hasLeftBottom(edge.index, edge.offset, edge.canScrollBackward, leaveThreshold)
            val followingGesture = (dragging || userScrollPending) && state.followsEnd
            val rebasedIndex = if (followingGesture && leftBottom) {
                // LazyColumn retains the old key when new rows are prepended. Its index can grow with no drag.
                state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.key == anchor.firstVisibleKey }?.index
            } else null
            if (followingGesture && leftBottom) {
                val movedAway = when {
                    rebasedIndex != null -> {
                        val offset = if (anchor.index == 0 && rebasedIndex > 0) maxOf(anchor.offset, leaveThreshold) else anchor.offset
                        movedAwayFromBottom(edge.index, edge.offset, rebasedIndex, offset)
                    }
                    !newestChanged -> movedAwayFromBottom(edge.index, edge.offset, anchor.index, anchor.offset)
                    else -> {
                        // A fling can carry the anchor offscreen. Compare the keys' order, since some rendered
                        // rows are absent from rowIds and its indexes then differ from the layout indexes.
                        val rows = latestRows
                        val anchorRank = (anchor.firstVisibleKey as? String)?.let(rows::indexOf) ?: -1
                        val currentRank = (edge.firstVisibleKey as? String)?.let(rows::indexOf) ?: -1
                        anchorRank >= 0 && currentRank > anchorRank
                    }
                }
                if (movedAway) {
                    if (state.position.followsEnd) state.position = state.position.copy(followsEnd = false)
                    freeze()
                }
            }

            // While dragging down toward the frozen boundary with withheld messages, admit them ahead of the wall
            // so the same drag glides past the old boundary row into the first new message without jumping.
            val approachingFrozenBoundary = dragging && !state.followsEnd && withheld && revealWithheld != null &&
                state.revealAnchor == null && state.restored && state.dragged &&
                edge.index == 0 && edge.offset <= leaveThreshold &&
                movedTowardBottom(edge.index, edge.offset, priorEdge.index, priorEdge.offset)
            if (approachingFrozenBoundary) {
                triggerReveal()
            }

            if (!dragging && !edge.scrolling && settleAfterStop == null) {
                val settledAtBottom = isAtBottom(edge.index, edge.offset, edge.canScrollBackward, returnTolerance)
                val missedFollow = state.followsEnd && userScrollPending && newestChanged && !settledAtBottom &&
                    rebasedIndex == edge.index && edge.offset == anchor.offset
                if (!state.followsEnd && settledAtBottom && withheld && revealWithheld != null &&
                    state.dragged && state.restored) {
                    triggerReveal()
                } else if (atLatest && !withheld && state.revealAnchor == null && state.dragged && state.restored &&
                    (missedFollow || (!state.followsEnd && settledAtBottom && (userScrollPending || priorEdge.revealing)))) {
                    state.returnToLatest()
                    handledLatestRequest = state.latestRequest
                }
                userScrollPending = false
                anchor = edge
            }
        }

        launch {
            state.list.interactionSource.interactions.collect { interaction ->
                when (interaction) {
                    is DragInteraction.Start -> {
                        // As on iOS (`ChatView`'s `.interacting` scroll phase): a real drag on the conversation puts the keyboard
                        // away and takes the focus from whatever field has it, a request card's too. Only a finger past the touch
                        // slop starts a DragInteraction: a tap and a scroll the app starts (following the newest message, a jump)
                        // do not, and they leave the keyboard up (#4210).
                        focusManager.clearFocus()
                        keyboard?.hide()
                        settleAfterStop?.cancel()
                        settleAfterStop = null
                        activeDrags += interaction
                        userScrollPending = true
                        if (!state.restored || state.programmaticScroll) state.epoch++
                        if (!state.dragged) state.dragged = true
                        if (!state.restored) state.restored = true
                        reconcileFollow()
                    }
                    is DragInteraction.Stop -> {
                        activeDrags -= interaction.start
                        if (activeDrags.isEmpty() && userScrollPending) {
                            // Compose emits Stop before starting the fling in a separate coroutine.
                            settleAfterStop?.cancel()
                            settleAfterStop = launch {
                                withFrameNanos { }
                                settleAfterStop = null
                                reconcileFollow()
                            }
                        }
                        reconcileFollow()
                    }
                    is DragInteraction.Cancel -> {
                        activeDrags -= interaction.start
                        reconcileFollow()
                    }
                }
            }
        }

        launch {
            snapshotFlow { scrollEdge() }.collect { edge ->
                state.capture()
                reconcileFollow(edge)
            }
        }

        launch {
            holdUnpinnedAnchor(
                state = state,
                activeDrags = activeDrags,
                onSettled = {
                    anchor = scrollEdge()
                    previousEdge = anchor
                    state.capture()
                },
            )
        }
    }
    LaunchedEffect(state, ready, rowIds, rowAliases, foreground, state.epoch) {
        if (!foreground || !ready || state.restored || state.dragged) return@LaunchedEffect
        if (rowIds.isEmpty()) { state.restored = true; return@LaunchedEffect }
        val saved = state.position
        val target = (entry ?: saved.rowId?.takeUnless { saved.followsEnd }?.let { ChatListEntry(it, offsetPx = saved.offsetPx) })
            ?.let { it.copy(rowId = rowAliases[it.rowId] ?: it.rowId) }
        val targetIndex = target?.let { rowIds.indexOf(it.rowId) } ?: -1
        state.programmaticScroll = true
        try {
            if (targetIndex >= 0 && target != null) {
                state.position = saved.copy(followsEnd = false)
                freeze()
                state.list.scrollToItem(targetIndex, if (target.lastLineAtTop) 0 else target.offsetPx)
                withFrameNanos { }
                // Instantiate at most once more if lazy measurement recycled the target row.
                if (state.list.layoutInfo.visibleItemsInfo.none { it.key == target.rowId }) {
                    state.list.scrollToItem(targetIndex)
                    withFrameNanos { }
                }
                val visible = state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.key == target.rowId }
                if (visible != null && !state.list.isScrollInProgress) {
                    val offset = when {
                        // In the reversed list the content padding after the items is the top one, under the top bar.
                        target.lastLineAtTop -> lastLineScrollOffset(state.list.layoutInfo.viewportEndOffset,
                            state.lastLineExtents[target.rowId] ?: 1, state.list.layoutInfo.afterContentPadding)
                        target.alignTop -> visible.size - state.list.layoutInfo.viewportEndOffset
                        else -> target.offsetPx
                    }
                    if (abs(visible.offset + offset) > 1) state.list.scrollToItem(targetIndex, offset)
                }
            } else {
                state.position = saved.copy(followsEnd = true)
                follow()
                state.list.scrollToItem(0)
            }
            state.restored = true
        } finally { state.programmaticScroll = false }
    }
    LaunchedEffect(state, state.expansionAnchor) {
        val anchor = state.expansionAnchor ?: return@LaunchedEffect
        state.programmaticScroll = true
        var settledFrames = 0
        try {
            while (true) {
                withFrameNanos { }
                if (state.expansionAnchor !== anchor || state.dragged || state.epoch != anchor.epoch) return@LaunchedEffect
                val index = state.rowIds.indexOf(anchor.rowId)
                if (index < 0) return@LaunchedEffect
                val layout = state.list.layoutInfo
                val visible = layout.visibleItemsInfo.firstOrNull { it.key == anchor.rowId }
                // The reversed list measures an item's offset from the newest edge: the same number scrollToItem takes.
                val topOffset = layout.viewportEndOffset - anchor.sizePx
                val target = if (anchor.riseToTop) topOffset else anchor.offsetPx
                val needs = visible == null || expansionNeedsScroll(visible.offset, target, anchor.riseToTop)
                if (needs) {
                    if (visible != null) {
                        val delta = visible.offset - target
                        if (abs(delta) > 1) state.list.scrollBy(delta.toFloat())
                    } else {
                        // It left the composed window (a whole fold laid out in one pass): put it at the newest edge
                        // first, then move it up by the offset it should have from that edge.
                        state.list.scrollToItem(index, 0)
                        withFrameNanos { }
                        val placed = state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.key == anchor.rowId }?.offset ?: 0
                        if (abs(placed - target) > 1) state.list.scrollBy((placed - target).toFloat())
                    }
                    settledFrames = 0
                } else if (state.expansionLoading) {
                    settledFrames = 0
                } else if (++settledFrames >= 3) {
                    return@LaunchedEffect
                }
            }
        } finally {
            state.programmaticScroll = false
            if (state.expansionAnchor === anchor) state.endExpansion()
        }
    }
    LaunchedEffect(state, state.revealAnchor) {
        val anchor = state.revealAnchor ?: return@LaunchedEffect
        try {
            val changed = withTimeoutOrNull(REVEAL_COMMIT_TIMEOUT_MS) {
                snapshotFlow { latestRows }.first { it != anchor.previousRowIds }
            } != null
            if (state.revealAnchor !== anchor || state.epoch != anchor.epoch || state.followsEnd) return@LaunchedEffect
            if (changed) {
                withFrameNanos { }
                if (state.revealAnchor !== anchor || state.epoch != anchor.epoch || state.followsEnd) return@LaunchedEffect
                if (!state.list.isScrollInProgress) {
                    val target = resolveRevealTarget(anchor, latestRows, latestRowAliases)
                    if (target != null) {
                        val (resolvedKey, targetIndex, anchorOffsetPx) = target
                        val visible = state.list.layoutInfo.visibleItemsInfo.firstOrNull { it.key == resolvedKey }
                        if (visible != null) {
                            val delta = visible.offset - anchorOffsetPx
                            if (abs(delta) > 1) {
                                state.programmaticScroll = true
                                try { state.list.scrollBy(delta.toFloat()) } finally { state.programmaticScroll = false }
                            }
                        } else {
                            state.programmaticScroll = true
                            try { state.list.scrollToItem(targetIndex, -anchorOffsetPx) } finally { state.programmaticScroll = false }
                        }
                    }
                }
            }
        } finally {
            if (state.revealAnchor === anchor) {
                state.clearReveal()
                state.capture()
            }
        }
    }
    LaunchedEffect(state, state.latestRequest) {
        if (state.latestRequest == 0) return@LaunchedEffect
        follow()
    }
    SideEffect(state, rowIds, rowAliases, foreground, state.followsEnd, state.restored, state.latestRequest, state.revealAnchor) {
        if (!foreground || !state.restored || rowIds.isEmpty()) return@SideEffect
        val revealAnchor = state.revealAnchor
        if (revealAnchor != null && !state.followsEnd) {
            if (revealAnchor.epoch == state.epoch && rowIds != revealAnchor.previousRowIds && !state.revealApplied) {
                val target = resolveRevealTarget(revealAnchor, rowIds, rowAliases)
                if (target != null) {
                    val (_, targetIndex, anchorOffsetPx) = target
                    val firstAnchorKey = revealAnchor.visibleAnchors.firstOrNull()?.first
                    val firstAnchorPreserved = firstAnchorKey != null && (rowAliases[firstAnchorKey] ?: firstAnchorKey) in rowIds
                    val targetScrollOffset = -anchorOffsetPx
                    if (!state.list.isScrollInProgress || !firstAnchorPreserved) {
                        if (state.list.firstVisibleItemIndex != targetIndex ||
                            state.list.firstVisibleItemScrollOffset != targetScrollOffset) {
                            state.list.requestScrollToItem(targetIndex, targetScrollOffset)
                        }
                    }
                    state.markRevealApplied()
                }
            }
            return@SideEffect
        }
        if (state.followsEnd && !state.list.isScrollInProgress) {
            // Apply the position with the new rows. LazyColumn would otherwise carry the old first key into
            // the next measure, which can place it above the newest row for a frame.
            state.list.requestScrollToItem(0)
        }
    }
    LaunchedEffect(state, hasOlder, loadingOlder, rowIds, foreground) {
        if (!foreground) return@LaunchedEffect
        snapshotFlow { state.dragged to (state.list.layoutInfo.visibleItemsInfo.maxOfOrNull { it.index } ?: -1) }
            .distinctUntilChanged().collect { (dragged, last) ->
                if (shouldPrefetch(dragged, older, loading, last, latestRows.size, prefetchRows)) load()
            }
    }
    LaunchedEffect(state) {
        snapshotFlow { state.position }.debounce(250).distinctUntilChanged().collect { state.persist() }
    }
}

/**
 * Keeps the visible reading anchor stationary on screen while idle and unpinned (`!state.followsEnd`).
 *
 * In `reverseLayout = true`, every visible row's screen Y is:
 * `screenTop(item) = (listBottomInRoot - beforeContentPadding) - offset - size`.
 * When the composer grows/shrinks, dynamic footer chrome changes the bottom inset, or a bottom-clipped row
 * below the reading anchor resizes (e.g. outbox settle), this compensates via `scrollBy(-drift)` and holds
 * any bottom-floor shrink-clamp shortfall in `unpinnedBottomCushionPx`.
 */
private suspend fun holdUnpinnedAnchor(
    state: ChatListState,
    activeDrags: Set<DragInteraction.Start>,
    onSettled: () -> Unit,
) {
    var locked: UnpinnedAnchorLock? = null

    fun belowSig(items: List<Triple<Any, Int, Int>>, anchorIndex: Int): Int {
        var h = 1
        for (i in 0 until anchorIndex) {
            val (k, _, sz) = items[i]
            h = 31 * h + k.hashCode()
            h = 31 * h + sz
        }
        return h
    }

    fun captureLock(frame: UnpinnedLayoutFrame): UnpinnedAnchorLock? {
        if (frame.visibleItems.isEmpty()) return null
        return UnpinnedAnchorLock(
            rows = frame.visibleItems.map { (key, offset, size) ->
                Triple(key, size, frame.actualNewestEdgePx - offset - size)
            },
            baseNewestEdgePx = frame.baseNewestEdgePx,
            epoch = frame.epoch,
        )
    }

    snapshotFlow {
        val layout = state.list.layoutInfo
        val height = layout.viewportSize.height
        if (height > 0) {
            val containerBottom = if (state.listBottomInRootPx >= 0) state.listBottomInRootPx else height
            val baseBottom = if (state.baseBottomPaddingPx >= 0) state.baseBottomPaddingPx else layout.beforeContentPadding
            UnpinnedLayoutFrame(
                baseNewestEdgePx = containerBottom - baseBottom,
                actualNewestEdgePx = containerBottom - layout.beforeContentPadding,
                visibleItems = layout.visibleItemsInfo.sortedBy { it.index }.map { Triple(it.key, it.offset, it.size) },
                followsEnd = state.followsEnd,
                restored = state.restored,
                programmatic = state.programmaticScroll,
                scrolling = state.list.isScrollInProgress,
                expanding = state.expansionAnchor != null,
                revealing = state.revealAnchor != null,
                epoch = state.epoch,
            )
        } else null
    }.distinctUntilChanged().collect { frame ->
        if (frame == null) return@collect
        if (frame.followsEnd) {
            locked = null
            if (state.unpinnedBottomCushionPx != 0) state.unpinnedBottomCushionPx = 0
            return@collect
        }
        if (!frame.restored || frame.programmatic || frame.scrolling ||
            frame.expanding || frame.revealing || activeDrags.isNotEmpty()
        ) {
            locked = null
            return@collect
        }
        val prev = locked
        if (prev == null || prev.epoch != frame.epoch) {
            locked = captureLock(frame)
            return@collect
        }
        val prevByKey = prev.rows.associateBy { it.first }
        var matchedIdx = -1
        var prevRow: Triple<Any, Int, Int>? = null
        for (i in frame.visibleItems.indices) {
            val (k, _, sz) = frame.visibleItems[i]
            val candidate = prevByKey[k]
            if (candidate != null && candidate.second == sz) {
                matchedIdx = i
                prevRow = candidate
                break
            }
        }
        if (matchedIdx < 0 || prevRow == null) {
            locked = captureLock(frame)
            return@collect
        }
        val (anchorKey, curOffset, curSize) = frame.visibleItems[matchedIdx]
        val prevAnchorIdx = prev.rows.indexOfFirst { it.first == anchorKey }
        val edgeChanged = frame.baseNewestEdgePx != prev.baseNewestEdgePx
        val belowChanged = prevAnchorIdx < 0 ||
            belowSig(frame.visibleItems, matchedIdx) != belowSig(prev.rows, prevAnchorIdx)
        if (!edgeChanged && !belowChanged) {
            locked = captureLock(frame)
            return@collect
        }
        val curScreenTop = frame.actualNewestEdgePx - curOffset - curSize
        val drift = curScreenTop - prevRow.third
        if (abs(drift) <= 1) {
            locked = captureLock(frame)
            return@collect
        }
        state.programmaticScroll = true
        try {
            if (drift < 0) {
                val release = minOf(state.unpinnedBottomCushionPx, -drift)
                if (release > 0) state.unpinnedBottomCushionPx -= release
                val remaining = drift + release
                if (abs(remaining) > 1) state.list.scrollBy(-remaining.toFloat())
            } else {
                val offsetBefore = curOffset
                val consumed = state.list.scrollBy(-drift.toFloat())
                val offsetAfter = state.list.layoutInfo.visibleItemsInfo
                    .firstOrNull { it.key == anchorKey }?.offset
                val actualIncrease = if (offsetAfter != null) {
                    offsetAfter - offsetBefore
                } else {
                    (-consumed).roundToInt()
                }
                val shortfall = (drift - actualIncrease).coerceAtLeast(0)
                if (shortfall > 1) state.unpinnedBottomCushionPx += shortfall
            }
        } finally {
            state.programmaticScroll = false
            onSettled()
            val latestLayout = state.list.layoutInfo
            val latestHeight = latestLayout.viewportSize.height
            val latestContainerBottom = if (state.listBottomInRootPx >= 0) state.listBottomInRootPx else latestHeight
            val latestActualEdge = latestContainerBottom - latestLayout.beforeContentPadding
            val latestVisible = latestLayout.visibleItemsInfo.sortedBy { it.index }
            locked = if (latestVisible.isNotEmpty()) {
                UnpinnedAnchorLock(
                    rows = latestVisible.map { info ->
                        val targetTop = if (info.key == anchorKey) prevRow.third
                            else latestActualEdge - info.offset - info.size
                        Triple(info.key, info.size, targetTop)
                    },
                    baseNewestEdgePx = frame.baseNewestEdgePx,
                    epoch = frame.epoch,
                )
            } else null
        }
    }
}

/** Whether a held fold header still has to move. A one-pixel rounding difference is settled, as the ordinary hold
 *  already treats it; a rise-to-top hold only ever moves the header up, never back down. */
internal fun expansionNeedsScroll(visibleOffset: Int, target: Int, riseToTop: Boolean): Boolean =
    if (riseToTop) visibleOffset - target > 1 else abs(visibleOffset - target) > 1

private fun resolveRevealTarget(
    anchor: ChatListState.RevealAnchor,
    rowIds: List<String>,
    rowAliases: Map<String, String>,
): Triple<String, Int, Int>? {
    for ((key, offsetPx) in anchor.visibleAnchors) {
        val resolved = rowAliases[key] ?: key
        val index = rowIds.indexOf(resolved)
        if (index >= 0) return Triple(resolved, index, offsetPx)
    }
    return null
}

@Composable
fun ChatList(
    state: ChatListState,
    modifier: Modifier = Modifier,
    contentPadding: PaddingValues = PaddingValues(12.dp),
    content: LazyListScope.() -> Unit,
) = ChatList(state, modifier, contentPadding, Arrangement.spacedBy(8.dp), content)

@Composable
fun ChatList(
    state: ChatListState,
    modifier: Modifier,
    contentPadding: PaddingValues,
    verticalArrangement: Arrangement.Vertical,
    content: LazyListScope.() -> Unit,
) {
    val density = LocalDensity.current
    val baseBottomPaddingPx = with(density) { contentPadding.calculateBottomPadding().roundToPx() }
    SideEffect { state.baseBottomPaddingPx = baseBottomPaddingPx }
    val cushionPx = state.unpinnedBottomCushionPx
    val effectivePadding = if (cushionPx > 0) {
        val layoutDirection = LocalLayoutDirection.current
        val cushionDp = with(density) { cushionPx.toDp() }
        PaddingValues(
            start = contentPadding.calculateStartPadding(layoutDirection),
            top = contentPadding.calculateTopPadding(),
            end = contentPadding.calculateEndPadding(layoutDirection),
            bottom = contentPadding.calculateBottomPadding() + cushionDp,
        )
    } else contentPadding
    LazyColumn(
        state = state.list,
        reverseLayout = true,
        modifier = modifier.onGloballyPositioned { coords ->
            state.listBottomInRootPx = (coords.positionInRoot().y + coords.size.height).roundToInt()
        },
        contentPadding = effectivePadding,
        verticalArrangement = verticalArrangement,
        content = content,
    )
}
