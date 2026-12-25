package persona.core.chatlist

/** Items must belong to one verified, continuous window, ordered oldest to newest. */
class ChatListWindow<T>(
    private val id: (T) -> String,
    private val order: Comparator<T>,
    private val countsAsUnread: (T) -> Boolean,
) {
    private class CountCache<T>(
        val live: List<T>,
        val size: Int,
        val last: T?,
        val max: T?,
        val unread: List<T>?,
    )

    private class FrozenState<T>(
        private val initial: List<T>,
        @Volatile var history: String? = null,
        private val explicitBoundary: T? = null,
    ) {
        private val mergeLock = Any()
        private var snapshot: LinkedHashMap<String, T>? = null
        private var lastLive: List<T>? = null
        private var lastLiveSize = -1
        @Volatile private var cachedSorted: List<T>? = null

        @Volatile private var boundaryComputed = false
        @Volatile private var boundaryValue: T? = null
        @Volatile var heldCount: Int? = null
        @Volatile private var countCache: CountCache<T>? = null

        fun boundary(order: Comparator<T>): T? {
            if (!boundaryComputed) {
                val initialMax = initial.maxWithOrNull(order)
                val computed = when {
                    initialMax == null -> explicitBoundary
                    explicitBoundary == null -> initialMax
                    order.compare(initialMax, explicitBoundary) >= 0 -> initialMax
                    else -> explicitBoundary
                }
                boundaryValue = computed
                boundaryComputed = true
            }
            return boundaryValue
        }

        fun currentItems(): List<T> = cachedSorted ?: initial

        private fun liveCache(live: List<T>, order: Comparator<T>): CountCache<T> {
            val size = live.size
            val last = live[size - 1]
            var cache = countCache
            if (cache == null || cache.live !== live || cache.size != size || cache.last !== last) {
                val max = live.maxWithOrNull(order)
                cache = CountCache(live, size, last, max, unread = null)
                countCache = cache
            }
            return cache
        }

        fun hasWithheld(live: List<T>, order: Comparator<T>): Boolean {
            if (live.isEmpty()) return false
            val max = liveCache(live, order).max ?: return false
            val end = boundary(order) ?: return true
            return order.compare(max, end) > 0
        }

        fun items(live: List<T>, id: (T) -> String, order: Comparator<T>): List<T> = synchronized(mergeLock) {
            val size = live.size
            val existing = cachedSorted
            if (lastLive === live && lastLiveSize == size && existing != null) return existing
            var map = snapshot
            var changed = false
            if (map == null) {
                map = initial.associateByTo(LinkedHashMap(initial.size), id)
                snapshot = map
                changed = true
            }
            val end = boundary(order)
            if (end != null) {
                for (item in live) {
                    if (order.compare(item, end) <= 0 && map.putIfAbsent(id(item), item) == null) {
                        changed = true
                    }
                }
            }
            val sorted = if (changed || existing == null) {
                map.values.sortedWith(order).also { cachedSorted = it }
            } else {
                existing
            }
            lastLive = live
            lastLiveSize = size
            sorted
        }

        fun newMessageCount(
            live: List<T>,
            below: T?,
            lastRead: T?,
            defer: Boolean,
            id: (T) -> String,
            order: Comparator<T>,
            countsAsUnread: (T) -> Boolean,
        ): Int {
            if (defer) {
                val held = heldCount
                if (held != null) return held
            }
            val anchor = below ?: boundary(order)
            val end = when {
                anchor == null -> lastRead
                lastRead == null -> anchor
                order.compare(anchor, lastRead) >= 0 -> anchor
                else -> lastRead
            } ?: return 0
            if (live.isEmpty()) return 0.also { heldCount = it }

            val size = live.size
            val last = live[size - 1]
            val cache = liveCache(live, order)
            val max = cache.max ?: return 0.also { heldCount = it }
            if (order.compare(max, end) <= 0) {
                return 0.also { heldCount = it }
            }

            var unread = cache.unread
            if (unread == null) {
                val seen = HashSet<String>(size)
                val collected = ArrayList<T>()
                for (item in live) {
                    if (seen.add(id(item)) && countsAsUnread(item)) {
                        collected += item
                    }
                }
                collected.sortWith(order)
                unread = collected
                countCache = CountCache(live, size, last, max, unread)
            }

            var low = 0
            var high = unread.size
            while (low < high) {
                val mid = (low + high) ushr 1
                if (order.compare(unread[mid], end) <= 0) low = mid + 1 else high = mid
            }
            return (unread.size - low).also { heldCount = it }
        }
    }

    private val stateLock = Any()
    @Volatile private var frozenState: FrozenState<T>? = null

    val isFrozen: Boolean get() = frozenState != null

    private fun historyRotated(previous: String?, current: String?): Boolean =
        previous != null && current != null && previous != current

    /**
     * Returns the active frozen state aligned to [history]. If [history] belongs to a new epoch, the frozen
     * window re-anchors directly to [live] without union-merging pre-rotation items. Never acquires merge locks.
     */
    private fun syncFrozen(live: List<T>, history: String?): FrozenState<T>? {
        val current = frozenState ?: return null
        if (history == null) return current
        val currentHistory = current.history
        if (currentHistory == history) return current
        if (currentHistory == null) {
            current.history = history
            return current
        }
        return synchronized(stateLock) {
            val latest = frozenState ?: return@synchronized null
            val latestHistory = latest.history
            when {
                latestHistory == history -> latest
                latestHistory == null -> {
                    latest.history = history
                    latest
                }
                else -> FrozenState(live.toList(), history = history).also { frozenState = it }
            }
        }
    }

    fun freeze(items: List<T>, history: String? = null) {
        val current = frozenState
        if (current != null && !historyRotated(current.history, history)) {
            if (current.history == null && history != null) current.history = history
            return
        }
        synchronized(stateLock) {
            val latest = frozenState
            if (latest != null && !historyRotated(latest.history, history)) {
                if (latest.history == null && history != null) latest.history = history
                return
            }
            frozenState = FrozenState(items.toList(), history = history)
        }
    }

    fun follow() {
        if (frozenState == null) return
        synchronized(stateLock) {
            frozenState = null
        }
    }

    /** Whether [live] currently holds items newer than the frozen boundary. Never blocks on background [items]. */
    fun hasWithheld(live: List<T>, history: String? = null): Boolean {
        val current = syncFrozen(live, history) ?: return false
        return current.hasWithheld(live, order)
    }

    /**
     * Admit items in [live] past the current frozen boundary while keeping the window frozen so subsequent
     * arrivals stay withheld. Returns true if the boundary moved. Never blocks on background [items].
     */
    fun advance(live: List<T>, history: String? = null): Boolean {
        if (frozenState == null || live.isEmpty()) return false
        synchronized(stateLock) {
            val current = frozenState ?: return false
            if (historyRotated(current.history, history)) {
                frozenState = FrozenState(live.toList(), history = history)
                return true
            }
            if (current.history == null && history != null) {
                current.history = history
            }
            if (!current.hasWithheld(live, order)) return false
            val liveMax = live.maxWithOrNull(order) ?: return false
            val existing = current.currentItems()
            val merged = LinkedHashMap<String, T>(existing.size + live.size)
            for (item in existing) {
                merged.putIfAbsent(id(item), item)
            }
            for (item in live) {
                merged.putIfAbsent(id(item), item)
            }
            frozenState = FrozenState(merged.values.toList(), history = history ?: current.history, explicitBoundary = liveMax)
            return true
        }
    }

    /** Preserve frozen values while admitting older pages and holes anywhere before the boundary. */
    fun items(live: List<T>, history: String? = null): List<T> {
        val current = syncFrozen(live, history) ?: return live
        return current.items(live, id, order)
    }

    /**
     * A measured visible boundary also counts messages already loaded below the current viewport. While [defer] holds,
     * keep the last count: streaming deltas must not rescan the transcript on the main thread. The next settled call,
     * or [follow], restores the exact count under the original rule.
     */
    fun newMessageCount(
        live: List<T>,
        below: T? = null,
        lastRead: T? = null,
        defer: Boolean = false,
        history: String? = null,
    ): Int {
        val current = syncFrozen(live, history) ?: return 0
        return current.newMessageCount(live, below, lastRead, defer, id, order, countsAsUnread)
    }
}

