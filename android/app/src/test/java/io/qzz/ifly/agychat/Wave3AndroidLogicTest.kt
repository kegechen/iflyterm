package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatTool
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.ConversationsPayload
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.SessionStateHelper
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests covering all 4 Wave 3 Android tracks:
 * - W3-A: 4-state attention counts, filter resolution, cross-host attention indicator
 * - W3-B: 5-item DoctorEngine report summary & safe-fix counting
 * - W3-C: CollabRoundtable v1 create validation, summary message dedup, countdown & consensus adoption
 * - W3-D: Tool Group 3-category summary + failed-first ordering, Thinking duration, Fed M3.5 & Phone mTLS bridge
 */
class Wave3AndroidLogicTest {

    private fun makeTab(pid: Long, runState: String, hasAgy: Boolean = true): AgyTabSummary =
        AgyTabSummary(
            wtPid = pid,
            agyPid = 0L,
            hasAgy = hasAgy,
            conversationId = "conv-$pid",
            bindSource = "test",
            title = "Tab $pid",
            cwd = "/work",
            runState = runState,
            preview = "",
            updatedAt = ""
        )

    @Test
    fun w3a_attentionCountsFilterAndCrossHostDot() {
        val tabs = listOf(
            makeTab(1L, SessionStateHelper.STATE_NEEDS_REVIEW),
            makeTab(2L, SessionStateHelper.STATE_RUNNING),
            makeTab(3L, SessionStateHelper.STATE_RUNNING),
            makeTab(4L, SessionStateHelper.STATE_ERROR),
            makeTab(5L, SessionStateHelper.STATE_IDLE),
            makeTab(6L, SessionStateHelper.STATE_RUNNING, hasAgy = false), // pure shell running excluded
            makeTab(7L, SessionStateHelper.STATE_ERROR, hasAgy = false) // error always surfaces in five-state
        )
        val counts = Wave3AndroidLogic.computeAttentionCounts(tabs)
        assertEquals(1, counts.urgent)
        assertEquals(2, counts.running)
        assertEquals(2, counts.error)
        assertFalse(counts.isEmpty)

        assertTrue(Wave3AndroidLogic.matchesAttentionFilter(tabs[0], Wave3AndroidLogic.AttentionFilterMode.URGENT))
        assertFalse(Wave3AndroidLogic.matchesAttentionFilter(tabs[1], Wave3AndroidLogic.AttentionFilterMode.URGENT))
        assertTrue(Wave3AndroidLogic.matchesAttentionFilter(tabs[1], Wave3AndroidLogic.AttentionFilterMode.RUNNING))
        assertFalse(Wave3AndroidLogic.matchesAttentionFilter(tabs[5], Wave3AndroidLogic.AttentionFilterMode.RUNNING))
        assertTrue(Wave3AndroidLogic.matchesAttentionFilter(tabs[3], Wave3AndroidLogic.AttentionFilterMode.ERROR))
        assertTrue(Wave3AndroidLogic.matchesAttentionFilter(tabs[6], Wave3AndroidLogic.AttentionFilterMode.ERROR))

        // Filter auto-clears if its count drops to 0
        val onlyRunning = Wave3AndroidLogic.AttentionCounts(urgent = 0, running = 2, error = 0)
        assertEquals(
            Wave3AndroidLogic.AttentionFilterMode.NONE,
            Wave3AndroidLogic.resolveActiveAttentionFilter(Wave3AndroidLogic.AttentionFilterMode.ERROR, onlyRunning)
        )
        assertEquals(
            Wave3AndroidLogic.AttentionFilterMode.RUNNING,
            Wave3AndroidLogic.resolveActiveAttentionFilter(Wave3AndroidLogic.AttentionFilterMode.RUNNING, onlyRunning)
        )

        // Cross-host attention ignores activeHostId and flags error > urgent
        val cached = mapOf(
            "host-a" to ConversationsPayload(tabs = listOf(makeTab(1L, SessionStateHelper.STATE_ERROR)), conversations = emptyList()),
            "host-b" to ConversationsPayload(tabs = listOf(makeTab(2L, SessionStateHelper.STATE_NEEDS_REVIEW)), conversations = emptyList()),
            "host-c" to ConversationsPayload(tabs = listOf(makeTab(3L, SessionStateHelper.STATE_ERROR)), conversations = emptyList())
        )
        val cross = Wave3AndroidLogic.computeCrossHostAttention("host-a", cached)
        assertTrue(cross.hasAny)
        assertEquals(2, cross.hostCount)
        assertTrue(cross.hasError)
        assertEquals(1, cross.urgentTotal)
        assertEquals(1, cross.errorTotal)
    }

