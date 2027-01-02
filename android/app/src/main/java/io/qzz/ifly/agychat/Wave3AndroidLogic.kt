package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatTool
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.ConversationsPayload
import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.data.SessionStateHelper
import java.util.Locale

/**
 * Pure-JVM domain logic & immutable data models for iFlyTerm v1.2.0 Wave 3 (Android):
 * - W3-A: 4-state attention summary strip & cross-host attention indicator
 * - W3-B: 5-item DoctorEngine health diagnostics & safe/confirm auto-fix rules
 * - W3-C: Controlled multi-model CollabRoundtable v1 validation, dedup, countdown & consensus adoption
 * - W3-D: Tool Group 3-category summary + failed-first ordering, Thinking duration formatting,
 *         Federation M3.5 approval ticket countdown & Phone mTLS dual-fingerprint bridge pairing
 */
object Wave3AndroidLogic {

    // =========================================================================
    // W3-A: 4-State Attention Strip + Cross-Host Attention Indicator
    // =========================================================================

    enum class AttentionFilterMode(val wireKey: String) {
        NONE(""),
        URGENT("urgent"),
        RUNNING("running"),
        ERROR("error")
    }

    data class AttentionCounts(
        val urgent: Int = 0,
        val running: Int = 0,
        val error: Int = 0
    ) {
        val total: Int get() = urgent + running + error
        val isEmpty: Boolean get() = total == 0
    }

    data class CrossHostAttentionSummary(
        val hostCount: Int = 0,
        val hasError: Boolean = false,
        val urgentTotal: Int = 0,
        val errorTotal: Int = 0
    ) {
        val hasAny: Boolean get() = hostCount > 0 && (urgentTotal > 0 || errorTotal > 0)
        val totalItems: Int get() = urgentTotal + errorTotal
    }

    fun computeAttentionCounts(tabs: List<AgyTabSummary>): AttentionCounts {
        var urgent = 0
        var running = 0
        var error = 0
        for (t in tabs) {
            if (!SessionStateHelper.isFiveStateTab(t.hasAgy, t.runState)) continue
            when (t.runState) {
                SessionStateHelper.STATE_NEEDS_REVIEW -> urgent++
                SessionStateHelper.STATE_RUNNING -> running++
                SessionStateHelper.STATE_ERROR -> error++
            }
        }
        return AttentionCounts(urgent = urgent, running = running, error = error)
    }

    fun resolveActiveAttentionFilter(
        current: AttentionFilterMode,
        counts: AttentionCounts
    ): AttentionFilterMode = when (current) {
        AttentionFilterMode.URGENT -> if (counts.urgent > 0) current else AttentionFilterMode.NONE
        AttentionFilterMode.RUNNING -> if (counts.running > 0) current else AttentionFilterMode.NONE
        AttentionFilterMode.ERROR -> if (counts.error > 0) current else AttentionFilterMode.NONE
        AttentionFilterMode.NONE -> AttentionFilterMode.NONE
    }

    fun matchesAttentionFilter(tab: AgyTabSummary, filter: AttentionFilterMode): Boolean {
        if (filter == AttentionFilterMode.NONE) return true
        if (!SessionStateHelper.isFiveStateTab(tab.hasAgy, tab.runState)) return false
        return when (filter) {
            AttentionFilterMode.URGENT -> tab.runState == SessionStateHelper.STATE_NEEDS_REVIEW
            AttentionFilterMode.RUNNING -> tab.runState == SessionStateHelper.STATE_RUNNING
            AttentionFilterMode.ERROR -> tab.runState == SessionStateHelper.STATE_ERROR
            AttentionFilterMode.NONE -> true
        }
    }

    fun computeCrossHostAttention(
        activeHostId: String,
        cachedByHostId: Map<String, ConversationsPayload>
    ): CrossHostAttentionSummary {
        var hostsWithAttention = 0
        var hasError = false
        var urgentTotal = 0
        var errorTotal = 0
        for ((hostId, payload) in cachedByHostId) {
            if (hostId == activeHostId) continue
            val c = computeAttentionCounts(payload.tabs)
            if (c.urgent > 0 || c.error > 0) {
                hostsWithAttention++
                urgentTotal += c.urgent
                errorTotal += c.error
                if (c.error > 0) hasError = true
            }
        }
        return CrossHostAttentionSummary(
            hostCount = hostsWithAttention,
            hasError = hasError,
            urgentTotal = urgentTotal,
            errorTotal = errorTotal
        )
    }

