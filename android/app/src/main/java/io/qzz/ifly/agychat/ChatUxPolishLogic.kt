package io.qzz.ifly.agychat

import java.util.Locale
import kotlin.math.abs

/**
 * Pure-JVM logic helpers for REQ-3e11-538 UX polish batch:
 * 1. Configurable top role filter bar (default hidden + ghost filter reset)
 * 2. Real-time 5-state "@" mention badge tokens + idle-first ordering + 2s freshness
 * 3. Single-Back dismissal chain tracker for "更多" menu sheets
 * 4. Top-edge / short-list downward pull-to-load-older gesture detector (P1-ANDROID-LOADMORE-SCROLL)
 */
object RoleFilterVisibilityLogic {
    const val PREF_KEY_SHOW_ROLE_FILTER_BAR = "show_role_filter_bar"
    const val DEFAULT_SHOW_ROLE_FILTER_BAR = false

    /**
     * When the top role filter bar is disabled, any active role filter key MUST be cleared
     * immediately so the session list is never stuck on an invisible ("ghost") role filter.
     */
    fun resolveEffectiveRoleFilterKey(showRoleFilterBar: Boolean, currentSelectedKey: String): String {
        return if (showRoleFilterBar) currentSelectedKey else ""
    }

    /**
     * Returns true only when the user explicitly enabled the top role filter bar and at least one
     * role entry exists in the current payload.
     */
    fun shouldShowRoleFilterBar(showRoleFilterBar: Boolean, entriesCount: Int): Boolean {
        return showRoleFilterBar && entriesCount > 0
    }
}

data class MentionStateVisualSpec(
    val stateKey: String,
    val label: String,
    val fgHex: String,
    val bgHex: String,
    val dotHex: String
)

object MentionStateHelper {
    const val STATE_IDLE = "idle"
    const val STATE_RUNNING = "running"
    const val STATE_WAITING = "waiting"
    const val STATE_NEEDS_REVIEW = "needs_review"
    const val STATE_ERROR = "error"

    /** Mention freshness cache TTL (2s) so "@" picker & inline suggestions reflect live agent state. */
    const val MENTION_FRESHNESS_TTL_MS = 2_000L

    /**
     * Normalizes raw backend `run_state` (and optional cross-host `busy` flag) into the canonical
     * 5-state vocabulary shared across home cards and "@" mention entries.
     */
    fun normalizeStateKey(runState: String, busy: Boolean = false): String {
        if (busy) return STATE_RUNNING
        return when (runState.trim().lowercase(Locale.ROOT)) {
            STATE_RUNNING -> STATE_RUNNING
            STATE_WAITING -> STATE_WAITING
            STATE_NEEDS_REVIEW -> STATE_NEEDS_REVIEW
            STATE_ERROR -> STATE_ERROR
            else -> STATE_IDLE
        }
    }

    /**
     * Canonical Chinese 5-state labels for "@" mention badges (100% aligned with UX spec):
     * 空闲 / 运行中 / 等待中 / 待处理 / 异常
     */
    fun label(runState: String, busy: Boolean = false): String = when (normalizeStateKey(runState, busy)) {
        STATE_RUNNING -> "运行中"
        STATE_WAITING -> "等待中"
        STATE_NEEDS_REVIEW -> "待处理"
        STATE_ERROR -> "异常"
        else -> "空闲"
    }

    /**
     * Idle-first sort priority at equal match tier so users picking an Agent via "@" see
     * immediately available ("空闲") sessions at the very top:
     * 空闲(0) -> 等待中(1) -> 运行中(2) -> 待处理(3) -> 异常(4)
     */
    fun mentionStateRank(runState: String, busy: Boolean = false): Int = when (normalizeStateKey(runState, busy)) {
        STATE_IDLE -> 0
        STATE_WAITING -> 1
        STATE_RUNNING -> 2
        STATE_NEEDS_REVIEW -> 3
        STATE_ERROR -> 4
        else -> 0
    }