    @Test
    fun w3b_doctorReportSummaryAndSafeFixCounts() {
        val report = Wave3AndroidLogic.DoctorReport(
            overallStatus = "warn",
            durationMs = 380L,
            checks = listOf(
                Wave3AndroidLogic.DoctorCheckItem("daemon_runtime", "守护进程", "warn", "陈旧备份", fixable = true, fixActionId = "restart_daemon_task", fixRisk = "confirm"),
                Wave3AndroidLogic.DoctorCheckItem("network_relay", "网络与中转", "ok", "在线"),
                Wave3AndroidLogic.DoctorCheckItem("hooks_and_guards", "Hook 护栏", "warn", "缺失", fixable = true, fixActionId = "reinstall_hooks", fixRisk = "safe"),
                Wave3AndroidLogic.DoctorCheckItem("voice_pipeline", "语音服务", "ok", "正常"),
                Wave3AndroidLogic.DoctorCheckItem("terminal_and_cache", "终端与缓存", "warn", "僵尸文件", fixable = true, fixActionId = "prune_dead_sessions", fixRisk = "safe")
            )
        )
        assertEquals(2, Wave3AndroidLogic.countSafeFixable(report))
        val unknownRiskReport = Wave3AndroidLogic.DoctorReport(
            overallStatus = "warn",
            durationMs = 100L,
            checks = listOf(
                Wave3AndroidLogic.DoctorCheckItem("x", "未知风险项", "warn", "待定", fixable = true, fixActionId = "act_x", fixRisk = "destructive")
            )
        )
        assertEquals(0, Wave3AndroidLogic.countSafeFixable(unknownRiskReport))
        val summary = Wave3AndroidLogic.summarizeDoctorReport(report)
        assertTrue(summary.contains("2 项正常"))
        assertTrue(summary.contains("3 项异常"))
        assertTrue(summary.contains("2 项可一键修复"))

        // Compact fix button labels & gateway-IP-redacted Doctor summary formatting (A3)
        assertEquals("重启守护服务", Wave3AndroidLogic.compactDoctorFixLabel("restart_daemon_via_task", "通过系统服务重启守护"))
        assertEquals("重启守护服务", Wave3AndroidLogic.compactDoctorFixLabel("custom", "通过系统服务重启守护"))
        assertEquals("一键修复", Wave3AndroidLogic.compactDoctorFixLabel("reinstall_hooks", ""))
        assertEquals("重装 Hook", Wave3AndroidLogic.compactDoctorFixLabel("reinstall_hooks", "重装 Hook"))

        val cleanedSummary = Wave3AndroidLogic.formatDoctorSummary(
            "语音前厅已就绪 · 模型 198-51-100-10-8300/deepseek-v4.1-flash",
            "ok"
        )
        assertEquals("语音前厅已就绪 · 模型\u00A0deepseek-v4.1-flash", cleanedSummary)
        assertEquals("检测通过", Wave3AndroidLogic.formatDoctorSummary("  ", "ok"))
        assertEquals("需要关注", Wave3AndroidLogic.formatDoctorSummary("", "warn"))
    }

