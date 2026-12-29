package io.qzz.ifly.agychat.voice

import java.util.Locale

/**
 * Pure Kotlin state machine helpers for:
 * 1) 3-layer anti-early-send EOU (configurable base silence + incomplete trailing phrase extension + 1.8s commit buffer).
 * 2) Hands-free dispatch confirmation phrase validation (forbids single-word triggers; requires target short code).
 * 3) Incremental punctuation-based sentence chunking for low-latency TTS streaming.
 */
object VoiceTurnController {

    const val COMMIT_BUFFER_MS = 1800L
    const val INCOMPLETE_EXTENSION_MS = 2500L
    const val DISPATCH_REVOKE_COUNTDOWN_MS = 3000L

    private val INCOMPLETE_TAILS = listOf(
        "因为", "但是", "不过", "如果", "然后", "比如", "就是", "而且", "所以",
        "虽然", "或者", "还是", "那么", "另外", "首先", "其次", "嗯", "那个",
        "我想想", "就是说", "也就是说", "比如说", "如果说", "的", "了", "着",
        ",", "，", "、"
    )

    private val CANCEL_KEYWORDS = listOf("取消", "算了", "别发", "停止", "不要发", "中止")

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
        val clamped = baseSilenceMs.coerceIn(1500L, 5000L)
        return if (looksIncomplete(partialText)) clamped + INCOMPLETE_EXTENSION_MS else clamped
    }

    /**
     * Hands-free dispatch confirmation guard (P0-1c):
     * Strictly forbids short words ("好的", "发吧", "行"). Requires explicit multi-char phrase
     * containing "确认派发" AND matching the pending draft's 4-char target short code.
     */
    fun matchesHandsfreeDispatchConfirm(spoken: String, targetShortCode: String): Boolean {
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

    private fun normalizeForMatch(s: String): String {
        val sb = StringBuilder(s.length)
        for (c in s.lowercase(Locale.US)) {
            if (c.isLetterOrDigit()) sb.append(c)
        }
        return sb.toString()
    }
}

/**
 * Splits incoming SSE text deltas into natural spoken sentences for immediate TTS queuing.
 * Thread-safe across OkHttp stream callback threads and Barge-in cancellation threads.
 */
class SpokenSentenceChunker {
    private val buf = StringBuilder()

    @Synchronized
    fun push(delta: String): List<String> {
        if (delta.isEmpty()) return emptyList()
        buf.append(delta)
        val ready = ArrayList<String>()
        while (true) {
            val cutIdx = findCutIndex(buf)
            if (cutIdx < 0) break
            val sentence = buf.substring(0, cutIdx + 1).trim()
            buf.delete(0, cutIdx + 1)
            if (sentence.isNotEmpty()) ready.add(sentence)
        }
        return ready
    }

    @Synchronized
    fun flush(): String {
        val tail = buf.toString().trim()
        buf.setLength(0)
        return tail
    }

    @Synchronized
    fun clear() {
        buf.setLength(0)
    }

    private fun findCutIndex(sb: CharSequence): Int {
        for (i in 0 until sb.length) {
            val c = sb[i]
            if (c == '。' || c == '！' || c == '？' || c == '；' || c == '\n' || c == '!' || c == '?') {
                return i
            }
            if ((c == '，' || c == ',') && i >= 22) {
                return i
            }
        }
        if (sb.length >= 60) {
            return sb.length - 1
        }
        return -1
    }
}
