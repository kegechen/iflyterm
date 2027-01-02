package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyChatItem
import io.qzz.ifly.agychat.data.AgyTabSummary
import io.qzz.ifly.agychat.data.RoundtableChatMeta
import io.qzz.ifly.agychat.data.SessionStateHelper
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.CopyOnWriteArrayList

/**
 * Pure-JVM domain logic & protocol helpers for Roundtable 2.0 / 3.0 (Background Multi-Model Meeting Room).
 * Zero Android framework / `org.json` dependency so every rule is deterministically covered by JVM tests.
 */
object RoundtableV2Logic {

    // 9+1 seat states (1:1 with server/collab_roundtable.go Roundtable 3.0)
    const val SEAT_PENDING = "pending"
    const val SEAT_QUEUED = "queued"
    const val SEAT_THINKING = "thinking"
    const val SEAT_QUEUED_TO_SPEAK = "queued_to_speak"
    const val SEAT_SPEAKING = "speaking"
    const val SEAT_REPLIED = "replied"
    const val SEAT_FAILED = "failed"
    const val SEAT_TIMED_OUT = "timed_out"
    const val SEAT_SKIPPED = "skipped"
    const val SEAT_STOPPED = "stopped"

    // 7 round_phase values (v2 5-state + v3 preparing_vote & formal_vote)
    const val PHASE_INITIAL_OPINIONS = "initial_opinions"
    const val PHASE_CROSS_DEBATE = "cross_debate"
    const val PHASE_PREPARING_VOTE = "preparing_vote"
    const val PHASE_FORMAL_VOTE = "formal_vote"
    const val PHASE_FOLLOWUP = "followup"
    const val PHASE_CONVERGING = "converging"
    const val PHASE_COMPLETED = "completed"

    val KNOWN_SEAT_STATES = setOf(
        SEAT_PENDING,
        SEAT_QUEUED,
        SEAT_THINKING,
        SEAT_QUEUED_TO_SPEAK,
        SEAT_SPEAKING,
        SEAT_REPLIED,
        SEAT_FAILED,
        SEAT_TIMED_OUT,
        SEAT_SKIPPED,
        SEAT_STOPPED
    )

    val KNOWN_ROUND_PHASES = setOf(
        PHASE_INITIAL_OPINIONS,
        PHASE_CROSS_DEBATE,
        PHASE_PREPARING_VOTE,
        PHASE_FORMAL_VOTE,
        PHASE_FOLLOWUP,
        PHASE_CONVERGING,
        PHASE_COMPLETED
    )

    const val DEFAULT_MAX_ROUNDS = Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS
    const val V3_CREATE_MAX_ROUNDS = Wave3AndroidLogic.ROUNDTABLE_V3_CREATE_MAX_ROUNDS
    const val HARD_MAX_ROUNDS = Wave3AndroidLogic.ROUNDTABLE_INTERJECT_HARD_MAX_ROUNDS
    const val HARD_MAX_INTERJECTS = Wave3AndroidLogic.ROUNDTABLE_INTERJECT_HARD_MAX_COUNT

    enum class StanceKind {
        OPENING,
        AGREE,
        DISAGREE,
        RESERVE,
        SUPPLEMENT
    }

    data class StanceBadge(
        val kind: StanceKind,
        val label: String
    )

    data class InterjectPolicy(
        val inputEnabled: Boolean,
        val sendEnabled: Boolean,
        val triggerRound: Boolean,
        val autoConverge: Boolean,
        val buttonLabel: String,
        val hintText: String,
        val limitBanner: String = ""
    )

    data class MergeUpdateResult(
        val roundtable: Wave3AndroidLogic.RoundtableRecord,
        val applied: Boolean,
        val needsFullRefresh: Boolean
    )

    data class MergedDivergenceRow(
        val point: String,
        val items: List<MergedDivergencePosition>
    )

    data class MergedDivergencePosition(
        val seat: String,
        val colorSlot: String,
        val stanceTag: String,
        val reason: String
    )

    data class ReplyQuotePreview(
        val targetLabel: String,
        val excerpt: String
    )

    fun normalizeSeatState(raw: String?): String {
        val clean = raw.orEmpty().trim().lowercase(Locale.ROOT)
        if (clean == "spoken") return SEAT_REPLIED
        return if (clean in KNOWN_SEAT_STATES) clean else SEAT_PENDING
    }

    fun isSeatInFlight(state: String): Boolean {
        val s = normalizeSeatState(state)
        return s == SEAT_THINKING ||
            s == SEAT_QUEUED ||
            s == SEAT_PENDING ||
            s == SEAT_QUEUED_TO_SPEAK ||
            s == SEAT_SPEAKING
    }

    fun isV3Roundtable(rt: Wave3AndroidLogic.RoundtableRecord): Boolean {
        if (rt.schemaVersion >= Wave3AndroidLogic.ROUNDTABLE_SCHEMA_VERSION_V3) return true
        if (rt.maxRounds >= 3) return true
        val ph = rt.roundPhase.trim().lowercase(Locale.ROOT)
        if (ph == PHASE_PREPARING_VOTE || ph == PHASE_FORMAL_VOTE) return true
        if (rt.voteProposals.isNotEmpty() || rt.speakQueue.isNotEmpty() || rt.activeSpeakerSeatId.isNotBlank()) return true
        val sc = rt.summaryCard
        if (sc != null && (sc.voteTally.isNotEmpty() || sc.agreedItems.isNotEmpty() || sc.disputedItems.isNotEmpty() || sc.rejectedItems.isNotEmpty())) {
            return true
        }
        return rt.messages.any {
            it.kind.equals("vote", ignoreCase = true) ||
                it.stances.isNotEmpty() ||
                it.finalThought.isNotBlank() ||
                it.votes.isNotEmpty() ||
                it.speakOrder > 0
        }
    }

    fun validateRoundtableV3Create(
        topic: String,
        selectors: List<String>,
        maxRounds: Int = DEFAULT_MAX_ROUNDS
    ): String? {
        if (topic.trim().isEmpty()) return "请输入圆桌讨论议题"
        val unique = selectors.map { it.trim() }.filter { it.isNotEmpty() }.distinct()
        if (unique.size < Wave3AndroidLogic.ROUNDTABLE_MIN_SEATS) {
            return "请至少选择 ${Wave3AndroidLogic.ROUNDTABLE_MIN_SEATS} 位参与会话"
        }
        if (unique.size > Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS) {
            return "单场圆桌最多支持 ${Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS} 位参与会话"
        }
        if (maxRounds !in Wave3AndroidLogic.ROUNDTABLE_MIN_ROUNDS..V3_CREATE_MAX_ROUNDS) {
            return "轮次上限须在 ${Wave3AndroidLogic.ROUNDTABLE_MIN_ROUNDS}~$V3_CREATE_MAX_ROUNDS 轮之间"
        }
        return null
    }

    fun canConvergeRoundtable(rt: Wave3AndroidLogic.RoundtableRecord): Boolean {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING" || statusUp == "STOPPED" || statusUp == "DONE") return false
        if (rt.summaryCard != null) return false
        return rt.seats.any { normalizeSeatState(it.state) == SEAT_REPLIED || it.replyCount > 0 }
    }

    /**
     * Tracks full-snapshot backfill requests when WS `event_seq` gaps or `latest_msg_id`-only
     * frames arrive concurrently with an in-flight `getRoundtable` call, guaranteeing no missed
     * messages are silently dropped when newer WS frames overtake an in-flight HTTP fetch.
     */
    class GapBackfillController(private val maxConsecutiveFollowups: Int = 4) {
        var inFlight: Boolean = false
            private set
        var pendingGapBackfill: Boolean = false
            private set
        private var consecutiveFollowups: Int = 0

        /**
         * Requests a full-snapshot backfill. Returns true if the caller should launch a fetch now;
         * returns false if a fetch is already in flight (and marks [pendingGapBackfill] so another
         * pass runs automatically on completion).
         */
        fun requestBackfill(): Boolean {
            pendingGapBackfill = true
            if (inFlight) return false
            pendingGapBackfill = false
            consecutiveFollowups = 0
            inFlight = true
            return true
        }

        data class FetchResolution(
            val applySnapshot: Boolean,
            val updatedRecord: Wave3AndroidLogic.RoundtableRecord,
            val shouldFollowupBackfill: Boolean
        )

        fun onFetchCompleted(
            current: Wave3AndroidLogic.RoundtableRecord,
            fresh: Wave3AndroidLogic.RoundtableRecord?,
            actionInFlight: Boolean = false
        ): FetchResolution {
            inFlight = false
            if (fresh == null) {
                if (actionInFlight) {
                    pendingGapBackfill = true
                    return FetchResolution(
                        applySnapshot = false,
                        updatedRecord = current,
                        shouldFollowupBackfill = false
                    )
                }
                val retry = pendingGapBackfill && consecutiveFollowups < maxConsecutiveFollowups
                if (retry) {
                    consecutiveFollowups++
                    pendingGapBackfill = false
                    inFlight = true
                }
                return FetchResolution(
                    applySnapshot = false,
                    updatedRecord = current,
                    shouldFollowupBackfill = retry
                )
            }
            val overtakenByNewerWs = fresh.eventSeq > 0L && current.eventSeq > 0L && fresh.eventSeq < current.eventSeq
            if (overtakenByNewerWs) {
                val kept = current.copy(interjectCount = maxOf(current.interjectCount, fresh.interjectCount))
                pendingGapBackfill = true
                val followup = !actionInFlight && consecutiveFollowups < maxConsecutiveFollowups
                if (followup) {
                    consecutiveFollowups++
                    pendingGapBackfill = false
                    inFlight = true
                }
                return FetchResolution(
                    applySnapshot = false,
                    updatedRecord = kept,
                    shouldFollowupBackfill = followup
                )
            }
            // Fresh snapshot caught up to (or surpassed) current.eventSeq.
            if (actionInFlight) {
                pendingGapBackfill = true
                return FetchResolution(
                    applySnapshot = false,
                    updatedRecord = current,
                    shouldFollowupBackfill = false
                )
            }
            // If another gap was flagged while this fetch ran and server still has no monotonic eventSeq, run one followup.
            val needExtraPass = pendingGapBackfill && fresh.eventSeq == 0L && consecutiveFollowups < maxConsecutiveFollowups
            if (needExtraPass) {
                consecutiveFollowups++
                pendingGapBackfill = false
                inFlight = true
            } else {
                pendingGapBackfill = false
                consecutiveFollowups = 0
            }
            return FetchResolution(
                applySnapshot = true,
                updatedRecord = fresh,
                shouldFollowupBackfill = needExtraPass
            )
        }

        fun reset() {
            inFlight = false
            pendingGapBackfill = false
            consecutiveFollowups = 0
        }
    }

    /**
     * Prevents slower HTTP action responses from regressing state already advanced by newer WS frames.
     */
    fun selectMonotonicRoundtable(
        current: Wave3AndroidLogic.RoundtableRecord,
        incoming: Wave3AndroidLogic.RoundtableRecord
    ): Pair<Wave3AndroidLogic.RoundtableRecord, Boolean> {
        if (incoming.eventSeq > 0L && current.eventSeq > 0L && incoming.eventSeq < current.eventSeq) {
            val kept = current.copy(
                interjectCount = maxOf(current.interjectCount, incoming.interjectCount)
            )
            return kept to false
        }
        return incoming to true
    }

    fun isSeatSettled(state: String): Boolean {
        val s = normalizeSeatState(state)
        return s == SEAT_REPLIED || s == SEAT_FAILED || s == SEAT_TIMED_OUT || s == SEAT_SKIPPED || s == SEAT_STOPPED
    }

    fun hasInFlightSeats(rt: Wave3AndroidLogic.RoundtableRecord): Boolean {
        return rt.status.equals("RUNNING", ignoreCase = true) && rt.seats.any { isSeatInFlight(it.state) }
    }

    fun seatStateLabel(state: String): String = seatStateLabel(state, queuePosition = 0)

