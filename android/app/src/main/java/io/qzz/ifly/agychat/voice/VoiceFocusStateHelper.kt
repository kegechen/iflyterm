package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceDraftUpdatedEvent
import io.qzz.ifly.agychat.data.VoiceFocusStateEvent
import java.util.Locale

/**
 * Pure-JVM helper for mapping live `/api/voice/events` `focus_state` snapshots to
 * the 5-tier priority status bar presentation in [VoiceCallActivity].
 *
 * Strictly adheres to voice_assistant_readonly_upgrade.md §5.3:
 *   1. NEEDS_REVIEW (pending auth prompt / needs_review)
 *   2. ERROR
 *   3. MAIN_BUSY (main session running)
 *   4. BACKGROUND_BUSY (main idle, subagents / bg tasks running)
 *   5. WAITING_TIMER (waiting for scheduled timer)
 *   6. IDLE (calm green, with optional queued/draft hint)
 *   7. UNKNOWN (legacy PC server without focus_state -> fallback to static label)
 */
object VoiceFocusStateHelper {

    enum class FocusStatusLevel {
        NEEDS_REVIEW,
        ERROR,
        MAIN_BUSY,
        BACKGROUND_BUSY,
        WAITING_TIMER,
        IDLE,
        UNKNOWN
    }

    data class FocusBadgePresentation(
        val level: FocusStatusLevel,
        val text: String,
        val contentDescription: String
    )

    /**
     * Guards against stale or cross-session SSE frames leaking into the active focus badge.
     */
    fun acceptsForFocus(event: VoiceFocusStateEvent?, currentFocusWtPid: Long): Boolean {
        if (event == null || currentFocusWtPid <= 0L) return false
        return event.wtPid > 0L && event.wtPid == currentFocusWtPid
    }

    /**
     * Applies a lightweight `draft_updated` SSE event onto an existing focus state without
     * fabricating a full focus state for legacy servers or crossing `wt_pid` boundaries.
     */
    fun applyDraftUpdate(
        current: VoiceFocusStateEvent?,
        event: VoiceDraftUpdatedEvent,
        currentFocusWtPid: Long
    ): VoiceFocusStateEvent? {
        if (current == null || currentFocusWtPid <= 0L) return current
        if (event.wtPid <= 0L || event.wtPid != currentFocusWtPid) return current
        if (current.wtPid != currentFocusWtPid) return null
        return if (current.hasDraft == event.hasDraft) current else current.copy(hasDraft = event.hasDraft)
    }

    /**
     * Resolves the 5-tier priority level (+ IDLE) from a live [VoiceFocusStateEvent].
     */
    fun resolveLevel(state: VoiceFocusStateEvent): FocusStatusLevel {
        val busy = state.busyKind.trim().lowercase(Locale.ROOT)
        val main = state.mainRunState.trim().lowercase(Locale.ROOT)
        val eff = state.effectiveRunState.trim().lowercase(Locale.ROOT)

        // Tier 1: pending approval / needs review (highest priority)
        if (state.hasPendingAuthPrompt || busy == "needs_review" || main == "needs_review" || eff == "needs_review") {
            return FocusStatusLevel.NEEDS_REVIEW
        }
        // Tier 2: error
        if (busy == "error" || main == "error" || eff == "error") {
            return FocusStatusLevel.ERROR
        }
        // Tier 3: main session actively running
        if (busy == "main_busy" || main == "running") {
            return FocusStatusLevel.MAIN_BUSY
        }
        // Tier 4: main idle while subagents or background tasks are running
        if (busy == "subagent_only" || busy == "bg_task_only" || state.runningSubagents > 0 || state.runningBgTasks > 0) {
            return FocusStatusLevel.BACKGROUND_BUSY
        }
        // Tier 5: waiting on timer
        if (busy == "waiting_timer" || state.waitingTimers > 0 || main == "waiting" || eff == "waiting") {
            return FocusStatusLevel.WAITING_TIMER
        }
        // Fallback: unknown busy_kind with effective_run_state == "running" (aligned with Go computeVoiceBusyKind)
        if (eff == "running") {
            return FocusStatusLevel.MAIN_BUSY
        }
        // Tier 6: idle
        return FocusStatusLevel.IDLE
    }

