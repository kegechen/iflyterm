package io.qzz.ifly.agychat.voice

import java.util.Locale

/**
 * Pure Kotlin state machine helpers for:
 * 1) 3-layer anti-early-send EOU (configurable base silence + incomplete trailing phrase extension + 1.8s commit buffer).
 * 2) Hands-free dispatch confirmation phrase validation (forbids single-word triggers; requires target short code).
 * 3) Incremental punctuation-based sentence chunking for low-latency TTS streaming.
 */
object VoiceTurnController {

    const val COMMIT_BUFFER_MS = 250L
    const val FAST_COMMAND_SILENCE_MS = 500L
    const val FAST_COMMAND_BUFFER_MS = 200L
    const val INCOMPLETE_EXTENSION_MS = 850L
    const val FREE_THINKING_COMPLETE_PERIOD_MIN_CHARS = 6
    const val DISPATCH_REVOKE_COUNTDOWN_MS = 3000L

    private val INCOMPLETE_TAILS = listOf(
        "因为", "但是", "不过", "如果", "然后", "比如", "就是", "而且", "所以",
        "虽然", "或者", "还是", "那么", "另外", "首先", "其次", "嗯", "那个",
        "我想想", "就是说", "也就是说", "比如说", "如果说",
        ",", "，", "、"
    )

    // Complete short conversational replies that must NOT incur the +1.1s incomplete extension.
    // Deliberately excludes bare single-char "发" so non-pending utterances starting with "发..." are not cut early.
    private val COMPLETE_SHORT_REPLIES = setOf(
        "好的", "好吧", "可以", "行吧", "行了", "是的", "对的", "没错", "继续", "展开",
        "说说", "听见", "听到", "收到", "明白", "懂了", "谢谢", "嗯好", "可以的", "没问题",
        "发吧", "发送", "派发", "取消", "算了", "挂了", "拜拜", "再见", "停"
    )

    private val CANCEL_KEYWORDS = listOf("取消", "算了", "别发", "停止", "不要发", "中止", "等等", "先不发", "不用发")

    // Strictly anchored short cancel commands used ONLY when a pending dispatch draft is active (P1-3).
    private val STRICT_FAST_CANCEL_REGEX = Regex(
        "^(?:取消|算了|别发|不要发|先不发|不用发|中止)(?:吧|了)?$"
    )

    // Strictly whole-utterance stop-broadcast matcher ("打断" / "别念了" / "停"):
    // Stops active TTS immediately without round-tripping to the LLM.
    private val STRICT_STOP_SPEAKING_REGEX = Regex(
        "^(?:打断|别念了?|别说了?|停|停一下|停下来|停止播报|先别念了?|先停一下|不用念了?|好了别念了?|闭嘴|安静)$"
    )

    // Strictly whole-utterance anchored hangup regex (P1-3): prevents false triggers like
    // "服务挂了" / "编译挂了" / "不要挂断" / "查下挂断日志". Ambiguous phrases go to LLM end_voice_call.
    private val STRICT_HANGUP_REGEX = Regex(
        "^(?:挂断(?:吧|电话)?|挂了吧|先挂了(?:吧)?|结束通话|挂电话(?:吧)?|拜拜(?:了|啦)?|再见(?:吧|了)?)$"
    )

    private val DRIVING_HINTS = listOf("开车", "驾驶", "高速", "路上", "红绿灯", "堵车", "车载", "导航", "停车")
    private val WALKING_HINTS = listOf("散步", "走路", "遛弯", "跑步", "外边", "出去走", "走一走")

    // Dev / assistant intent guards: never drop legitimate coding/assistant requests even if they mention "导航" or numbers.
    private val ASSISTANT_INTENT_GUARDS = listOf(
        "代码", "会话", "绘画", "队列", "代发", "待发", "方案", "派单", "提交", "打包",
        "分支", "仓库", "报错", "接口", "日志", "测试", "编译", "构建", "改一下", "帮我",
        "查一下", "看看", "总结", "音色", "声音", "模型", "你是谁", "叫什么"
    )

    // High-confidence Chinese map/car-headunit navigation broadcast templates (Amap/Baidu/Tencent/CarPlay).
    private val NAV_DISTANCE_MANEUVER_REGEX = Regex(
        "(?:前方|距离|大约|约)?(?:\\d+|[一二两三四五六七八九十百千万]+)\\s*(?:米|公里|千米).{0,10}(?:左转|右转|掉头|直行|靠左|靠右|进入|驶入|驶出|下高架|上高架|上匝道|下匝道|环岛|红绿灯|违章|拍照|测速|限速|拥堵|缓行|施工|变道|出口|服务区|收费站|目的地)"
    )
    private val NAV_DIRECT_ALERT_REGEX = Regex(
        "(?:当前道路限速|您已超速|已超速请减速|区间测速|前方有?(?:测速|违章拍照|闯红灯拍照|压线拍照|电子眼|监控|礼让行人|拥堵|缓行|事故|施工)|已为您重新规划路线|您已偏航|全程约?\\d+|到达目的地附近|本次导航结束|导航已结束|请沿当前道路继续行驶|准备(?:左转|右转|掉头|靠右|靠左)|保持(?:直行|靠左|靠右)行驶|通过(?:红绿灯|路口|环岛)|驶入(?:主路|辅路|隧道|高速|高架|匝道))"
    )

