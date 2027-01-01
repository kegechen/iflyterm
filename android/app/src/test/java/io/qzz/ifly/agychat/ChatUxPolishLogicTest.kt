package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.FedExposedSessionSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.SessionRoleSummary
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ChatUxPolishLogicTest {

    // =========================================================================
    // 1. Configurable top role filter bar (default hidden + ghost filter reset)
    // =========================================================================

    @Test
    fun roleFilterVisibility_defaultsToHiddenAndClearsGhostFilterWhenOff() {
        assertFalse(RoleFilterVisibilityLogic.DEFAULT_SHOW_ROLE_FILTER_BAR)
        assertEquals("show_role_filter_bar", RoleFilterVisibilityLogic.PREF_KEY_SHOW_ROLE_FILTER_BAR)

        // Hidden bar clears any previously active role filter key immediately
        assertEquals("", RoleFilterVisibilityLogic.resolveEffectiveRoleFilterKey(false, "id:reviewer"))
        assertFalse(RoleFilterVisibilityLogic.shouldShowRoleFilterBar(false, 5))

        // Enabled bar preserves active filter and shows only when entries exist
        assertEquals("id:reviewer", RoleFilterVisibilityLogic.resolveEffectiveRoleFilterKey(true, "id:reviewer"))
        assertTrue(RoleFilterVisibilityLogic.shouldShowRoleFilterBar(true, 1))
        assertFalse(RoleFilterVisibilityLogic.shouldShowRoleFilterBar(true, 0))
    }

    // =========================================================================
    // 2. "@" mention 5-state badges, idle-first sorting, role non-overwrite, 2s TTL
    // =========================================================================

    @Test
    fun mentionStateHelper_mapsCanonicalFiveStatesAndDayNightTokens() {
        assertEquals("空闲", MentionStateHelper.label("idle"))
        assertEquals("空闲", MentionStateHelper.label(""))
        assertEquals("运行中", MentionStateHelper.label("running"))
        assertEquals("运行中", MentionStateHelper.label("idle", busy = true))
        assertEquals("等待中", MentionStateHelper.label("waiting"))
        assertEquals("待处理", MentionStateHelper.label("needs_review"))
        assertEquals("异常", MentionStateHelper.label("error"))

        // Idle-first order: 空闲(0) < 等待中(1) < 运行中(2) < 待处理(3) < 异常(4)
        assertTrue(MentionStateHelper.mentionStateRank("idle") < MentionStateHelper.mentionStateRank("waiting"))
        assertTrue(MentionStateHelper.mentionStateRank("waiting") < MentionStateHelper.mentionStateRank("running"))
        assertTrue(MentionStateHelper.mentionStateRank("running") < MentionStateHelper.mentionStateRank("needs_review"))
        assertTrue(MentionStateHelper.mentionStateRank("needs_review") < MentionStateHelper.mentionStateRank("error"))

        // Day/Night visual specs carry distinct hex colors for all 5 states
        for (st in listOf("idle", "running", "waiting", "needs_review", "error")) {
            val light = MentionStateHelper.visualSpec(st, isNight = false)
            val dark = MentionStateHelper.visualSpec(st, isNight = true)
            assertEquals(st, light.stateKey)
            assertEquals(st, dark.stateKey)
            assertTrue(light.fgHex.startsWith("#") && light.bgHex.startsWith("#") && light.dotHex.startsWith("#"))
            assertTrue(dark.fgHex.startsWith("#") && dark.bgHex.startsWith("#") && dark.dotHex.startsWith("#"))
            assertFalse(light.bgHex == dark.bgHex)
        }
    }

    @Test
    fun mentionStateHelper_freshnessTtlIsTwoSeconds() {
        assertEquals(2_000L, MentionStateHelper.MENTION_FRESHNESS_TTL_MS)
        assertTrue(MentionStateHelper.shouldRefreshMentionTabs(0L, 10_000L))
        assertFalse(MentionStateHelper.shouldRefreshMentionTabs(10_000L, 11_999L))
        assertTrue(MentionStateHelper.shouldRefreshMentionTabs(10_000L, 12_000L))
        assertTrue(MentionStateHelper.shouldRefreshMentionTabs(10_000L, 15_000L))
        // Clock skew backward triggers refresh defensively
        assertTrue(MentionStateHelper.shouldRefreshMentionTabs(10_000L, 9_500L))
    }

    @Test
    fun slashCompletion_sortsMentionsIdleFirstAndNeverOverwritesStateWithRoleBadge() {
        val role = SessionRoleSummary(roleId = "dev", name = "研发", badge = "研发", color = "blue")
        val tabs = listOf(
            AgyTabSummary(
                wtPid = 101L, agyPid = 201L, hasAgy = true, provider = "agy",
                title = "故障排查", cwd = "/workspace/a", conversationId = "aaaa1111",
                bindSource = "hook", runState = "error", preview = "", updatedAt = "",
                alias = "err_agent", role = role
            ),
            AgyTabSummary(
                wtPid = 102L, agyPid = 202L, hasAgy = true, provider = "agy",
                title = "代码编写", cwd = "/workspace/b", conversationId = "bbbb2222",
                bindSource = "hook", runState = "running", preview = "", updatedAt = "",
                alias = "run_agent", role = role
            ),
            AgyTabSummary(
                wtPid = 103L, agyPid = 203L, hasAgy = true, provider = "claude",
                title = "待确认", cwd = "/workspace/c", conversationId = "cccc3333",
                bindSource = "hook", runState = "needs_review", preview = "", updatedAt = "",
                alias = "rev_agent", role = role
            ),
            AgyTabSummary(
                wtPid = 104L, agyPid = 204L, hasAgy = true, provider = "codex",
                title = "空闲助手", cwd = "/workspace/d", conversationId = "dddd4444",
                bindSource = "hook", runState = "idle", preview = "", updatedAt = "",
                alias = "idle_agent", role = role
            ),
            AgyTabSummary(
                wtPid = 105L, agyPid = 205L, hasAgy = true, provider = "pi",
                title = "等待响应", cwd = "/workspace/e", conversationId = "eeee5555",
                bindSource = "hook", runState = "waiting", preview = "", updatedAt = "",
                alias = "wait_agent", role = role
            )
        )

        // eligibleMentionTabs sorts idle -> waiting -> running -> needs_review -> error
        val eligible = SlashCompletionHelper.eligibleMentionTabs("self_conv", 999L, tabs)
        assertEquals(
            listOf("idle", "waiting", "running", "needs_review", "error"),
            eligible.map { it.second.runState }
        )

        // resolveSessionMentions keeps idle-first order AND separates stateKey from roleBadge
        val res = SlashCompletionHelper.resolveSessionMentions("@", 1, "self_conv", 999L, tabs)
        assertNotNull(res)
        val rows = res!!.rows
        assertEquals(5, rows.size)
        assertEquals(listOf("idle", "waiting", "running", "needs_review", "error"), rows.map { it.stateKey })
        for (row in rows) {
            assertEquals("研发", row.roleBadge)
            assertTrue("stateKey must never be overwritten by roleBadge", row.stateKey.isNotBlank())
        }
    }

    @Test
    fun slashCompletion_crossHostStage2SortsIdleFirstAndPopulatesStateKey() {
        val host = FedHostStatusView(
            hostFp = "a".repeat(64),
            hostFpShort = "aaaaaaaa",
            principalId = "host:${"a".repeat(64)}",
            handle = "lab",
            reachable = "online",
            transport = "p2p_lan"
        )
        val stage = SlashCompletionHelper.detectCrossHostMentionStage("@lab/", 5, listOf(host))
            as SlashCompletionHelper.CrossHostMentionStage.Stage2
        val res = SlashCompletionHelper.resolveCrossHostStage2Suggestions(
            stage = stage,
            sessions = listOf(
                FedExposedSessionSummary(
                    sessionKey = "conv:1", alias = "busy_one", title = "构建中",
                    roleBadge = "构建", tier = "read_only", runState = "idle", busy = true
                ),
                FedExposedSessionSummary(
                    sessionKey = "conv:2", alias = "free_one", title = "空闲机",
                    roleBadge = "测试", tier = "controlled_task", runState = "idle", busy = false
                )
            )
        )
        // Row 0 = back, Row 1 = free_one (idle), Row 2 = busy_one (running), Row 3 = refresh
        assertEquals(4, res.rows.size)
        assertEquals("@lab/free_one", res.rows[1].primary)
        assertEquals("idle", res.rows[1].stateKey)
        assertEquals("测试", res.rows[1].roleBadge)
        assertEquals("@lab/busy_one", res.rows[2].primary)
        assertEquals("running", res.rows[2].stateKey)
        assertEquals("构建", res.rows[2].roleBadge)
    }

    // =========================================================================
    // 3. "更多" menu chain single-Back dismissal tracker
    // =========================================================================

    @Test
    fun menuSheetChain_replaceAndSingleBackPopAllAndOwnerIsolation() {
        val chain = MenuSheetChain<String, String>()

        // Open root "更多" sheet
        assertTrue(chain.push("Main", "more", replacePrevious = true).isEmpty())
        assertEquals(1, chain.depth("Main"))

        // Navigating to a sub-page replaces previous sheet so only 1 layer remains
        assertEquals(listOf("more"), chain.push("Main", "sound", replacePrevious = true))
        assertEquals(1, chain.depth("Main"))
        assertTrue(chain.contains("Main", "sound"))

        // Temporary confirm overlay stacks on top without closing parent until Back
        assertTrue(chain.push("Main", "confirm_del", replacePrevious = false).isEmpty())
        assertEquals(2, chain.depth("Main"))

        // Another activity's chain stays completely isolated
        chain.push("Chat", "chat_more", replacePrevious = true)
        assertEquals(1, chain.depth("Chat"))

        // Single Back on "Main" pops the entire chain LIFO
        assertEquals(listOf("confirm_del", "sound"), chain.popAllForBack("Main"))
        assertEquals(0, chain.depth("Main"))
        assertEquals(1, chain.depth("Chat"))

        // Normal button dismiss removes only that sheet
        chain.push("Chat", "picker", replacePrevious = false)
        chain.remove("Chat", "picker")
        assertEquals(1, chain.depth("Chat"))
        assertTrue(chain.contains("Chat", "chat_more"))
    }

    // =========================================================================
    // 4. P1-ANDROID-LOADMORE-SCROLL: top-edge / short-list pull-down detector
    // =========================================================================

    @Test
    fun topPullLoadMore_triggersOnTopEdgeDownwardPullExceedingTouchSlopOncePerGesture() {
        val detector = TopPullLoadMoreDetector()
        val slop = 24f

        // Short list / already at top (`canScrollUp = false, firstVisible = 0`)
        detector.onActionDown(
            x = 100f, y = 200f,
            canScrollUp = false, firstVisiblePosition = 0,
            hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
        )
        assertTrue(detector.isArmed())

        // Small jitter below touchSlop must NOT trigger
        assertFalse(
            detector.onActionMove(
                x = 102f, y = 220f, touchSlop = slop,
                canScrollUp = false, firstVisiblePosition = 0,
                hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
            )
        )

        // Downward pull exceeding touchSlop triggers loadOlderMessages ONCE
        assertTrue(
            detector.onActionMove(
                x = 104f, y = 232f, touchSlop = slop,
                canScrollUp = false, firstVisiblePosition = 0,
                hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
            )
        )

        // Continued dragging in the same gesture must NOT fire again (prevents runaway paging)
        assertFalse(
            detector.onActionMove(
                x = 104f, y = 320f, touchSlop = slop,
                canScrollUp = false, firstVisiblePosition = 0,
                hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
            )
        )

        // Release and start a fresh pull -> can trigger again once loading finished
        detector.onActionUpOrCancel()
        detector.onActionDown(
            x = 100f, y = 200f,
            canScrollUp = false, firstVisiblePosition = 0,
            hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
        )
        assertTrue(
            detector.onActionMove(
                x = 100f, y = 240f, touchSlop = slop,
                canScrollUp = false, firstVisiblePosition = 0,
                hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true
            )
        )
    }

    @Test
    fun topPullLoadMore_doesNotMisfireOnNonTopLoadingNoHistoryHorizontalOrUpward() {
        val detector = TopPullLoadMoreDetector()
        val slop = 24f

        // 1. Not at top (canScrollUp = true)
        detector.onActionDown(100f, 200f, canScrollUp = true, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true)
        assertFalse(detector.isArmed())
        assertFalse(detector.onActionMove(100f, 260f, slop, canScrollUp = true, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true))

        // 2. firstVisible > 0
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 2, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true)
        assertFalse(detector.isArmed())

        // 3. Already loading
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = true, firstLoadDone = true)
        assertFalse(detector.isArmed())

        // 4. No more history
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = false, isLoadingMore = false, firstLoadDone = true)
        assertFalse(detector.isArmed())

        // 5. Initial load not done yet
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = false)
        assertFalse(detector.isArmed())

        // 6. Horizontal swipe dominates vertical delta -> must NOT trigger
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true)
        assertFalse(detector.onActionMove(200f, 240f, slop, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true))

        // 7. Upward drag disarms so reversing later in same gesture will NOT misfire
        detector.onActionDown(100f, 200f, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true)
        assertFalse(detector.onActionMove(100f, 160f, slop, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true))
        assertFalse(detector.isArmed())
        assertFalse(detector.onActionMove(100f, 260f, slop, canScrollUp = false, firstVisiblePosition = 0, hasMoreHistory = true, isLoadingMore = false, firstLoadDone = true))
    }

    // =========================================================================
    // 5. AND-P1-3: 10s WS->HTTP fallback late send_ack & markOptimisticFailed terminal guard
    // =========================================================================

    @Test
    fun wsHttpFallback_lateSendAckPromotesAndPreventsHttpFailureFromRestoringDraft() {
        val state = WsHttpFallbackGuard.DualChannelState()
        // 10s timeout triggers HTTP fallback while preserving pending entry
        assertTrue(WsHttpFallbackGuard.onHttpFallbackTriggered(state))
        // Re-trigger is idempotent (prevents duplicate HTTP dispatch on WS disconnect)
        assertFalse(WsHttpFallbackGuard.onHttpFallbackTriggered(state))

        // Late WS send_ack arrives before HTTP finishes -> promotes to "sent"
        assertEquals(WsHttpFallbackGuard.Outcome.MARK_SENT, WsHttpFallbackGuard.onLateWsSendAck(state))
        assertEquals("sent", state.optimisticStatus)

        // HTTP fallback later fails -> terminal guard MUST drop failure (no onError / no draft restore)
        assertEquals(WsHttpFallbackGuard.Outcome.NONE, WsHttpFallbackGuard.onHttpFailure(state))
        assertEquals("sent", state.optimisticStatus)
        assertFalse(WsHttpFallbackGuard.canMarkFailed("sent"))
        assertFalse(WsHttpFallbackGuard.canMarkFailed("failed"))
        assertFalse(WsHttpFallbackGuard.canMarkFailed(null))
        assertTrue(WsHttpFallbackGuard.canMarkFailed("sending"))
    }

    @Test
    fun wsHttpFallback_defersWsSendErrorWhileHttpInFlightAndFailsOnlyWhenBothFail() {
        val state = WsHttpFallbackGuard.DualChannelState()
        assertTrue(WsHttpFallbackGuard.onHttpFallbackTriggered(state))

        // WS send_error arrives while HTTP fallback is still in-flight -> defer failure
        assertEquals(WsHttpFallbackGuard.Outcome.NONE, WsHttpFallbackGuard.onWsSendError(state))
        assertEquals("sending", state.optimisticStatus)

        // Case A: HTTP succeeds -> marks sent cleanly
        val stateOk = state.copy()
        assertEquals(WsHttpFallbackGuard.Outcome.MARK_SENT, WsHttpFallbackGuard.onHttpSuccess(stateOk))
        assertEquals("sent", stateOk.optimisticStatus)

        // Case B: HTTP also fails -> now both channels failed, marks failed once
        assertEquals(WsHttpFallbackGuard.Outcome.MARK_FAILED, WsHttpFallbackGuard.onHttpFailure(state))
        assertEquals("failed", state.optimisticStatus)
        // Subsequent duplicate failures are suppressed by terminal guard
        assertEquals(WsHttpFallbackGuard.Outcome.NONE, WsHttpFallbackGuard.onHttpFailure(state))
    }

    // =========================================================================
    // 6. AND-P1-4: prependOlder sparse-seq friendly window continuity guard
    // =========================================================================

    @Test
    fun historyPrependGuard_acceptsSparseStepIndexAndRejectsShiftedWindowOrOutOfOrderSlice() {
        // Real sparse backend StepIndex (folded tool/thinking steps skipped 69): MUST succeed
        assertTrue(
            HistoryPrependGuard.canPrependOlder(
                currentOldestSeq = 70,
                expectedBeforeSeq = 70,
                olderSeqs = listOf(50, 60, 68)
            )
        )
        // Dense contiguous or overlapping older slice with matching window anchor -> accepted
        assertTrue(
            HistoryPrependGuard.canPrependOlder(
                currentOldestSeq = 100,
                expectedBeforeSeq = 100,
                olderSeqs = listOf(90, 95, 100)
            )
        )
        // Window shifted (e.g. returned to tail oldest=500 while request was for around_seq oldest=100) -> rejected!
        assertFalse(
            HistoryPrependGuard.canPrependOlder(
                currentOldestSeq = 500,
                expectedBeforeSeq = 100,
                olderSeqs = listOf(60, 80, 99)
            )
        )
        // Out-of-order slice containing seq newer than currentOldestSeq -> rejected!
        assertFalse(
            HistoryPrependGuard.canPrependOlder(
                currentOldestSeq = 100,
                expectedBeforeSeq = 100,
                olderSeqs = listOf(80, 120)
            )
        )
        // Empty existing or empty incoming -> safe no-op
        assertTrue(HistoryPrependGuard.canPrependOlder(currentOldestSeq = null, expectedBeforeSeq = 100, olderSeqs = listOf(1, 2)))
        assertTrue(HistoryPrependGuard.canPrependOlder(currentOldestSeq = 100, expectedBeforeSeq = 100, olderSeqs = emptyList()))
    }
}
