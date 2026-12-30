package io.qzz.ifly.agychat.voice

import java.util.Locale

/**
 * Pure Kotlin state machine helpers for:
 * 1) 3-layer anti-early-send EOU (configurable base silence + incomplete trailing phrase extension + 1.8s commit buffer).
 * 2) Hands-free dispatch confirmation phrase validation (forbids single-word triggers; requires target short code).
 * 3) Incremental punctuation-based sentence chunking for low-latency TTS streaming.
 */
object VoiceTurnController {

    const val COMMIT_BUFFER_MS = 700L
    const val INCOMPLETE_EXTENSION_MS = 1500L
    const val DISPATCH_REVOKE_COUNTDOWN_MS = 3000L

    private val INCOMPLETE_TAILS = listOf(
        "因为", "但是", "不过", "如果", "然后", "比如", "就是", "而且", "所以",
        "虽然", "或者", "还是", "那么", "另外", "首先", "其次", "嗯", "那个",
        "我想想", "就是说", "也就是说", "比如说", "如果说", "的", "了", "着",
        ",", "，", "、"
    )

    private val CANCEL_KEYWORDS = listOf("取消", "算了", "别发", "停止", "不要发", "中止", "等等", "先不发", "不用发")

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

    // Explicit short send commands (matched after stripping optional polite lead-ins like "好的/行/嗯/那就").
    // Deliberately excludes bare filler words ("嗯/好/好的/行") to prevent accidental triggers.
    private val STRICT_SHORT_CONFIRM_REGEX = Regex(
        "^(?:发吧|发送(?:吧)?|发了|发出去(?:吧)?|发过去(?:吧)?|派发(?:吧)?|执行(?:吧)?|发吧发吧|确认发送|确认派发|确认执行|直接发(?:吧)?|帮我发(?:吧)?|发给电脑(?:吧)?|发给他(?:吧)?|发给它(?:吧)?)$"
    )

    private val NATURAL_CONFIRM_PHRASES = listOf(
        "确认派发", "确认发送", "确认执行", "发过去", "发出去", "发给电脑", "交给电脑",
        "发给主会话", "发给他", "发给它", "直接发", "马上发", "立刻发", "现在发",
        "可以发", "就这样发", "就这么发", "开始执行", "派发吧", "发送吧", "执行吧", "帮我发"
    )

    private val MANUAL_SEND_TAILS = listOf("发吧", "就这样发", "发送吧", "你觉得呢", "你说呢")

    /**
     * Returns true when the current partial utterance looks syntactically unfinished
     * (e.g., ends with a conjunction/filler or is too short), so we extend silence wait.
     * Single-char "发" is ONLY exempted when a dispatch draft is currently pending.
     */
    fun looksIncomplete(rawText: String, hasPendingDispatch: Boolean = false): Boolean {
        val text = rawText.trim()
        if (text.isEmpty()) return true
        // Complete short voice commands must not incur the +1.5s incomplete penalty.
        if (matchesPureVoiceSendCommand(text) ||
            (hasPendingDispatch && matchesNaturalVoiceDispatchConfirm(text)) ||
            matchesCancelCommand(text) ||
            matchesHangupCommand(text) ||
            matchesStopSpeakingCommand(text)
        ) {
            return false
        }
        val effectiveLen = text.count { !it.isWhitespace() && it !in "，。！？、,.!?;；" }
        if (effectiveLen < 3) return true
        val lower = text.lowercase(Locale.US)
        return INCOMPLETE_TAILS.any { lower.endsWith(it) }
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
     * Computes total silence duration required before entering the 1.8s visual/audible commit buffer.
     */
    fun requiredSilenceBeforeBufferMs(
        baseSilenceMs: Long,
        partialText: String,
        hasPendingDispatch: Boolean = false
    ): Long {
        val clamped = baseSilenceMs.coerceIn(800L, 4500L)
        return if (looksIncomplete(partialText, hasPendingDispatch)) clamped + INCOMPLETE_EXTENSION_MS else clamped
    }

    private val NEGATION_GUARDS = listOf(
        "不发", "不想", "不要", "别", "暂不", "先不", "还没", "不是",
        "不了", "不出", "不动", "不行", "不好", "不对", "不用", "没",
        "等会", "稍等", "再发", "改一下", "改一改", "修改", "补充", "加上", "换成"
    )

    private val QUESTION_GUARDS = listOf("吗", "么", "呢", "?", "？")

    /**
     * Strict pure send command matcher (only short unambiguous send imperatives with optional
     * polite lead-ins, e.g. "发吧", "好的发吧", "发送", "直接发", "发过去吧").
     * Safe to use as an explicit user send intent even when no pending draft was pre-created.
     */
    fun matchesPureVoiceSendCommand(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty()) return false
        if (QUESTION_GUARDS.any { raw.contains(it) }) return false
        val normSpoken = normalizeForMatch(raw)
        if (normSpoken.length < 2 || normSpoken.length > 12) return false
        if (matchesCancelCommand(raw)) return false
        if (NEGATION_GUARDS.any { normSpoken.contains(it) }) return false

        if (STRICT_SHORT_CONFIRM_REGEX.matches(normSpoken)) return true
        for (lead in listOf("好的", "好吧", "行了", "行吧", "可以", "那先", "那就", "嗯", "行", "好", "那")) {
            if (normSpoken.startsWith(lead) && normSpoken.length > lead.length) {
                val stripped = normSpoken.removePrefix(lead)
                if (STRICT_SHORT_CONFIRM_REGEX.matches(stripped)) return true
            }
        }
        return false
    }