    // Canonical explicit send commands — IDENTICAL to server/voice_concierge.go:isExplicitVoiceSendConfirmation
    // to prevent client/server confirmation drift.
    private val CANONICAL_EXPLICIT_SEND_CMDS = listOf(
        "直接发过去吧", "直接发出去吧", "直接发过去", "直接发出去",
        "确认发送吧", "确认派发吧", "确认发吧", "确认发送", "确认派发", "确认发",
        "直接发送", "发送出去", "发给主会话", "发给电脑吧", "发给电脑",
        "发给他吧", "发给它吧", "给他发吧", "给它发吧", "发给他", "发给它", "给他发", "给它发",
        "发送一下吧", "发送一下", "发一下吧", "发一下",
        "就这样发吧", "就这么发吧", "就这样发", "就这么发",
        "帮我发过去", "帮我发出去", "帮我发送", "帮我发吧", "帮我发",
        "发出去吧", "发过去吧", "直接发吧", "立刻发送", "马上发送", "现在发送",
        "立刻发吧", "马上发吧", "现在发吧",
        "发出去", "发过去", "直接发", "立刻发", "马上发", "现在发",
        "发送吧", "派发吧", "发了吧", "发送", "派发", "发吧", "发了", "发呗"
    )

    private val MANUAL_SEND_TAILS = listOf("发吧", "就这样发", "发送吧", "你觉得呢", "你说呢")

    fun isFastVoiceCommand(rawText: String, hasPendingDispatch: Boolean = false): Boolean {
        val text = rawText.trim()
        if (text.isEmpty() || text.length > 16) return false
        if (matchesPureVoiceSendCommand(text) ||
            (hasPendingDispatch && matchesNaturalVoiceDispatchConfirm(text)) ||
            matchesHangupCommand(text) ||
            matchesStopSpeakingCommand(text)
        ) {
            return true
        }
        if (hasPendingDispatch) {
            val norm = normalizeForMatch(text)
            if (norm.length in 2..6 && STRICT_FAST_CANCEL_REGEX.matches(norm)) {
                return true
            }
        }
        return false
    }

    /**
     * Returns true when the current partial utterance looks syntactically unfinished
     * (e.g., ends with a conjunction/filler or is an incomplete fragment), so we extend silence wait.
     * Terminal punctuation from Zipformer-punct and common complete short replies do NOT incur penalty.
     * In [freeThinkingMode], a trailing period ('。' / '.') still extends silence for short fragments
     * (`< 6` effective chars) or conjunction/comma tails, while a complete declarative sentence
     * (`>= 6` effective chars without an incomplete tail) commits without the +850ms penalty.
     */
    fun looksIncomplete(
        rawText: String,
        hasPendingDispatch: Boolean = false,
        freeThinkingMode: Boolean = false
    ): Boolean {
        val text = rawText.trim()
        if (text.isEmpty()) return true
        if (isFastVoiceCommand(text, hasPendingDispatch)) {
            return false
        }
        val norm = normalizeForMatch(text)
        if (norm in COMPLETE_SHORT_REPLIES) return false
        val effectiveLen = text.count { !it.isWhitespace() && it !in "，。！？、,.!?;；" }
        if (effectiveLen < 2) return true
        val lastChar = text.last()
        val isQuestionOrExclam = lastChar == '？' || lastChar == '！' || lastChar == '?' || lastChar == '!'
        val isPeriod = lastChar == '。' || lastChar == '.'
        if (effectiveLen >= 3 && (isQuestionOrExclam || (isPeriod && !freeThinkingMode))) {
            return false
        }
        if (effectiveLen < 3) return true
        val trimmedForTail = if (freeThinkingMode && isPeriod) text.trimEnd('。', '.', ' ', '\t') else text
        val lower = trimmedForTail.lowercase(Locale.US)
        if (INCOMPLETE_TAILS.any { lower.endsWith(it) }) {
            return true
        }
        if (freeThinkingMode && isPeriod) {
            return effectiveLen < FREE_THINKING_COMPLETE_PERIOD_MIN_CHARS
        }
        return false
    }

    /**
     * Checks whether the speaker explicitly ended with an immediate-send trigger phrase
     * in brainstorm mode.
     */
    fun hasManualSendTail(rawText: String): Boolean {
        val t = rawText.trim().trimEnd('。', '！', '？', '.', '!', '?')
        if (t.length < 5) return false
        return MANUAL_SEND_TAILS.any { t.endsWith(it) }
    }

    /**
     * Computes total silence duration required before entering the visual commit buffer.
     * Short unambiguous commands (e.g. "发/发吧/确认发送/取消/挂了吧") use a snappy 500ms window.
     */
    fun requiredSilenceBeforeBufferMs(
        baseSilenceMs: Long,
        partialText: String,
        hasPendingDispatch: Boolean = false,
        freeThinkingMode: Boolean = false
    ): Long {
        if (isFastVoiceCommand(partialText, hasPendingDispatch)) {
            return FAST_COMMAND_SILENCE_MS
        }
        val clamped = if (freeThinkingMode) {
            VoiceWave2Logic.clampFreeThinkingSilenceMs(baseSilenceMs)
        } else {
            baseSilenceMs.coerceIn(550L, 4500L)
        }
        return if (looksIncomplete(partialText, hasPendingDispatch, freeThinkingMode)) {
            clamped + INCOMPLETE_EXTENSION_MS
        } else {
            clamped
        }
    }