data class ChatReadingKey(val scope: String, val conversation: String)

data class ChatReadingPosition(
    val rowId: String? = null,
    val offsetPx: Int = 0,
    val followsEnd: Boolean = true,
    val expanded: Set<String> = emptySet(),
)

/** Supply a scope-owned cache with ordered durable writes; these calls must not block the UI thread. */
interface ChatAnchorStore {
    fun read(key: ChatReadingKey): ChatReadingPosition?
    fun write(key: ChatReadingKey, position: ChatReadingPosition)
}

data class ChatListEntry(val rowId: String, val lastLineAtTop: Boolean = false, val offsetPx: Int = 0, val alignTop: Boolean = false)

internal const val LEAVE_BOTTOM_THRESHOLD_DP = 16f
internal const val RETURN_BOTTOM_TOLERANCE_DP = 4f

/** Whether the reverse-layout list has moved far enough from the newest edge to stop following. */
internal fun hasLeftBottom(
    firstVisibleItemIndex: Int,
    firstVisibleItemScrollOffset: Int,
    canScrollBackward: Boolean,
    leaveThresholdPx: Int,
): Boolean = canScrollBackward && (firstVisibleItemIndex > 0 || firstVisibleItemScrollOffset > leaveThresholdPx)

/** Whether the reverse-layout list has moved further toward older history than [anchorIndex]/[anchorOffset]. */
internal fun movedAwayFromBottom(
    firstVisibleItemIndex: Int,
    firstVisibleItemScrollOffset: Int,
    anchorIndex: Int,
    anchorOffset: Int,
): Boolean = firstVisibleItemIndex > anchorIndex ||
    (firstVisibleItemIndex == anchorIndex && firstVisibleItemScrollOffset > anchorOffset)