    // =========================================================================
    // W3-B: DoctorEngine 5-Item Health Diagnostics & Auto-Fix
    // =========================================================================

    data class DoctorCheckItem(
        val id: String,
        val title: String,
        val status: String, // "ok" | "warn" | "error"
        val summary: String,
        val detail: String = "",
        val fixable: Boolean = false,
        val fixActionId: String = "",
        val fixLabel: String = "",
        val fixRisk: String = "safe", // "safe" | "confirm"
        val durationMs: Long = 0L
    )

    data class DoctorReport(
        val overallStatus: String, // "ok" | "warn" | "error"
        val generatedAtMs: Long = 0L,
        val appVersion: String = "",
        val os: String = "",
        val arch: String = "",
        val durationMs: Long = 0L,
        val checks: List<DoctorCheckItem> = emptyList()
    )

    data class DoctorFixActionResult(
        val actionId: String,
        val ok: Boolean,
        val message: String
    )

    data class DoctorFixResponse(
        val ok: Boolean,
        val results: List<DoctorFixActionResult>,
        val report: DoctorReport?
    )

    fun countSafeFixable(report: DoctorReport): Int =
        report.checks.count { it.status != "ok" && it.fixable && it.fixRisk == "safe" && it.fixActionId.isNotBlank() }

    private val DOCTOR_GATEWAY_IP_PREFIX_RE = Regex(
        """(?<!\S)(?:\d{1,3}(?:[.-]\d{1,3}){3}(?:[-:]\d{2,5})?)/"""
    )
    private val DOCTOR_MULTI_DOTS_RE = Regex("""\.{4,}""")

    /**
     * Shortens verbose server fix action labels so Doctor row buttons fit cleanly on 360dp phones
     * without mid-word ellipsis truncation (e.g. `通过系统服务重启守护` -> `重启守护服务`).
     */
    fun compactDoctorFixLabel(fixActionId: String, rawLabel: String): String {
        val raw = rawLabel.trim()
        val idLow = fixActionId.trim().lowercase(Locale.ROOT)
        if (idLow.contains("restart") && idLow.contains("daemon")) {
            return "重启守护服务"
        }
        if (raw.isEmpty()) return "一键修复"
        if (raw.contains("通过系统服务重启守护")) return "重启守护服务"
        if (raw.startsWith("通过系统服务") && raw.length > 6) {
            return raw.removePrefix("通过系统服务").trim().ifEmpty { "重启守护服务" }
        }
        return raw
    }

    /**
     * Formats Doctor check summary for mobile cards:
     * - Strips raw IP/port gateway provider prefixes before `/` (e.g. `10-0-0-1-8300/model` -> `model`)
     *   so long unbroken slugs do not split CJK words (`模 / 型`) or expose gateway IP segments.
     * - Uses non-breaking space after `模型` to keep the word intact across line wraps.
     */
    fun formatDoctorSummary(rawSummary: String, status: String): String {
        val trimmed = rawSummary.trim()
        if (trimmed.isEmpty()) {
            return if (status == "ok") "检测通过" else "需要关注"
        }
        var out = DOCTOR_GATEWAY_IP_PREFIX_RE.replace(trimmed, "")
        out = out.replace("模型 ", "模型\u00A0")
        out = DOCTOR_MULTI_DOTS_RE.replace(out, "…")
        return out.trim()
    }

    fun summarizeDoctorReport(report: DoctorReport): String {
        val total = report.checks.size
        val okCount = report.checks.count { it.status == "ok" }
        val issueCount = total - okCount
        val safeFixCount = countSafeFixable(report)
        return if (issueCount == 0 && report.overallStatus == "ok") {
            "全部 $total 项检测正常 · 服务与链路健康"
        } else if (safeFixCount > 0) {
            "$total 项检测：$okCount 项正常 · $issueCount 项异常（$safeFixCount 项可一键修复）"
        } else {
            "$total 项检测：$okCount 项正常 · $issueCount 项需关注"
        }
    }