    fun requiredCommitBufferMs(partialText: String, hasPendingDispatch: Boolean = false): Long =
        if (isFastVoiceCommand(partialText, hasPendingDispatch)) FAST_COMMAND_BUFFER_MS else COMMIT_BUFFER_MS

    private val ALLOWED_CONFIRM_IDIOMS = listOf(
        "不用再问我了", "不用再问了", "不用再问", "不用问我了", "不用问了",
        "别再问我了", "别再问了", "别再问", "别问我了", "别问了",
        "不要再问我了", "不要再问了", "不要再问",
        "就按这个", "按这个",
        "没问题", "没毛病", "可以的", "可以", "好的", "好吧", "好嘞", "行了",
        "对的", "是的", "没错", "嗯对",
        "那就", "那先", "嗯嗯", "赶紧", "麻烦"
    )

    private val LEADING_CONFIRM_FILLERS = listOf("行吧", "嗯", "行", "好", "那", "请", "就", "对", "是")

    // Pre-strip hard guards: questions (including ASR without '?'), conditions, deferrals,
    // modifications, resets, cancellations, and direct negations.
    // Must mirror server/voice_concierge.go:isExplicitVoiceSendConfirmation identically.
    private val QUESTION_GUARDS = listOf(
        "吗", "呢", "?", "？",
        "发么", "行么", "好么", "对么", "是么", "了么",
        "是否", "能不能", "可不可以", "行不行", "要不要",
        "发了吗", "发了没", "没有", "啥", "什么", "怎么", "为什么"
    )

    private val PRE_STRIP_HARD_GUARDS = listOf(
        // Conditional
        "如果", "要是", "假如", "倘若", "万一", "前提", "条件",
        // Deferral / wait
        "等等", "等一下", "等下", "等会", "等会儿", "稍等", "稍后", "一会儿再", "回头再", "晚点再", "先等",
        "wait", "later", "hold",
        // Modification / addition / review / reset / cancel
        "修改", "改一下", "改一改", "先改", "再改", "重新改", "补充", "加上", "换成", "重写", "调整",
        "先看", "看看再", "删", "清空", "清除", "重置", "取消", "算了", "中止", "停止",
        "reset", "clear", "cancel", "stop", "abort", "don't", "dont", "do not",
        // Direct negations (distinct from allowed "没问题"/"不用再问*"/"别再问*")
        "不是", "没确认", "未确认", "我没说", "没说", "没让",
        "暂时不", "暂不", "先不", "不想", "不发", "不行", "不对", "不能", "不可",
        "还没", "还未", "不用发", "不用直接", "不要发", "不要直接", "别发", "别直接"
    )

    private val POST_STRIP_NEGATION_GUARDS = listOf("不要", "别", "不用", "没", "不")

    private val SENT_RECEIPT_MARKERS = listOf(
        "已经发过去", "已排入待发队列", "已加入待发队列", "已经排队发送", "已排队发送", "已直接发给主会话", "已发给主会话",
        "已直接发给电脑", "排入待发队列", "已发给电脑", "已经发送", "已发送", "已派发",
        "已取消派发", "已语音取消", "已取消"
    )

    private val ASSISTANT_ASK_TO_SEND_MARKERS = listOf(
        "要发吗", "排队发吗", "发不发", "发送吗", "派发吗",
        "发过去吗", "发出去吗", "发给电脑吗", "直接发给电脑吗",
        "要我现在发", "确认要发", "确认发送吗", "需要发送吗", "发给主会话吗", "可以发吗"
    )

    private fun failsPreStripConfirmGuards(raw: String): Boolean {
        val lower = raw.lowercase(Locale.US)
        if (QUESTION_GUARDS.any { lower.contains(it) }) return true
        if (PRE_STRIP_HARD_GUARDS.any { lower.contains(it) }) return true
        if (lower.contains("not ") || lower.startsWith("no ") || lower == "no") return true
        return false
    }

    private fun stripAllowedConfirmIdioms(normSpoken: String): String {
        var s = normSpoken
        for (idiom in ALLOWED_CONFIRM_IDIOMS) {
            if (s.contains(idiom)) {
                s = s.replace(idiom, "")
            }
        }
        var changed = true
        while (changed) {
            changed = false
            for (lead in LEADING_CONFIRM_FILLERS) {
                if (lead == "就" && (s.startsWith("就这样") || s.startsWith("就这么"))) {
                    continue
                }
                if (s.startsWith(lead)) {
                    s = s.removePrefix(lead)
                    changed = true
                }
            }
        }
        return s
    }

    /**
     * Explicit voice send command matcher — identical rules to server/voice_concierge.go:
     * requires short utterance (<= 24 chars), zero question/negation/condition/deferral/modification/reset
     * words, and 100% consumption by 1..3 repetitions of canonical explicit send commands.
     */
    fun hasExplicitVoiceSendCommand(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty() || raw.length > 24) return false
        if (failsPreStripConfirmGuards(raw)) return false
        val normBeforeStrip = normalizeForMatch(raw)
        if (normBeforeStrip.isEmpty()) return false
        val normSpoken = stripAllowedConfirmIdioms(normBeforeStrip)
        if (normSpoken.isEmpty()) return false
        if (POST_STRIP_NEGATION_GUARDS.any { normSpoken.contains(it) }) return false

