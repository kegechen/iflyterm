package io.qzz.ifly.agychat

import java.util.Locale
import java.util.concurrent.CopyOnWriteArrayList

/**
 * Pure-JVM domain logic & protocol helpers for Roundtable 2.0 (Group-Chat Multi-Model Meeting Room).
 * Zero Android framework / `org.json` dependency so every rule is deterministically covered by JVM tests.
 */
object RoundtableV2Logic {

    // 7+1 seat states (1:1 with server/collab_roundtable.go)
    const val SEAT_QUEUED = "queued"
    const val SEAT_THINKING = "thinking"
    const val SEAT_REPLIED = "replied"
    const val SEAT_FAILED = "failed"
    const val SEAT_TIMED_OUT = "timed_out"
    const val SEAT_SKIPPED = "skipped"
    const val SEAT_PENDING = "pending"
    const val SEAT_STOPPED = "stopped"

    // 5 round_phase values
    const val PHASE_INITIAL_OPINIONS = "initial_opinions"
    const val PHASE_CROSS_DEBATE = "cross_debate"
    const val PHASE_FOLLOWUP = "followup"
    const val PHASE_CONVERGING = "converging"
    const val PHASE_COMPLETED = "completed"

    val KNOWN_SEAT_STATES = setOf(
        SEAT_QUEUED,
        SEAT_THINKING,
        SEAT_REPLIED,
        SEAT_FAILED,
        SEAT_TIMED_OUT,
        SEAT_SKIPPED,
        SEAT_PENDING,
        SEAT_STOPPED
    )

    val KNOWN_ROUND_PHASES = setOf(
        PHASE_INITIAL_OPINIONS,
        PHASE_CROSS_DEBATE,
        PHASE_FOLLOWUP,
        PHASE_CONVERGING,
        PHASE_COMPLETED
    )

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
        return if (clean in KNOWN_SEAT_STATES) clean else SEAT_PENDING
    }

    fun isSeatInFlight(state: String): Boolean {
        val s = normalizeSeatState(state)
        return s == SEAT_THINKING || s == SEAT_QUEUED || s == SEAT_PENDING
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

    fun seatStateLabel(state: String): String = when (normalizeSeatState(state)) {
        SEAT_QUEUED -> "排队中"
        SEAT_THINKING -> "思考中"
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
     * Derives the effective 5-state `round_phase` with clean fallback for legacy servers that omit `round_phase`.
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
            PHASE_INITIAL_OPINIONS -> "第 ${round} 轮 · 各抒己见"
            PHASE_CROSS_DEBATE -> "第 ${round} 轮 · 交叉辩论"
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

        val merged = current.copy(
            status = nextStatus,
            roundPhase = nextPhase,
            currentRound = nextRound,
            maxRounds = nextMaxRounds,
            roundDeadlineMs = nextDeadline,
            eventSeq = if (event.eventSeq > 0L) event.eventSeq else current.eventSeq,
            seats = nextSeats,
            messages = nextMessages,
            summaryCard = nextSummary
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
     * - `RUNNING` with in-flight (`thinking`/`queued`) seats: auto-switches to `trigger_round = false`
     *   to avoid `409 round_in_progress` while still letting users append guidance.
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
}