    // =========================================================================
    // W3-C: CollabRoundtable v1 / v2 / v3 (Controlled Multi-Model Meeting Room)
    // =========================================================================

    const val ROUNDTABLE_MIN_SEATS = 2
    const val ROUNDTABLE_MAX_SEATS = 5
    const val ROUNDTABLE_MIN_ROUNDS = 1
    const val ROUNDTABLE_MAX_ROUNDS = 3
    const val ROUNDTABLE_V3_CREATE_MAX_ROUNDS = 4
    const val ROUNDTABLE_DEFAULT_ROUNDS = 3
    const val ROUNDTABLE_SCHEMA_VERSION_V3 = 3
    const val ROUNDTABLE_INTERJECT_HARD_MAX_ROUNDS = 6
    const val ROUNDTABLE_INTERJECT_HARD_MAX_COUNT = 4

    /**
     * Lightweight roundtable summary pushed in `GET /api/agy/conversations` (`active_roundtables[]`)
     * and derived from `RoundtableRecord` for the Home single-slot entry bar.
     */
    data class RoundtableOverview(
        val roundtableId: String,
        val topic: String = "",
        val status: String = "RUNNING", // "RUNNING" | "CONVERGING" | "DONE" | "STOPPED" | "TIMED_OUT"
        val currentRound: Int = 1,
        val maxRounds: Int = ROUNDTABLE_DEFAULT_ROUNDS,
        val roundPhase: String = "",
        val speakingAlias: String = "",
        val queuedCount: Int = 0,
        val thinkingCount: Int = 0,
        val seatCount: Int = 0,
        val agreedCount: Int = 0,
        val disputedCount: Int = 0,
        val updatedAtMs: Long = 0L
    )

    data class RoundtableListPayload(
        val ok: Boolean = true,
        val roundtables: List<RoundtableRecord> = emptyList(),
        val total: Int = 0,
        val activeCount: Int = 0,
        val historyCount: Int = 0,
        val hasMore: Boolean = false
    )

    data class RoundtableSeat(
        val seatId: String,
        val wtPid: Long = 0L,
        val conversationId: String = "",
        val shortCode: String = "",
        val alias: String = "",
        val roleBadge: String = "",
        val colorSlot: String = "slate",
        val provider: String = "",
        val hostHandle: String = "",
        val state: String = "pending", // "pending" | "queued" | "thinking" | "queued_to_speak" | "speaking" | "replied" | "failed" | "timed_out" | "skipped" | "stopped"
        val errorReason: String = "",
        val lastReqId: String = "",
        val replyCount: Int = 0,
        val retryCount: Int = 0,
        val queuePosition: Int = 0,
        val thinkingStartedAtMs: Long = 0L,
        val thoughtCompletedAtMs: Long = 0L,
        val spokenAtMs: Long = 0L,
        val thinkingDurationMs: Long = 0L,
        val speakOrder: Int = 0
    )

    data class RoundtableDebateSections(
        val agrees: List<String> = emptyList(),
        val disagrees: List<String> = emptyList(),
        val additions: List<String> = emptyList()
    ) {
        val isEmpty: Boolean
            get() = agrees.isEmpty() && disagrees.isEmpty() && additions.isEmpty()
    }

    data class RoundtableStance(
        val targetSeat: String = "",
        val position: String = "", // "support" | "oppose" | "reserve"
        val reason: String = ""
    )

    data class RoundtableVoteProposal(
        val proposalId: String = "",
        val title: String = "",
        val summary: String = ""
    )

    data class RoundtableVote(
        val proposalId: String = "",
        val title: String = "",
        val choice: String = "", // normalized: "approve" | "reject" | "reserve"
        val rawStance: String = "",
        val reason: String = ""
    )

    data class RoundtableVoterBallot(
        val seatId: String = "",
        val alias: String = "",
        val colorSlot: String = "slate",
        val choice: String = "", // normalized: "approve" | "reject" | "reserve"
        val reason: String = ""
    )