        // Allow polite confirmation prefix + "发" (e.g. "可以发", "好的发", "那就发", "对，发")
        // while keeping bare single-char "发" gated on pending draft or assistant ask-to-send prompt.
        if (normBeforeStrip.length >= 2 &&
            (normSpoken == "发" || normSpoken == "发啊" || normSpoken == "发呀" || normSpoken == "发啦")
        ) {
            return true
        }

        var rem = normSpoken
        var matchedCount = 0
        while (rem.isNotEmpty() && matchedCount < 3) {
            val cmd = CANONICAL_EXPLICIT_SEND_CMDS.firstOrNull { rem.startsWith(it) }
            if (cmd != null) {
                rem = rem.removePrefix(cmd)
                matchedCount++
            } else {
                val stripped = rem.trimStart('吧', '呗', '啊', '呀', '啦', '了')
                if (stripped.length < rem.length && matchedCount > 0) {
                    rem = stripped
                } else {
                    return false
                }
            }
        }
        return rem.isEmpty() && matchedCount > 0
    }

    /**
     * Strict pure send command matcher (alias of canonical explicit send command matcher).
     */
    fun matchesPureVoiceSendCommand(spoken: String): Boolean = hasExplicitVoiceSendCommand(spoken)

    /**
     * Natural hands-free voice confirmation when a pending dispatch draft is ALREADY displayed/announced:
     * Mirrors server/voice_concierge.go:isPendingDraftVoiceConfirm identically.
     */
    fun matchesNaturalVoiceDispatchConfirm(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty() || raw.length > 24) return false
        if (failsPreStripConfirmGuards(raw)) return false
        if (hasExplicitVoiceSendCommand(raw)) return true
        val normSpoken = stripAllowedConfirmIdioms(normalizeForMatch(raw))
        if (normSpoken.isEmpty()) return false
        if (POST_STRIP_NEGATION_GUARDS.any { normSpoken.contains(it) }) return false
        return normSpoken == "发" ||
            normSpoken == "发啊" ||
            normSpoken == "发呀" ||
            normSpoken == "发啦" ||
            normSpoken == "发吧发吧" ||
            normSpoken == "确认" ||
            normSpoken == "确认执行" ||
            normSpoken == "确认执行吧" ||
            normSpoken == "执行吧" ||
            normSpoken == "开始发" ||
            normSpoken == "开始吧"
    }

    /**
     * Mirrors server/voice_concierge.go:looksLikeAssistantAskedToSend identically.
     * Detects when the last assistant reply verbally asked whether to send/dispatch
     * (even if the LLM forgot to emit a pending_dispatch tool call).
     */
    fun looksLikeAssistantAskedToSend(assistantText: String): Boolean {
        val t = assistantText.trim()
        if (t.isEmpty()) return false
        if (SENT_RECEIPT_MARKERS.any { t.contains(it) }) return false
        return ASSISTANT_ASK_TO_SEND_MARKERS.any { t.contains(it) }
    }

    /**
     * Matches bare single-character pending-draft confirmation ("发") so we can
     * intercept stray noise when neither pendingDispatch nor assistant ask-to-send exists.
     * Explicit polite phrases like "可以发" / "好的发" / "对，发" are NOT swallowed here.
     */
    fun matchesSingleCharPendingConfirm(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty() || raw.length > 8) return false
        if (hasExplicitVoiceSendCommand(raw)) return false
        if (failsPreStripConfirmGuards(raw)) return false
        val normSpoken = stripAllowedConfirmIdioms(normalizeForMatch(raw))
        if (normSpoken.isEmpty()) return false
        if (POST_STRIP_NEGATION_GUARDS.any { normSpoken.contains(it) }) return false
        return normSpoken == "发"
    }

    /**
     * Strictly anchored stop-broadcast command ("打断" / "别念了" / "停").
     */
    fun matchesStopSpeakingCommand(spoken: String, assistantName: String = "9527"): Boolean {
        var norm = normalizeForMatch(spoken)
        if (norm.isEmpty() || norm.length > 14) return false
        val normName = normalizeForMatch(assistantName)
        if (normName.isNotEmpty() && norm.startsWith(normName) && norm.length > normName.length) {
            norm = norm.removePrefix(normName)
        } else if (normName == "9527" && norm.startsWith("九五二七") && norm.length > 4) {
            norm = norm.removePrefix("九五二七")
        }
        return STRICT_STOP_SPEAKING_REGEX.matches(norm)
    }

    /**
     * Legacy explicit short-code confirmation matcher (kept as superset).
     */
    fun matchesHandsfreeDispatchConfirm(spoken: String, targetShortCode: String): Boolean {
        if (matchesNaturalVoiceDispatchConfirm(spoken)) return true
        val normSpoken = normalizeForMatch(spoken)
        val normCode = normalizeForMatch(targetShortCode)
        if (normCode.length < 2) return false
        val hasConfirmPhrase = normSpoken.contains("确认派发") || normSpoken.contains("确认发送")
        if (!hasConfirmPhrase) return false
        return normSpoken.contains(normCode)
    }

    fun matchesCancelCommand(spoken: String): Boolean {
        val norm = normalizeForMatch(spoken)
        return CANCEL_KEYWORDS.any { norm.contains(it) }
    }

    /**
     * Strictly anchored local fast-path hangup matcher (P1-3).
     * Strips leading/trailing punctuation and optional assistant codename prefix (e.g. "9527，挂了吧"),
     * and only matches unambiguous full-utterance hangup commands.
     */
    fun matchesHangupCommand(spoken: String, assistantName: String = "9527"): Boolean {
        var norm = normalizeForMatch(spoken)
        if (norm.isEmpty() || norm.length > 14) return false
        val normName = normalizeForMatch(assistantName)
        if (normName.isNotEmpty() && norm.startsWith(normName) && norm.length > normName.length) {
            norm = norm.removePrefix(normName)
        }
        // Strip common polite lead-ins ("好的挂了吧" / "行挂了吧" / "那挂了吧")
        for (lead in listOf("好的", "好吧", "行了", "行吧", "那先", "那就", "嗯", "行", "好", "那")) {
            if (norm.startsWith(lead) && norm.length > lead.length) {
                val stripped = norm.removePrefix(lead)
                if (STRICT_HANGUP_REGEX.matches(stripped)) return true
            }
        }
        return STRICT_HANGUP_REGEX.matches(norm)
    }

    /**
     * Builds a polite, time-aware local fallback greeting when starting a voice call
     * (used only if the server did not return a memory-enriched greeting).
     */
    fun buildWarmGreeting(assistantName: String, hourOfDay: Int): String {
        val trimmed = assistantName.trim().take(16)
        val displayName = if (trimmed == "9527") "九五二七" else trimmed.ifBlank { "九五二七" }
        val timeGreet = when (hourOfDay) {
            in 5..8 -> "早上好"
            in 9..11 -> "上午好"
            in 12..13 -> "中午好"
            in 14..17 -> "下午好"
            in 18..22 -> "晚上好"
            else -> "夜深了，辛苦了"
        }
        return "$timeGreet，我是$displayName，随时待命，有什么需要直接说就好。"
    }

    /**
     * Builds a gentle one-time reminder when a pending requirement draft has been left
     * unanswered for ~90 seconds without nagging repeatedly.
     */
    fun buildPendingDraftIdleReminder(summary: String): String {
        val clean = summary.trim().trim('，', '。', '！', '？', '；', '：', '、', ',', '!', '?', ';', ':', ' ')
            .take(28)
        return if (clean.isNotEmpty()) {
            "顺便提醒一下，刚才还有个「$clean」的需求等着确认，现在要发吗，还是先留着？"
        } else {
            "顺便提醒一下，刚才还有个整理好的需求等着确认，现在要发吗，还是先留着？"
        }
    }

    /**
     * Builds a warm contextual closing farewell starting with "好的". When an unhandled
     * pending requirement draft exists at hangup, reminds the user it is being saved to draft.
     */
    fun buildWarmFarewell(
        mode: String,
        bluetoothScoActive: Boolean,
        recentTexts: List<String>,
        hourOfDay: Int,
        hasPendingDraft: Boolean = false,
        pendingDraftSummary: String = ""
    ): String {
        if (hasPendingDraft) {
            val clean = pendingDraftSummary.trim()
                .trim('，', '。', '！', '？', '；', '：', '、', ',', '!', '?', ';', ':', ' ')
                .take(28)
            return if (clean.isNotEmpty()) {
                "好的，刚才「$clean」这个需求还没处理完，挂断会直接帮你存到草稿里，回来随时接着发。下次见。"
            } else {
                "好的，刚才有个需求还没处理完，挂断会直接帮你存到草稿里，回来随时接着发。下次见。"
            }
        }
        val joined = recentTexts.takeLast(6).joinToString(" ")
        return when {
            mode == "handsfree" || bluetoothScoActive || DRIVING_HINTS.any { joined.contains(it) } ->
                "好的，开车注意安全，一路顺风。"
            WALKING_HINTS.any { joined.contains(it) } ->
                "好的，散步愉快，注意看路。"
            hourOfDay >= 22 || hourOfDay < 5 ->
                "好的，夜深了注意休息，下次见。"
            else ->
                "好的，有事随时叫我，下次见。"
        }
    }

    /**
     * High-precision semantic filter for in-car / mobile navigation TTS prompts
     * (e.g. "前方300米右转", "当前道路限速80", "前方有测速拍照", "已为您重新规划路线").
     * Never blocks utterances that address the assistant or contain coding/task intent.
     */
    fun isLikelyNavigationPrompt(rawText: String, assistantName: String = "9527"): Boolean {
        val text = rawText.trim()
        if (text.length < 4) return false
        if (mentionsAssistantName(text, assistantName)) return false
        if (ASSISTANT_INTENT_GUARDS.any { text.contains(it) }) return false
        return NAV_DISTANCE_MANEUVER_REGEX.containsMatchIn(text) ||
            NAV_DIRECT_ALERT_REGEX.containsMatchIn(text)
    }

    /**
     * Strict driving wake-word gate: when enabled, only utterances containing the assistant's
     * name/codename (or explicit short call/dispatch control commands) are forwarded.
     */
    fun passesDrivingWakeWordGate(
        rawText: String,
        assistantName: String = "9527",
        hasPendingDispatch: Boolean = false
    ): Boolean {
        val text = rawText.trim()
        if (text.isEmpty()) return false
        if (mentionsAssistantName(text, assistantName)) return true
        if (matchesHangupCommand(text, assistantName)) return true
        if (matchesStopSpeakingCommand(text, assistantName)) return true
        if (matchesCancelCommand(text)) return true
        if (matchesPureVoiceSendCommand(text)) return true
        if (hasPendingDispatch && matchesNaturalVoiceDispatchConfirm(text)) return true
        return false
    }

    private fun mentionsAssistantName(rawText: String, assistantName: String): Boolean {
        val normText = normalizeForMatch(rawText)
        val normName = normalizeForMatch(assistantName)
        if (normName.isNotEmpty() && normText.contains(normName)) return true
        if (normName == "9527" && normText.contains("九五二七")) {
            return true
        }
        return false
    }

    private val SPOKEN_ACK_WORDS = listOf(
        "准备好了", "没问题", "知道了", "了解了",
        "好的", "好吧", "行吧", "收到", "明白", "可以", "是的", "对的", "嗯嗯"
    )

    private val SPOKEN_STUTTER_SINGLE_CHARS = charArrayOf('好', '嗯', '行', '对', '哦')

    /**
     * Collapses stuttered ack phrases ("好的好的好的", "好的，好的，好的", "收到收到") and
     * consecutive duplicate clauses while preserving natural reduplications ("看看", "试试", "慢慢").
     * Mirrors server/voice_concierge.go:dedupSpokenRepeats.
     */
    fun dedupSpokenText(raw: String): String {
        var s = raw.trim()
        if (s.isEmpty()) return ""
        var changed = true
        while (changed) {
            changed = false
            for (ack in SPOKEN_ACK_WORDS) {
                val next = collapseAdjacentPhrase(s, ack)
                if (next != s) {
                    s = next
                    changed = true
                }
            }
            for (ch in SPOKEN_STUTTER_SINGLE_CHARS) {
                val next = collapseTripleSingleChar(s, ch)
                if (next != s) {
                    s = next
                    changed = true
                }
            }
        }
        s = collapseAdjacentDuplicateClauses(s)
        s = collapseBackToBackLongRepeat(s)
        return s.trim()
    }

    private fun isCjkHan(c: Char): Boolean = c in '\u4e00'..'\u9fff'
    private fun isAsciiAlnum(c: Char): Boolean = c in 'a'..'z' || c in 'A'..'Z' || c in '0'..'9'
    private fun isAsciiDigit(c: Char): Boolean = c in '0'..'9'
    private fun isSpokenBoundaryChar(c: Char): Boolean = c in "，、。！!？?;；:：,. \t\r\n"

    internal fun isDedupableSpokenSegment(norm: String): Boolean {
        if (norm.length < 2) return false
        return norm.any { isCjkHan(it) || it in 'a'..'z' }
    }

    private fun isChineseOnlyRepeatCandidate(s: String, start: Int, len: Int): Boolean {
        var hanCount = 0
        for (k in start until start + len) {
            val c = s[k]
            if (isAsciiAlnum(c)) return false
            if (isCjkHan(c)) hanCount++
        }
        return hanCount >= 2
    }

    private fun collapseAdjacentPhrase(s: String, phrase: String): String {
        val plen = phrase.length
        if (plen == 0 || s.length < plen * 2) return s
        val out = StringBuilder(s.length)
        var i = 0
        while (i < s.length) {
            if (s.startsWith(phrase, i)) {
                out.append(phrase)
                i += plen
                while (true) {
                    var j = i
                    while (j < s.length && s[j] in "，、。！!, \t") j++
                    if (s.startsWith(phrase, j)) {
                        val after = j + plen
                        if (after < s.length && !isSpokenBoundaryChar(s[after]) && !s.startsWith(phrase, after)) {
                            break
                        }
                        i = after
                    } else {
                        break
                    }
                }
            } else {
                out.append(s[i])
                i++
            }
        }
        return out.toString()
    }

    private fun collapseTripleSingleChar(s: String, target: Char): String {
        val out = StringBuilder(s.length)
        var i = 0
        while (i < s.length) {
            if (s[i] == target) {
                var count = 1
                var j = i + 1
                while (j < s.length) {
                    var k = j
                    while (k < s.length && s[k] in "，、, ") k++
                    if (k < s.length && s[k] == target) {
                        count++
                        j = k + 1
                    } else {
                        break
                    }
                }
                if (count >= 3) {
                    out.append(target)
                    i = j
                    continue
                }
            }
            out.append(s[i])
            i++
        }
        return out.toString()
    }

    private fun collapseAdjacentDuplicateClauses(s: String): String {
        val segs = ArrayList<String>()
        val cur = StringBuilder()
        for (i in s.indices) {
            val c = s[i]
            cur.append(c)
            // Do NOT split ASCII commas inside formatted numbers like "1,000,000".
            if (c == ',' && i > 0 && i + 1 < s.length && isAsciiDigit(s[i - 1]) && isAsciiDigit(s[i + 1])) {
                continue
            }
            if (c in "，。！？；,!?;") {
                segs.add(cur.toString())
                cur.setLength(0)
            }
        }
        if (cur.isNotEmpty()) segs.add(cur.toString())
        if (segs.size <= 1) return s
        val out = StringBuilder(s.length)
        var prevNorm = ""
        for (seg in segs) {
            val norm = normalizeForMatch(seg)
            if (isDedupableSpokenSegment(norm) && norm == prevNorm) continue
            out.append(seg)
            prevNorm = if (isDedupableSpokenSegment(norm)) norm else if (norm.isNotEmpty()) "" else prevNorm
        }
        return out.toString()
    }

    private fun collapseBackToBackLongRepeat(s: String): String {
        val n = s.length
        if (n < 6) return s
        val out = StringBuilder(n)
        var i = 0
        while (i < n) {
            var matchedLen = 0
            val maxL = minOf((n - i) / 2, 32)
            for (l in maxL downTo 3) {
                if (isChineseOnlyRepeatCandidate(s, i, l) && s.regionMatches(i, s, i + l, l)) {
                    matchedLen = l
                    break
                }
            }
            if (matchedLen > 0) {
                val pat = s.substring(i, i + matchedLen)
                out.append(pat)
                i += matchedLen
                while (i + matchedLen <= n && s.regionMatches(i, pat, 0, matchedLen)) {
                    i += matchedLen
                }
            } else {
                out.append(s[i])
                i++
            }
        }
        return out.toString()
    }

    internal fun normalizeForMatch(s: String): String {
        val sb = StringBuilder(s.length)
        for (c in s.lowercase(Locale.US)) {
            if (c.isLetterOrDigit()) sb.append(c)
        }
        return sb.toString()
    }

    data class VoiceErrorPresentation(
        val spokenPrompt: String,
        val statusHint: String,
        val perfStage: String,
        val perfKind: String,
        val retryableTransport: Boolean
    )

    private val HTTP_STATUS_REGEX = Regex("HTTP\\s+(\\d{3})", RegexOption.IGNORE_CASE)

    fun classifyVoiceTurnError(message: String, errorCode: String = ""): VoiceErrorPresentation {
        val code = errorCode.trim().lowercase(Locale.ROOT)
        val msg = message.trim()
        val low = msg.lowercase(Locale.ROOT)

        if (code == "upstream_gateway_down" ||
            (code != "transport_error" && (
                msg.contains("模型网关未启动") ||
                    msg.contains("本地模型网关") ||
                    ((low.contains("127.0.0.1") || low.contains("localhost") || low.contains("::1")) &&
                        (low.contains("connectex") || low.contains("connection refused") || low.contains("actively refused")))
                ))
        ) {
            return VoiceErrorPresentation(
                spokenPrompt = "电脑端模型网关未启动或无法连接，请检查电脑模型服务。",
                statusHint = "电脑端模型网关未启动，请检查模型服务",
                perfStage = "upstream",
                perfKind = "upstream_gateway_down",
                retryableTransport = false
            )
        }

        val httpCode = HTTP_STATUS_REGEX.find(msg)?.groupValues?.getOrNull(1)
        if (code == "upstream_auth" || code == "upstream_model_not_found" ||
            httpCode == "401" || httpCode == "403" || httpCode == "404" ||
            msg.contains("鉴权失败") || msg.contains("模型不可用") || msg.contains("未检测到本机可用")
        ) {
            val kind = when {
                code.isNotEmpty() -> code
                httpCode != null -> "http_$httpCode"
                else -> "upstream_config"
            }
            return VoiceErrorPresentation(
                spokenPrompt = "模型配置或鉴权出错，请检查语音模型设置。",
                statusHint = "模型配置异常，请检查语音模型设置",
                perfStage = "upstream",
                perfKind = kind,
                retryableTransport = false
            )
        }

        if (code == "upstream_rate_limit" || httpCode == "429" || msg.contains("限流")) {
            return VoiceErrorPresentation(
                spokenPrompt = "模型请求太频繁了，请稍后再试。",
                statusHint = "模型请求限流，请稍后重试",
                perfStage = "upstream",
                perfKind = "upstream_rate_limit",
                retryableTransport = false
            )
        }

        if (code == "upstream_timeout" || msg.contains("超时") || low.contains("timeout") || low.contains("timed out")) {
            val isUpstream = code.startsWith("upstream") || msg.contains("前厅") || msg.contains("语音助手")
            return VoiceErrorPresentation(
                spokenPrompt = "语音助手响应超时了，请再说一次。",
                statusHint = "响应超时，可点击重试或重新说话",
                perfStage = if (isUpstream) "upstream" else "network",
                perfKind = if (isUpstream) "upstream_timeout" else "net_timeout",
                retryableTransport = false
            )
        }

        if (code == "upstream_server_error" || (httpCode != null && httpCode.startsWith("5"))) {
            return VoiceErrorPresentation(
                spokenPrompt = "模型服务暂时异常，请稍后再试。",
                statusHint = "模型服务异常，可点击重试",
                perfStage = "upstream",
                perfKind = if (httpCode != null) "http_$httpCode" else "upstream_server_error",
                retryableTransport = false
            )
        }

        val isTransport = code == "transport_error" ||
            msg.contains("SSE 连接中断") ||
            msg.contains("SSE 流意外中断") ||
            msg.contains("实时连接意外中断") ||
            msg.contains("网络连接错误") ||
            msg.contains("网络连接中断") ||
            msg.contains("空响应流")
        val isNetwork = isTransport ||
            code == "upstream_network" ||
            msg.contains("网络错误") ||
            low.contains("unable to resolve host") ||
            low.contains("socketexception") ||
            low.contains("broken pipe") ||
            low.contains("connection reset") ||
            low.contains("eofexception") ||
            low.contains("failed to connect") ||
            low.contains("no route to host") ||
            low.contains("no such host")
        if (isNetwork) {
            return VoiceErrorPresentation(
                spokenPrompt = "刚才出现网络错误，请检查网络后重试。",
                statusHint = "网络错误，可点击重试或重新说话",
                perfStage = "network",
                perfKind = if (code == "upstream_network") "upstream_network" else "network_error",
                retryableTransport = isTransport
            )
        }

        return VoiceErrorPresentation(
            spokenPrompt = "语音助手处理出错了，请检查模型状态或重试。",
            statusHint = "请求失败，可点击重试或重新说话",
            perfStage = "upstream",
            perfKind = code.ifBlank { httpCode?.let { "http_$it" } ?: "sse_error" },
            retryableTransport = false
        )
    }
}