    fun seatStateLabel(state: String, queuePosition: Int): String = when (normalizeSeatState(state)) {
        SEAT_QUEUED -> "排队中"
        SEAT_THINKING -> "思考中"
        SEAT_QUEUED_TO_SPEAK -> if (queuePosition > 0) "排队 #$queuePosition" else "排队待发"
        SEAT_SPEAKING -> "发言中"
        SEAT_REPLIED -> "已发言"
        SEAT_FAILED -> "失败"
        SEAT_TIMED_OUT -> "超时"
        SEAT_SKIPPED -> "本轮未点名"
        SEAT_STOPPED -> "已暂停"
        else -> "等待中"
    }

    fun seatDisplayName(seat: Wave3AndroidLogic.RoundtableSeat): String {
        val base = seat.alias.trim().ifEmpty {
            seat.roleBadge.trim().ifEmpty {
                seat.shortCode.trim().ifEmpty { seat.seatId.trim().ifEmpty { "成员" } }
            }
        }
        return if (base.startsWith("@") || base.startsWith("#")) base else "@$base"
    }

    fun seatAvatarChar(alias: String, roleBadge: String = "", shortCode: String = ""): String {
        val raw = alias.trim().ifEmpty { roleBadge.trim().ifEmpty { shortCode.trim() } }
            .trimStart('@', '#', ' ')
        if (raw.isEmpty()) return "席"
        val first = raw.first()
        return if (first in 'a'..'z') first.uppercaseChar().toString() else first.toString()
    }

    /**
     * Formats bubble author name safely; avoids orphan `@` when historical `summary` / system
     * entries have empty alias/roleBadge/seatId.
     */
    fun messageAuthorDisplayName(msg: Wave3AndroidLogic.RoundtableMessage): String {
        val raw = msg.alias.trim()
            .ifEmpty { msg.roleBadge.trim() }
            .ifEmpty { msg.seatId.trim() }
        if (raw.isEmpty()) {
            return if (msg.kind.equals("summary", ignoreCase = true)) "圆桌总结" else "圆桌成员"
        }
        return if (raw.startsWith("@") || raw.startsWith("#")) raw else "@$raw"
    }

    /**
     * Derives the effective 7-state `round_phase` with clean fallback for legacy v2 servers that omit `round_phase`.
     */
    fun resolveEffectivePhase(rt: Wave3AndroidLogic.RoundtableRecord): String {
        val explicit = rt.roundPhase.trim().lowercase(Locale.ROOT)
        if (explicit in KNOWN_ROUND_PHASES) {
            if (rt.status.equals("CONVERGING", ignoreCase = true)) return PHASE_CONVERGING
            if (rt.status.equals("DONE", ignoreCase = true)) return PHASE_COMPLETED
            return explicit
        }
        return when (rt.status.trim().uppercase(Locale.ROOT)) {
            "CONVERGING" -> PHASE_CONVERGING
            "DONE" -> PHASE_COMPLETED
            else -> when {
                rt.currentRound <= 1 -> PHASE_INITIAL_OPINIONS
                rt.currentRound == 2 -> PHASE_CROSS_DEBATE
                rt.currentRound == 3 && rt.maxRounds >= 3 -> PHASE_FORMAL_VOTE
                else -> PHASE_FOLLOWUP
            }
        }
    }

