package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceDraftUpdatedEvent
import io.qzz.ifly.agychat.data.VoiceFocusStateEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for live `/api/voice/events` `focus_state` 5-tier priority mapping,
 * cross-`wt_pid` isolation, legacy server null fallback, and `draft_updated` compatibility.
 */
class VoiceFocusStateTest {

    @Test
    fun priorityTier1_pendingApprovalOverridesErrorAndMainBusy() {
        val state = VoiceFocusStateEvent(
            wtPid = 1001L,
            effectiveRunState = "needs_review",
            mainRunState = "error",
            busyKind = "main_busy",
            runningSubagents = 2,
            runningBgTasks = 1,
            hasPendingAuthPrompt = true,
            summaryCn = "当前有权限弹窗待审批"
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.NEEDS_REVIEW, VoiceFocusStateHelper.resolveLevel(state))
        val pres = VoiceFocusStateHelper.formatBadge("iflyterm开发", 1001L, state)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.NEEDS_REVIEW, pres.level)
        assertTrue(pres.text.contains("iflyterm开发"))
        assertTrue(pres.text.contains("待确认"))
        assertTrue(pres.contentDescription.contains("权限弹窗待审批"))
    }

    @Test
    fun priorityTier2_errorOverridesMainBusyAndSubagents() {
        val state = VoiceFocusStateEvent(
            wtPid = 1002L,
            effectiveRunState = "error",
            mainRunState = "error",
            busyKind = "error",
            stateReason = "上游鉴权失败",
            runningSubagents = 1,
            runningBgTasks = 2
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.ERROR, VoiceFocusStateHelper.resolveLevel(state))
        val pres = VoiceFocusStateHelper.formatBadge("后端服务", 1002L, state)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.ERROR, pres.level)
        assertTrue(pres.text.contains("出错"))
        assertTrue(pres.text.contains("上游鉴权失败"))
    }

    @Test
    fun priorityTier3_mainBusyTakesPrecedenceOverBackgroundWork() {
        val state = VoiceFocusStateEvent(
            wtPid = 1003L,
            effectiveRunState = "running",
            mainRunState = "running",
            busyKind = "main_busy",
            runningSubagents = 2,
            runningBgTasks = 1
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.MAIN_BUSY, VoiceFocusStateHelper.resolveLevel(state))
        val pres = VoiceFocusStateHelper.formatBadge("重构任务", 1003L, state)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.MAIN_BUSY, pres.level)
        assertTrue(pres.text.contains("主会话处理中"))
    }

    @Test
    fun priorityTier4_mainIdleWithSubagentsAndBgTasksNeverMisclassifiedAsMainBusy() {
        val subAndTask = VoiceFocusStateEvent(
            wtPid = 1004L,
            effectiveRunState = "running",
            mainRunState = "idle",
            busyKind = "subagent_only",
            runningSubagents = 2,
            runningBgTasks = 1,
            summaryCn = "主会话空闲，后台有2个子Agent和1个构建任务在跑"
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.BACKGROUND_BUSY, VoiceFocusStateHelper.resolveLevel(subAndTask))
        val pres1 = VoiceFocusStateHelper.formatBadge("老A", 1004L, subAndTask)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.BACKGROUND_BUSY, pres1.level)
        assertTrue(pres1.text.contains("主会话空闲"))
        assertTrue(pres1.text.contains("2个子Agent/1个任务运行中"))
        assertFalse(pres1.text.contains("主会话处理中"))

        val bgTaskOnly = VoiceFocusStateEvent(
            wtPid = 1004L,
            effectiveRunState = "running",
            mainRunState = "idle",
            busyKind = "bg_task_only",
            runningSubagents = 0,
            runningBgTasks = 1
        )
        val pres2 = VoiceFocusStateHelper.formatBadge("老A", 1004L, bgTaskOnly)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.BACKGROUND_BUSY, pres2.level)
        assertTrue(pres2.text.contains("主会话空闲 · 1个后台任务运行中"))
    }

    @Test
    fun priorityTier5_waitingTimerAndTier6IdleWithQueueAndDraft() {
        val waiting = VoiceFocusStateEvent(
            wtPid = 1005L,
            effectiveRunState = "waiting",
            mainRunState = "waiting",
            busyKind = "waiting_timer",
            waitingTimers = 1
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.WAITING_TIMER, VoiceFocusStateHelper.resolveLevel(waiting))
        val presWait = VoiceFocusStateHelper.formatBadge("巡检", 1005L, waiting)
        assertTrue(presWait.text.contains("等待定时任务"))

        val idle = VoiceFocusStateEvent(
            wtPid = 1005L,
            effectiveRunState = "idle",
            mainRunState = "idle",
            busyKind = "idle",
            pendingQueueCount = 2,
            hasDraft = true
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.IDLE, VoiceFocusStateHelper.resolveLevel(idle))
        val presIdle = VoiceFocusStateHelper.formatBadge("巡检", 1005L, idle)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.IDLE, presIdle.level)
        assertTrue(presIdle.text.contains("空闲"))
        assertTrue(presIdle.text.contains("待发2"))
        assertTrue(presIdle.text.contains("草稿"))
        assertTrue(presIdle.contentDescription.contains("待发送队列 2 条"))
        assertTrue(presIdle.contentDescription.contains("有未发送草稿"))
    }

    @Test
    fun legacyServerNullFallback_preservesOriginalStaticLabel() {
        val pres = VoiceFocusStateHelper.formatBadge("前端开发", 2001L, null)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.UNKNOWN, pres.level)
        assertEquals("当前通话会话：前端开发", pres.text)
        assertEquals("当前通话会话：前端开发", pres.contentDescription)

        val blankTitle = VoiceFocusStateHelper.formatBadge("", 2001L, null)
        assertEquals("当前通话会话：会话 #2001", blankTitle.text)
    }

    @Test
    fun crossWtPidIsolation_rejectsStaleOrForeignSessionEvents() {
        val foreignState = VoiceFocusStateEvent(
            wtPid = 9999L,
            effectiveRunState = "error",
            mainRunState = "error",
            busyKind = "error"
        )
        assertFalse(VoiceFocusStateHelper.acceptsForFocus(foreignState, 1001L))
        assertFalse(VoiceFocusStateHelper.acceptsForFocus(foreignState, 0L))
        assertTrue(VoiceFocusStateHelper.acceptsForFocus(foreignState, 9999L))

        val pres = VoiceFocusStateHelper.formatBadge("目标会话", 1001L, foreignState)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.UNKNOWN, pres.level)
        assertEquals("当前通话会话：目标会话", pres.text)
    }

    @Test
    fun draftUpdatedEvent_updatesOnlyMatchingFocusState() {
        val cur = VoiceFocusStateEvent(wtPid = 3001L, busyKind = "idle", hasDraft = false)
        // Foreign pid ignored
        val unchanged = VoiceFocusStateHelper.applyDraftUpdate(
            current = cur,
            event = VoiceDraftUpdatedEvent(wtPid = 9999L, hasDraft = true),
            currentFocusWtPid = 3001L
        )
        assertNotNull(unchanged)
        assertFalse(unchanged!!.hasDraft)

        // Matching pid updates hasDraft
        val updated = VoiceFocusStateHelper.applyDraftUpdate(
            current = cur,
            event = VoiceDraftUpdatedEvent(wtPid = 3001L, hasDraft = true, draftChars = 42),
            currentFocusWtPid = 3001L
        )
        assertNotNull(updated)
        assertTrue(updated!!.hasDraft)

        // Null state (legacy server) remains null without fabricating focus_state
        val stillNull = VoiceFocusStateHelper.applyDraftUpdate(
            current = null,
            event = VoiceDraftUpdatedEvent(wtPid = 3001L, hasDraft = true),
            currentFocusWtPid = 3001L
        )
        assertNull(stillNull)
    }

    @Test
    fun unknownBusyKindWithRunningEffectiveState_fallsBackToMainBusy() {
        val state = VoiceFocusStateEvent(
            wtPid = 1006L,
            effectiveRunState = "running",
            mainRunState = "",
            busyKind = "future_unknown_kind"
        )
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.MAIN_BUSY, VoiceFocusStateHelper.resolveLevel(state))
        val pres = VoiceFocusStateHelper.formatBadge("未来版本", 1006L, state)
        assertEquals(VoiceFocusStateHelper.FocusStatusLevel.MAIN_BUSY, pres.level)
        assertTrue(pres.text.contains("主会话处理中"))
    }
}