    /**
     * Natural hands-free voice confirmation when a pending dispatch draft is ALREADY displayed/announced:
     * Supports both pure short send commands and short confirmation phrases while rejecting bare
     * fillers ("嗯/好/好的/行"), questions ("现在发吗"), and negative/revision phrases.
     */
    fun matchesNaturalVoiceDispatchConfirm(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty()) return false
        if (QUESTION_GUARDS.any { raw.contains(it) }) return false
        if (matchesPureVoiceSendCommand(raw)) return true
        val normSpoken = normalizeForMatch(raw)
        if (normSpoken.isEmpty() || normSpoken.length > 18) return false
        if (matchesCancelCommand(raw)) return false
        if (NEGATION_GUARDS.any { normSpoken.contains(it) }) return false
        // When a draft is ALREADY pending ("准备好了，要发吗"), accept concise "发" / "好的发" / "嗯发".
        if (normSpoken == "发") return true
        for (lead in listOf("好的", "好吧", "行了", "行吧", "可以", "那就", "嗯", "行", "好", "那")) {
            if (normSpoken == lead + "发") return true
        }
        if (normSpoken.length < 2) return false
        return NATURAL_CONFIRM_PHRASES.any { normSpoken.contains(it) }
    }

    /**
     * Matches single-character pending-draft confirmation ("发" / "好的发" / "嗯发") so we can
     * intercept it cleanly even if pendingDispatch expired right before utterance commit.
     */
    fun matchesSingleCharPendingConfirm(spoken: String): Boolean {
        val raw = spoken.trim()
        if (raw.isEmpty() || QUESTION_GUARDS.any { raw.contains(it) }) return false
        val normSpoken = normalizeForMatch(raw)
        if (normSpoken.isEmpty() || normSpoken.length > 6) return false
        if (matchesCancelCommand(raw) || NEGATION_GUARDS.any { normSpoken.contains(it) }) return false
        if (normSpoken == "发") return true
        for (lead in listOf("好的", "好吧", "行了", "行吧", "可以", "那就", "嗯", "行", "好", "那")) {
            if (normSpoken == lead + "发") return true
        }
        return false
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
     * Builds a warm contextual closing farewell starting with "好的" followed by a
     * context-aware wish (driving / walking / late night / generic fallback).
     */
    fun buildWarmFarewell(
        mode: String,
        bluetoothScoActive: Boolean,
        recentTexts: List<String>,
        hourOfDay: Int
    ): String {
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

    private fun normalizeForMatch(s: String): String {
        val sb = StringBuilder(s.length)
        for (c in s.lowercase(Locale.US)) {
            if (c.isLetterOrDigit()) sb.append(c)
        }
        return sb.toString()
    }
}

/**
 * Splits incoming SSE text deltas into natural spoken sentences for low-latency TTS streaming.
 * Uses a fast first-chunk cut (>= 8 chars at comma/period or >= 20 chars) so voice response starts
 * quickly, then merges subsequent sentences naturally for smooth continuous speech.
 */
class SpokenSentenceChunker {
    private val buf = StringBuilder()
    private var firstChunkEmitted = false

    @Synchronized
    fun push(delta: String): List<String> {
        if (delta.isEmpty()) return emptyList()
        buf.append(delta)
        val ready = ArrayList<String>()
        while (true) {
            val cutIdx = findCutIndex(buf, !firstChunkEmitted)
            if (cutIdx < 0) break
            val sentence = buf.substring(0, cutIdx + 1).trim()
            buf.delete(0, cutIdx + 1)
            if (sentence.isNotEmpty()) {
                ready.add(sentence)
                firstChunkEmitted = true
            }
        }
        return ready
    }

    @Synchronized
    fun flush(): String {
        val tail = buf.toString().trim()
        buf.setLength(0)
        firstChunkEmitted = false
        return tail
    }

    @Synchronized
    fun clear() {
        buf.setLength(0)
        firstChunkEmitted = false
    }

    private fun findCutIndex(sb: CharSequence, isFirstChunk: Boolean): Int {
        val commaMin = if (isFirstChunk) 8 else 38
        val hardMax = if (isFirstChunk) 24 else 90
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
            return sb.length - 1
        }
        return -1
    }
}