    data class RoundtableVoteTally(
        val proposalId: String = "",
        val topic: String = "",
        val approveCount: Int = 0,
        val rejectCount: Int = 0,
        val reserveCount: Int = 0,
        val totalVoters: Int = 0,
        val unvotedSeats: List<String> = emptyList(),
        val outcome: String = "", // "agreed" | "disputed" | "rejected" | ""
        val outcomeReason: String = "",
        val decisionPrompt: String = "",
        val voters: List<RoundtableVoterBallot> = emptyList(),
        val positions: List<RoundtablePosition> = emptyList()
    )

    data class RoundtableMessage(
        val msgId: String,
        val round: Int = 1,
        val seatId: String = "",
        val alias: String = "",
        val roleBadge: String = "",
        val colorSlot: String = "slate",
        val kind: String = "opinion", // "topic" | "opinion" | "rebuttal" | "vote" | "user_interject" | "summary" | "system"
        val content: String = "",
        val reqId: String = "",
        val createdAtMs: Long = 0L,
        val structuredSections: RoundtableDebateSections? = null,
        val stance: String = "",
        val speakOrder: Int = 0,
        val thoughtCompletedAtMs: Long = 0L,
        val spokenAtMs: Long = 0L,
        val thinkingDurationMs: Long = 0L,
        val stances: List<RoundtableStance> = emptyList(),
        val finalThought: String = "",
        val votes: List<RoundtableVote> = emptyList()
    ) {
        val finalView: String get() = finalThought
    }

    data class RoundtablePosition(
        val seat: String,
        val colorSlot: String = "slate",
        val stance: String
    )

    data class RoundtableDivergence(
        val point: String,
        val positions: List<RoundtablePosition> = emptyList()
    )

    data class RoundtableDissent(
        val seat: String,
        val colorSlot: String = "slate",
        val point: String = "",
        val reason: String = ""
    )

    data class RoundtableSummaryCard(
        val consensus: List<String> = emptyList(),
        val divergences: List<RoundtableDivergence> = emptyList(),
        val dissents: List<RoundtableDissent> = emptyList(),
        val decisionsNeeded: List<String> = emptyList(),
        val recommendedNextAction: String = "",
        val generatedBy: String = "", // "voice_llm" | "markdown_fallback" | "rule_fallback" | "vote_tally"
        val voteTally: List<RoundtableVoteTally> = emptyList(),
        val agreedItems: List<RoundtableVoteTally> = emptyList(),
        val disputedItems: List<RoundtableVoteTally> = emptyList(),
        val rejectedItems: List<RoundtableVoteTally> = emptyList()
    )

