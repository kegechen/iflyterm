package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.VoiceFocusStateEvent
import io.qzz.ifly.agychat.data.VoicePendingAuthSummary
import java.util.Locale

/**
 * Pure-JVM Wave 2 voice domain logic (zero android.* or org.json dependencies so every rule
 * can be exhaustively verified by `:app:testStandardDebugUnitTest`).
 */
object VoiceWave2Logic {

    const val FREE_THINKING_MIN_MS = 1200L
    const val FREE_THINKING_DEFAULT_MS = 1500L
    const val FREE_THINKING_MAX_MS = 2000L

    const val POLISH_MIN_CHARS = 15
    const val POLISH_POST_DICTATION_MIN_CHARS = 10
    const val POLISH_MAX_RUNES = 2000
    const val POLISH_MAX_DRAFT_BYTES = 8 * 1024

    const val CLOUD_STT_MAX_SECONDS = 60
    const val CLOUD_STT_WARN_AT_SECONDS = 50
    const val CLOUD_STT_MAX_BYTES = 5 * 1024 * 1024
    const val LOCAL_STT_MAX_SECONDS = 120

    const val SSE_404_MAX_RETRIES = 3
    private val SSE_404_BACKOFF_MS = longArrayOf(1000L, 2000L, 4000L)

    private val HARD_BLOCKED_AUTH_KINDS = setOf("askpass", "pty_secret", "oauth_handoff")

    enum class DictationBackend {
        SHERPA_LOCAL,
        SYSTEM_SPEECH,
        SERVER_STT,
        UNAVAILABLE
    }

    data class Sse404RecoveryDecision(
        val shouldRebuildSession: Boolean,
        val delayMs: Long = 0L,
        val stopPermanently: Boolean = false
    )

    data class AuthDecisionCardModel(
        val showApproveButton: Boolean,
        val canApproveByVoice: Boolean,
        val blockedReasonCode: String, // "" | "blocked_high_risk" | "blocked_context"
        val badgeText: String,
        val warningBannerText: String,
        val approveOptionKey: String,
        val approveOptionLabel: String,
        val rejectOptionKey: String,
        val rejectOptionLabel: String
    )

    data class PolishErrorPresentation(
        val message: String,
        val shouldHidePolishEntry: Boolean = false,
        val cooldownSec: Int = 0,
        val retryable: Boolean = false
    )

    data class HotwordItem(
        val text: String,
        val score: Float = 1.5f
    )

    fun clampFreeThinkingSilenceMs(ms: Long): Long =
        ms.coerceIn(FREE_THINKING_MIN_MS, FREE_THINKING_MAX_MS)

    /**
     * Resolves dictation engine priority for both `voiceBeta` and `standard` flavors:
     * 1) On-device Sherpa-ONNX (offline-first, highest privacy, 120s limit)
     * 2) Android system SpeechRecognizer (zero model download)
     * 3) PC server `/api/voice/stt` proxy (60s / 5MiB limit)
     */
    fun resolveDictationBackend(
        hasSherpaInstalled: Boolean,
        hasSystemSpeechRecognizer: Boolean,
        serverSttEnabled: Boolean
    ): DictationBackend = when {
        hasSherpaInstalled -> DictationBackend.SHERPA_LOCAL
        hasSystemSpeechRecognizer -> DictationBackend.SYSTEM_SPEECH
        serverSttEnabled -> DictationBackend.SERVER_STT
        else -> DictationBackend.UNAVAILABLE
    }

    /**
     * Decides whether `/api/voice/events` HTTP 404 should trigger automatic session rebuild + reconnect.
     * - JSON `code == "voice_session_not_found"`: rebuild via `POST /api/voice/session/start` with 1s -> 2s -> 4s backoff (max 3 attempts).
     * - Non-JSON 404 (legacy server without SSE endpoint) or retry budget exhausted: stop permanently.
     */
    fun evaluateSse404Recovery(
        httpCode: Int,
        errorCode: String,
        consecutiveRebuildAttempts: Int
    ): Sse404RecoveryDecision {
        if (httpCode != 404) {
            return Sse404RecoveryDecision(shouldRebuildSession = false, stopPermanently = (httpCode == 405))
        }
        val cleanCode = errorCode.trim().lowercase(Locale.ROOT)
        if (cleanCode != "voice_session_not_found") {
            return Sse404RecoveryDecision(shouldRebuildSession = false, stopPermanently = true)
        }
        if (consecutiveRebuildAttempts < 0 || consecutiveRebuildAttempts >= SSE_404_MAX_RETRIES) {
            return Sse404RecoveryDecision(shouldRebuildSession = false, stopPermanently = true)
        }
        return Sse404RecoveryDecision(
            shouldRebuildSession = true,
            delayMs = SSE_404_BACKOFF_MS[consecutiveRebuildAttempts],
            stopPermanently = false
        )
    }