    @Test
    fun w3c_roundtableValidationDedupCountdownAndConsensus() {
        assertNotNull(Wave3AndroidLogic.validateRoundtableCreate("", listOf("@a", "@b"), 2))
        assertNotNull(Wave3AndroidLogic.validateRoundtableCreate("议题", listOf("@a"), 2))
        assertNotNull(Wave3AndroidLogic.validateRoundtableCreate("议题", listOf("@a", "@b", "@c", "@d", "@e", "@f"), 2))
        assertNotNull(Wave3AndroidLogic.validateRoundtableCreate("议题", listOf("@a", "@b"), 4))
        assertNull(Wave3AndroidLogic.validateRoundtableCreate("评审语音状态机", listOf("@架构师", "@UI"), 2))

        val msgs = listOf(
            Wave3AndroidLogic.RoundtableMessage(msgId = "m1", kind = "opinion", content = "观点 1"),
            Wave3AndroidLogic.RoundtableMessage(msgId = "m2", kind = "summary", content = "重复汇总文本")
        )
        assertEquals(2, Wave3AndroidLogic.filterDisplayMessages(msgs, hasSummaryCard = false).size)
        assertEquals(1, Wave3AndroidLogic.filterDisplayMessages(msgs, hasSummaryCard = true).size)

        assertEquals("02:05", Wave3AndroidLogic.formatRoundtableDeadlineCountdown(125_000L, 0L))

        val rt = Wave3AndroidLogic.RoundtableRecord(
            roundtableId = "rt_1",
            topic = "审批防 TOCTOU",
            summaryCard = Wave3AndroidLogic.RoundtableSummaryCard(
                consensus = listOf("坚持两阶段 action_hash"),
                decisionsNeeded = listOf("默认超时 180s"),
                recommendedNextAction = "立即合并并上线"
            )
        )
        val adopted = Wave3AndroidLogic.buildAdoptConsensusText(rt)
        assertTrue(adopted.contains("坚持两阶段 action_hash"))
        assertTrue(adopted.contains("默认超时 180s"))
        assertTrue(adopted.contains("立即合并并上线"))
    }

    @Test
    fun w3d_toolCategoriesFailedFirstThinkingAndMobileBridge() {
        val tools = listOf(
            AgyChatTool(name = "read_file", summary = "a.kt", argsPreview = "", outputPreview = "", exitCode = 0, status = "done"),
            AgyChatTool(name = "grep_search", summary = "b.kt", argsPreview = "", outputPreview = "", exitCode = 0, status = "done"),
            AgyChatTool(name = "edit_file", summary = "c.kt", argsPreview = "", outputPreview = "", exitCode = 0, status = "done"),
            AgyChatTool(name = "run_command", summary = "gradle failed", argsPreview = "", outputPreview = "err", exitCode = 1, status = "error")
        )
        val summary = Wave3AndroidLogic.summarizeToolGroup(tools)
        assertEquals(2, summary.readCount)
        assertEquals(1, summary.editCount)
        assertEquals(1, summary.cmdCount)
        assertEquals(1, summary.failedCount)
        assertEquals("读文件 2 · 改代码 1 · 跑命令 1", summary.categoryText)

        val ordered = Wave3AndroidLogic.orderToolsFailedFirst(tools)
        assertEquals("error", ordered.first().status)
        assertEquals("run_command", ordered.first().name)

        assertEquals("思考中 6s", Wave3AndroidLogic.formatThinkingSummary(6L, isStreaming = true))
        assertEquals("已思考 14s", Wave3AndroidLogic.formatThinkingSummary(14L, isStreaming = false))

        assertEquals("120s 后失效", Wave3AndroidLogic.formatApprovalCountdown(120_000L, 0L))
        assertEquals("已过期", Wave3AndroidLogic.formatApprovalCountdown(1000L, 5000L))
        assertEquals("ABCDEF12", Wave3AndroidLogic.formatShortFingerprint("abcdef1234567890"))

        val relayA = HostProfile(
            id = "h1", name = "DevPC-Win", mode = ConnectionMode.RELAY,
            relayUrl = "wss://relay.example/v1", relayNodeId = "a".repeat(32), relayPcFp = "1".repeat(64)
        )
        val relayB = HostProfile(
            id = "h2", name = "MacMini-M4", mode = ConnectionMode.RELAY,
            relayUrl = "wss://relay.example/v1", relayNodeId = "b".repeat(32), relayPcFp = "2".repeat(64)
        )
        val directC = HostProfile(id = "h3", name = "DirectBox", mode = ConnectionMode.DIRECT, directUrl = "http://10.0.0.1:7681")
        assertFalse(Wave3AndroidLogic.canShowMobileBridgePairing(listOf(relayA, directC)))
        assertTrue(Wave3AndroidLogic.canShowMobileBridgePairing(listOf(relayA, relayB, directC)))
        assertEquals("macmini-m4", Wave3AndroidLogic.sanitizeHostHandleSuggestion("MacMini-M4", "b".repeat(32)))
    }
}