    /**
     * WCAG 2.1 AA Day/Night visual tokens aligned with home conversation status badges.
     */
    fun visualSpec(runState: String, isNight: Boolean, busy: Boolean = false): MentionStateVisualSpec {
        val key = normalizeStateKey(runState, busy)
        val lbl = label(key)
        return when (key) {
            STATE_RUNNING -> if (isNight) {
                MentionStateVisualSpec(key, lbl, "#93C5FD", "#172554", "#60A5FA")
            } else {
                MentionStateVisualSpec(key, lbl, "#1D4ED8", "#EFF6FF", "#2563EB")
            }
            STATE_WAITING -> if (isNight) {
                MentionStateVisualSpec(key, lbl, "#FCD34D", "#2E2009", "#FBBF24")
            } else {
                MentionStateVisualSpec(key, lbl, "#92400E", "#FFFBEB", "#D97706")
            }
            STATE_NEEDS_REVIEW -> if (isNight) {
                MentionStateVisualSpec(key, lbl, "#FCD34D", "#2E2009", "#FBBF24")
            } else {
                MentionStateVisualSpec(key, lbl, "#92400E", "#FFFBEB", "#D97706")
            }
            STATE_ERROR -> if (isNight) {
                MentionStateVisualSpec(key, lbl, "#FCA5A5", "#3B1519", "#F87171")
            } else {
                MentionStateVisualSpec(key, lbl, "#B91C1C", "#FEF2F2", "#DC2626")
            }
            else -> if (isNight) {
                MentionStateVisualSpec(key, lbl, "#6EE7B7", "#0D2B22", "#34D399")
            } else {
                MentionStateVisualSpec(key, lbl, "#047857", "#ECFDF5", "#10B981")
            }
        }
    }

    /**
     * Returns true when cached conversation tabs are stale for "@" mention purposes.
     */
    fun shouldRefreshMentionTabs(
        lastFetchMs: Long,
        nowMs: Long,
        ttlMs: Long = MENTION_FRESHNESS_TTL_MS
    ): Boolean {
        if (lastFetchMs <= 0L) return true
        val elapsed = nowMs - lastFetchMs
        return elapsed < 0L || elapsed >= ttlMs
    }
}

/**
 * Stateless page frame stored in [MenuBackStack]. Holds ONLY a deduplication [routeKey] and a
 * stateless [reopen] closure (never retains Android Views or Dialog references), ensuring zero
 * WindowLeaked risk and fresh live state every time the user navigates back.
 */
data class MenuPageFrame(
    val routeKey: String,
    val reopen: () -> Unit
)

/**
 * Pure-JVM per-owner multi-level page back stack for the "更多" menu hierarchy:
 * - Page sheets push onto the stack (`pushPage`), with `CLEAR_TOP` loop protection on duplicate
 *   [MenuPageFrame.routeKey] and hard [maxDepth] cap (`MAX_DEPTH = 6`).
 * - System Back / top-left `←` pops the current frame and returns the parent frame to reopen
 *   (`popForBack`), while overlays (confirm / picker sheets) stay completely outside this stack.
 * - Sub-Activity launches (Downloads / VoicePluginSettings / DiagLog / QrScan) mark a one-shot
 *   `pendingActivityRestore` flag only when a menu stack is active, restoring the top frame on
 *   host `onResume` unless cancelled (e.g. QR pair succeeded).
 */
class MenuBackStack<Owner>(val maxDepth: Int = MAX_DEPTH) {
    companion object {
        const val MAX_DEPTH = 6
    }

    private val stacks = mutableMapOf<Owner, MutableList<MenuPageFrame>>()
    private val pendingActivityRestore = mutableSetOf<Owner>()

    /**
     * Predicts whether pushing [routeKey] (with [isRoot]) will have a parent page to return to,
     * allowing UI builders to decide whether to render the top-left `←` button BEFORE showing.
     */
    fun willHaveBackParent(owner: Owner, routeKey: String, isRoot: Boolean = false): Boolean {
        if (isRoot) return false
        val list = stacks[owner] ?: return false
        if (list.isEmpty()) return false
        val existingIdx = list.indexOfFirst { it.routeKey == routeKey }
        return if (existingIdx >= 0) existingIdx > 0 else true
    }