    private fun compactReason(raw: String, maxChars: Int = 12): String {
        val cleaned = raw.trim().replace(Regex("\\s+"), " ")
        if (cleaned.isEmpty()) return ""
        return if (cleaned.length <= maxChars) cleaned else cleaned.take(maxChars - 1) + "…"
    }

    private fun buildAuxHints(state: VoiceFocusStateEvent): String {
        val parts = mutableListOf<String>()
        if (state.pendingQueueCount > 0) parts.add("待发${state.pendingQueueCount}")
        if (state.hasDraft) parts.add("草稿")
        return if (parts.isEmpty()) "" else "（${parts.joinToString(" · ")}）"
    }

    private fun buildBackgroundStatusText(state: VoiceFocusStateEvent): String {
        val subs = state.runningSubagents.coerceAtLeast(0)
        val tasks = state.runningBgTasks.coerceAtLeast(0)
        val busyDetail = when {
            subs > 0 && tasks > 0 -> "${subs}个子Agent/${tasks}个任务运行中"
            subs > 0 -> "${subs}个子Agent运行中"
            tasks > 0 -> "${tasks}个后台任务运行中"
            state.busyKind.equals("subagent_only", ignoreCase = true) -> "子Agent运行中"
            state.busyKind.equals("bg_task_only", ignoreCase = true) -> "后台任务运行中"
            else -> "后台任务运行中"
        }
        return "主会话空闲 · $busyDetail"
    }

    /**
     * Formats the top-bar badge label & accessibility description.
     * Falls back cleanly to legacy `"当前通话会话：$label"` when [state] is null or mismatched.
     */
    fun formatBadge(
        focusTitle: String,
        focusWtPid: Long,
        state: VoiceFocusStateEvent?
    ): FocusBadgePresentation {
        val label = focusTitle.trim().ifBlank { "会话 #$focusWtPid" }
        if (!acceptsForFocus(state, focusWtPid) || state == null) {
            val legacy = "当前通话会话：$label"
            return FocusBadgePresentation(
                level = FocusStatusLevel.UNKNOWN,
                text = legacy,
                contentDescription = legacy
            )
        }

        val level = resolveLevel(state)
        val aux = buildAuxHints(state)
        val reason = compactReason(state.stateReason)

        val statusLabel = when (level) {
            FocusStatusLevel.NEEDS_REVIEW -> when {
                state.hasPendingAuthPrompt -> "待确认 · 审批弹窗"
                reason.isNotEmpty() -> "待确认 · $reason"
                else -> "待确认"
            }
            FocusStatusLevel.ERROR -> if (reason.isNotEmpty()) "出错 · $reason" else "出错"
            FocusStatusLevel.MAIN_BUSY -> "主会话处理中"
            FocusStatusLevel.BACKGROUND_BUSY -> buildBackgroundStatusText(state)
            FocusStatusLevel.WAITING_TIMER -> if (state.waitingTimers > 1) {
                "等待${state.waitingTimers}个定时任务"
            } else {
                "等待定时任务"
            }
            FocusStatusLevel.IDLE -> "空闲"
            FocusStatusLevel.UNKNOWN -> ""
        }

        val displayText = if (statusLabel.isNotEmpty()) {
            "$label · $statusLabel$aux"
        } else {
            "当前通话会话：$label"
        }

        val spokenSummary = state.summaryCn.trim()
        val desc = buildString {
            append("当前通话会话：").append(label)
            if (statusLabel.isNotEmpty()) {
                append("，状态：").append(statusLabel)
            }
            if (spokenSummary.isNotEmpty() && !spokenSummary.equals(statusLabel, ignoreCase = true)) {
                append("，").append(spokenSummary)
            }
            if (state.pendingQueueCount > 0) {
                append("，待发送队列 ").append(state.pendingQueueCount).append(" 条")
            }
            if (state.hasDraft) {
                append("，有未发送草稿")
            }
        }

        return FocusBadgePresentation(
            level = level,
            text = displayText,
            contentDescription = desc
        )
    }
}
