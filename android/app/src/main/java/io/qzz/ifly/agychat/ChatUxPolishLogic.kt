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
 * Pure-JVM per-owner sheet stack tracker powering single-Back dismissal of the entire "更多" menu
 * chain. Android UI binds real `BottomSheetDialog` instances to this tracker per Activity.
 */
class MenuSheetChain<Owner, Sheet> {
    private val chains = mutableMapOf<Owner, MutableList<Sheet>>()

    /**
     * Pushes [sheet] onto [owner]'s active menu chain.
     * When [replacePrevious] is true, returns all previously open sheets in LIFO order so the
     * caller can dismiss them immediately (enforcing single-layer navigation).
     */
    fun push(owner: Owner, sheet: Sheet, replacePrevious: Boolean): List<Sheet> {
        val list = chains.getOrPut(owner) { mutableListOf() }
        val toDismiss = if (replacePrevious) {
            list.filter { it != sheet }.asReversed()
        } else {
            emptyList()
        }
        if (replacePrevious) {
            list.clear()
        } else {
            list.remove(sheet)
        }
        list.add(sheet)
        return toDismiss
    }

    /**
     * Removes [sheet] when dismissed normally (e.g., via button click or programmatic dismiss).
     */
    fun remove(owner: Owner, sheet: Sheet) {
        val list = chains[owner] ?: return
        list.remove(sheet)
        if (list.isEmpty()) {
            chains.remove(owner)
        }
    }

    /**
     * Pops and returns ALL open sheets in [owner]'s menu chain (LIFO order) so a single Back press
     * at any depth closes the whole menu chain directly back to the underlying page.
     */
    fun popAllForBack(owner: Owner): List<Sheet> {
        val list = chains.remove(owner) ?: return emptyList()
        return list.asReversed()
    }

    fun depth(owner: Owner): Int = chains[owner]?.size ?: 0

    fun contains(owner: Owner, sheet: Sheet): Boolean = chains[owner]?.contains(sheet) == true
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