/**
 * Splits incoming SSE text deltas into natural spoken sentences for low-latency TTS streaming.
 * Uses a fast first-chunk cut (>= 6 chars at comma/period or >= 18 chars) with ASCII token
 * (decimal/semver/path/URL) and UTF-16 surrogate-pair protection so voice response starts quickly
 * without breaking numbers like "0.85" or versions like "v1.0.1".
 */
class SpokenSentenceChunker {
    private val buf = StringBuilder()
    private var firstChunkEmitted = false
    private var lastEmittedNorm = ""

    @Synchronized
    fun push(delta: String): List<String> {
        if (delta.isEmpty()) return emptyList()
        buf.append(delta)
        val ready = ArrayList<String>()
        while (true) {
            val cutIdx = findCutIndex(buf, !firstChunkEmitted)
            if (cutIdx < 0) break
            val rawSentence = buf.substring(0, cutIdx + 1).trim()
            buf.delete(0, cutIdx + 1)
            val sentence = VoiceTurnController.dedupSpokenText(rawSentence)
            // Only emit & consume firstChunkEmitted when chunk has speakable text (skip leading bare punct)
            // and skip exact adjacent duplicate sentences.
            if (sentence.any { it.isLetterOrDigit() }) {
                val norm = VoiceTurnController.normalizeForMatch(sentence)
                if (VoiceTurnController.isDedupableSpokenSegment(norm) && norm == lastEmittedNorm) continue
                lastEmittedNorm = if (VoiceTurnController.isDedupableSpokenSegment(norm)) norm else ""
                ready.add(sentence)
                firstChunkEmitted = true
            }
        }
        return ready
    }

