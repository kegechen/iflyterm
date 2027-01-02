package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.FedExposedSessionSummary
import io.qzz.ifly.agychat.data.FedHostStatusView
import io.qzz.ifly.agychat.data.SessionRoleSummary
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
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
    // 3. "更多" multi-level MenuBackStack state machine (REQ-3e11-592 / 605)
    // =========================================================================

    @Test
    fun menuBackStack_multiLevelPushPopAndWillHaveBackParent() {
        val stack = MenuBackStack<String>()
        val reopened = mutableListOf<String>()

        // Empty stack: opening root or direct standalone page has no back parent
        assertFalse(stack.canGoBack("Chat"))
        assertFalse(stack.willHaveBackParent("Chat", "more_chat", isRoot = true))
        assertFalse(stack.willHaveBackParent("Chat", "sound_settings", isRoot = false))

        // 4-level flow: more_chat -> more_global_settings -> sound_settings -> sound_registry_store
        assertEquals(1, stack.pushPage("Chat", MenuPageFrame("more_chat") { reopened.add("more_chat") }, isRoot = true))
        assertFalse(stack.canGoBack("Chat"))
        assertTrue(stack.willHaveBackParent("Chat", "more_global_settings"))
        assertFalse(stack.willHaveBackParent("Chat", "more_chat", isRoot = false))

        assertEquals(2, stack.pushPage("Chat", MenuPageFrame("more_global_settings") { reopened.add("more_global_settings") }))
        assertTrue(stack.canGoBack("Chat"))
        assertTrue(stack.willHaveBackParent("Chat", "sound_settings"))

        assertEquals(3, stack.pushPage("Chat", MenuPageFrame("sound_settings") { reopened.add("sound_settings") }))
        assertEquals(4, stack.pushPage("Chat", MenuPageFrame("sound_registry_store") { reopened.add("sound_registry_store") }))
        assertEquals(
            listOf("more_chat", "more_global_settings", "sound_settings", "sound_registry_store"),
            stack.routeKeys("Chat")
        )

        // Step-by-step Back pops one level at a time down to root, then closes completely
        val p1 = stack.popForBack("Chat")
        assertEquals("sound_settings", p1?.routeKey)
        assertTrue(stack.willHaveBackParent("Chat", "sound_settings")) // index 2 > 0 -> keep ←
        p1?.reopen?.invoke()

        val p2 = stack.popForBack("Chat")
        assertEquals("more_global_settings", p2?.routeKey)
        assertTrue(stack.willHaveBackParent("Chat", "more_global_settings")) // index 1 > 0 -> keep ←
        p2?.reopen?.invoke()

        val p3 = stack.popForBack("Chat")
        assertEquals("more_chat", p3?.routeKey)
        assertFalse(stack.willHaveBackParent("Chat", "more_chat", isRoot = true)) // root -> hide ←
        assertFalse(stack.willHaveBackParent("Chat", "more_chat", isRoot = false)) // index 0 -> hide ←
        p3?.reopen?.invoke()

        assertNull(stack.popForBack("Chat"))
        assertEquals(0, stack.depth("Chat"))
        assertNull(stack.peekTop("Chat"))
        assertEquals(listOf("sound_settings", "more_global_settings", "more_chat"), reopened)
    }

    @Test
    fun menuBackStack_clearTopPreventsMutualJumpLoopsAndReplacesClosure() {
        val stack = MenuBackStack<String>()
        var version = 0

        // Mutual jump: more_main -> host_manager(v1) -> host_editor -> host_manager(v2)
        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        stack.pushPage("Main", MenuPageFrame("host_manager") { version = 1 })
        stack.pushPage("Main", MenuPageFrame("host_editor") {})
        assertEquals(3, stack.depth("Main"))

        // Re-entering host_manager truncates back to index 1 (CLEAR_TOP) and updates reopen closure
        assertEquals(2, stack.pushPage("Main", MenuPageFrame("host_manager") { version = 2 }))
        assertEquals(listOf("more_main", "host_manager"), stack.routeKeys("Main"))
        stack.peekTop("Main")?.reopen?.invoke()
        assertEquals(2, version)

        // Back from host_manager goes directly to more_main (no ping-pong loop)
        assertEquals("more_main", stack.popForBack("Main")?.routeKey)
        assertNull(stack.popForBack("Main"))
    }

    @Test
    fun menuBackStack_enforcesMaxDepthPreservingRootFrame() {
        val stack = MenuBackStack<String>(maxDepth = 4)
        assertEquals(6, MenuBackStack.MAX_DEPTH)

        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        stack.pushPage("Main", MenuPageFrame("p1") {})
        stack.pushPage("Main", MenuPageFrame("p2") {})
        stack.pushPage("Main", MenuPageFrame("p3") {})
        assertEquals(listOf("more_main", "p1", "p2", "p3"), stack.routeKeys("Main"))

        // Exceeding maxDepth drops oldest intermediate (index 1 = "p1") while preserving root ("more_main")
        assertEquals(4, stack.pushPage("Main", MenuPageFrame("p4") {}))
        assertEquals(listOf("more_main", "p2", "p3", "p4"), stack.routeKeys("Main"))

        assertEquals(4, stack.pushPage("Main", MenuPageFrame("p5") {}))
        assertEquals(listOf("more_main", "p3", "p4", "p5"), stack.routeKeys("Main"))

        // isRoot = true resets entire deep stack cleanly
        assertEquals(1, stack.pushPage("Main", MenuPageFrame("more_main_fresh") {}, isRoot = true))
        assertEquals(listOf("more_main_fresh"), stack.routeKeys("Main"))
    }

    @Test
    fun menuBackStack_pendingActivityRestoreIsOneShotCancellableAndIsolated() {
        val stack = MenuBackStack<String>()

        // Launching sub-Activity when no menu stack is active must NOT arm restore
        assertFalse(stack.markPendingActivityRestore("Main"))
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertNull(stack.consumePendingActivityRestore("Main"))

        // Launching sub-Activity from active stack arms one-shot restore of top frame
        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        stack.pushPage("Main", MenuPageFrame("host_manager") {})
        assertTrue(stack.markPendingActivityRestore("Main"))
        assertTrue(stack.isPendingActivityRestore("Main"))

        // Owner isolation: Chat remains unaffected
        stack.pushPage("Chat", MenuPageFrame("more_chat") {}, isRoot = true)
        assertFalse(stack.isPendingActivityRestore("Chat"))
        assertNull(stack.consumePendingActivityRestore("Chat"))

        // First onResume consumes restore flag and returns top frame while keeping full stack intact
        val restored = stack.consumePendingActivityRestore("Main")
        assertEquals("host_manager", restored?.routeKey)
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertEquals(listOf("more_main", "host_manager"), stack.routeKeys("Main"))

        // Second onResume MUST NOT re-trigger restore (no infinite reopen loop)
        assertNull(stack.consumePendingActivityRestore("Main"))

        // Cancelling pending restore (e.g. QR scan succeeded) suppresses restore on next resume
        assertTrue(stack.markPendingActivityRestore("Main"))
        stack.clearPendingActivityRestore("Main")
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertNull(stack.consumePendingActivityRestore("Main"))

        // Dismiss-all / clear wipes both stack and any pending activity restore without touching other owners
        assertTrue(stack.markPendingActivityRestore("Main"))
        stack.clear("Main")
        assertEquals(0, stack.depth("Main"))
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertNull(stack.consumePendingActivityRestore("Main"))
        assertEquals(1, stack.depth("Chat"))
    }

    @Test
    fun menuBackStack_standaloneEntryCanPushSubPageAndReturnWithoutRootArrow() {
        val stack = MenuBackStack<String>()

        // Direct external entry (e.g. from chat toolbar, not from More): depth = 1, no ←
        assertFalse(stack.willHaveBackParent("Chat", "fed_exposure"))
        assertEquals(1, stack.pushPage("Chat", MenuPageFrame("fed_exposure") {}))
        assertFalse(stack.canGoBack("Chat"))

        // Navigating to child sheet from standalone entry shows ← (depth = 2)
        assertTrue(stack.willHaveBackParent("Chat", "fed_hub"))
        assertEquals(2, stack.pushPage("Chat", MenuPageFrame("fed_hub") {}))
        assertTrue(stack.canGoBack("Chat"))

        // Back returns to standalone parent, which still has no ← (index 0)
        assertEquals("fed_exposure", stack.popForBack("Chat")?.routeKey)
        assertFalse(stack.willHaveBackParent("Chat", "fed_exposure"))
        assertFalse(stack.canGoBack("Chat"))
        assertNull(stack.popForBack("Chat"))
    }

    @Test
    fun menuBackStack_noGhostStackAfterCancelOrEarlyReturnReopen() {
        val stack = MenuBackStack<String>()

        // 1. Cancelling pending restore when no active page is displayed clears the suspended stack
        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        stack.pushPage("Main", MenuPageFrame("host_manager") {})
        assertTrue(stack.markPendingActivityRestore("Main"))
        stack.clearPendingActivityRestore("Main", clearStack = true)
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertEquals(0, stack.depth("Main"))
        assertNull(stack.consumePendingActivityRestore("Main"))

        // 2. Cancelling pending restore while an active page IS still showing preserves the stack
        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        assertTrue(stack.markPendingActivityRestore("Main"))
        stack.clearPendingActivityRestore("Main", clearStack = false)
        assertFalse(stack.isPendingActivityRestore("Main"))
        assertEquals(1, stack.depth("Main"))

        // 3. After deferred reopen(), if reopen returned early without showing a page (and no
        //    activity restore is pending), reconcileAfterReopen wipes any ghost stack
        stack.pushPage("Main", MenuPageFrame("host_editor") {})
        assertEquals("more_main", stack.popForBack("Main")?.routeKey)
        stack.reconcileAfterReopen("Main", hasActivePage = true)
        assertEquals(1, stack.depth("Main"))

        stack.reconcileAfterReopen("Main", hasActivePage = false)
        assertEquals(0, stack.depth("Main"))
        assertFalse(stack.willHaveBackParent("Main", "host_editor"))

        // 4. reconcileAfterReopen does NOT clear when a new sub-Activity restore was armed inside reopen
        stack.pushPage("Main", MenuPageFrame("more_main") {}, isRoot = true)
        assertTrue(stack.markPendingActivityRestore("Main"))
        stack.reconcileAfterReopen("Main", hasActivePage = false)
        assertEquals(1, stack.depth("Main"))
        assertTrue(stack.isPendingActivityRestore("Main"))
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

    // =========================================================================
    // 7. REQ-1827-14 Plan A: merged sticky home active header + status filter bar
    // =========================================================================

    @Test
    fun homeActiveHeaderBar_hidesWhenEmptyAndNoCountsAndShowsWhenActiveOrFiltered() {
        val zeroCounts = Wave3AndroidLogic.AttentionCounts()

        // Completely empty active list + no status counts + no active filter -> GONE (0dp)
        val hiddenNormal = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 0,
            isSearching = false,
            counts = zeroCounts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
        )
        assertFalse(hiddenNormal.visible)
        assertTrue(hiddenNormal.pills.isEmpty())

        // Search with 0 active hits and no counts -> GONE (0dp, avoids misleading "匹配 0 条")
        val hiddenSearch = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 0,
            isSearching = true,
            counts = zeroCounts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
        )
        assertFalse(hiddenSearch.visible)

        // Active sessions present (all idle) -> VISIBLE with "活跃会话" and 0 pills
        val idleOnly = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 4,
            isSearching = false,
            counts = zeroCounts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
        )
        assertTrue(idleOnly.visible)
        assertEquals("活跃会话", idleOnly.title)
        assertTrue(idleOnly.pills.isEmpty())

        // Filtered to 0 active rows (e.g. role + status filter intersection) with non-zero counts -> MUST stay VISIBLE
        val filteredEmptyWithCounts = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 0,
            isSearching = false,
            counts = Wave3AndroidLogic.AttentionCounts(running = 2),
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.RUNNING
        )
        assertTrue(filteredEmptyWithCounts.visible)
        assertEquals("活跃会话", filteredEmptyWithCounts.title)
        assertEquals(1, filteredEmptyWithCounts.pills.size)
        assertEquals("运行中 2 ×\uFE0E", filteredEmptyWithCounts.pills[0].displayLabel)
        assertTrue(filteredEmptyWithCounts.pills[0].selected)

        // Defensive guard: selected filter stays visible & cancellable even if counts drop to 0
        val defensiveSelected = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 0,
            isSearching = false,
            counts = zeroCounts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.ERROR
        )
        assertTrue(defensiveSelected.visible)
        assertEquals(1, defensiveSelected.pills.size)
        assertEquals("异常 0 ×\uFE0E", defensiveSelected.pills[0].displayLabel)
        assertTrue(defensiveSelected.pills[0].contentDescription.contains("取消筛选"))
    }

    @Test
    fun homeActiveHeaderBar_formatsSearchTitleAndSelectedInlineCancelMarkWithoutSeparateClearPill() {
        val counts = Wave3AndroidLogic.AttentionCounts(urgent = 1, running = 3, error = 2)

        // Search mode title + 3 status pills (none selected)
        val searchState = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 5,
            isSearching = true,
            counts = counts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.NONE
        )
        assertTrue(searchState.visible)
        assertEquals("匹配 5 条", searchState.title)
        assertEquals(listOf("待处理 1", "运行中 3", "异常 2"), searchState.pills.map { it.displayLabel })
        assertTrue(searchState.pills.none { it.selected })

        // Selected URGENT pill carries inline ×\uFE0E and clear TalkBack hint; total pills stays 3 (no 4th clear pill)
        val urgentSelected = HomeActiveHeaderBarLogic.resolveBarState(
            activeChatCount = 1,
            isSearching = false,
            counts = counts,
            selectedFilter = Wave3AndroidLogic.AttentionFilterMode.URGENT
        )
        assertEquals("活跃会话", urgentSelected.title)
        assertEquals(3, urgentSelected.pills.size)
        assertEquals("待处理 1 ×\uFE0E", urgentSelected.pills[0].displayLabel)
        assertTrue(urgentSelected.pills[0].selected)
        assertEquals("已选中待处理 1，再次点击取消筛选", urgentSelected.pills[0].contentDescription)
        assertEquals("运行中 3", urgentSelected.pills[1].displayLabel)
        assertFalse(urgentSelected.pills[1].selected)
        assertEquals("异常 2", urgentSelected.pills[2].displayLabel)
        assertFalse(urgentSelected.pills[2].selected)
    }
}