    /**
     * Pushes [frame] onto [owner]'s stack and returns the resulting stack depth.
     * - [isRoot] == true clears any prior frames and starts a fresh root stack (depth 1).
     * - Duplicate [MenuPageFrame.routeKey] applies `CLEAR_TOP` truncation so mutual jumps
     *   (e.g. `host_manager <-> host_editor`, `about <-> experimental_beta`) never create loops.
     * - Enforces [maxDepth] by preserving the root frame (index 0) and dropping the oldest
     *   intermediate frame (index 1) when full.
     */
    fun pushPage(owner: Owner, frame: MenuPageFrame, isRoot: Boolean = false): Int {
        pendingActivityRestore.remove(owner)
        val list = stacks.getOrPut(owner) { mutableListOf() }
        if (isRoot) {
            list.clear()
            list.add(frame)
            return list.size
        }
        val existingIdx = list.indexOfFirst { it.routeKey == frame.routeKey }
        if (existingIdx >= 0) {
            while (list.size > existingIdx) {
                list.removeAt(list.lastIndex)
            }
            list.add(frame)
            return list.size
        }
        val safeMax = maxDepth.coerceAtLeast(1)
        while (list.size >= safeMax) {
            if (list.size > 1) {
                list.removeAt(1)
            } else {
                list.removeAt(0)
            }
        }
        list.add(frame)
        return list.size
    }

    /**
     * Pops the current top frame and returns the parent frame to reopen, or null if now empty.
     */
    fun popForBack(owner: Owner): MenuPageFrame? {
        pendingActivityRestore.remove(owner)
        val list = stacks[owner] ?: return null
        if (list.isNotEmpty()) {
            list.removeAt(list.lastIndex)
        }
        if (list.isEmpty()) {
            stacks.remove(owner)
            return null
        }
        return list.last()
    }

    fun peekTop(owner: Owner): MenuPageFrame? = stacks[owner]?.lastOrNull()

    fun depth(owner: Owner): Int = stacks[owner]?.size ?: 0

    fun canGoBack(owner: Owner): Boolean = depth(owner) > 1

    fun routeKeys(owner: Owner): List<String> = stacks[owner]?.map { it.routeKey } ?: emptyList()

    fun clear(owner: Owner) {
        stacks.remove(owner)
        pendingActivityRestore.remove(owner)
    }

    fun markPendingActivityRestore(owner: Owner): Boolean {
        val list = stacks[owner]
        if (list.isNullOrEmpty()) return false
        pendingActivityRestore.add(owner)
        return true
    }

    fun isPendingActivityRestore(owner: Owner): Boolean = pendingActivityRestore.contains(owner)

    fun clearPendingActivityRestore(owner: Owner, clearStack: Boolean = false) {
        pendingActivityRestore.remove(owner)
        if (clearStack) {
            stacks.remove(owner)
        }
    }

    /**
     * Enforces the no-ghost-stack invariant after a deferred `reopen()` callback completes:
     * if no page dialog is active and no sub-Activity restore is pending, clears the stack.
     */
    fun reconcileAfterReopen(owner: Owner, hasActivePage: Boolean) {
        if (!hasActivePage && !pendingActivityRestore.contains(owner)) {
            stacks.remove(owner)
        }
    }

    fun consumePendingActivityRestore(owner: Owner): MenuPageFrame? {
        if (!pendingActivityRestore.remove(owner)) return null
        val top = stacks[owner]?.lastOrNull()
        if (top == null) {
            stacks.remove(owner)
        }
        return top
    }
}

/**
 * Pure-JVM gesture detector for top-edge / short-list pull-down to load older chat messages
 * (fixes P1-ANDROID-LOADMORE-SCROLL where `!rv.canScrollVertically(-1)` causes `onScrolled` dy == 0).
 *
 * Guarantees:
 * - Only arms on ACTION_DOWN when the list is already at the very top (`!canScrollUp && firstVisible == 0`)
 *   and older history is eligible (`hasMoreHistory && !isLoadingMore && firstLoadDone`).
 * - Triggers AT MOST ONCE per user pull gesture when downward delta exceeds `touchSlop` and
 *   dominates horizontal movement (`dy > touchSlop && dy > abs(dx)`).
 * - Immediately disarms on upward drag, invalid state change, or ACTION_UP/CANCEL — never causing
 *   runaway auto-paging.
 */
class TopPullLoadMoreDetector {
    private var armed: Boolean = false
    private var triggeredInGesture: Boolean = false
    private var downX: Float = 0f
    private var downY: Float = 0f

    fun isArmed(): Boolean = armed

