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

    // Strictly whole-utterance anchored hangup regex (P1-3): prevents false triggers like
    // "服务挂了" / "编译挂了" / "不要挂断" / "查下挂断日志". Ambiguous phrases go to LLM end_voice_call.
    private val STRICT_HANGUP_REGEX = Regex(
        "^(?:挂断(?:吧|电话)?|挂了吧|先挂了(?:吧)?|结束通话|挂电话(?:吧)?|拜拜(?:了|啦)?|再见(?:吧|了)?)$"
    )

    private val DRIVING_HINTS = listOf("开车", "驾驶", "高速", "路上", "红绿灯", "堵车", "车载", "导航", "停车")
    private val WALKING_HINTS = listOf("散步", "走路", "遛弯", "跑步", "外边", "出去走", "走一走")

    private val NATURAL_CONFIRM_PHRASES = listOf(
        "确认派发", "确认发送", "确认执行", "发过去", "发给电脑", "交给电脑",
        "直接发", "可以发", "就这样发", "开始执行", "派发吧", "发送吧", "执行吧", "帮我发"
    )

    private val MANUAL_SEND_TAILS = listOf("发吧", "就这样发", "发送吧", "你觉得呢", "你说呢")

    /**
     * Returns true when the current partial utterance looks syntactically unfinished
     * (e.g., ends with a conjunction/filler or is too short), so we extend silence wait.
     */
    fun looksIncomplete(rawText: String): Boolean {
        val text = rawText.trim()
        if (text.isEmpty()) return true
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
    fun requiredSilenceBeforeBufferMs(baseSilenceMs: Long, partialText: String): Long {
        val clamped = baseSilenceMs.coerceIn(800L, 4500L)
        return if (looksIncomplete(partialText)) clamped + INCOMPLETE_EXTENSION_MS else clamped
    }

    private val NEGATION_GUARDS = listOf("不发", "不想", "不要", "别", "暂不", "先不", "还没", "不是")

    /**
     * Natural hands-free voice confirmation for a single-session bound call:
     * Still forbids single-char fillers ("嗯/好/行") and negative phrases against accidental trigger,
     * while letting users confirm naturally by voice without touching the screen or memorizing short-codes.
     */
    fun matchesNaturalVoiceDispatchConfirm(spoken: String): Boolean {
        val normSpoken = normalizeForMatch(spoken)
        if (normSpoken.length < 3) return false
        if (matchesCancelCommand(spoken)) return false
        if (NEGATION_GUARDS.any { normSpoken.contains(it) }) return false
        return NATURAL_CONFIRM_PHRASES.any { normSpoken.contains(it) }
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