    data class RoundtableRecord(
        val roundtableId: String,
        val topic: String,
        val mode: String = "review", // "review" | "brainstorm"
        val status: String = "RUNNING", // "RUNNING" | "CONVERGING" | "DONE" | "STOPPED" | "TIMED_OUT"
        val roundPhase: String = "", // "initial_opinions" | "cross_debate" | "preparing_vote" | "formal_vote" | "followup" | "converging" | "completed"
        val currentRound: Int = 1,
        val maxRounds: Int = ROUNDTABLE_DEFAULT_ROUNDS,
        val autoAdvance: Boolean = true,
        val autoConverge: Boolean = true,
        val interjectCount: Int = 0,
        val eventSeq: Long = 0L,
        val roundTimeoutSec: Int = 180,
        val roundDeadlineMs: Long = 0L,
        val createdAtMs: Long = 0L,
        val updatedAtMs: Long = 0L,
        val seats: List<RoundtableSeat> = emptyList(),
        val messages: List<RoundtableMessage> = emptyList(),
        val summaryCard: RoundtableSummaryCard? = null,
        val schemaVersion: Int = 0,
        val speakQueue: List<String> = emptyList(),
        val activeSpeakerSeatId: String = "",
        val speakPacingMs: Long = 0L,
        val voteProposals: List<RoundtableVoteProposal> = emptyList(),
        val messageCount: Int = 0,
        val latestMessagePreview: String = "",
        val noteInterjectCount: Int = 0
    ) {
        val effectiveMessageCount: Int get() = maxOf(messageCount, messages.size)

        fun toOverview(): RoundtableOverview {
            val speakingSeat = seats.firstOrNull {
                (activeSpeakerSeatId.isNotBlank() && it.seatId == activeSpeakerSeatId) ||
                    it.state.equals("speaking", ignoreCase = true)
            }
            val speakingAlias = speakingSeat?.let { s ->
                s.alias.trim().ifEmpty { s.roleBadge.trim().ifEmpty { s.shortCode.trim() } }
            }.orEmpty()
            val queuedCnt = maxOf(
                speakQueue.size,
                seats.count { it.state.equals("queued_to_speak", ignoreCase = true) }
            )
            val thinkingCnt = seats.count {
                val st = it.state.trim().lowercase(Locale.ROOT)
                st == "thinking" || st == "pending" || st == "queued"
            }
            val (agreedCnt, disputedCnt) = computeSummaryConclusionCounts(summaryCard)
            return RoundtableOverview(
                roundtableId = roundtableId,
                topic = topic,
                status = status,
                currentRound = currentRound,
                maxRounds = maxRounds,
                roundPhase = roundPhase,
                speakingAlias = speakingAlias,
                queuedCount = queuedCnt,
                thinkingCount = thinkingCnt,
                seatCount = seats.size,
                agreedCount = agreedCnt,
                disputedCount = disputedCnt,
                updatedAtMs = updatedAtMs
            )
        }
    }

    data class RoundtableInterjectResult(
        val ok: Boolean = true,
        val roundtable: RoundtableRecord,
        val message: RoundtableMessage? = null,
        val triggeredRound: Int = 0
    )

    data class RoundtableUpdateEvent(
        val roundtableId: String,
        val eventSeq: Long = 0L,
        val status: String = "",
        val roundPhase: String = "",
        val currentRound: Int = 0,
        val maxRounds: Int = 0,
        val roundDeadlineMs: Long = 0L,
        val changedSeatId: String = "",
        val seats: List<RoundtableSeat>? = null,
        val latestMsgId: String = "",
        val latestMessage: RoundtableMessage? = null,
        val summaryCard: RoundtableSummaryCard? = null,
        val schemaVersion: Int = 0,
        val hasSpeakQueue: Boolean = false,
        val speakQueue: List<String> = emptyList(),
        val hasActiveSpeakerSeatId: Boolean = false,
        val activeSpeakerSeatId: String = "",
        val hasVoteProposals: Boolean = false,
        val voteProposals: List<RoundtableVoteProposal> = emptyList(),
        val updatedAtMs: Long = 0L,
        val topic: String = ""
    )

    const val ROUNDTABLE_PREPARING_VOTE_TOAST = "正在提炼第 3 轮投票议案，请稍候"
    const val ROUNDTABLE_CONVERGING_TOAST = "正在汇总结论，请稍候再操作"

    /**
     * Pure-JVM summary conclusion counter aligned 1:1 with Go `buildRoundtableOverview`
     * (`server/collab_roundtable_v3.go`) and Web `normalizeActiveRoundtableOverview`
     * (`server/assets/web/wave3_panels.js`).
     *
     * When any vote summary array is present (`voteTally`, `agreedItems`, or `disputedItems`),
     * both counts strictly come from `agreedItems.size` and `disputedItems.size` (even if one or
     * both are 0, e.g. all proposals rejected) instead of leaking legacy `consensus`/`dissents`.
     * Otherwise falls back to legacy `consensus` and `dissents`.
     */
    fun computeSummaryConclusionCounts(summaryCard: RoundtableSummaryCard?): Pair<Int, Int> {
        if (summaryCard == null) return 0 to 0
        val hasVoteSummary = summaryCard.voteTally.isNotEmpty() ||
            summaryCard.agreedItems.isNotEmpty() ||
            summaryCard.disputedItems.isNotEmpty()
        return if (hasVoteSummary) {
            summaryCard.agreedItems.size to summaryCard.disputedItems.size
        } else {
            summaryCard.consensus.count { it.isNotBlank() } to summaryCard.dissents.size
        }
    }