    fun onActionDown(
        x: Float,
        y: Float,
        canScrollUp: Boolean,
        firstVisiblePosition: Int,
        hasMoreHistory: Boolean,
        isLoadingMore: Boolean,
        firstLoadDone: Boolean
    ) {
        triggeredInGesture = false
        if (!canScrollUp && firstVisiblePosition == 0 && hasMoreHistory && !isLoadingMore && firstLoadDone) {
            armed = true
            downX = x
            downY = y
        } else {
            armed = false
        }
    }

    fun onActionMove(
        x: Float,
        y: Float,
        touchSlop: Float,
        canScrollUp: Boolean,
        firstVisiblePosition: Int,
        hasMoreHistory: Boolean,
        isLoadingMore: Boolean,
        firstLoadDone: Boolean
    ): Boolean {
        if (!armed || triggeredInGesture) return false
        if (canScrollUp || firstVisiblePosition != 0 || !hasMoreHistory || isLoadingMore || !firstLoadDone) {
            armed = false
            return false
        }
        val dy = y - downY
        val dx = abs(x - downX)
        if (dy < -touchSlop) {
            armed = false
            return false
        }
        if (dy > touchSlop && dy > dx) {
            triggeredInGesture = true
            armed = false
            return true
        }
        return false
    }

    fun onActionUpOrCancel() {
        armed = false
        triggeredInGesture = false
    }
}

/**
 * Pure-JVM state transition rules for 10s WS->HTTP fallback reconciliation (AND-P1-3).
 * Ensures:
 * - A 10s HTTP fallback keeps the pending WS entry mapped so a late `send_ack` can still promote
 *   the optimistic prompt to `"sent"`.
 * - Terminal guard: `markOptimisticFailed` NEVER overwrites `"sent"` or reconciled/missing prompts,
 *   nor triggers draft-restore `onError` after delivery succeeded on either channel.
 * - While HTTP fallback is still in-flight, a WS `send_error` defers failure until HTTP resolves.
 */
object WsHttpFallbackGuard {
    data class DualChannelState(
        var optimisticStatus: String = "sending", // "sending" | "sent" | "failed" | "reconciled"
        var httpFallbackDispatched: Boolean = false,
        var httpFailed: Boolean = false
    )

    enum class Outcome {
        NONE,
        MARK_SENT,
        MARK_FAILED
    }

    /** Terminal guard for `markOptimisticFailed`: only `"sending"` prompts may transition to `"failed"`. */
    fun canMarkFailed(currentStatus: String?): Boolean = currentStatus == "sending"

    /** Only `"sending"` prompts need to transition to `"sent"` (idempotent on duplicate acks). */
    fun canMarkSent(currentStatus: String?): Boolean = currentStatus == "sending"

    fun onHttpFallbackTriggered(state: DualChannelState): Boolean {
        if (state.httpFallbackDispatched || state.optimisticStatus != "sending") return false
        state.httpFallbackDispatched = true
        return true
    }

    fun onLateWsSendAck(state: DualChannelState): Outcome {
        if (!canMarkSent(state.optimisticStatus)) return Outcome.NONE
        state.optimisticStatus = "sent"
        return Outcome.MARK_SENT
    }

    fun onWsSendError(state: DualChannelState): Outcome {
        if (!canMarkFailed(state.optimisticStatus)) return Outcome.NONE
        if (state.httpFallbackDispatched && !state.httpFailed) {
            return Outcome.NONE
        }
        state.optimisticStatus = "failed"
        return Outcome.MARK_FAILED
    }

    fun onHttpSuccess(state: DualChannelState): Outcome {
        if (!canMarkSent(state.optimisticStatus)) return Outcome.NONE
        state.optimisticStatus = "sent"
        return Outcome.MARK_SENT
    }

    fun onHttpFailure(state: DualChannelState): Outcome {
        state.httpFailed = true
        if (!canMarkFailed(state.optimisticStatus)) return Outcome.NONE
        state.optimisticStatus = "failed"
        return Outcome.MARK_FAILED
    }
}