    /**
     * Fail-closed auth decision card evaluator.
     * Primary gate: `summary.voiceApprovable == false`.
     * Defense-in-depth gate: `kind in {"askpass", "pty_secret", "oauth_handoff"}`.
     * When blocked, NEVER renders an approve button and NEVER allows voice approval.
     */
    fun evaluateAuthDecisionCard(summary: VoicePendingAuthSummary): AuthDecisionCardModel {
        val normKind = summary.kind.trim().lowercase(Locale.ROOT)
        val hardBlockedByKind = normKind in HARD_BLOCKED_AUTH_KINDS
        val approvable = summary.voiceApprovable && !hardBlockedByKind

        val rejectOpt = summary.options.firstOrNull { opt ->
            val k = opt.key.trim().lowercase(Locale.ROOT)
            val s = opt.style.trim().lowercase(Locale.ROOT)
            k == "exit" || k == "cancel" || k == "deny" || k == "reject" || k == "no" || s == "danger" || s == "secondary"
        }
        val approveOpt = summary.options.firstOrNull { opt ->
            val k = opt.key.trim().lowercase(Locale.ROOT)
            val s = opt.style.trim().lowercase(Locale.ROOT)
            opt.key != rejectOpt?.key && (s == "primary" || k == "trust" || k == "allow" || k == "yes" || k == "approve" || k == "confirm")
        } ?: summary.options.firstOrNull { it.key != rejectOpt?.key }

        if (!approvable) {
            val isHighRisk = hardBlockedByKind || normKind == "tui_confirm"
            val reasonCode = if (isHighRisk) "blocked_high_risk" else "blocked_context"
            val warningText = if (hardBlockedByKind) {
                "涉及密码或账号登录，安全策略已禁用语音直批，请停车后切回聊天页手动处理"
            } else if (normKind == "tui_confirm") {
                "涉及高危不可逆或受限环境确认，安全策略已禁用语音直批，请切回聊天页核对"
            } else {
                "当前环境不支持语音审批，请切回聊天页核对"
            }
            return AuthDecisionCardModel(
                showApproveButton = false,
                canApproveByVoice = false,
                blockedReasonCode = reasonCode,
                badgeText = "高危操作 · 禁止语音审批",
                warningBannerText = warningText,
                approveOptionKey = "",
                approveOptionLabel = "",
                rejectOptionKey = rejectOpt?.key.orEmpty(),
                rejectOptionLabel = rejectOpt?.label?.ifBlank { "拒绝" } ?: "拒绝"
            )
        }

        return AuthDecisionCardModel(
            showApproveButton = approveOpt != null,
            canApproveByVoice = approveOpt != null,
            blockedReasonCode = "",
            badgeText = "中低风险 · 支持语音审批",
            warningBannerText = "",
            approveOptionKey = approveOpt?.key.orEmpty(),
            approveOptionLabel = approveOpt?.label?.ifBlank { "允许" } ?: "允许",
            rejectOptionKey = rejectOpt?.key.orEmpty(),
            rejectOptionLabel = rejectOpt?.label?.ifBlank { "拒绝" } ?: "拒绝"
        )
    }

    fun shouldShowPolishPill(
        polishEnabled: Boolean,
        text: String,
        justFinishedDictationChars: Int = 0
    ): Boolean {
        if (!polishEnabled) return false
        val trimmedLen = text.trim().codePointCount(0, text.trim().length)
        if (trimmedLen == 0) return false
        return trimmedLen >= POLISH_MIN_CHARS ||
            (justFinishedDictationChars >= POLISH_POST_DICTATION_MIN_CHARS && trimmedLen >= POLISH_POST_DICTATION_MIN_CHARS)
    }