    /**
     * Resolves `(agreedCount, disputedCount)` for incremental WS overview synchronization
     * (`ChatSessionStore.syncRoundtableUpdateAcrossCaches`): recomputes via
     * [computeSummaryConclusionCounts] when `summaryCard != null`, or preserves cached counts
     * when the delta event does not carry a `summaryCard`.
     */
    fun resolveOverviewConclusionCounts(
        summaryCard: RoundtableSummaryCard?,
        existingAgreedCount: Int = 0,
        existingDisputedCount: Int = 0
    ): Pair<Int, Int> {
        if (summaryCard == null) {
            return existingAgreedCount.coerceAtLeast(0) to existingDisputedCount.coerceAtLeast(0)
        }
        return computeSummaryConclusionCounts(summaryCard)
    }

    fun isRoundtablePreparingVote(rt: RoundtableRecord): Boolean {
        return rt.status.trim().equals("RUNNING", ignoreCase = true) &&
            rt.roundPhase.trim().equals("preparing_vote", ignoreCase = true)
    }

    private fun isRoundtableSeatInFlightState(raw: String): Boolean {
        return when (raw.trim().lowercase(Locale.ROOT)) {
            "replied", "spoken", "failed", "timed_out", "skipped", "stopped" -> false
            else -> true
        }
    }

    /**
     * Pure-JVM visibility/click guard for the "再聊一轮" (`btnNextRound`) control, aligned with
     * Web `renderRoundtableDockCtrlHtml` and Go `/next` + `/interject` 409 rules.
     */
    fun canTriggerAnotherRound(rt: RoundtableRecord): Boolean {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING") return false
        if (isRoundtablePreparingVote(rt)) return false
        val isRunning = statusUp == "RUNNING"
        val inFlight = isRunning && rt.seats.any { isRoundtableSeatInFlightState(it.state) }
        if (inFlight) return false
        val anyReplied = rt.seats.any {
            val s = it.state.trim().lowercase(Locale.ROOT)
            s == "replied" || s == "spoken" || it.replyCount > 0
        }
        if (!anyReplied) return false
        if (rt.currentRound >= ROUNDTABLE_INTERJECT_HARD_MAX_ROUNDS) return false
        return if (isRunning) {
            rt.currentRound < rt.maxRounds
        } else {
            rt.interjectCount < ROUNDTABLE_INTERJECT_HARD_MAX_COUNT
        }
    }

    /**
     * Pure-JVM visibility guard for failed/timed-out seat card action ("重试此席" / "单独追问此席").
     * Hidden during `CONVERGING` and `RUNNING + preparing_vote` to prevent 409 `proposal_preparing`.
     */
    fun canRetryRoundtableSeat(rt: RoundtableRecord): Boolean {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING") return false
        if (isRoundtablePreparingVote(rt)) return false
        return true
    }

    fun nextRoundBlockedReason(rt: RoundtableRecord): String? {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING") return ROUNDTABLE_CONVERGING_TOAST
        if (isRoundtablePreparingVote(rt)) return ROUNDTABLE_PREPARING_VOTE_TOAST
        return null
    }

    fun retrySeatBlockedReason(rt: RoundtableRecord): String? {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING") return ROUNDTABLE_CONVERGING_TOAST
        if (isRoundtablePreparingVote(rt)) return ROUNDTABLE_PREPARING_VOTE_TOAST
        return null
    }

    fun validateRoundtableCreate(topic: String, selectors: List<String>, maxRounds: Int): String? {
        if (topic.trim().isEmpty()) return "请输入圆桌讨论议题"
        val unique = selectors.map { it.trim() }.filter { it.isNotEmpty() }.distinct()
        if (unique.size < ROUNDTABLE_MIN_SEATS) return "请至少选择 $ROUNDTABLE_MIN_SEATS 位参与会话"
        if (unique.size > ROUNDTABLE_MAX_SEATS) return "单场圆桌最多支持 $ROUNDTABLE_MAX_SEATS 位参与会话"
        if (maxRounds !in ROUNDTABLE_MIN_ROUNDS..ROUNDTABLE_MAX_ROUNDS) {
            return "轮次上限须在 $ROUNDTABLE_MIN_ROUNDS~$ROUNDTABLE_MAX_ROUNDS 轮之间"
        }
        return null
    }