    @Synchronized
    fun flush(): String {
        val prevNorm = lastEmittedNorm
        val tail = VoiceTurnController.dedupSpokenText(buf.toString().trim())
        buf.setLength(0)
        firstChunkEmitted = false
        lastEmittedNorm = ""
        if (!tail.any { it.isLetterOrDigit() }) return ""
        val norm = VoiceTurnController.normalizeForMatch(tail)
        if (VoiceTurnController.isDedupableSpokenSegment(norm) && norm == prevNorm) return ""
        return tail
    }

    @Synchronized
    fun clear() {
        buf.setLength(0)
        firstChunkEmitted = false
        lastEmittedNorm = ""
    }

    private fun isAsciiTokenChar(c: Char): Boolean =
        (c in 'A'..'Z') || (c in 'a'..'z') || (c in '0'..'9') ||
            c == '.' || c == '_' || c == '/' || c == ':' || c == '@' || c == '#' || c == '%' || c == '-'

    private fun findCutIndex(sb: CharSequence, isFirstChunk: Boolean): Int {
        val commaMin = if (isFirstChunk) 6 else 36
        val hardMax = if (isFirstChunk) 18 else 90
        val tokenExtendMax = hardMax + 14
        for (i in 0 until sb.length) {
            val c = sb[i]
            if (c == '。' || c == '！' || c == '？' || c == '；' || c == '\n' || c == '!' || c == '?') {
                return i
            }
            if ((c == '，' || c == ',') && i >= commaMin) {
                return i
            }
        }
        if (sb.length >= hardMax) {
            var cut = hardMax - 1
            // Avoid splitting inside an ASCII word, decimal ("0.85"), semver ("v1.0.1"), path, or URL.
            if (isAsciiTokenChar(sb[cut])) {
                // First try extending up to tokenExtendMax to wait for token end if buffer already has it or more deltas are coming.
                var end = cut
                while (end + 1 < sb.length && end + 1 < tokenExtendMax && isAsciiTokenChar(sb[end + 1])) {
                    end++
                }
                if (end + 1 == sb.length && sb.length < tokenExtendMax) {
                    // Token may still be streaming in the next delta; wait briefly up to tokenExtendMax.
                    return -1
                }
                if (end + 1 < sb.length && !isAsciiTokenChar(sb[end + 1])) {
                    cut = end
                } else {
                    // Backtrack to before the ASCII token if a clean boundary exists after char 4.
                    var back = cut
                    while (back > 4 && isAsciiTokenChar(sb[back])) {
                        back--
                    }
                    if (!isAsciiTokenChar(sb[back])) {
                        cut = back
                    }
                }
            }
            // Never split a UTF-16 surrogate pair (e.g. emoji).
            if (cut >= 0 && cut < sb.length && Character.isHighSurrogate(sb[cut])) {
                cut = if (cut + 1 < sb.length) cut + 1 else cut - 1
            }
            if (cut < 0) return -1
            return cut
        }
        return -1
    }
}
