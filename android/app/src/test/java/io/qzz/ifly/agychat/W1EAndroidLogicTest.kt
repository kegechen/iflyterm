package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyConversationSummary
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.SessionRoleSummary
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class W1EAndroidLogicTest {

    // =========================================================================
    // 1. Main-session idle decoupling (`main_run_state`) & send_error draft restore
    // =========================================================================

    @Test
    fun mainRunStateDecouplingAllowsSendWhenOnlySubagentsOrTimersRun() {
        // Aggregate state is "running" (e.g. background subagent/task), but main_run_state is "idle"
        assertEquals("idle", ChatStateDecoupler.resolveMainRunState("idle", "running"))
        assertFalse(ChatStateDecoupler.isMainSessionRunning("idle", "running"))
        assertFalse(
            ChatStateDecoupler.shouldShowStopButton(
                mainRunState = "idle",
                aggregateRunState = "running",
                hasPayload = false,
                isSending = false,
                isImportingImages = false
            )
        )
        assertFalse(ChatStateDecoupler.shouldAutoEnqueue("idle", "running"))
    }

    @Test
    fun mainRunStateRunningShowsStopAndAutoEnqueues() {
        assertTrue(ChatStateDecoupler.isMainSessionRunning("running", "running"))
        assertTrue(
            ChatStateDecoupler.shouldShowStopButton(
                mainRunState = "running",
                aggregateRunState = "running",
                hasPayload = false,
                isSending = false,
                isImportingImages = false
            )
        )
        assertFalse(
            ChatStateDecoupler.shouldShowStopButton(
                mainRunState = "running",
                aggregateRunState = "running",
                hasPayload = true,
                isSending = false,
                isImportingImages = false
            )
        )
        assertTrue(ChatStateDecoupler.shouldAutoEnqueue("running", "running"))
    }

    @Test
    fun legacyServerMissingMainRunStateFallsBackToAggregateRunState() {
        assertEquals("running", ChatStateDecoupler.resolveMainRunState("", "running"))
        assertEquals("waiting", ChatStateDecoupler.resolveMainRunState(null, "waiting"))
        assertEquals("idle", ChatStateDecoupler.resolveMainRunState("", ""))
        assertTrue(ChatStateDecoupler.isMainSessionRunning("", "running"))
        assertTrue(ChatStateDecoupler.shouldAutoEnqueue(null, "running"))
    }

    @Test
    fun sendErrorRestoresDraftOnlyWhenInputIsEmpty() {
        assertTrue(ChatStateDecoupler.shouldRestoreDraftOnSendError(""))
        assertTrue(ChatStateDecoupler.shouldRestoreDraftOnSendError("   \n\t "))
        assertTrue(ChatStateDecoupler.shouldRestoreDraftOnSendError(null))
        assertFalse(ChatStateDecoupler.shouldRestoreDraftOnSendError("用户刚打的新文字"))

        assertEquals(
            "终端正在等待权限/认证确认，请先处理顶栏提示",
            ChatStateDecoupler.formatSendErrorMessage("pending_auth_prompt", "blocked")
        )
        assertEquals(
            "当前会话正在处理跨机任务，请稍后再试",
            ChatStateDecoupler.formatSendErrorMessage("session_busy", "busy")
        )
        assertEquals(
            "发送失败：写入超时",
            ChatStateDecoupler.formatSendErrorMessage("internal", "写入超时")
        )
    }

    // =========================================================================
    // 2. On-demand Host Metrics thresholds, formatting & 2s anti-tap cooldown
    // =========================================================================

    @Test
    fun hostMetricsLoadTiersFollowWcagThresholds() {
        assertEquals(MetricLoadTier.NORMAL, HostMetricsHelper.loadTier(0.0))
        assertEquals(MetricLoadTier.NORMAL, HostMetricsHelper.loadTier(59.9))
        assertEquals(MetricLoadTier.WARN, HostMetricsHelper.loadTier(60.0))
        assertEquals(MetricLoadTier.WARN, HostMetricsHelper.loadTier(84.9))
        assertEquals(MetricLoadTier.CRITICAL, HostMetricsHelper.loadTier(85.0))
        assertEquals(MetricLoadTier.CRITICAL, HostMetricsHelper.loadTier(100.0))
        assertEquals(MetricLoadTier.NORMAL, HostMetricsHelper.loadTier(-1.0))
    }

    @Test
    fun hostMetricsFormattingAndRefreshCooldown() {
        assertEquals("--", HostMetricsHelper.formatPercent(-1.0))
        assertEquals("0%", HostMetricsHelper.formatPercent(0.0))
        assertEquals("42%", HostMetricsHelper.formatPercent(41.6))
        assertEquals("100%", HostMetricsHelper.formatPercent(120.0))

        val gb = 1024L * 1024L * 1024L
        assertEquals("16.0 / 32.0 GB", HostMetricsHelper.formatMemPair(16L * gb, 32L * gb))
        assertEquals("512 / 768 MB", HostMetricsHelper.formatMemPair(512L * 1024 * 1024, 768L * 1024 * 1024))
        assertEquals("内存信息暂不可用", HostMetricsHelper.formatMemPair(0L, 0L))

        assertEquals("运行 3 天 2 小时", HostMetricsHelper.formatUptimeCn(3L * 86400L + 2L * 3600L))
        assertEquals("运行 5 小时", HostMetricsHelper.formatUptimeCn(5L * 3600L))
        assertEquals("运行 12 分钟", HostMetricsHelper.formatUptimeCn(12L * 60L))
        assertEquals("16 核 · 运行 2 天", HostMetricsHelper.formatCpuSubtitle(16, 2L * 86400L))
        assertEquals("v1.2.0 · 4 活跃会话", HostMetricsHelper.formatVersionAndSessions("1.2.0", 4))
        assertEquals("Windows / amd64", HostMetricsHelper.formatOsArch("windows", "amd64"))

        // 2-second anti-tap cooldown
        assertTrue(HostMetricsHelper.canTriggerManualRefresh(0L, 1_000L, isLoading = false))
        assertFalse(HostMetricsHelper.canTriggerManualRefresh(1_000L, 2_500L, isLoading = false))
        assertTrue(HostMetricsHelper.canTriggerManualRefresh(1_000L, 3_000L, isLoading = false))
        assertFalse(HostMetricsHelper.canTriggerManualRefresh(1_000L, 9_000L, isLoading = true))
    }

    // =========================================================================
    // 3. Home single-row Role Filter Bar aggregation, promotion & overflow
    // =========================================================================

    private fun makeTab(cid: String, role: SessionRoleSummary?): AgyTabSummary = AgyTabSummary(
        wtPid = cid.hashCode().toLong().coerceAtLeast(1L),
        agyPid = 0L,
        hasAgy = true,
        title = cid,
        cwd = "",
        conversationId = cid,
        bindSource = "hook",
        runState = "idle",
        preview = "",
        updatedAt = "",
        role = role
    )

    private fun makeConv(cid: String, role: SessionRoleSummary?): AgyConversationSummary = AgyConversationSummary(
        conversationId = cid,
        title = cid,
        preview = "",
        updatedAt = "",
        messageCount = 1,
        boundPid = 0L,
        runState = "idle",
        role = role
    )

    @Test
    fun roleFilterCollectsDeduplicatesAndSortsByCountDesc() {
        val dev = SessionRoleSummary("engineer", "研发", "研发", "sky")
        val rev = SessionRoleSummary("reviewer", "评审官", "评审", "rose")
        val arch = SessionRoleSummary("architect", "架构师", "架构", "indigo")
        val tabs = listOf(
            makeTab("c1", dev),
            makeTab("c2", dev),
            makeTab("c3", rev),
            makeTab("c4", null)
        )
        // c1 duplicated in conversations must not be double counted; c5 adds arch
        val convs = listOf(
            makeConv("c1", dev),
            makeConv("c5", arch),
            makeConv("c6", rev),
            makeConv("c7", rev)
        )
        val entries = RoleFilterLogic.collectEntries(tabs, convs)
        assertEquals(3, entries.size)
        assertEquals("id:reviewer", entries[0].key)
        assertEquals(3, entries[0].count)
        assertEquals("id:engineer", entries[1].key)
        assertEquals(2, entries[1].count)
        assertEquals("id:architect", entries[2].key)
        assertEquals(1, entries[2].count)
    }

    @Test
    fun roleFilterPromotesSelectedOverflowRoleAndClearsMissingRole() {
        val entries = listOf(
            RoleFilterEntry("id:reviewer", "评审", "评审官", "rose", 4),
            RoleFilterEntry("id:engineer", "研发", "研发", "sky", 3),
            RoleFilterEntry("id:architect", "架构", "架构师", "indigo", 2),
            RoleFilterEntry("id:coordinator", "调度", "话事人", "amber", 1)
        )

        // Selected role is index 3 (would otherwise overflow when cap = 2): must promote to slot #0
        val promoted = RoleFilterLogic.packSingleRow(entries, activeKey = "id:coordinator", maxVisibleChips = 2)
        assertEquals("id:coordinator", promoted.resolvedActiveKey)
        assertEquals(listOf("id:coordinator", "id:reviewer"), promoted.visible.map { it.key })
        assertEquals(listOf("id:engineer", "id:architect"), promoted.overflow.map { it.key })

        // Disappeared role resets cleanly to ""
        val cleared = RoleFilterLogic.packSingleRow(entries, activeKey = "id:nonexistent", maxVisibleChips = 3)
        assertEquals("", cleared.resolvedActiveKey)
        assertEquals(3, cleared.visible.size)
        assertEquals(1, cleared.overflow.size)

        // Empty list returns empty pack
        val empty = RoleFilterLogic.packSingleRow(emptyList(), activeKey = "id:reviewer", maxVisibleChips = 3)
        assertTrue(empty.visible.isEmpty())
        assertTrue(empty.overflow.isEmpty())
        assertEquals("", empty.resolvedActiveKey)
    }

    @Test
    fun wsFallbackPreventsDuplicateExecutionWhenAlreadyReconciledOrSent() {
        val stillSending = mapOf("opt-1" to "sending")
        assertTrue(ChatStateDecoupler.shouldFallbackWsSendToHttp("opt-1", stillSending))

        // Legacy server without send_ack: snapshot already reconciled & removed opt-1 -> MUST NOT resend!
        assertFalse(ChatStateDecoupler.shouldFallbackWsSendToHttp("opt-1", emptyMap()))

        // Already acked ("sent") or failed -> MUST NOT resend!
        assertFalse(ChatStateDecoupler.shouldFallbackWsSendToHttp("opt-1", mapOf("opt-1" to "sent")))
        assertFalse(ChatStateDecoupler.shouldFallbackWsSendToHttp("opt-1", mapOf("opt-1" to "failed")))
    }

    @Test
    fun plainShellCommandHidesInitialRoleQuickSelect() {
        assertTrue(RoleFilterLogic.isPlainShellCommand("pwsh"))
        assertTrue(RoleFilterLogic.isPlainShellCommand("C:\\Windows\\System32\\cmd.exe /k"))
        assertTrue(RoleFilterLogic.isPlainShellCommand("/bin/zsh"))
        assertTrue(RoleFilterLogic.isPlainShellCommand("bash -l"))
        assertFalse(RoleFilterLogic.isPlainShellCommand("agy"))
        assertFalse(RoleFilterLogic.isPlainShellCommand("claude --model sonnet"))
        assertFalse(RoleFilterLogic.isPlainShellCommand("codex"))
        assertFalse(RoleFilterLogic.isPlainShellCommand("astudio"))
    }
}