    /**
     * Avoids rendering duplicate `kind == "summary"` message bubbles when structured `summaryCard` is present.
     */
    fun filterDisplayMessages(messages: List<RoundtableMessage>, hasSummaryCard: Boolean): List<RoundtableMessage> {
        if (!hasSummaryCard) return messages
        return messages.filterNot { it.kind.equals("summary", ignoreCase = true) }
    }

    fun formatRoundtableDeadlineCountdown(deadlineMs: Long, nowMs: Long): String {
        if (deadlineMs <= 0L) return ""
        val remSec = ((deadlineMs - nowMs) / 1000L).coerceAtLeast(0L)
        val m = remSec / 60L
        val s = remSec % 60L
        return String.format(Locale.US, "%02d:%02d", m, s)
    }

    fun buildAdoptConsensusText(rt: RoundtableRecord): String {
        val card = rt.summaryCard ?: return rt.topic
        return buildString {
            append("【圆桌共识 · ${rt.topic.take(48)}】\n")
            if (card.consensus.isNotEmpty()) {
                append("已达成共识：\n")
                card.consensus.forEachIndexed { idx, line ->
                    append("${idx + 1}. $line\n")
                }
            }
            if (card.decisionsNeeded.isNotEmpty()) {
                append("待决策事项：\n")
                card.decisionsNeeded.forEachIndexed { idx, line ->
                    append("${idx + 1}. $line\n")
                }
            }
            if (card.recommendedNextAction.isNotBlank()) {
                append("建议下一步：${card.recommendedNextAction}")
            }
        }.trim()
    }

    // =========================================================================
    // W3-D: Tool Group 3-Category Summary, Thinking Peek, Fed M3.5 & Phone Bridge
    // =========================================================================

    enum class ToolActionCategory { READ, EDIT, COMMAND, OTHER }

    data class ToolGroupSummary(
        val readCount: Int,
        val editCount: Int,
        val cmdCount: Int,
        val otherCount: Int,
        val totalCount: Int,
        val failedCount: Int,
        val runningCount: Int,
        val categoryText: String
    )

    fun classifyToolName(rawName: String): ToolActionCategory {
        val n = rawName.trim().lowercase(Locale.ROOT)
        return when {
            n.contains("read") || n.contains("view") || n.contains("list") || n.contains("find") ||
                n.contains("grep") || n.contains("glob") || n.contains("search") || n.contains("stat") ||
                n.contains("outline") -> ToolActionCategory.READ
            n.contains("edit") || n.contains("write") || n.contains("replace") || n.contains("patch") ||
                n.contains("create") || n.contains("delete") || n.contains("rename") || n.contains("multi_replace") ->
                ToolActionCategory.EDIT
            n.contains("run") || n.contains("exec") || n.contains("command") || n.contains("shell") ||
                n.contains("bash") || n.contains("terminal") || n.contains("pty") || n.contains("build") ||
                n.contains("test") -> ToolActionCategory.COMMAND
            else -> ToolActionCategory.OTHER
        }
    }

    fun summarizeToolGroup(tools: List<AgyChatTool>, fallbackCount: Int = 0, fallbackFailed: Int = 0): ToolGroupSummary {
        var readCount = 0
        var editCount = 0
        var cmdCount = 0
        var otherCount = 0
        var failedCount = fallbackFailed
        var runningCount = 0
        for (t in tools) {
            when (classifyToolName(t.name)) {
                ToolActionCategory.READ -> readCount++
                ToolActionCategory.EDIT -> editCount++
                ToolActionCategory.COMMAND -> cmdCount++
                ToolActionCategory.OTHER -> otherCount++
            }
            if (t.status == "error") failedCount++
            if (t.status == "running") runningCount++
        }
        val total = tools.size.coerceAtLeast(fallbackCount)
        if (tools.isEmpty() && total > 0) {
            otherCount = total
        }
        val nonZero = mutableListOf<Pair<String, Int>>()
        if (readCount > 0) nonZero.add("读文件" to readCount)
        if (editCount > 0) nonZero.add("改代码" to editCount)
        if (cmdCount > 0) nonZero.add("跑命令" to cmdCount)
        if (otherCount > 0) nonZero.add("其他" to otherCount)
        val catText = if (nonZero.isEmpty()) {
            "调用 $total 个工具"
        } else {
            nonZero.take(3).joinToString(" · ") { "${it.first} ${it.second}" } +
                if (nonZero.size > 3) " · 其他 ${nonZero.drop(3).sumOf { it.second }}" else ""
        }
        return ToolGroupSummary(
            readCount = readCount,
            editCount = editCount,
            cmdCount = cmdCount,
            otherCount = otherCount,
            totalCount = total,
            failedCount = failedCount,
            runningCount = runningCount,
            categoryText = catText
        )
    }