    fun isPolishInputTooLong(text: String): Boolean {
        val t = text.trim()
        return t.codePointCount(0, t.length) > POLISH_MAX_RUNES
    }

    fun mapPolishError(
        httpCode: Int,
        code: String,
        retryAfterSec: Int = 0,
        rawError: String = ""
    ): PolishErrorPresentation {
        val c = code.trim().lowercase(Locale.ROOT)
        return when {
            c == "forbidden_command" || httpCode == 422 -> PolishErrorPresentation(
                message = "整理结果命中受限重置指令，已自动拦截，请保留原文",
                retryable = false
            )
            c == "rate_limited" || httpCode == 429 -> {
                val sec = retryAfterSec.coerceAtLeast(3)
                PolishErrorPresentation(
                    message = "整理过于频繁，请 ${sec} 秒后重试",
                    cooldownSec = sec,
                    retryable = true
                )
            }
            c == "voice_llm_unavailable" || httpCode == 503 -> PolishErrorPresentation(
                message = "暂未配置轻量整理模型，已保留原文听写",
                shouldHidePolishEntry = true,
                retryable = false
            )
            c == "upstream_timeout" || httpCode == 504 -> PolishErrorPresentation(
                message = "整理请求超时（12s），已保留原文，可点击重试",
                retryable = true
            )
            c == "input_too_long" -> PolishErrorPresentation(
                message = "内容超出 2000 字上限，请精简后再整理",
                retryable = false
            )
            else -> PolishErrorPresentation(
                message = rawError.trim().ifEmpty { "整理失败，已保留原文" },
                retryable = true
            )
        }
    }

    /**
     * Incremental hotword refresh check: only reload Sherpa-ONNX hotwords when `version_hash`
     * is non-blank and differs from the previously loaded hash.
     */
    fun shouldReloadHotwords(prevVersionHash: String, nextVersionHash: String, items: List<HotwordItem>): Boolean {
        val next = nextVersionHash.trim()
        if (next.isEmpty() || items.isEmpty()) return false
        return prevVersionHash.trim() != next
    }

    /**
     * Formats hotwords into Sherpa-ONNX `modified_beam_search` hotwords file lines (`<text> :score`).
     * Sanitizes control characters/newlines and enforces 2..32 rune bounds.
     */
    fun formatSherpaHotwordsFile(items: List<HotwordItem>, maxCount: Int = 60): String {
        val seen = LinkedHashSet<String>()
        val sb = StringBuilder()
        var written = 0
        for (item in items) {
            if (written >= maxCount) break
            val clean = item.text
                .replace('\r', ' ')
                .replace('\n', ' ')
                .replace('\t', ' ')
                .replace(":", "")
                .trim()
            if (clean.isEmpty()) continue
            val runes = clean.codePointCount(0, clean.length)
            if (runes < 2 || runes > 32) continue
            val key = clean.lowercase(Locale.ROOT)
            if (!seen.add(key)) continue
            val score = item.score.coerceIn(0.5f, 5.0f)
            if (sb.isNotEmpty()) sb.append('\n')
            sb.append(clean).append(" :").append(String.format(Locale.US, "%.1f", score))
            written++
        }
        return sb.toString()
    }

    fun hasActiveDecisionCard(state: VoiceFocusStateEvent?): Boolean {
        if (state == null) return false
        return state.pendingAuthSummary != null || state.pendingQuestionSummary != null
    }

    /**
     * Mirrors server `containsForbiddenVoiceResetCommand` to fail-closed block `/clear`, `/reset`,
     * and `/new` in voice dispatch editing / draft saving paths.
     */
    fun isForbiddenResetCommand(text: String): Boolean {
        val raw = text.trim()
        if (raw.isEmpty()) return false
        val forbidden = arrayOf("/clear", "/reset", "/new")
        for (line in raw.split('\n', '\r')) {
            val t = line.trim().lowercase(Locale.ROOT)
            if (t.isEmpty()) continue
            for (cmd in forbidden) {
                if (t == cmd || t.startsWith("$cmd ") || t.startsWith("$cmd\t")) {
                    return true
                }
            }
        }
        return false
    }
}