/**
 * Pure-JVM window continuity guard for `ChatSessionStore.prependOlder` (AND-P1-4).
 *
 * NOTE: Backend `AgyChatItem.seq` comes from sparse `StepIndex` (folded tool outputs, pure thinking,
 * and hidden system steps advance `StepIndex` without emitting visible items), so legitimate older
 * pages naturally have `max(older.seq) < currentOldestSeq - 1`. Continuity is therefore guarded by:
 * 1) Exact window anchor match (`expectedBeforeSeq == currentOldestSeq`) so an older page fetched
 *    for a previous `around_seq` / tail window can never be spliced after the window shifted;
 * 2) Monotonic upper bound (`max(older.seq) <= currentOldestSeq`) so newer slices can never be
 *    prepended ahead of older items.
 */
object HistoryPrependGuard {
    fun canPrependOlder(
        currentOldestSeq: Int?,
        expectedBeforeSeq: Int?,
        olderSeqs: Collection<Int>
    ): Boolean {
        if (olderSeqs.isEmpty()) return true
        if (expectedBeforeSeq != null && currentOldestSeq != null && currentOldestSeq != expectedBeforeSeq) {
            return false
        }
        if (currentOldestSeq != null) {
            val maxOlderSeq = olderSeqs.maxOrNull() ?: return true
            if (maxOlderSeq > currentOldestSeq) {
                return false
            }
        }
        return true
    }
}

/**
 * Pure-JVM presentation & visibility logic for the merged single-row sticky home bar
 * (`barAttentionSummary`: left "活跃会话"/"匹配 N 条" title + right status filter pills,
 * REQ-1827-14 Plan A).
 *
 * Guarantees:
 * - Bar is hidden (`visible = false`, 0dp) only when there are neither active chat rows nor any
 *   non-zero status counts / active status filter.
 * - Any currently selected status filter stays rendered with an inline monochrome cancel mark
 *   (`×\uFE0E`) so the user can always tap to clear it without a dedicated "× 清除" pill.
 */
object HomeActiveHeaderBarLogic {
    const val DEFAULT_TITLE = "活跃会话"
    const val CANCEL_MARK = "×\uFE0E"

    data class PillSpec(
        val mode: Wave3AndroidLogic.AttentionFilterMode,
        val baseLabel: String,
        val displayLabel: String,
        val selected: Boolean,
        val contentDescription: String
    )

    data class BarState(
        val visible: Boolean,
        val title: String,
        val pills: List<PillSpec>
    )

    fun resolveBarState(
        activeChatCount: Int,
        isSearching: Boolean,
        counts: Wave3AndroidLogic.AttentionCounts,
        selectedFilter: Wave3AndroidLogic.AttentionFilterMode
    ): BarState {
        val pills = buildList {
            if (counts.urgent > 0 || selectedFilter == Wave3AndroidLogic.AttentionFilterMode.URGENT) {
                add(buildPill(Wave3AndroidLogic.AttentionFilterMode.URGENT, "待处理 ${counts.urgent}", selectedFilter))
            }
            if (counts.running > 0 || selectedFilter == Wave3AndroidLogic.AttentionFilterMode.RUNNING) {
                add(buildPill(Wave3AndroidLogic.AttentionFilterMode.RUNNING, "运行中 ${counts.running}", selectedFilter))
            }
            if (counts.error > 0 || selectedFilter == Wave3AndroidLogic.AttentionFilterMode.ERROR) {
                add(buildPill(Wave3AndroidLogic.AttentionFilterMode.ERROR, "异常 ${counts.error}", selectedFilter))
            }
        }
        val visible = activeChatCount > 0 || pills.isNotEmpty()
        val title = if (isSearching) "匹配 ${activeChatCount.coerceAtLeast(0)} 条" else DEFAULT_TITLE
        return BarState(visible = visible, title = title, pills = pills)
    }

    private fun buildPill(
        mode: Wave3AndroidLogic.AttentionFilterMode,
        baseLabel: String,
        selectedFilter: Wave3AndroidLogic.AttentionFilterMode
    ): PillSpec {
        val selected = selectedFilter == mode
        val displayLabel = if (selected) "$baseLabel $CANCEL_MARK" else baseLabel
        val contentDesc = if (selected) {
            "已选中$baseLabel，再次点击取消筛选"
        } else {
            "点击筛选$baseLabel"
        }
        return PillSpec(
            mode = mode,
            baseLabel = baseLabel,
            displayLabel = displayLabel,
            selected = selected,
            contentDescription = contentDesc
        )
    }
}