    fun orderToolsFailedFirst(tools: List<AgyChatTool>): List<AgyChatTool> {
        if (tools.size <= 1) return tools
        val failed = tools.filter { it.status == "error" }
        if (failed.isEmpty()) return tools
        val rest = tools.filterNot { it.status == "error" }
        return failed + rest
    }

    fun formatThinkingSummary(elapsedSec: Long, isStreaming: Boolean): String {
        val sec = elapsedSec.coerceAtLeast(0L)
        return when {
            isStreaming && sec > 0L -> "思考中 ${sec}s"
            isStreaming -> "思考中…"
            sec > 0L -> "已思考 ${sec}s"
            else -> "已完成思考"
        }
    }

    data class FedPendingApprovalItem(
        val approvalId: String,
        val commandPreview: String,
        val fromHostHandle: String,
        val reqId: String,
        val wtPid: Long,
        val actionHash: String,
        val expiresAtMs: Long
    )

    data class FedApprovalDecideResult(
        val ok: Boolean,
        val httpCode: Int = 200,
        val code: String = "",
        val message: String = "",
        val ticketTtlSec: Int = 120
    )

    data class MobileBridgeInviteResult(
        val ok: Boolean,
        val pairUri: String = "",
        val hostNodeId: String = "",
        val hostFp: String = "",
        val expiresAtMs: Long = 0L,
        val code: String = "",
        val error: String = ""
    )

    data class MobileBridgeAcceptResult(
        val ok: Boolean,
        val handle: String = "",
        val hostFp: String = "",
        val code: String = "",
        val error: String = ""
    )

    fun formatApprovalCountdown(expiresAtMs: Long, nowMs: Long): String {
        if (expiresAtMs <= 0L) return ""
        val remSec = ((expiresAtMs - nowMs) / 1000L).coerceAtLeast(0L)
        return if (remSec == 0L) "已过期" else "${remSec}s 后失效"
    }

    fun formatShortFingerprint(fp: String): String {
        val clean = fp.trim().lowercase(Locale.ROOT)
        return if (clean.length >= 8) clean.take(8).uppercase(Locale.ROOT) else clean.uppercase(Locale.ROOT)
    }

    /**
     * Phone mTLS dual-fingerprint bridge pairing is available when at least 2 Relay-configured hosts
     * exist on the phone (same relay URL/account scope validated at pair time).
     */
    fun eligibleMobileBridgeHosts(hosts: List<HostProfile>): List<HostProfile> =
        hosts.filter { it.mode == ConnectionMode.RELAY && it.hasRelayConfigured() }

    fun canShowMobileBridgePairing(hosts: List<HostProfile>): Boolean =
        eligibleMobileBridgeHosts(hosts).size >= 2

    fun sanitizeHostHandleSuggestion(name: String, fallbackNodeId: String): String {
        val raw = name.trim().lowercase(Locale.ROOT)
            .replace(Regex("[^a-z0-9_-]+"), "-")
            .trim('-', '_')
        val candidate = if (raw.length >= 2 && raw[0].isLetterOrDigit()) raw.take(24) else ""
        if (candidate.isNotEmpty()) return candidate
        return "host-${fallbackNodeId.take(6).ifBlank { "peer" }}"
    }
}