    fun phaseBadgeLabel(rt: Wave3AndroidLogic.RoundtableRecord): String {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "STOPPED") return "已暂停"
        if (statusUp == "TIMED_OUT") return "部分超时"
        val round = rt.currentRound.coerceAtLeast(1)
        return when (resolveEffectivePhase(rt)) {
            PHASE_CONVERGING -> "正在收敛结论…"
            PHASE_COMPLETED -> "已收敛 · 待你决策"
            PHASE_INITIAL_OPINIONS -> if (isV3Roundtable(rt)) "第 ${round} 轮 · 独立观点" else "第 ${round} 轮 · 各抒己见"
            PHASE_CROSS_DEBATE -> if (isV3Roundtable(rt)) "第 ${round} 轮 · 互评表态" else "第 ${round} 轮 · 交叉辩论"
            PHASE_PREPARING_VOTE -> "正在提炼第 3 轮投票议案…"
            PHASE_FORMAL_VOTE -> "第 ${round} 轮 · 正式投票表决"
            PHASE_FOLLOWUP -> "第 ${round} 轮 · 追问续聊"
            else -> "第 ${round} 轮 · 讨论中"
        }
    }

    fun roundDividerText(round: Int, seatCount: Int, isFollowup: Boolean = false): String {
        val n = seatCount.coerceAtLeast(2)
        return when {
            round <= 1 -> "第 1 轮 · 各抒己见（${n} 位成员并发发表独立观点）"
            round == 2 && !isFollowup -> "第 2 轮 · 互评交锋（成员阅读彼此观点，表达认同、质疑或保留意见）"
            else -> "第 ${round} 轮 · 追问续聊"
        }
    }

    fun v3RoundDividerText(
        round: Int,
        seatCount: Int,
        roundPhase: String = "",
        isFollowup: Boolean = false
    ): String {
        val n = seatCount.coerceAtLeast(2)
        val ph = roundPhase.trim().lowercase(Locale.ROOT)
        return when {
            ph == PHASE_FORMAL_VOTE || (round == 3 && !isFollowup) ->
                "第 ${round.coerceAtLeast(3)} 轮 · 正式投票表决（每人投出一票并说明理由）"
            ph == PHASE_PREPARING_VOTE ->
                "正在提炼第 3 轮投票议案…"
            round <= 1 ->
                "第 1 轮 · 独立观点（${n} 位成员各自独立作答 · 先想先发）"
            round == 2 && !isFollowup ->
                "第 2 轮 · 互评表态（互评点名 · 给出最终想法）"
            else ->
                "第 ${round} 轮 · 追问续聊"
        }
    }

    // Leading boundary avoids matching email addresses (e.g. user@example.com) while still supporting
    // CJK-adjacent mentions ("请@架构师") and `@#shortCode` selectors.
    private val MENTION_IN_TEXT_RE = Regex("""(?<![A-Za-z0-9._%+-])@#?([A-Za-z0-9_\-\u4E00-\u9FA5]{1,24})""")

    fun resolveMessageStances(msg: Wave3AndroidLogic.RoundtableMessage): List<StanceBadge> {
        val kindLow = msg.kind.trim().lowercase(Locale.ROOT)
        if (kindLow == "topic" || kindLow == "system" || kindLow == "summary" || kindLow == "user_interject") {
            return emptyList()
        }
        val explicitStance = msg.stance.trim().lowercase(Locale.ROOT)
        if (explicitStance.isNotEmpty()) {
            val mentioned = extractFirstMention(msg.content)
            return when (explicitStance) {
                "opening" -> listOf(StanceBadge(StanceKind.OPENING, "初始观点"))
                "agree" -> listOf(
                    StanceBadge(
                        StanceKind.AGREE,
                        if (mentioned.isNotEmpty()) "认同 @$mentioned" else "认同"
                    )
                )
                "disagree" -> listOf(
                    StanceBadge(
                        StanceKind.DISAGREE,
                        if (mentioned.isNotEmpty()) "不同意见 · @$mentioned" else "不同意见"
                    )
                )
                "reserve" -> listOf(StanceBadge(StanceKind.RESERVE, "保留意见"))
                "supplement" -> listOf(StanceBadge(StanceKind.SUPPLEMENT, "补充建议"))
                else -> emptyList()
            }
        }
        if (kindLow == "opinion") {
            return listOf(StanceBadge(StanceKind.OPENING, "初始观点"))
        }
        val sec = msg.structuredSections
        if (sec != null && !sec.isEmpty) {
            val badges = mutableListOf<StanceBadge>()
            if (sec.agrees.isNotEmpty()) {
                val target = extractFirstMention(sec.agrees.first())
                badges.add(
                    StanceBadge(
                        StanceKind.AGREE,
                        if (target.isNotEmpty()) "认同 @$target" else "认同"
                    )
                )
            }
            if (sec.disagrees.isNotEmpty()) {
                val combined = sec.disagrees.joinToString(" ")
                val target = extractFirstMention(combined)
                val isReserve = combined.contains("保留") || combined.contains("顾虑") || combined.contains("担忧")
                if (isReserve) {
                    badges.add(StanceBadge(StanceKind.RESERVE, "保留意见"))
                } else {
                    badges.add(
                        StanceBadge(
                            StanceKind.DISAGREE,
                            if (target.isNotEmpty()) "不同意见 · @$target" else "不同意见"
                        )
                    )
                }
            }
            if (sec.additions.isNotEmpty() && badges.size < 2) {
                badges.add(StanceBadge(StanceKind.SUPPLEMENT, "补充建议"))
            }
            if (badges.isNotEmpty()) return badges
        }
        if (kindLow == "rebuttal") {
            val text = msg.content
            return when {
                text.contains("反驳") || text.contains("不同意") || text.contains("反对") -> {
                    val target = extractFirstMention(text)
                    listOf(
                        StanceBadge(
                            StanceKind.DISAGREE,
                            if (target.isNotEmpty()) "不同意见 · @$target" else "不同意见"
                        )
                    )
                }
                text.contains("保留意见") || text.contains("顾虑") -> listOf(StanceBadge(StanceKind.RESERVE, "保留意见"))
                text.contains("认同") || text.contains("赞同") -> {
                    val target = extractFirstMention(text)
                    listOf(
                        StanceBadge(
                            StanceKind.AGREE,
                            if (target.isNotEmpty()) "认同 @$target" else "认同"
                        )
                    )
                }
                else -> listOf(StanceBadge(StanceKind.SUPPLEMENT, "补充建议"))
            }
        }
        return emptyList()
    }

    private fun extractFirstMention(text: String): String {
        val m = MENTION_IN_TEXT_RE.find(text) ?: return ""
        return m.groupValues.getOrNull(1).orEmpty().trim()
    }

    fun extractReplyQuote(
        msg: Wave3AndroidLogic.RoundtableMessage,
        priorMessages: List<Wave3AndroidLogic.RoundtableMessage>
    ): ReplyQuotePreview? {
        if (!msg.kind.equals("rebuttal", ignoreCase = true)) return null
        val probeText = buildString {
            msg.structuredSections?.disagrees?.firstOrNull()?.let { append(it).append(' ') }
            msg.structuredSections?.agrees?.firstOrNull()?.let { append(it).append(' ') }
            append(msg.content)
        }
        val mentioned = extractFirstMention(probeText)
        if (mentioned.isEmpty()) return null
        val selfAlias = msg.alias.trim().trimStart('@')
        if (selfAlias.isNotEmpty() && mentioned.equals(selfAlias, ignoreCase = true)) return null
        val targetMsg = priorMessages.lastOrNull { prev ->
            if (prev.msgId == msg.msgId) return@lastOrNull false
            val k = prev.kind.lowercase(Locale.ROOT)
            if (k != "opinion" && k != "rebuttal" && k != "user_interject") return@lastOrNull false
            val a = prev.alias.trim().trimStart('@')
            val rb = prev.roleBadge.trim().trimStart('@')
            a.equals(mentioned, ignoreCase = true) || rb.equals(mentioned, ignoreCase = true)
        } ?: return null
        val firstLine = targetMsg.content
            .lineSequence()
            .map { it.trim().removePrefix("- ").removePrefix("* ").removePrefix("1. ").trim() }
            .firstOrNull { it.isNotEmpty() && !it.startsWith("[DONE ") }
            .orEmpty()
        if (firstLine.isEmpty()) return null
        val snippet = if (firstLine.length > 42) firstLine.take(41) + "…" else firstLine
        return ReplyQuotePreview(targetLabel = "回应 @$mentioned", excerpt = snippet)
    }

    /**
     * Merges a real-time WS `roundtable_updated` frame into the current room state with strict
     * monotonic `event_seq` deduplication so out-of-order frames never regress UI state.
     */
    fun mergeRoundtableUpdateEvent(
        current: Wave3AndroidLogic.RoundtableRecord,
        event: Wave3AndroidLogic.RoundtableUpdateEvent
    ): MergeUpdateResult {
        if (event.roundtableId.isBlank() || event.roundtableId != current.roundtableId) {
            return MergeUpdateResult(current, applied = false, needsFullRefresh = false)
        }
        if (event.eventSeq > 0L && current.eventSeq > 0L && event.eventSeq <= current.eventSeq) {
            return MergeUpdateResult(current, applied = false, needsFullRefresh = false)
        }

        val nextStatus = event.status.ifBlank { current.status }
        val nextRound = if (event.currentRound > 0) event.currentRound else current.currentRound
        val nextMaxRounds = if (event.maxRounds > 0) maxOf(event.maxRounds, current.maxRounds) else current.maxRounds
        val nextDeadline = if (event.roundDeadlineMs > 0L) event.roundDeadlineMs else current.roundDeadlineMs
        val nextPhase = event.roundPhase.ifBlank { current.roundPhase }
        val nextSeats = if (!event.seats.isNullOrEmpty()) event.seats else current.seats

        var needsFullRefresh = current.eventSeq > 0L && event.eventSeq > current.eventSeq + 1L
        val nextMessages = current.messages.toMutableList()
        val incomingMsg = event.latestMessage
        if (incomingMsg != null && incomingMsg.msgId.isNotBlank()) {
            val existIdx = nextMessages.indexOfFirst { it.msgId == incomingMsg.msgId }
            if (existIdx >= 0) {
                nextMessages[existIdx] = incomingMsg
            } else {
                nextMessages.add(incomingMsg)
            }
        } else if (event.latestMsgId.isNotBlank() && nextMessages.none { it.msgId == event.latestMsgId }) {
            // Legacy/delta frame only carries latest_msg_id without latest_message payload.
            needsFullRefresh = true
        }

        val restartedNextRound = nextStatus.equals("RUNNING", ignoreCase = true) && nextRound > current.currentRound
        val nextSummary = when {
            event.summaryCard != null -> event.summaryCard
            restartedNextRound -> null
            else -> current.summaryCard
        }
        val nextSchemaVersion = if (event.schemaVersion > 0) maxOf(event.schemaVersion, current.schemaVersion) else current.schemaVersion
        val nextSpeakQueue = if (event.hasSpeakQueue) event.speakQueue else current.speakQueue
        val nextActiveSpeaker = if (event.hasActiveSpeakerSeatId) event.activeSpeakerSeatId else current.activeSpeakerSeatId
        val nextVoteProposals = if (event.hasVoteProposals) event.voteProposals else current.voteProposals
        val nextUpdatedAt = if (event.updatedAtMs > 0L) maxOf(event.updatedAtMs, current.updatedAtMs) else current.updatedAtMs

        val merged = current.copy(
            topic = event.topic.ifBlank { current.topic },
            status = nextStatus,
            roundPhase = nextPhase,
            currentRound = nextRound,
            maxRounds = nextMaxRounds,
            roundDeadlineMs = nextDeadline,
            eventSeq = if (event.eventSeq > 0L) event.eventSeq else current.eventSeq,
            updatedAtMs = nextUpdatedAt,
            seats = nextSeats,
            messages = nextMessages,
            summaryCard = nextSummary,
            schemaVersion = nextSchemaVersion,
            speakQueue = nextSpeakQueue,
            activeSpeakerSeatId = nextActiveSpeaker,
            voteProposals = nextVoteProposals,
            messageCount = maxOf(current.messageCount, nextMessages.size)
        )
        return MergeUpdateResult(
            roundtable = merged,
            applied = true,
            needsFullRefresh = needsFullRefresh
        )
    }

    /**
     * Resolves bottom interject composer mode & anti-409 auto-downgrade behavior:
     * - `CONVERGING`: disabled to prevent `409 already_converging`.
     * - `preparing_vote`: disabled to prevent `409 proposal_preparing`.
     * - `RUNNING` with in-flight (`pending`/`queued`/`thinking`/`queued_to_speak`/`speaking`) seats:
     *   auto-switches to `trigger_round = false` to avoid `409 round_in_progress`.
     * - At hard cap (`interjectCount >= 4 || currentRound >= 6`): locks to `trigger_round = false`
     *   with a gentle notice banner.
     * - Settled / `DONE` / `STOPPED` / `TIMED_OUT`: defaults to `trigger_round = true`, `auto_converge = true`.
     */
    fun resolveInterjectPolicy(rt: Wave3AndroidLogic.RoundtableRecord): InterjectPolicy {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        if (statusUp == "CONVERGING") {
            return InterjectPolicy(
                inputEnabled = false,
                sendEnabled = false,
                triggerRound = false,
                autoConverge = false,
                buttonLabel = "收敛中",
                hintText = "正在汇总共识与分歧，请稍候…"
            )
        }
        if (resolveEffectivePhase(rt) == PHASE_PREPARING_VOTE && statusUp == "RUNNING") {
            return InterjectPolicy(
                inputEnabled = false,
                sendEnabled = false,
                triggerRound = false,
                autoConverge = false,
                buttonLabel = "提炼中",
                hintText = "正在提炼第 3 轮投票议案，请稍候…"
            )
        }
        if (hasInFlightSeats(rt)) {
            return InterjectPolicy(
                inputEnabled = true,
                sendEnabled = true,
                triggerRound = false,
                autoConverge = false,
                buttonLabel = "发补充",
                hintText = "成员思考中，发送将作为补充记录（不中断本轮）"
            )
        }
        val atCap = rt.interjectCount >= HARD_MAX_INTERJECTS || rt.currentRound >= HARD_MAX_ROUNDS
        if (atCap) {
            return InterjectPolicy(
                inputEnabled = true,
                sendEnabled = true,
                triggerRound = false,
                autoConverge = false,
                buttonLabel = "记结论",
                hintText = "记录你的最终决定或备注…",
                limitBanner = "已达 ${HARD_MAX_ROUNDS} 轮 / ${HARD_MAX_INTERJECTS} 次插话上限，后续发送仅记录备注，不再续开新轮"
            )
        }
        return InterjectPolicy(
            inputEnabled = true,
            sendEnabled = true,
            triggerRound = true,
            autoConverge = true,
            buttonLabel = "发送",
            hintText = "在群里插话引导、@成员追问或给出决定…"
        )
    }

    fun extractTargetSeatsFromInput(
        inputText: String,
        seats: List<Wave3AndroidLogic.RoundtableSeat>
    ): List<String> {
        if (inputText.isBlank() || seats.isEmpty()) return emptyList()
        val matched = LinkedHashSet<String>()
        for (m in MENTION_IN_TEXT_RE.findAll(inputText)) {
            val tok = m.groupValues.getOrNull(1).orEmpty().trim()
            if (tok.isEmpty()) continue
            val seat = seats.firstOrNull { s ->
                val aliasClean = s.alias.trim().trimStart('@')
                val badgeClean = s.roleBadge.trim().trimStart('@')
                val shortClean = s.shortCode.trim().trimStart('#')
                aliasClean.equals(tok, ignoreCase = true) ||
                    badgeClean.equals(tok, ignoreCase = true) ||
                    shortClean.equals(tok, ignoreCase = true) ||
                    s.seatId.trim().equals(tok, ignoreCase = true)
            }
            if (seat != null) {
                val canonical = seat.alias.trim().trimStart('@').ifEmpty { seat.seatId.trim() }
                if (canonical.isNotEmpty()) matched.add(canonical)
            }
        }
        return matched.toList()
    }

    fun insertMentionToken(currentText: String, alias: String): String {
        val cleanAlias = alias.trim().trimStart('@')
        if (cleanAlias.isEmpty()) return currentText
        val token = "@$cleanAlias"
        val existsRegex = Regex("""(?<![A-Za-z0-9_\-\u4E00-\u9FA5])${Regex.escape(token)}(?![A-Za-z0-9_\-\u4E00-\u9FA5])""")
        if (existsRegex.containsMatchIn(currentText)) {
            return if (currentText.endsWith(" ")) currentText else "$currentText "
        }
        val trimmedEnd = currentText.trimEnd()
        return if (trimmedEnd.isEmpty()) {
            "$token "
        } else {
            "$trimmedEnd $token "
        }
    }

    /**
     * Merges `summary_card.divergences` and `summary_card.dissents` without losing any seat's
     * dissenting view or duplicating identical points.
     */
    fun buildMergedDivergenceRows(card: Wave3AndroidLogic.RoundtableSummaryCard): List<MergedDivergenceRow> {
        val rows = mutableListOf<MergedDivergenceRow>()
        val seenKeys = LinkedHashSet<String>()
        for (d in card.divergences) {
            val pt = d.point.trim()
            if (pt.isEmpty() && d.positions.isEmpty()) continue
            val items = d.positions.mapNotNull { pos ->
                val seat = pos.seat.trim()
                val stance = pos.stance.trim()
                if (seat.isEmpty() && stance.isEmpty()) return@mapNotNull null
                val dedup = "${pt.lowercase(Locale.ROOT)}|${seat.trimStart('@').lowercase(Locale.ROOT)}|${stance.lowercase(Locale.ROOT)}"
                seenKeys.add(dedup)
                MergedDivergencePosition(
                    seat = if (seat.startsWith("@") || seat.isEmpty()) seat else "@$seat",
                    colorSlot = pos.colorSlot,
                    stanceTag = inferShortStanceTag(stance),
                    reason = stance
                )
            }
            rows.add(MergedDivergenceRow(point = pt.ifEmpty { "观点分歧" }, items = items))
        }
        if (card.dissents.isNotEmpty()) {
            val grouped = LinkedHashMap<String, MutableList<MergedDivergencePosition>>()
            for (dis in card.dissents) {
                val pt = dis.point.trim().ifEmpty { "保留意见" }
                val seat = dis.seat.trim()
                val reason = dis.reason.trim().ifEmpty { pt }
                val dedup = "${pt.lowercase(Locale.ROOT)}|${seat.trimStart('@').lowercase(Locale.ROOT)}|${reason.lowercase(Locale.ROOT)}"
                if (dedup in seenKeys) continue
                seenKeys.add(dedup)
                val list = grouped.getOrPut(pt) { mutableListOf() }
                list.add(
                    MergedDivergencePosition(
                        seat = if (seat.startsWith("@") || seat.isEmpty()) seat else "@$seat",
                        colorSlot = dis.colorSlot,
                        stanceTag = "保留意见",
                        reason = reason
                    )
                )
            }
            for ((pt, items) in grouped) {
                val existingIdx = rows.indexOfFirst { it.point.equals(pt, ignoreCase = true) }
                if (existingIdx >= 0) {
                    val existing = rows[existingIdx]
                    rows[existingIdx] = existing.copy(items = existing.items + items)
                } else {
                    rows.add(MergedDivergenceRow(point = pt, items = items))
                }
            }
        }
        return rows
    }

    private fun inferShortStanceTag(stanceText: String): String {
        val s = stanceText.trim()
        return when {
            s.contains("反对") || s.contains("不同意") || s.contains("反驳") -> "不同意见"
            s.contains("认同") || s.contains("赞同") || s.contains("支持") -> "赞同"
            else -> "保留意见"
        }
    }

    /**
     * Builds the full 3-section structured Markdown conclusion for Copy / Adopt actions.
     */
    fun buildFullConclusionMarkdown(rt: Wave3AndroidLogic.RoundtableRecord): String {
        val card = rt.summaryCard ?: return rt.topic
        val mergedDivs = buildMergedDivergenceRows(card)
        return buildString {
            append("【圆桌讨论结论 · ${rt.topic.take(48)}】（共 ${rt.currentRound} 轮 · ${rt.seats.size} 位成员）\n")
            if (card.consensus.isNotEmpty()) {
                append("\n1. 达成共识：\n")
                card.consensus.forEachIndexed { idx, line ->
                    append("   ${idx + 1}. $line\n")
                }
            }
            if (mergedDivs.isNotEmpty()) {
                append("\n2. 保留意见与分歧：\n")
                for (row in mergedDivs) {
                    append("   - ${row.point}\n")
                    for (pos in row.items) {
                        val who = pos.seat.ifBlank { "席位" }
                        append("     · $who（${pos.stanceTag}）：${pos.reason}\n")
                    }
                }
            }
            if (card.decisionsNeeded.isNotEmpty()) {
                append("\n3. 待你决策：\n")
                card.decisionsNeeded.forEachIndexed { idx, line ->
                    append("   ${idx + 1}. $line\n")
                }
            }
            if (card.recommendedNextAction.isNotBlank()) {
                append("\n建议下一步：${card.recommendedNextAction}")
            }
        }.trim()
    }

    /**
     * Builds a focused follow-up prompt for the "就分歧再聊一轮" CTA on the conclusion card.
     */
    fun buildDebateDivergencePrompt(rt: Wave3AndroidLogic.RoundtableRecord): String {
        val card = rt.summaryCard
        val mergedDivs = card?.let { buildMergedDivergenceRows(it) }.orEmpty()
        return when {
            mergedDivs.isNotEmpty() -> {
                val points = mergedDivs.take(3).joinToString("；") { it.point }
                "请大家聚焦以下尚未收敛的分歧再深入讨论一轮，明确各自方案的利弊与最小可行折中：$points"
            }
            !card?.decisionsNeeded.isNullOrEmpty() -> {
                val items = card!!.decisionsNeeded.take(3).joinToString("；")
                "请各位成员针对以下待决策项补充关键依据与明确推荐：$items"
            }
            else -> "请各位成员结合上一轮结论，再深入补充一轮潜在边界风险与执行细节。"
        }
    }

    /**
     * Filters timeline messages for display:
     * - Deduplicates ONLY the latest `kind == "summary"` bubble when a live `summaryCard` is rendered
     *   (keeping historical earlier-round `summary` messages preserved in timeline after interject re-opens).
     */
    fun filterGroupTimelineMessages(
        messages: List<Wave3AndroidLogic.RoundtableMessage>,
        hasSummaryCard: Boolean
    ): List<Wave3AndroidLogic.RoundtableMessage> {
        if (!hasSummaryCard) return messages
        val lastSummaryIdx = messages.indexOfLast { it.kind.equals("summary", ignoreCase = true) }
        if (lastSummaryIdx < 0) return messages
        return messages.filterIndexed { idx, _ -> idx != lastSummaryIdx }
    }

    fun formatElapsedSeconds(elapsedMs: Long): String {
        val sec = (elapsedMs / 1000L).coerceAtLeast(0L)
        val m = sec / 60L
        val s = sec % 60L
        return String.format(Locale.US, "%02d:%02d", m, s)
    }

    // =========================================================================
    // Lightweight in-process event bus for WS `roundtable_updated` delivery
    // =========================================================================

    fun interface RoundtableEventListener {
        fun onRoundtableUpdated(hostId: String, event: Wave3AndroidLogic.RoundtableUpdateEvent)
    }

    private val eventListeners = CopyOnWriteArrayList<RoundtableEventListener>()

    fun registerEventListener(listener: RoundtableEventListener) {
        eventListeners.addIfAbsent(listener)
    }

    fun unregisterEventListener(listener: RoundtableEventListener) {
        eventListeners.remove(listener)
    }

    fun dispatchEvent(hostId: String, event: Wave3AndroidLogic.RoundtableUpdateEvent) {
        if (event.roundtableId.isBlank()) return
        for (l in eventListeners) {
            runCatching { l.onRoundtableUpdated(hostId, event) }
        }
    }

    // =========================================================================
    // Roundtable 3.0: Home Single-Slot Entry & Member "会议中" Chip
    // =========================================================================

    enum class HomeBannerMode {
        HIDDEN,
        ACTIVE,
        UNREAD_DONE
    }

    data class HomeSingleSlotBannerState(
        val mode: HomeBannerMode = HomeBannerMode.HIDDEN,
        val primaryRoundtableId: String = "",
        val titleText: String = "",
        val roundBadgeText: String = "",
        val extraActiveCount: Int = 0,
        val extraBadgeText: String = "",
        val subtitleText: String = "",
        val actionLabel: String = "",
        val showDismissButton: Boolean = false,
        val activeCount: Int = 0,
        val primaryUpdatedAtMs: Long = 0L
    )

    data class HomeMemberRoundtableChip(
        val roundtableId: String,
        val label: String = "会议中",
        val seatStateLabel: String = "",
        val topic: String = "",
        val roundBadge: String = "",
        val activeRoundtableCount: Int = 1,
        val hasHardBlockingPrimaryBadge: Boolean = false
    )

    private fun statusPriorityForHome(status: String): Int = when (status.trim().uppercase(Locale.ROOT)) {
        "RUNNING" -> 0
        "CONVERGING" -> 1
        "DONE" -> 2
        else -> 3
    }

    /**
     * Computes the Home screen strict single-slot roundtable entry bar:
     * - 0 active & no unread recent DONE -> [HomeBannerMode.HIDDEN] (0dp)
     * - 1 active (`RUNNING`/`CONVERGING`) -> [HomeBannerMode.ACTIVE] single bar
     * - 2+ active -> STILL single bar showing deterministic primary + `+N 场` badge (never stacks 2nd row)
     * - 0 active + recent unread `DONE` -> reuses the SAME single slot in emerald [HomeBannerMode.UNREAD_DONE]
     * - `STOPPED` / `TIMED_OUT` / already-seen `DONE` -> archived to history, never occupies Home slot.
     */
    fun computeHomeSingleSlotBanner(
        overviews: List<Wave3AndroidLogic.RoundtableOverview>,
        seenSummaryAtById: Map<String, Long> = emptyMap(),
        dismissedDoneAtById: Map<String, Long> = emptyMap(),
        nowMs: Long = 0L,
        recentDoneWindowMs: Long = 10 * 60_000L
    ): HomeSingleSlotBannerState {
        val active = overviews
            .filter {
                val st = it.status.trim().uppercase(Locale.ROOT)
                st == "RUNNING" || st == "CONVERGING"
            }
            .sortedWith(
                compareBy<Wave3AndroidLogic.RoundtableOverview> { statusPriorityForHome(it.status) }
                    .thenByDescending { it.updatedAtMs }
                    .thenBy { it.roundtableId }
            )

        if (active.isNotEmpty()) {
            val primary = active.first()
            val extra = (active.size - 1).coerceAtLeast(0)
            val cleanTopic = stripMachineProtocolNoise(primary.topic).ifBlank { "多模型圆桌讨论" }
            val maxR = primary.maxRounds.coerceAtLeast(primary.currentRound).coerceAtLeast(1)
            val roundBadge = if (primary.status.equals("CONVERGING", ignoreCase = true)) {
                "收敛结论中"
            } else {
                "第 ${primary.currentRound.coerceAtLeast(1)}/$maxR 轮"
            }
            return HomeSingleSlotBannerState(
                mode = HomeBannerMode.ACTIVE,
                primaryRoundtableId = primary.roundtableId,
                titleText = "圆桌会议 · $cleanTopic",
                roundBadgeText = roundBadge,
                extraActiveCount = extra,
                extraBadgeText = if (extra > 0) "+$extra 场" else "",
                subtitleText = formatHomeBannerSubtitle(primary),
                actionLabel = "进入 ›",
                showDismissButton = false,
                activeCount = active.size,
                primaryUpdatedAtMs = primary.updatedAtMs
            )
        }

        val unreadDone = overviews
            .filter { it.status.equals("DONE", ignoreCase = true) }
            .filter { ov ->
                if (nowMs > 0L && recentDoneWindowMs > 0L && ov.updatedAtMs > 0L) {
                    (nowMs - ov.updatedAtMs) <= recentDoneWindowMs
                } else {
                    true
                }
            }
            .filter { ov ->
                val watermark = ov.updatedAtMs.coerceAtLeast(1L)
                val seenAt = seenSummaryAtById[ov.roundtableId] ?: 0L
                val dismissedAt = dismissedDoneAtById[ov.roundtableId] ?: 0L
                seenAt < watermark && dismissedAt < watermark
            }
            .sortedWith(
                compareByDescending<Wave3AndroidLogic.RoundtableOverview> { it.updatedAtMs }
                    .thenBy { it.roundtableId }
            )
            .firstOrNull()

        if (unreadDone != null) {
            val cleanTopic = stripMachineProtocolNoise(unreadDone.topic).ifBlank { "多模型圆桌讨论" }
            val summarySub = buildString {
                append("共 ${unreadDone.currentRound.coerceAtLeast(1)} 轮")
                if (unreadDone.seatCount > 0) append(" · ${unreadDone.seatCount} 位成员")
                if (unreadDone.agreedCount > 0 || unreadDone.disputedCount > 0) {
                    if (unreadDone.agreedCount > 0) append(" · 达成一致 ${unreadDone.agreedCount} 项")
                    if (unreadDone.disputedCount > 0) append(" · 待拍板 ${unreadDone.disputedCount} 项")
                } else {
                    append(" · 已生成结论卡")
                }
            }
            return HomeSingleSlotBannerState(
                mode = HomeBannerMode.UNREAD_DONE,
                primaryRoundtableId = unreadDone.roundtableId,
                titleText = "圆桌已出结论 · $cleanTopic",
                roundBadgeText = "已出结论",
                extraActiveCount = 0,
                extraBadgeText = "",
                subtitleText = summarySub,
                actionLabel = "查看结论 ›",
                showDismissButton = true,
                activeCount = 0,
                primaryUpdatedAtMs = unreadDone.updatedAtMs
            )
        }

        return HomeSingleSlotBannerState(mode = HomeBannerMode.HIDDEN)
    }

    fun formatHomeBannerSubtitle(overview: Wave3AndroidLogic.RoundtableOverview): String {
        val parts = mutableListOf<String>()
        if (overview.seatCount > 0) {
            parts.add("${overview.seatCount} 位成员")
        }
        val statusUp = overview.status.trim().uppercase(Locale.ROOT)
        val phaseLow = overview.roundPhase.trim().lowercase(Locale.ROOT)
        when {
            statusUp == "CONVERGING" || phaseLow == PHASE_CONVERGING -> {
                parts.add("正在汇总投票与结论")
            }
            phaseLow == PHASE_PREPARING_VOTE -> {
                parts.add("正在提炼第 3 轮投票议案")
            }
            overview.speakingAlias.isNotBlank() -> {
                val sp = overview.speakingAlias.trim().let { if (it.startsWith("@")) it else "@$it" }
                parts.add("$sp 正在发言")
                if (overview.queuedCount > 0) {
                    parts.add("${overview.queuedCount} 人排队")
                } else if (overview.thinkingCount > 0) {
                    parts.add("${overview.thinkingCount} 人思考中")
                }
            }
            overview.queuedCount > 0 -> {
                parts.add("${overview.queuedCount} 人排队待发")
                if (overview.thinkingCount > 0) parts.add("${overview.thinkingCount} 人思考中")
            }
            overview.thinkingCount > 0 -> {
                parts.add("${overview.thinkingCount} 人并行思考中")
            }
            else -> {
                parts.add("后台推进中")
            }
        }
        return parts.joinToString(" · ")
    }

    fun buildHomeMemberRoundtableChip(tab: AgyTabSummary): HomeMemberRoundtableChip? {
        if (!tab.inRoundtable || tab.activeRoundtableId.isBlank()) return null
        val hardBlock = tab.hasPendingAuth ||
            tab.runState == SessionStateHelper.STATE_NEEDS_REVIEW ||
            tab.runState == SessionStateHelper.STATE_ERROR
        val roundBadge = if (tab.roundtableRound > 0) {
            val maxR = tab.roundtableMaxRounds.coerceAtLeast(tab.roundtableRound)
            "第 ${tab.roundtableRound}/$maxR 轮"
        } else {
            ""
        }
        return HomeMemberRoundtableChip(
            roundtableId = tab.activeRoundtableId,
            label = "会议中",
            seatStateLabel = if (tab.roundtableSeatState.isNotBlank()) seatStateLabel(tab.roundtableSeatState) else "",
            topic = stripMachineProtocolNoise(tab.roundtableTopic),
            roundBadge = roundBadge,
            activeRoundtableCount = tab.activeRoundtableCount.coerceAtLeast(1),
            hasHardBlockingPrimaryBadge = hardBlock
        )
    }

    // =========================================================================
    // Roundtable 3.0: 3-Step Agenda Progress Bar
    // =========================================================================

    enum class StepState {
        COMPLETED,
        CURRENT,
        PENDING
    }

    data class AgendaStepItem(
        val stepNumber: Int,
        val label: String,
        val state: StepState
    )

    data class AgendaProgressModel(
        val steps: List<AgendaStepItem>,
        val currentStepNumber: Int,
        val allCompleted: Boolean,
        val preparingVoteBanner: String = "",
        val isLegacyTwoRound: Boolean = false
    )

    fun computeAgendaProgress(rt: Wave3AndroidLogic.RoundtableRecord): AgendaProgressModel {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        val phase = resolveEffectivePhase(rt)
        val isLegacyTwo = !isV3Roundtable(rt) && rt.maxRounds <= 2
        val labels = if (isLegacyTwo) {
            listOf("独立观点", "互评交锋")
        } else {
            listOf("独立观点", "互评表态", "投票表决")
        }
        val totalSteps = labels.size
        val preparingBanner = if (phase == PHASE_PREPARING_VOTE && statusUp == "RUNNING") {
            "正在提炼第 3 轮投票议案…"
        } else {
            ""
        }
        if (statusUp == "DONE" || phase == PHASE_COMPLETED || statusUp == "CONVERGING" || phase == PHASE_CONVERGING) {
            val completedSteps = labels.mapIndexed { idx, lbl ->
                AgendaStepItem(stepNumber = idx + 1, label = lbl, state = StepState.COMPLETED)
            }
            return AgendaProgressModel(
                steps = completedSteps,
                currentStepNumber = totalSteps + 1,
                allCompleted = true,
                preparingVoteBanner = "",
                isLegacyTwoRound = isLegacyTwo
            )
        }

        val activeStep = when (phase) {
            PHASE_INITIAL_OPINIONS -> 1
            PHASE_CROSS_DEBATE -> 2.coerceAtMost(totalSteps)
            PHASE_PREPARING_VOTE -> 3.coerceAtMost(totalSteps)
            PHASE_FORMAL_VOTE -> 3.coerceAtMost(totalSteps)
            PHASE_FOLLOWUP -> totalSteps + 1
            else -> rt.currentRound.coerceIn(1, totalSteps)
        }
        val allDone = activeStep > totalSteps
        val items = labels.mapIndexed { idx, lbl ->
            val num = idx + 1
            val st = when {
                num < activeStep -> StepState.COMPLETED
                num == activeStep -> StepState.CURRENT
                else -> StepState.PENDING
            }
            AgendaStepItem(stepNumber = num, label = lbl, state = st)
        }
        return AgendaProgressModel(
            steps = items,
            currentStepNumber = activeStep,
            allCompleted = allDone,
            preparingVoteBanner = preparingBanner,
            isLegacyTwoRound = isLegacyTwo
        )
    }

    // =========================================================================
    // Roundtable 3.0: 4-Stage Ordered Speak Queue & Single-Line Status Bar
    // =========================================================================

    enum class SeatStage4 {
        THINKING,
        QUEUED_TO_SPEAK,
        SPEAKING,
        SPOKEN,
        ERROR,
        INACTIVE
    }

    data class SeatQueueEntry(
        val seatId: String,
        val displayName: String,
        val avatarChar: String,
        val colorSlot: String,
        val stage: SeatStage4,
        val stateLabel: String,
        val queuePosition: Int = 0,
        val speakOrder: Int = 0,
        val thinkingDurationMs: Long = 0L,
        val isActiveSpeaker: Boolean = false
    )

    data class SpeakQueueStatusBar(
        val visible: Boolean = false,
        val activeSpeakerSeatId: String = "",
        val activeSpeakerLabel: String = "",
        val queuedEntries: List<SeatQueueEntry> = emptyList(),
        val thinkingEntries: List<SeatQueueEntry> = emptyList(),
        val spokenCount: Int = 0,
        val totalActiveSeats: Int = 0,
        val singleLineText: String = "",
        val allParallelThinking: Boolean = false
    )

    data class SpeakQueueSnapshot(
        val seatEntries: List<SeatQueueEntry>,
        val activeSpeakerSeatId: String,
        val statusBar: SpeakQueueStatusBar
    )

    /**
     * Resolves the 4-stage ordered speaking queue with a strict single-speaker invariant:
     * at most ONE seat can be marked [SeatStage4.SPEAKING] / `isActiveSpeaker = true` at any time.
     */
    fun computeSpeakQueueSnapshot(rt: Wave3AndroidLogic.RoundtableRecord): SpeakQueueSnapshot {
        val statusUp = rt.status.trim().uppercase(Locale.ROOT)
        val isRunning = statusUp == "RUNNING"

        // Guarantee at most ONE active speaker across the entire room.
        val resolvedActiveSeatId: String = if (!isRunning) {
            ""
        } else {
            val explicit = rt.activeSpeakerSeatId.trim()
            if (explicit.isNotEmpty() && rt.seats.any { it.seatId == explicit }) {
                explicit
            } else {
                rt.seats.firstOrNull { normalizeSeatState(it.state) == SEAT_SPEAKING }?.seatId.orEmpty()
            }
        }

        val queueIndexBySeatId = HashMap<String, Int>(rt.speakQueue.size)
        rt.speakQueue.forEachIndexed { idx, sid ->
            val clean = sid.trim()
            if (clean.isNotEmpty() && clean != resolvedActiveSeatId && !queueIndexBySeatId.containsKey(clean)) {
                queueIndexBySeatId[clean] = idx + 1
            }
        }

        val entries = ArrayList<SeatQueueEntry>(rt.seats.size)
        var fallbackQueueRank = queueIndexBySeatId.size
        for (seat in rt.seats) {
            val normState = normalizeSeatState(seat.state)
            val isActiveSpeaker = resolvedActiveSeatId.isNotEmpty() && seat.seatId == resolvedActiveSeatId
            val inExplicitQueue = queueIndexBySeatId.containsKey(seat.seatId)

            val stage: SeatStage4
            var qPos = 0
            val label: String
            when {
                isActiveSpeaker -> {
                    stage = SeatStage4.SPEAKING
                    label = "发言中"
                }
                isRunning && (normState == SEAT_SPEAKING || normState == SEAT_QUEUED_TO_SPEAK || inExplicitQueue) -> {
                    stage = SeatStage4.QUEUED_TO_SPEAK
                    qPos = when {
                        queueIndexBySeatId.containsKey(seat.seatId) -> queueIndexBySeatId[seat.seatId]!!
                        seat.queuePosition > 0 -> seat.queuePosition
                        else -> ++fallbackQueueRank
                    }
                    label = "排队 #$qPos"
                }
                normState == SEAT_REPLIED -> {
                    stage = SeatStage4.SPOKEN
                    label = "已发言"
                }
                normState == SEAT_FAILED -> {
                    stage = SeatStage4.ERROR
                    label = "失败"
                }
                normState == SEAT_TIMED_OUT -> {
                    stage = SeatStage4.ERROR
                    label = "超时"
                }
                normState == SEAT_SKIPPED -> {
                    stage = SeatStage4.INACTIVE
                    label = "本轮未点名"
                }
                normState == SEAT_STOPPED -> {
                    stage = SeatStage4.INACTIVE
                    label = "已暂停"
                }
                else -> {
                    stage = SeatStage4.THINKING
                    label = if (normState == SEAT_QUEUED) "排队中" else "思考中"
                }
            }

            entries.add(
                SeatQueueEntry(
                    seatId = seat.seatId,
                    displayName = seatDisplayName(seat),
                    avatarChar = seatAvatarChar(seat.alias, seat.roleBadge, seat.shortCode),
                    colorSlot = seat.colorSlot,
                    stage = stage,
                    stateLabel = label,
                    queuePosition = qPos,
                    speakOrder = seat.speakOrder,
                    thinkingDurationMs = seat.thinkingDurationMs,
                    isActiveSpeaker = isActiveSpeaker
                )
            )
        }

        val activeEntry = entries.firstOrNull { it.isActiveSpeaker }
        val queuedEntries = entries.filter { it.stage == SeatStage4.QUEUED_TO_SPEAK }
            .sortedWith(compareBy<SeatQueueEntry> { if (it.queuePosition > 0) it.queuePosition else Int.MAX_VALUE }.thenBy { it.seatId })
        val thinkingEntries = entries.filter { it.stage == SeatStage4.THINKING }
        val spokenCount = entries.count { it.stage == SeatStage4.SPOKEN }
        val totalActiveSeats = entries.count { it.stage != SeatStage4.INACTIVE }

        val baseOrder = spokenCount + if (activeEntry != null) 1 else 0
        val allParallelThinking = isRunning && activeEntry == null && queuedEntries.isEmpty() && thinkingEntries.isNotEmpty()
        val singleLineText = when {
            !isRunning -> ""
            resolveEffectivePhase(rt) == PHASE_PREPARING_VOTE -> "正在提炼第 3 轮投票议案…"
            allParallelThinking -> {
                val names = thinkingEntries.joinToString("、") { it.displayName }
                "全员并行思考中（$names），先想好先发言…"
            }
            queuedEntries.isNotEmpty() && thinkingEntries.isNotEmpty() -> {
                val qPart = queuedEntries.mapIndexed { idx, e ->
                    val orderNo = baseOrder + idx + 1
                    "#$orderNo ${e.displayName}"
                }.joinToString(" → ")
                val tPart = thinkingEntries.joinToString("、") { it.displayName }
                "排队待发：$qPart  ·  思考中：$tPart"
            }
            queuedEntries.isNotEmpty() -> {
                val qPart = queuedEntries.mapIndexed { idx, e ->
                    val orderNo = baseOrder + idx + 1
                    "#$orderNo ${e.displayName}"
                }.joinToString(" → ")
                "排队待发：$qPart"
            }
            thinkingEntries.isNotEmpty() -> {
                val tPart = thinkingEntries.joinToString("、") { it.displayName }
                "思考中：$tPart"
            }
            else -> ""
        }

        val statusBar = SpeakQueueStatusBar(
            visible = singleLineText.isNotEmpty(),
            activeSpeakerSeatId = resolvedActiveSeatId,
            activeSpeakerLabel = activeEntry?.displayName.orEmpty(),
            queuedEntries = queuedEntries,
            thinkingEntries = thinkingEntries,
            spokenCount = spokenCount,
            totalActiveSeats = totalActiveSeats,
            singleLineText = singleLineText,
            allParallelThinking = allParallelThinking
        )
        return SpeakQueueSnapshot(
            seatEntries = entries,
            activeSpeakerSeatId = resolvedActiveSeatId,
            statusBar = statusBar
        )
    }

    // =========================================================================
    // Roundtable 3.0: Round 2 Stances & Final Thought Blue Bar
    // =========================================================================

    enum class R2StancePosition {
        SUPPORT,
        OPPOSE,
        RESERVE
    }

    data class R2StanceChip(
        val targetSeat: String,
        val position: R2StancePosition,
        val label: String,
        val reason: String = ""
    )

    data class R2MessageModel(
        val stanceChips: List<R2StanceChip> = emptyList(),
        val finalThought: String = "",
        val fromStructured: Boolean = false
    )

    private val FINAL_THOUGHT_BLOCK_RE = Regex(
        """(?:【(?:我的)?最终想法】|最终想法\s*[:：])\s*(.+)""",
        RegexOption.DOT_MATCHES_ALL
    )

    private fun normalizeMentionDisplay(raw: String): String {
        val clean = raw.trim()
        if (clean.isEmpty()) return ""
        return if (clean.startsWith("@") || clean.startsWith("#")) clean else "@$clean"
    }

    fun resolveR2MessageModel(msg: Wave3AndroidLogic.RoundtableMessage): R2MessageModel {
        val explicitFinal = stripMachineProtocolNoise(msg.finalThought).trim()
        if (msg.stances.isNotEmpty() || explicitFinal.isNotEmpty()) {
            val chips = msg.stances.map { st ->
                val target = normalizeMentionDisplay(st.targetSeat)
                val pos = when (st.position.trim().lowercase(Locale.ROOT)) {
                    "support", "agree" -> R2StancePosition.SUPPORT
                    "oppose", "disagree" -> R2StancePosition.OPPOSE
                    else -> R2StancePosition.RESERVE
                }
                val lbl = when (pos) {
                    R2StancePosition.SUPPORT -> if (target.isNotEmpty()) "支持 $target" else "支持"
                    R2StancePosition.OPPOSE -> if (target.isNotEmpty()) "反驳 $target" else "反驳"
                    R2StancePosition.RESERVE -> if (target.isNotEmpty()) "保留意见 · $target" else "保留意见"
                }
                R2StanceChip(
                    targetSeat = target,
                    position = pos,
                    label = lbl,
                    reason = stripMachineProtocolNoise(st.reason)
                )
            }
            val finalView = explicitFinal.ifEmpty { extractFinalThoughtFromPlainText(msg.content) }
            return R2MessageModel(
                stanceChips = chips,
                finalThought = finalView,
                fromStructured = true
            )
        }

        // Legacy fallback: derive from v2 structured_sections + plain text
        val fallbackChips = mutableListOf<R2StanceChip>()
        val sec = msg.structuredSections
        if (sec != null && !sec.isEmpty) {
            for (line in sec.agrees) {
                val target = extractFirstMention(line).let { normalizeMentionDisplay(it) }
                fallbackChips.add(
                    R2StanceChip(
                        targetSeat = target,
                        position = R2StancePosition.SUPPORT,
                        label = if (target.isNotEmpty()) "支持 $target" else "支持",
                        reason = stripMachineProtocolNoise(line)
                    )
                )
            }
            for (line in sec.disagrees) {
                val target = extractFirstMention(line).let { normalizeMentionDisplay(it) }
                val isReserve = line.contains("保留") || line.contains("顾虑") || line.contains("担忧")
                val pos = if (isReserve) R2StancePosition.RESERVE else R2StancePosition.OPPOSE
                val lbl = when (pos) {
                    R2StancePosition.OPPOSE -> if (target.isNotEmpty()) "反驳 $target" else "反驳"
                    else -> if (target.isNotEmpty()) "保留意见 · $target" else "保留意见"
                }
                fallbackChips.add(
                    R2StanceChip(
                        targetSeat = target,
                        position = pos,
                        label = lbl,
                        reason = stripMachineProtocolNoise(line)
                    )
                )
            }
        } else if (msg.kind.equals("rebuttal", ignoreCase = true)) {
            for (badge in resolveMessageStances(msg)) {
                val pos = when (badge.kind) {
                    StanceKind.AGREE -> R2StancePosition.SUPPORT
                    StanceKind.DISAGREE -> R2StancePosition.OPPOSE
                    else -> R2StancePosition.RESERVE
                }
                val target = extractFirstMention(badge.label).let { normalizeMentionDisplay(it) }
                val lbl = when (pos) {
                    R2StancePosition.SUPPORT -> if (target.isNotEmpty()) "支持 $target" else "支持"
                    R2StancePosition.OPPOSE -> if (target.isNotEmpty()) "反驳 $target" else "反驳"
                    R2StancePosition.RESERVE -> if (target.isNotEmpty()) "保留意见 · $target" else "保留意见"
                }
                fallbackChips.add(R2StanceChip(targetSeat = target, position = pos, label = lbl))
            }
        }

        val fallbackFinal = extractFinalThoughtFromPlainText(msg.content)
        return R2MessageModel(
            stanceChips = fallbackChips,
            finalThought = fallbackFinal,
            fromStructured = false
        )
    }

    private fun extractFinalThoughtFromPlainText(raw: String): String {
        val cleaned = stripMachineProtocolNoise(raw)
        val m = FINAL_THOUGHT_BLOCK_RE.find(cleaned) ?: return ""
        return m.groupValues.getOrNull(1).orEmpty()
            .lineSequence()
            .map { it.trim() }
            .takeWhile { !it.startsWith("【") }
            .filter { it.isNotEmpty() }
            .joinToString(" ")
            .trim()
    }

    // =========================================================================
    // Roundtable 3.0: Round 3 Votes, 3-Color Tally Bars & Conclusion Partitions
    // =========================================================================

    enum class VoteChoice {
        APPROVE,
        REJECT,
        RESERVE
    }

    data class MessageVoteBadge(
        val proposalId: String = "",
        val title: String = "",
        val choice: VoteChoice,
        val symbol: String,
        val label: String,
        val reason: String = ""
    )

    data class VoteTallyBarModel(
        val proposalId: String = "",
        val topic: String = "",
        val approveCount: Int = 0,
        val reserveCount: Int = 0,
        val rejectCount: Int = 0,
        val totalVoters: Int = 0,
        val unvotedSeats: List<String> = emptyList(),
        val approveRatio: Float = 0f,
        val reserveRatio: Float = 0f,
        val rejectRatio: Float = 0f,
        val outcome: String = "",
        val outcomeReason: String = "",
        val outcomeBadgeLabel: String = "",
        val decisionPrompt: String = "",
        val approveVoters: List<Wave3AndroidLogic.RoundtableVoterBallot> = emptyList(),
        val reserveVoters: List<Wave3AndroidLogic.RoundtableVoterBallot> = emptyList(),
        val rejectVoters: List<Wave3AndroidLogic.RoundtableVoterBallot> = emptyList(),
        val positions: List<Wave3AndroidLogic.RoundtablePosition> = emptyList()
    )

    data class ConclusionPartitionModel(
        val hasVoteData: Boolean = false,
        val voteBars: List<VoteTallyBarModel> = emptyList(),
        val agreedItems: List<VoteTallyBarModel> = emptyList(),
        val disputedItems: List<VoteTallyBarModel> = emptyList(),
        val rejectedItems: List<VoteTallyBarModel> = emptyList(),
        val fallbackConsensus: List<String> = emptyList(),
        val fallbackDivergences: List<MergedDivergenceRow> = emptyList(),
        val fallbackDecisionsNeeded: List<String> = emptyList(),
        val recommendedNextAction: String = "",
        val isUnanimous: Boolean = false
    )

    fun normalizeVoteChoice(raw: String): VoteChoice {
        val clean = raw.trim().lowercase(Locale.ROOT)
        return when {
            clean == "approve" || clean == "agree" || clean == "support" || clean == "yes" ||
                clean.contains("赞成") || clean.contains("同意") || clean.contains("支持") -> VoteChoice.APPROVE
            clean == "reject" || clean == "oppose" || clean == "disagree" || clean == "no" ||
                clean.contains("反对") || clean.contains("不同意") || clean.contains("否决") -> VoteChoice.REJECT
            else -> VoteChoice.RESERVE
        }
    }

    fun voteChoiceSymbol(choice: VoteChoice): String = when (choice) {
        VoteChoice.APPROVE -> "✓\uFE0E"
        VoteChoice.REJECT -> "✕\uFE0E"
        VoteChoice.RESERVE -> "−"
    }

    fun voteChoiceLabel(choice: VoteChoice): String = when (choice) {
        VoteChoice.APPROVE -> "✓\uFE0E 赞成"
        VoteChoice.REJECT -> "✕\uFE0E 反对"
        VoteChoice.RESERVE -> "− 保留"
    }

    fun resolveMessageVoteBadges(msg: Wave3AndroidLogic.RoundtableMessage): List<MessageVoteBadge> {
        if (msg.votes.isEmpty()) return emptyList()
        return msg.votes.map { v ->
            val choice = normalizeVoteChoice(v.choice.ifBlank { v.rawStance })
            MessageVoteBadge(
                proposalId = v.proposalId,
                title = stripMachineProtocolNoise(v.title),
                choice = choice,
                symbol = voteChoiceSymbol(choice),
                label = voteChoiceLabel(choice),
                reason = stripMachineProtocolNoise(v.reason)
            )
        }
    }

    fun buildVoteTallyBarModel(tally: Wave3AndroidLogic.RoundtableVoteTally): VoteTallyBarModel {
        val approve = tally.approveCount.coerceAtLeast(0)
        val reserve = tally.reserveCount.coerceAtLeast(0)
        val reject = tally.rejectCount.coerceAtLeast(0)
        val castTotal = approve + reserve + reject
        val denom = maxOf(castTotal, tally.totalVoters).coerceAtLeast(0)
        val aRatio = if (castTotal > 0) approve.toFloat() / castTotal.toFloat() else 0f
        val rRatio = if (castTotal > 0) reserve.toFloat() / castTotal.toFloat() else 0f
        val jRatio = if (castTotal > 0) reject.toFloat() / castTotal.toFloat() else 0f

        val effOutcome = tally.outcome.trim().lowercase(Locale.ROOT).ifEmpty {
            when {
                castTotal == 0 -> "disputed"
                reject == 0 && approve > denom / 2 && approve >= 2 -> "agreed"
                approve == 0 && reject > denom / 2 -> "rejected"
                else -> "disputed"
            }
        }
        val badgeLabel = when (effOutcome) {
            "agreed" -> when {
                denom > 0 && approve == denom && reserve == 0 && reject == 0 -> "$approve/$denom 赞成"
                denom > 0 -> "$approve/$denom 多数通过"
                else -> "达成一致"
            }
            "rejected" -> if (denom > 0) "$reject/$denom 反对未通过" else "未通过"
            else -> when {
                tally.outcomeReason.equals("insufficient_votes", ignoreCase = true) -> "票数不足 · 待拍板"
                reject > 0 -> "存在分歧 · 待拍板"
                else -> "待拍板"
            }
        }

        val approveVoters = tally.voters.filter { normalizeVoteChoice(it.choice) == VoteChoice.APPROVE }
        val reserveVoters = tally.voters.filter { normalizeVoteChoice(it.choice) == VoteChoice.RESERVE }
        val rejectVoters = tally.voters.filter { normalizeVoteChoice(it.choice) == VoteChoice.REJECT }

        return VoteTallyBarModel(
            proposalId = tally.proposalId,
            topic = stripMachineProtocolNoise(tally.topic),
            approveCount = approve,
            reserveCount = reserve,
            rejectCount = reject,
            totalVoters = denom,
            unvotedSeats = tally.unvotedSeats,
            approveRatio = aRatio,
            reserveRatio = rRatio,
            rejectRatio = jRatio,
            outcome = effOutcome,
            outcomeReason = tally.outcomeReason,
            outcomeBadgeLabel = badgeLabel,
            decisionPrompt = stripMachineProtocolNoise(tally.decisionPrompt),
            approveVoters = approveVoters,
            reserveVoters = reserveVoters,
            rejectVoters = rejectVoters,
            positions = tally.positions
        )
    }

    /**
     * Returns live or finalized vote tallies for the Vote Tally Card.
     * - Prefers authoritative `summaryCard.voteTally` when available.
     * - Otherwise aggregates live `votes[]` from Round 3 messages so the vote bar updates in real time
     *   as each seat casts its ballot.
     */
    fun computeLiveVoteTallies(rt: Wave3AndroidLogic.RoundtableRecord): List<VoteTallyBarModel> {
        val cardTallies = rt.summaryCard?.voteTally.orEmpty()
        if (cardTallies.isNotEmpty()) {
            return cardTallies.map { buildVoteTallyBarModel(it) }
        }

        val voteMsgs = rt.messages.filter { it.votes.isNotEmpty() }
        if (voteMsgs.isEmpty()) return emptyList()

        data class MutableBucket(
            val proposalId: String,
            var topic: String,
            val voterBySeat: LinkedHashMap<String, Wave3AndroidLogic.RoundtableVoterBallot> = LinkedHashMap()
        )

        val buckets = LinkedHashMap<String, MutableBucket>()
        for (p in rt.voteProposals) {
            val key = p.proposalId.ifBlank { p.title }
            if (key.isNotBlank()) {
                buckets[key] = MutableBucket(proposalId = p.proposalId, topic = p.title.ifBlank { p.proposalId })
            }
        }

        val seatMap = rt.seats.associateBy { it.seatId }
        for (msg in voteMsgs) {
            val seatKey = msg.seatId.ifBlank { msg.alias.ifBlank { msg.msgId } }
            val seatObj = seatMap[msg.seatId]
            val alias = msg.alias.ifBlank { seatObj?.alias.orEmpty() }.ifBlank { seatKey }
            val color = msg.colorSlot.ifBlank { seatObj?.colorSlot ?: "slate" }
            for (v in msg.votes) {
                val key = v.proposalId.ifBlank { v.title.ifBlank { "default" } }
                val bucket = buckets.getOrPut(key) {
                    MutableBucket(
                        proposalId = v.proposalId,
                        topic = v.title.ifBlank { rt.topic }
                    )
                }
                if (bucket.topic.isBlank() && v.title.isNotBlank()) {
                    bucket.topic = v.title
                }
                bucket.voterBySeat[seatKey] = Wave3AndroidLogic.RoundtableVoterBallot(
                    seatId = msg.seatId,
                    alias = alias,
                    colorSlot = color,
                    choice = normalizeVoteChoice(v.choice.ifBlank { v.rawStance }).name.lowercase(Locale.ROOT),
                    reason = v.reason
                )
            }
        }

        val totalEligibleSeats = rt.seats.count {
            val st = normalizeSeatState(it.state)
            st != SEAT_SKIPPED && st != SEAT_STOPPED
        }.coerceAtLeast(rt.seats.size)

        return buckets.values.map { b ->
            val voters = b.voterBySeat.values.toList()
            val approve = voters.count { normalizeVoteChoice(it.choice) == VoteChoice.APPROVE }
            val reject = voters.count { normalizeVoteChoice(it.choice) == VoteChoice.REJECT }
            val reserve = voters.count { normalizeVoteChoice(it.choice) == VoteChoice.RESERVE }
            val votedSeatIds = voters.mapNotNull { it.seatId.takeIf { s -> s.isNotBlank() } }.toSet()
            val unvoted = rt.seats
                .filter { it.seatId.isNotBlank() && it.seatId !in votedSeatIds }
                .map { seatDisplayName(it) }
            buildVoteTallyBarModel(
                Wave3AndroidLogic.RoundtableVoteTally(
                    proposalId = b.proposalId,
                    topic = b.topic,
                    approveCount = approve,
                    rejectCount = reject,
                    reserveCount = reserve,
                    totalVoters = maxOf(totalEligibleSeats, voters.size),
                    unvotedSeats = unvoted,
                    voters = voters
                )
            )
        }
    }

    /**
     * Builds the final Conclusion Card partition:
     * - Clearly separates `agreedItems` ("达成一致"), `disputedItems` ("争议保留 · 待你拍板"),
     *   and `rejectedItems` ("未通过").
     * - Seamlessly falls back to v2 `consensus` / `divergences`+`dissents` / `decisionsNeeded` when
     *   effective vote count is 0 (zero-vote fail-safe, never renders an empty card).
     */
    fun buildConclusionPartition(rt: Wave3AndroidLogic.RoundtableRecord): ConclusionPartitionModel {
        val card = rt.summaryCard
        if (card == null) {
            val liveBars = computeLiveVoteTallies(rt)
            return ConclusionPartitionModel(
                hasVoteData = liveBars.isNotEmpty(),
                voteBars = liveBars
            )
        }

        val voteBars = computeLiveVoteTallies(rt)
        val hasExplicitPartitions = card.agreedItems.isNotEmpty() ||
            card.disputedItems.isNotEmpty() ||
            card.rejectedItems.isNotEmpty()

        val agreed = if (card.agreedItems.isNotEmpty()) {
            card.agreedItems.map { buildVoteTallyBarModel(it.copy(outcome = it.outcome.ifBlank { "agreed" })) }
        } else if (!hasExplicitPartitions && voteBars.isNotEmpty()) {
            voteBars.filter { it.outcome == "agreed" }
        } else {
            emptyList()
        }

        val disputed = if (card.disputedItems.isNotEmpty()) {
            card.disputedItems.map { buildVoteTallyBarModel(it.copy(outcome = it.outcome.ifBlank { "disputed" })) }
        } else if (!hasExplicitPartitions && voteBars.isNotEmpty()) {
            voteBars.filter { it.outcome == "disputed" }
        } else {
            emptyList()
        }

        val rejected = if (card.rejectedItems.isNotEmpty()) {
            card.rejectedItems.map { buildVoteTallyBarModel(it.copy(outcome = it.outcome.ifBlank { "rejected" })) }
        } else if (!hasExplicitPartitions && voteBars.isNotEmpty()) {
            voteBars.filter { it.outcome == "rejected" }
        } else {
            emptyList()
        }

        val totalEffectiveVotes = voteBars.sumOf { it.approveCount + it.reserveCount + it.rejectCount }
        val hasVoteData = totalEffectiveVotes > 0 || hasExplicitPartitions
        val fallbackDivs = buildMergedDivergenceRows(card)
        val isUnanimous = if (hasVoteData) {
            disputed.isEmpty() && rejected.isEmpty() && agreed.isNotEmpty() &&
                voteBars.all { it.rejectCount == 0 && it.reserveCount == 0 }
        } else {
            fallbackDivs.isEmpty() && card.decisionsNeeded.isEmpty() && card.consensus.isNotEmpty()
        }

        return ConclusionPartitionModel(
            hasVoteData = hasVoteData,
            voteBars = voteBars,
            agreedItems = agreed,
            disputedItems = disputed,
            rejectedItems = rejected,
            fallbackConsensus = card.consensus.map { stripMachineProtocolNoise(it) }.filter { it.isNotEmpty() },
            fallbackDivergences = fallbackDivs,
            fallbackDecisionsNeeded = card.decisionsNeeded.map { stripMachineProtocolNoise(it) }.filter { it.isNotEmpty() },
            recommendedNextAction = stripMachineProtocolNoise(card.recommendedNextAction),
            isUnanimous = isUnanimous
        )
    }

    fun buildAdoptMajorityPrompt(item: VoteTallyBarModel): String {
        val topic = item.topic.ifBlank { "该争议议题" }
        val majorityLabel = when {
            item.approveCount >= item.rejectCount && item.approveCount >= item.reserveCount -> "赞成方"
            item.rejectCount >= item.approveCount && item.rejectCount >= item.reserveCount -> "反对方"
            else -> "多数意见"
        }
        return "我拍板采纳「$topic」的$majorityLabel（赞成 ${item.approveCount} · 保留 ${item.reserveCount} · 反对 ${item.rejectCount}），请按该结论落地推进。"
    }

    fun buildFollowupDisputePrompt(item: VoteTallyBarModel): String {
        val topic = item.topic.ifBlank { "该争议议题" }
        val dissentingTargets = (item.rejectVoters + item.reserveVoters)
            .mapNotNull { v -> v.alias.trim().trimStart('@').takeIf { it.isNotEmpty() } }
            .distinct()
            .take(3)
        val mentionPrefix = if (dissentingTargets.isNotEmpty()) {
            dissentingTargets.joinToString(" ") { "@$it" } + " "
        } else {
            ""
        }
        return "${mentionPrefix}请就分歧议题「$topic」补充核心风险依据与最小可行折中方案。"
    }

    // =========================================================================
    // Roundtable 3.0: Machine Noise Sanitization, Replay & Full Markdown Minutes
    // =========================================================================

    private val LEADING_RT_TAG_LINE_RE = Regex(
        """^\s*\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|NOTE)\s+)?RT(?:FF)?-[A-Za-z0-9_-]{3,48}\s*\]\s*""",
        RegexOption.IGNORE_CASE
    )
    private val INLINE_RT_BRACKET_RE = Regex(
        """\[\s*(?:(?:REQ|DONE|ACK|PING|PROGRESS|NOTE)\s+)?RT(?:FF)?-[A-Za-z0-9_-]{3,48}\s*\]""",
        RegexOption.IGNORE_CASE
    )
    private val BARE_RT_ID_RE = Regex(
        """(?<![A-Za-z0-9_/])(?:RTFF?[0-9A-Fa-f]{4,}|RT-[0-9A-Fa-f]{6,}(?:-R\d+(?:-S\d+)?(?:-T\d+)?)?)(?![A-Za-z0-9_])"""
    )
    private val RT_REPLY_FOOTER_RE = Regex(
        """(?m)^\s*回复首行请携带\s*\[DONE\s+[^\]]+\]\s*以便圆桌自动归集[。.]?\s*$"""
    )
    private val ALIAS_MAPPING_FOOTER_RE = Regex(
        """(?m)^\s*\[iFlyTerm\s*别名映射\s*[:：][^\]]*\]\s*$"""
    )

    /**
     * Strips `RT-...` / `[DONE RT-...]` / `RTFF...` machine tracking strings, reply-instruction
     * footers, and alias-mapping lines while preserving fenced Markdown code blocks verbatim.
     */
    fun stripMachineProtocolNoise(raw: String): String {
        if (raw.isBlank()) return ""
        val lines = raw.replace("\r\n", "\n").replace("\r", "\n").split("\n")
        val out = ArrayList<String>(lines.size)
        var inFence = false
        for (line in lines) {
            val trimmed = line.trimStart()
            if (trimmed.startsWith("```") || trimmed.startsWith("~~~")) {
                inFence = !inFence
                out.add(line)
                continue
            }
            if (inFence) {
                out.add(line)
                continue
            }
            if (RT_REPLY_FOOTER_RE.matches(line) || ALIAS_MAPPING_FOOTER_RE.matches(line)) {
                continue
            }
            var cleaned = LEADING_RT_TAG_LINE_RE.replace(line, "")
            cleaned = INLINE_RT_BRACKET_RE.replace(cleaned, "")
            cleaned = BARE_RT_ID_RE.replace(cleaned, "")
            // Drop lines that became blank solely because they only held a protocol header
            if (cleaned.isBlank() && line.isNotBlank()) {
                continue
            }
            out.add(cleaned.trimEnd())
        }
        return out.joinToString("\n").trim()
    }

    fun formatRoundtableReadableHeader(topic: String, round: Int = 0, maxRounds: Int = 0): String {
        val cleanTopic = stripMachineProtocolNoise(topic).ifBlank { "多模型讨论" }
        return when {
            round > 0 && maxRounds > 0 -> "圆桌会议 · $cleanTopic · 第 $round/$maxRounds 轮"
            round > 0 -> "圆桌会议 · $cleanTopic · 第 $round 轮"
            else -> "圆桌会议 · $cleanTopic"
        }
    }

    fun formatSpeakOrderTag(speakOrder: Int): String = if (speakOrder > 0) "#$speakOrder" else ""

    fun formatThinkingDurationShort(durationMs: Long): String {
        if (durationMs <= 0L) return ""
        val sec = ((durationMs + 500L) / 1000L).coerceAtLeast(1L)
        return if (sec < 60L) {
            "思考 ${sec}s"
        } else {
            val m = sec / 60L
            val rem = sec % 60L
            if (rem == 0L) "思考 ${m}m" else "思考 ${m}m${rem}s"
        }
    }

    /**
     * Formats exact speaking timestamp:
     * - Same day as [referenceDayMs] (or when [referenceDayMs] <= 0): `HH:mm:ss`
     * - Cross-day: `MM-DD HH:mm`
     */
    fun formatAbsoluteSpeakTime(
        timestampMs: Long,
        referenceDayMs: Long = 0L,
        timeZone: TimeZone = TimeZone.getDefault()
    ): String {
        if (timestampMs <= 0L) return ""
        val crossDay = if (referenceDayMs > 0L) {
            val c1 = Calendar.getInstance(timeZone).apply { timeInMillis = timestampMs }
            val c2 = Calendar.getInstance(timeZone).apply { timeInMillis = referenceDayMs }
            c1.get(Calendar.YEAR) != c2.get(Calendar.YEAR) ||
                c1.get(Calendar.DAY_OF_YEAR) != c2.get(Calendar.DAY_OF_YEAR)
        } else {
            false
        }
        val pattern = if (crossDay) "MM-dd HH:mm" else "HH:mm:ss"
        val sdf = SimpleDateFormat(pattern, Locale.US).apply { this.timeZone = timeZone }
        return sdf.format(Date(timestampMs))
    }

    fun formatMeetingDurationSummary(
        createdAtMs: Long,
        updatedAtMs: Long,
        timeZone: TimeZone = TimeZone.getDefault()
    ): String {
        if (createdAtMs <= 0L) return ""
        val startStr = SimpleDateFormat("HH:mm:ss", Locale.US).apply { this.timeZone = timeZone }
            .format(Date(createdAtMs))
        if (updatedAtMs <= createdAtMs) return startStr
        val endStr = SimpleDateFormat("HH:mm:ss", Locale.US).apply { this.timeZone = timeZone }
            .format(Date(updatedAtMs))
        val totalSec = ((updatedAtMs - createdAtMs) / 1000L).coerceAtLeast(1L)
        val min = totalSec / 60L
        val sec = totalSec % 60L
        val durText = when {
            min > 0L && sec > 0L -> "${min}分${sec}秒"
            min > 0L -> "${min}分"
            else -> "${sec}秒"
        }
        return "$startStr – $endStr（耗时 $durText）"
    }

    /**
     * Filters replay timeline messages by [selectedSeatId] when the user taps a member chip in Row 2.
     * Passing null or blank restores the complete timeline.
     */
    fun filterMessagesBySeat(
        messages: List<Wave3AndroidLogic.RoundtableMessage>,
        selectedSeatId: String?
    ): List<Wave3AndroidLogic.RoundtableMessage> {
        val target = selectedSeatId.orEmpty().trim()
        if (target.isEmpty()) return messages
        return messages.filter { msg ->
            msg.seatId.equals(target, ignoreCase = true) ||
                msg.alias.trim().trimStart('@').equals(target.trimStart('@'), ignoreCase = true)
        }
    }

    /**
     * Generates a complete, self-contained Markdown meeting minutes document for one-click copy/export:
     * - Readable title, meeting span, seat roster
     * - Full round-by-round transcript with `#k` speak order, `HH:mm:ss` exact time, `思考 Xs`,
     *   R2 stances & final thought, R3 vote badges
     * - Structured Vote Tally breakdown, Agreed items, Disputed items (pending user decision),
     *   and recommended next action
     * - Strictly 0 raw `RT-...` / `RTFF...` machine protocol strings.
     */
    fun buildFullMinutesMarkdown(
        rt: Wave3AndroidLogic.RoundtableRecord,
        timeZone: TimeZone = TimeZone.getDefault()
    ): String {
        val cleanTopic = stripMachineProtocolNoise(rt.topic).ifBlank { "多模型圆桌讨论" }
        val durationLine = formatMeetingDurationSummary(rt.createdAtMs, rt.updatedAtMs, timeZone)
        val partition = buildConclusionPartition(rt)
        val refDay = rt.createdAtMs.takeIf { it > 0L } ?: rt.updatedAtMs
        val timeline = filterGroupTimelineMessages(rt.messages, hasSummaryCard = rt.summaryCard != null)

        return buildString {
            append("# 圆桌会议纪要 · ").append(cleanTopic).append('\n')
            append("- 轮次：共 ${rt.currentRound.coerceAtLeast(1)} 轮")
            if (rt.seats.isNotEmpty()) {
                append(" · ${rt.seats.size} 位成员（")
                append(rt.seats.joinToString("、") { seatDisplayName(it) })
                append('）')
            }
            append('\n')
            if (durationLine.isNotEmpty()) {
                append("- 时间：").append(durationLine).append('\n')
            }

            if (timeline.isNotEmpty()) {
                append("\n## 会议发言记录\n")
                var currentRoundHeader = -1
                for (msg in timeline) {
                    val kindLow = msg.kind.trim().lowercase(Locale.ROOT)
                    if (kindLow == "topic" || kindLow == "system") continue
                    if (msg.round != currentRoundHeader) {
                        currentRoundHeader = msg.round
                        append("\n### 第 ${msg.round} 轮\n")
                    }
                    val orderTag = formatSpeakOrderTag(msg.speakOrder)
                    val author = if (kindLow == "user_interject") "主持人插话" else messageAuthorDisplayName(msg)
                    val tsMs = if (msg.spokenAtMs > 0L) msg.spokenAtMs else msg.createdAtMs
                    val timeStr = formatAbsoluteSpeakTime(tsMs, refDay, timeZone)
                    val thinkStr = formatThinkingDurationShort(msg.thinkingDurationMs)
                    val metaParts = buildList {
                        if (orderTag.isNotEmpty()) add(orderTag)
                        add(author)
                        if (timeStr.isNotEmpty()) add(timeStr)
                        if (thinkStr.isNotEmpty()) add(thinkStr)
                    }
                    append("- **").append(metaParts.joinToString(" · ")).append("**\n")

                    val r2 = if (msg.stances.isNotEmpty() || msg.finalThought.isNotBlank()) {
                        resolveR2MessageModel(msg)
                    } else null
                    if (r2 != null && r2.stanceChips.isNotEmpty()) {
                        append("  - 表态：")
                        append(r2.stanceChips.joinToString("；") { chip ->
                            if (chip.reason.isNotBlank()) "${chip.label}（${chip.reason}）" else chip.label
                        })
                        append('\n')
                    }
                    val voteBadges = resolveMessageVoteBadges(msg)
                    if (voteBadges.isNotEmpty()) {
                        append("  - 投票：")
                        append(voteBadges.joinToString("；") { vb ->
                            val head = if (vb.title.isNotBlank()) "${vb.title}：${vb.label}" else vb.label
                            if (vb.reason.isNotBlank()) "$head（${vb.reason}）" else head
                        })
                        append('\n')
                    }
                    val cleanBody = stripMachineProtocolNoise(msg.content)
                    if (cleanBody.isNotEmpty()) {
                        for (ln in cleanBody.lineSequence()) {
                            append("  ").append(ln).append('\n')
                        }
                    }
                    if (r2 != null && r2.finalThought.isNotBlank()) {
                        append("  - 最终想法：").append(r2.finalThought).append('\n')
                    }
                }
            }

            if (partition.voteBars.isNotEmpty()) {
                append("\n## 投票明细统计\n")
                partition.voteBars.forEachIndexed { idx, bar ->
                    append("${idx + 1}. **${bar.topic.ifBlank { "议题 ${idx + 1}" }}**")
                    append("（赞成 ${bar.approveCount} · 保留 ${bar.reserveCount} · 反对 ${bar.rejectCount} · ${bar.outcomeBadgeLabel}）\n")
                    if (bar.approveVoters.isNotEmpty()) {
                        append("   - 赞成：").append(bar.approveVoters.joinToString("、") { normalizeMentionDisplay(it.alias.ifBlank { it.seatId }) }).append('\n')
                    }
                    if (bar.reserveVoters.isNotEmpty()) {
                        append("   - 保留：").append(bar.reserveVoters.joinToString("、") { normalizeMentionDisplay(it.alias.ifBlank { it.seatId }) }).append('\n')
                    }
                    if (bar.rejectVoters.isNotEmpty()) {
                        append("   - 反对：").append(bar.rejectVoters.joinToString("、") { normalizeMentionDisplay(it.alias.ifBlank { it.seatId }) }).append('\n')
                    }
                }
            }

            if (partition.agreedItems.isNotEmpty() || partition.fallbackConsensus.isNotEmpty()) {
                append("\n## 达成一致项\n")
                if (partition.agreedItems.isNotEmpty()) {
                    partition.agreedItems.forEachIndexed { idx, item ->
                        append("${idx + 1}. ${item.topic}（${item.outcomeBadgeLabel}）\n")
                    }
                } else {
                    partition.fallbackConsensus.forEachIndexed { idx, line ->
                        append("${idx + 1}. $line\n")
                    }
                }
            }

            if (partition.disputedItems.isNotEmpty() || partition.fallbackDivergences.isNotEmpty()) {
                append("\n## 争议保留 · 待拍板\n")
                if (partition.disputedItems.isNotEmpty()) {
                    partition.disputedItems.forEachIndexed { idx, item ->
                        append("${idx + 1}. ${item.topic}（赞成 ${item.approveCount} · 保留 ${item.reserveCount} · 反对 ${item.rejectCount}）\n")
                        for (pos in item.positions) {
                            val who = normalizeMentionDisplay(pos.seat).ifBlank { "成员" }
                            append("   - $who：${stripMachineProtocolNoise(pos.stance)}\n")
                        }
                        if (item.decisionPrompt.isNotBlank()) {
                            append("   - 待拍板点：${item.decisionPrompt}\n")
                        }
                    }
                } else {
                    for (row in partition.fallbackDivergences) {
                        append("- ${stripMachineProtocolNoise(row.point)}\n")
                        for (pos in row.items) {
                            val who = pos.seat.ifBlank { "成员" }
                            append("  - $who（${pos.stanceTag}）：${stripMachineProtocolNoise(pos.reason)}\n")
                        }
                    }
                }
            }

            if (partition.rejectedItems.isNotEmpty()) {
                append("\n## 未通过议案\n")
                partition.rejectedItems.forEachIndexed { idx, item ->
                    append("${idx + 1}. ${item.topic}（${item.outcomeBadgeLabel}）\n")
                }
            }

            if (partition.fallbackDecisionsNeeded.isNotEmpty()) {
                append("\n## 待决策事项\n")
                partition.fallbackDecisionsNeeded.forEachIndexed { idx, line ->
                    append("${idx + 1}. $line\n")
                }
            }

            if (partition.recommendedNextAction.isNotBlank()) {
                append("\n## 建议下一步\n")
                append(partition.recommendedNextAction).append('\n')
            }
        }.trim()
    }

    // =========================================================================
    // Roundtable 3.0: Personal Chat Fold-Card & "My Messages" Filter Helpers
    // =========================================================================

    fun isRoundtableChatItem(item: AgyChatItem): Boolean = item.roundtableMeta != null

    /**
     * Returns true when a user chat message is a Roundtable dispatch prompt and therefore MUST be
     * excluded from "My Messages" quick-jump navigation (`computeRealUserAdapterPositions`).
     */
    fun isRoundtablePromptChatItem(item: AgyChatItem): Boolean {
        val meta = item.roundtableMeta
        if (meta != null) {
            return meta.kind.equals("prompt", ignoreCase = true) ||
                (meta.kind.isBlank() && item.role.equals("user", ignoreCase = true))
        }
        if (!item.role.equals("user", ignoreCase = true)) return false
        val head = item.content.trimStart()
        return LEADING_RT_TAG_LINE_RE.containsMatchIn(head)
    }

    fun formatPersonalChatCardBadge(meta: RoundtableChatMeta): String {
        val phase = meta.phaseLabel.trim()
        return when {
            meta.round > 0 && phase.isNotEmpty() -> "第 ${meta.round} 轮 · $phase"
            meta.round > 0 && meta.maxRounds > 0 -> "第 ${meta.round}/${meta.maxRounds} 轮"
            meta.round > 0 -> "第 ${meta.round} 轮"
            phase.isNotEmpty() -> phase
            else -> "圆桌会议"
        }
    }

    // =========================================================================
    // Pure-JVM Host-Isolated Roundtable Cache (HostTag / hostEpoch Guard)
    // =========================================================================

    /**
     * Pure-JVM host-isolated cache enforcing strict `hostId` + `hostEpoch` gating so stale network
     * callbacks or WS frames from a previous host can never pollute the active host's banner cache.
     */
    class HostRoundtableCache {
        private var activeHostId: String = ""
        private var activeHostEpoch: Long = 0L
        private val byHost = LinkedHashMap<String, List<Wave3AndroidLogic.RoundtableOverview>>()

        @Synchronized
        fun onHostSwitched(newHostId: String, newEpoch: Long, clearPreviousHost: Boolean = true) {
            val prev = activeHostId
            if (clearPreviousHost && prev.isNotBlank() && prev != newHostId) {
                byHost.remove(prev)
            }
            activeHostId = newHostId.trim()
            activeHostEpoch = newEpoch
            if (activeHostId.isBlank()) {
                byHost.clear()
            }
        }

        @Synchronized
        fun putIfCurrent(
            tag: HostTag,
            overviews: List<Wave3AndroidLogic.RoundtableOverview>
        ): Boolean {
            if (tag.hostId.isBlank()) return false
            if (tag.hostId != activeHostId || tag.epoch != activeHostEpoch) return false
            byHost[tag.hostId] = overviews.toList()
            return true
        }

        @Synchronized
        fun getForActiveHost(): List<Wave3AndroidLogic.RoundtableOverview> {
            if (activeHostId.isBlank()) return emptyList()
            return byHost[activeHostId].orEmpty()
        }

        @Synchronized
        fun getForHost(hostId: String): List<Wave3AndroidLogic.RoundtableOverview> {
            if (hostId.isBlank()) return emptyList()
            return byHost[hostId].orEmpty()
        }

        @Synchronized
        fun clearHost(hostId: String) {
            if (hostId.isBlank()) return
            byHost.remove(hostId)
        }
    }
}