/** Whether the reverse-layout list has moved closer to the newest edge than [anchorIndex]/[anchorOffset]. */
internal fun movedTowardBottom(
    firstVisibleItemIndex: Int,
    firstVisibleItemScrollOffset: Int,
    anchorIndex: Int,
    anchorOffset: Int,
): Boolean = firstVisibleItemIndex < anchorIndex ||
    (firstVisibleItemIndex == anchorIndex && firstVisibleItemScrollOffset < anchorOffset)

/** Whether the reverse-layout list is settled at (or within small tolerance of) the newest edge. */
internal fun isAtBottom(
    firstVisibleItemIndex: Int,
    firstVisibleItemScrollOffset: Int,
    canScrollBackward: Boolean,
    returnTolerancePx: Int,
): Boolean = !canScrollBackward || (firstVisibleItemIndex == 0 && firstVisibleItemScrollOffset <= returnTolerancePx)

internal fun shouldPrefetch(dragged: Boolean, hasOlder: Boolean, loading: Boolean, lastVisible: Int, rows: Int, distance: Int): Boolean =
    dragged && hasOlder && !loading && rows > 0 && lastVisible >= (rows - 1 - distance).coerceAtLeast(0)

/**
 * Reverse layout coordinates grow from the latest end towards history. [topPadding] is the list's content padding at
 * the top (the bar the page floats over it): the last line goes right under it, not behind it.
 */
internal fun lastLineScrollOffset(viewportEnd: Int, lastLineExtent: Int, topPadding: Int = 0): Int =
    -(viewportEnd - topPadding - lastLineExtent).coerceAtLeast(0)
