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
    const val FREE_THINKING_DEFAULT_MS = 1200L
    const val FREE_THINKING_MAX_MS = 2000L

    /** First-sentence Edge TTS total client budget (2.8s); balances Xiaoxiao voice retention vs tail latency. */
    const val FIRST_SENTENCE_EDGE_TIMEOUT_MS = 2800L

    /** Consecutive real Edge TTS failures within the same turn generation before locking remainder of turn to system TTS. */
    const val EDGE_FALLBACK_LOCK_CONSECUTIVE_FAILURES = 2

    const val POLISH_MIN_CHARS = 15
    const val POLISH_POST_DICTATION_MIN_CHARS = 10
    const val POLISH_MAX_RUNES = 2000
    const val POLISH_MAX_DRAFT_BYTES = 8 * 1024

    const val CLOUD_STT_MAX_SECONDS = 60
    const val CLOUD_STT_WARN_AT_SECONDS = 50
    const val CLOUD_STT_MAX_BYTES = 5 * 1024 * 1024
    const val LOCAL_STT_MAX_SECONDS = 120
    const val LOCAL_STT_WARN_AT_SECONDS = 110

    const val BOTTOM_VOICE_HOLD_MS = 110L
    const val BOTTOM_VOICE_HOLD_SLOP_DP = 16f
    const val HOLD_CANCEL_TRIGGER_DP = 48f
    const val HOLD_CANCEL_RELEASE_DP = 36f
    const val PREPARING_SHORT_HOLD_HINT_MS = 600L
    const val DICTATION_TAIL_SILENCE_MS = 600
    const val DICTATION_PCM_CHUNK_SAMPLES = 640 // 40ms @ 16kHz (~25Hz capture)
    const val DICTATION_PCM_QUEUE_MAX_CHUNKS = 250 // 10s bounded PCM buffer (~640KB)

    const val SSE_404_MAX_RETRIES = 3
    private val SSE_404_BACKOFF_MS = longArrayOf(1000L, 2000L, 4000L)

    private val HARD_BLOCKED_AUTH_KINDS = setOf("askpass", "pty_secret", "oauth_handoff")

    enum class DictationBackend {
        SHERPA_LOCAL,
        SYSTEM_SPEECH,
        SERVER_STT,
        UNAVAILABLE
    }

    enum class OfflineComposerVoiceMode {
        OFFLINE_READY,
        NEEDS_MODEL_DOWNLOAD,
        UNAVAILABLE
    }

    enum class RunningSendMode {
        QUEUE,
        STEER
    }

    data class RunningSendBarState(
        val visible: Boolean,
        val mode: RunningSendMode,
        val headerText: String,
        val primaryButtonLabel: String
    )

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

    data class TtsBudgetDecision(
        val skipEdge: Boolean,
        val effectiveTimeoutMs: Long,
        val maxAttempts: Int,
        val sendFirstFlag: Boolean
    )

    /**
     * Resolves per-sentence Edge TTS budget and retry policy:
     * - If the current turn generation is already locked to system TTS (after consecutive real failures), skip Edge immediately.
     * - Explicit short timeouts (e.g. hangup farewell 1500ms) run single-attempt with that timeout.
     * - First sentence of a turn runs single-attempt with 2.8s budget + `first_sentence=true` / `X-Voice-TTS-First: 1`.
     * - Subsequent sentences keep standard 2-attempt Edge synthesis without first-sentence flag.
     */
    fun resolveTtsBudget(
        isFirstSentence: Boolean,
        explicitTimeoutMs: Long = 0L,
        lockedToSystem: Boolean = false
    ): TtsBudgetDecision {
        if (lockedToSystem) {
            return TtsBudgetDecision(
                skipEdge = true,
                effectiveTimeoutMs = 0L,
                maxAttempts = 0,
                sendFirstFlag = isFirstSentence
            )
        }
        if (explicitTimeoutMs > 0L) {
            return TtsBudgetDecision(
                skipEdge = false,
                effectiveTimeoutMs = explicitTimeoutMs,
                maxAttempts = 1,
                sendFirstFlag = isFirstSentence
            )
        }
        if (isFirstSentence) {
            return TtsBudgetDecision(
                skipEdge = false,
                effectiveTimeoutMs = FIRST_SENTENCE_EDGE_TIMEOUT_MS,
                maxAttempts = 1,
                sendFirstFlag = true
            )
        }
        return TtsBudgetDecision(
            skipEdge = false,
            effectiveTimeoutMs = 0L,
            maxAttempts = 2,
            sendFirstFlag = false
        )
    }

    /**
     * Per-turn-generation consecutive Edge TTS failure tracker.
     * Isolates failure counts by `turnGen`, resets on any Edge success, ignores deliberate user
     * cancellations (barge-in / stopPlaybackOnly), and locks the remainder of the turn to system TTS
     * once [EDGE_FALLBACK_LOCK_CONSECUTIVE_FAILURES] consecutive real failures occur.
     */
    class VoiceTtsFailureLockTracker {
        private val lock = Any()
        private var currentGen: Long = -1L
        private var consecutiveFailures: Int = 0
        private var lockedToSystem: Boolean = false

        fun isLockedToSystem(gen: Long): Boolean = synchronized(lock) {
            currentGen == gen && lockedToSystem
        }

        fun consecutiveFailureCount(gen: Long): Int = synchronized(lock) {
            if (currentGen == gen) consecutiveFailures else 0
        }

        fun resetForGeneration(gen: Long) = synchronized(lock) {
            if (gen < currentGen) return@synchronized
            if (currentGen != gen) {
                currentGen = gen
                consecutiveFailures = 0
                lockedToSystem = false
            }
        }

        fun recordEdgeSuccess(gen: Long) = synchronized(lock) {
            if (gen < currentGen) return@synchronized
            if (currentGen != gen) {
                currentGen = gen
                consecutiveFailures = 0
                lockedToSystem = false
            } else if (!lockedToSystem) {
                consecutiveFailures = 0
            }
        }

        /**
         * Records an Edge TTS failure/timeout for [gen]. Deliberate cancellations ([isUserCancellation])
         * and stale generations (`gen < currentGen`) are ignored so barge-in or late in-flight
         * callbacks never corrupt the active generation's lockout state.
         * Returns true if [gen] is now locked to system TTS.
         */
        fun recordEdgeFailure(gen: Long, isUserCancellation: Boolean): Boolean = synchronized(lock) {
            if (isUserCancellation || gen < currentGen) {
                return@synchronized (currentGen == gen && lockedToSystem)
            }
            if (currentGen != gen) {
                currentGen = gen
                consecutiveFailures = 0
                lockedToSystem = false
            }
            consecutiveFailures += 1
            if (consecutiveFailures >= EDGE_FALLBACK_LOCK_CONSECUTIVE_FAILURES) {
                lockedToSystem = true
            }
            lockedToSystem
        }
    }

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

    fun resolveOfflineComposerVoiceMode(
        isVoiceBeta: Boolean,
        hasSherpaInstalled: Boolean
    ): OfflineComposerVoiceMode = when {
        !isVoiceBeta -> OfflineComposerVoiceMode.UNAVAILABLE
        hasSherpaInstalled -> OfflineComposerVoiceMode.OFFLINE_READY
        else -> OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD
    }

    fun resolveEmptyComposerPlaceholder(
        voiceMode: OfflineComposerVoiceMode,
        isSending: Boolean,
        isImportingImages: Boolean,
        hasImages: Boolean,
        hasQuote: Boolean,
        isMainRunning: Boolean
    ): String = when {
        isSending -> "发送中…"
        isImportingImages -> "正在读取图片…"
        hasImages -> "添加图片说明…"
        hasQuote -> "回复引用内容…"
        isMainRunning -> "追加消息（/ 命令 · @ 会话）"
        else -> "输入消息（/ 命令 · @ 会话）"
    }

    /**
     * v1.1 redesign: "长按语音转文字" moved from `etMessage` down to the bottom toolbar blank zone
     * (`tvEmptyVoiceHoldZone`), so `etMessage` stays strictly left-aligned for native typing/paste.
     */
    @Suppress("UNUSED_PARAMETER")
    fun shouldCenterEmptyComposerPlaceholder(
        voiceMode: OfflineComposerVoiceMode,
        draftText: String,
        hasImages: Boolean,
        hasQuote: Boolean,
        isSending: Boolean,
        isImportingImages: Boolean,
        isDictating: Boolean
    ): Boolean = false

    /**
     * Whether the borderless bottom-toolbar blank zone (`tvEmptyVoiceHoldZone`) should be shown
     * when idle (empty composer + offline model ready). Callers MUST lock visibility during
     * active dictation so an in-progress touch stream is never detached.
     */
    fun shouldShowBottomVoiceHoldZone(
        voiceMode: OfflineComposerVoiceMode,
        draftText: String,
        hasImages: Boolean,
        hasQuote: Boolean = false,
        isSending: Boolean = false,
        isImportingImages: Boolean = false,
        isDictating: Boolean = false
    ): Boolean {
        return voiceMode == OfflineComposerVoiceMode.OFFLINE_READY &&
            draftText.isEmpty() &&
            !hasImages &&
            !hasQuote &&
            !isSending &&
            !isImportingImages &&
            !isDictating
    }

    fun shouldAllowEmptyComposerLongPressVoice(
        voiceMode: OfflineComposerVoiceMode,
        draftText: String,
        hasImages: Boolean,
        hasQuote: Boolean = false,
        isSending: Boolean,
        isImportingImages: Boolean,
        isDictating: Boolean
    ): Boolean = shouldShowBottomVoiceHoldZone(
        voiceMode = voiceMode,
        draftText = draftText,
        hasImages = hasImages,
        hasQuote = hasQuote,
        isSending = isSending,
        isImportingImages = isImportingImages,
        isDictating = isDictating
    )

    /**
     * 12dp hysteresis for swipe-up cancel gesture:
     * - Enters cancel-armed when upward drag >= 48dp.
     * - Releases back to recording only when finger slides down below 36dp.
     */
    fun resolveHoldCancelArmed(currentlyArmed: Boolean, upwardDragDp: Float): Boolean {
        return if (currentlyArmed) {
            upwardDragDp >= HOLD_CANCEL_RELEASE_DP
        } else {
            upwardDragDp >= HOLD_CANCEL_TRIGGER_DP
        }
    }

    enum class BottomHoldReleaseAction {
        FINISH_TRANSCRIBE,
        CANCEL_EXPLICIT,
        CANCEL_SILENT_PREPARING,
        CANCEL_SHOW_PREPARE_HINT,
        SHORT_TAP_PULSE,
        NOOP
    }

    /**
     * Resolves ACTION_UP / ACTION_CANCEL on the bottom thumb hold zone (or compact mic):
     * - Explicit swipe-up cancel or ACTION_CANCEL while recording -> CANCEL_EXPLICIT.
     * - Released while still in PREPARING (before first AudioRecord PCM frame):
     *   - held < 600ms -> CANCEL_SHOW_PREPARE_HINT (gentle toast "正在准备麦克风，请稍久按住");
     *   - held >= 600ms -> CANCEL_SILENT_PREPARING (silent cancel without error).
     * - Released after captureReady == true -> FINISH_TRANSCRIBE.
     * - Short tap (< 110ms & < 16dp) before hold triggered -> SHORT_TAP_PULSE (no IME pop).
     */
    fun resolveBottomHoldRelease(
        holdRecordingActive: Boolean,
        captureReady: Boolean,
        dictationCancelArmed: Boolean,
        isActionCancel: Boolean,
        heldMs: Long,
        movedBeyondSlop: Boolean
    ): BottomHoldReleaseAction = when {
        holdRecordingActive && (dictationCancelArmed || isActionCancel) ->
            BottomHoldReleaseAction.CANCEL_EXPLICIT
        holdRecordingActive && !captureReady ->
            if (heldMs in 0L until PREPARING_SHORT_HOLD_HINT_MS) {
                BottomHoldReleaseAction.CANCEL_SHOW_PREPARE_HINT
            } else {
                BottomHoldReleaseAction.CANCEL_SILENT_PREPARING
            }
        holdRecordingActive ->
            BottomHoldReleaseAction.FINISH_TRANSCRIBE
        !isActionCancel && !movedBeyondSlop && heldMs in 0L until BOTTOM_VOICE_HOLD_MS ->
            BottomHoldReleaseAction.SHORT_TAP_PULSE
        else ->
            BottomHoldReleaseAction.NOOP
    }

    fun resolveLocalSttWarnRemainingSec(
        elapsedSec: Int,
        maxSec: Int = LOCAL_STT_MAX_SECONDS
    ): Int {
        if (elapsedSec < LOCAL_STT_WARN_AT_SECONDS) return 0
        return (maxSec - elapsedSec).coerceAtLeast(0)
    }

    /**
     * Shared dBFS normalization with noise-floor cutoff (aligned with `VoiceSessionService`).
     */
    fun normalizeAudioRmsPeak(rms: Float, peak: Float): Float {
        val safeRms = if (rms.isFinite()) rms.coerceAtLeast(0f) else 0f
        val safePeak = if (peak.isFinite()) peak.coerceAtLeast(0f) else 0f
        val effective = maxOf(safeRms, safePeak * 0.45f)
        val db = (20.0 * kotlin.math.log10(effective.coerceAtLeast(1e-5f).toDouble())).toFloat()
        val linearDb = ((db + 50f) / 36f).coerceIn(0f, 1f)
        return if (linearDb <= 0.04f) {
            0f
        } else {
            Math.pow(linearDb.toDouble(), 1.15).toFloat().coerceIn(0f, 1f)
        }
    }

    fun tailSilenceSampleCount(
        sampleRate: Int = 16000,
        minSilenceMs: Int = DICTATION_TAIL_SILENCE_MS
    ): Int {
        val safeRate = sampleRate.coerceAtLeast(8000)
        val safeMs = minSilenceMs.coerceAtLeast(500)
        return ((safeRate.toLong() * safeMs.toLong()) / 1000L).toInt()
    }

    data class DictationEngineCacheKey(
        val packId: String,
        val encoderPath: String,
        val encoderLastModified: Long,
        val hotwordsPath: String,
        val hotwordsLength: Long,
        val hotwordsLastModified: Long,
        val sampleRate: Int = 16000,
        val enableVad: Boolean = false,
        val bpeVocabLastModified: Long = 0L,
        val hotwordsScore: Float = 1.5f
    )

    fun buildDictationEngineCacheKey(
        packId: String,
        encoderPath: String,
        encoderLastModified: Long,
        hotwordsPath: String?,
        hotwordsLength: Long,
        hotwordsLastModified: Long,
        sampleRate: Int = 16000,
        enableVad: Boolean = false,
        bpeVocabLastModified: Long = 0L,
        hotwordsScore: Float = 1.5f
    ): DictationEngineCacheKey = DictationEngineCacheKey(
        packId = packId.trim(),
        encoderPath = encoderPath.trim(),
        encoderLastModified = encoderLastModified,
        hotwordsPath = hotwordsPath?.trim().orEmpty(),
        hotwordsLength = if (hotwordsPath.isNullOrBlank()) 0L else hotwordsLength,
        hotwordsLastModified = if (hotwordsPath.isNullOrBlank()) 0L else hotwordsLastModified,
        sampleRate = sampleRate,
        enableVad = enableVad,
        bpeVocabLastModified = bpeVocabLastModified,
        hotwordsScore = if (hotwordsScore.isFinite()) hotwordsScore else 1.5f
    )

    /**
     * Thread-safe bounded PCM chunk queue decoupling high-priority `AudioRecord` capture from
     * Sherpa-ONNX model init & decode so opening words during 0.6s-2.5s cold start are buffered
     * and caught up with zero syllable loss while strictly capping memory footprint.
     */
    class PcmBoundedChunkQueue(val maxChunks: Int = DICTATION_PCM_QUEUE_MAX_CHUNKS) {
        sealed class PollResult {
            data class Chunk(val samples: FloatArray) : PollResult()
            data object EndOfStream : PollResult()
            data object Aborted : PollResult()
            data object Timeout : PollResult()
        }

        private val lock = Object()
        private val deque = ArrayDeque<FloatArray>(maxChunks.coerceAtLeast(1))
        private var eof: Boolean = false
        private var aborted: Boolean = false
        var droppedOldestCount: Int = 0
            private set

        fun offer(samples: FloatArray): Boolean {
            if (samples.isEmpty()) return false
            synchronized(lock) {
                if (eof || aborted) return false
                while (deque.size >= maxChunks.coerceAtLeast(1)) {
                    deque.removeFirst()
                    droppedOldestCount++
                }
                deque.addLast(samples)
                lock.notifyAll()
                return true
            }
        }

        fun markEndOfStream() {
            synchronized(lock) {
                eof = true
                lock.notifyAll()
            }
        }

        fun abort() {
            synchronized(lock) {
                aborted = true
                deque.clear()
                lock.notifyAll()
            }
        }

        fun size(): Int = synchronized(lock) { deque.size }

        fun isClosed(): Boolean = synchronized(lock) { eof || aborted }

        fun takeNext(timeoutMs: Long = 100L): PollResult {
            synchronized(lock) {
                if (aborted) return PollResult.Aborted
                if (deque.isNotEmpty()) return PollResult.Chunk(deque.removeFirst())
                if (eof) return PollResult.EndOfStream
                if (timeoutMs > 0L) {
                    runCatching { lock.wait(timeoutMs) }
                }
                if (aborted) return PollResult.Aborted
                if (deque.isNotEmpty()) return PollResult.Chunk(deque.removeFirst())
                if (eof) return PollResult.EndOfStream
                return PollResult.Timeout
            }
        }
    }

    const val EMPTY_COMPOSER_HOLD_MS = 220L
    const val EMPTY_COMPOSER_SLOP_DP = 18f

    enum class EmptyComposerTouchUpOutcome {
        FINISH_DICTATION,
        CANCEL_DICTATION,
        TAP_TO_TYPE,
        NOOP
    }

    /**
     * When empty composer is eligible for hold-to-speak and IME is not already open on the focused
     * EditText, intercept ACTION_DOWN so Android never prematurely pops the keyboard during a hold.
     */
    fun shouldInterceptEmptyComposerDown(
        eligible: Boolean,
        hasFocus: Boolean,
        isImeVisible: Boolean
    ): Boolean = eligible && !(hasFocus && isImeVisible)

    /**
     * Resolves ACTION_UP / ACTION_CANCEL after an empty-composer touch gesture:
     * - If hold recording started: finish (or cancel if swiped up / ACTION_CANCEL).
     * - If intercepted before 220ms with <18dp movement on ACTION_UP: treat as quick tap to focus & show IME.
     * - Otherwise: no-op (never pop IME after dragging away or cancel).
     */
    fun resolveEmptyComposerTouchUp(
        holdRecordingActive: Boolean,
        dictationCancelArmed: Boolean,
        isActionCancel: Boolean,
        interceptedDown: Boolean,
        heldMs: Long,
        movedBeyondSlop: Boolean
    ): EmptyComposerTouchUpOutcome = when {
        holdRecordingActive && (dictationCancelArmed || isActionCancel) ->
            EmptyComposerTouchUpOutcome.CANCEL_DICTATION
        holdRecordingActive ->
            EmptyComposerTouchUpOutcome.FINISH_DICTATION
        interceptedDown && !isActionCancel && !movedBeyondSlop && heldMs in 0L until EMPTY_COMPOSER_HOLD_MS ->
            EmptyComposerTouchUpOutcome.TAP_TO_TYPE
        else ->
            EmptyComposerTouchUpOutcome.NOOP
    }

    fun shouldShowCompactMicInToolbar(
        voiceMode: OfflineComposerVoiceMode,
        hasPayload: Boolean
    ): Boolean = when (voiceMode) {
        OfflineComposerVoiceMode.OFFLINE_READY -> hasPayload
        OfflineComposerVoiceMode.NEEDS_MODEL_DOWNLOAD -> true
        OfflineComposerVoiceMode.UNAVAILABLE -> false
    }

    fun polishLoadingSubtitle(style: String, elapsedMs: Long): String {
        val isConcise = style.trim().equals("concise", ignoreCase = true)
        return if (elapsedMs >= 3000L) {
            if (isConcise) "正在进一步凝练表达，请稍候…" else "内容较丰富，正在完善细节与约束…"
        } else {
            if (isConcise) "正在精简冗余表达并提炼要点…" else "正在提炼关键信息并梳理结构…"
        }
    }

    fun resolveRunningSendBarState(
        isMainRunning: Boolean,
        hasPayload: Boolean,
        boundPid: Long,
        isSending: Boolean,
        isImportingImages: Boolean,
        isDictating: Boolean,
        selectedMode: RunningSendMode
    ): RunningSendBarState {
        val visible = isMainRunning && hasPayload && boundPid > 0L &&
            !isSending && !isImportingImages && !isDictating
        val effectiveMode = if (visible) selectedMode else RunningSendMode.QUEUE
        return RunningSendBarState(
            visible = visible,
            mode = effectiveMode,
            headerText = if (effectiveMode == RunningSendMode.STEER) {
                "AI 运行中 · 立即插话引导"
            } else {
                "AI 运行中 · 发送方式"
            },
            primaryButtonLabel = if (effectiveMode == RunningSendMode.STEER) "引导" else "排队"
        )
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
                message = "整理结果包含受限重置命令，已自动拦截，原内容未改动",
                retryable = false
            )
            c == "rate_limited" || httpCode == 429 -> {
                val sec = retryAfterSec.coerceAtLeast(3)
                PolishErrorPresentation(
                    message = "操作过于频繁，请 ${sec} 秒后重试",
                    cooldownSec = sec,
                    retryable = true
                )
            }
            c == "voice_llm_unavailable" || httpCode == 503 -> PolishErrorPresentation(
                message = "电脑端暂未配置需求整理模型，已保留原内容",
                shouldHidePolishEntry = true,
                retryable = false
            )
            c == "client_timeout" || c == "upstream_timeout" || httpCode == 504 -> PolishErrorPresentation(
                message = "需求整理超时，已保留原内容，请重试",
                retryable = true
            )
            c == "input_too_long" -> PolishErrorPresentation(
                message = "内容超出 2000 字上限，请精简后再整理",
                retryable = false
            )
            httpCode == 502 || c == "upstream_error" -> PolishErrorPresentation(
                message = "需求整理服务暂时不可用，已保留原内容，请稍后重试",
                retryable = true
            )
            else -> PolishErrorPresentation(
                message = rawError.trim().takeIf { it.isNotEmpty() && !it.contains("Exception") && !it.contains("EOF") }
                    ?: "需求整理服务暂时不可用，已保留原内容，请稍后重试",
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
            val score = if (item.score.isFinite()) item.score.coerceIn(0.5f, 5.0f) else 1.5f
            if (sb.isNotEmpty()) sb.append('\n')
            sb.append(clean).append(" :").append(String.format(Locale.US, "%.1f", score))
            written++
        }
        return sb.toString()
    }

    data class SherpaHotwordsDecision(
        val enableBeamSearch: Boolean,
        val modelingUnit: String = "",
        val formattedContent: String = "",
        val validLineCount: Int = 0,
        val reason: String = ""
    )

    /**
     * Verifies that a BPE vocab file is genuinely plain-text `bpe.vocab` and NOT a binary
     * SentencePiece protobuf (`bpe.model`), which causes Sherpa-ONNX C++ to call exit(-1).
     */
    fun isValidTextBpeVocab(fileName: String, headBytes: ByteArray): Boolean {
        if (!fileName.equals("bpe.vocab", ignoreCase = true)) return false
        if (headBytes.isEmpty()) return false
        for (b in headBytes) {
            val u = b.toInt() and 0xFF
            if (u == 0 || (u < 0x20 && u != 0x09 && u != 0x0A && u != 0x0D)) return false
        }
        val text = runCatching { String(headBytes, Charsets.UTF_8) }.getOrNull() ?: return false
        // Require at least one valid SentencePiece text vocab line: `<token><whitespace><finite-float>`.
        for (rawLine in text.lineSequence()) {
            val line = rawLine.trim()
            if (line.isEmpty()) continue
            val parts = line.split(Regex("\\s+"))
            if (parts.size == 2 && parts[0].isNotEmpty()) {
                val score = parts[1].toFloatOrNull()
                if (score != null && score.isFinite()) {
                    return true
                }
            }
        }
        return false
    }

    /**
     * Parses a complete plain-text `bpe.vocab` file (`<piece> <float-score>` per line).
     * Rejects binary/control-char corruption anywhere in the file and returns `emptySet()` fail-closed.
     */
    fun parseSherpaBpeVocabTokens(vocabText: String): Set<String> {
        if (vocabText.isBlank()) return emptySet()
        for (ch in vocabText) {
            val code = ch.code
            if (code == 0 || (code < 0x20 && code != 0x09 && code != 0x0A && code != 0x0D)) {
                return emptySet()
            }
        }
        val set = HashSet<String>(4096)
        for (rawLine in vocabText.lineSequence()) {
            val line = rawLine.trim()
            if (line.isEmpty()) continue
            val parts = line.split(Regex("\\s+"))
            if (parts.size != 2 || parts[0].isEmpty()) return emptySet()
            val score = parts[1].toFloatOrNull()
            if (score == null || !score.isFinite()) return emptySet()
            set.add(parts[0])
        }
        return set
    }

    private fun canSegmentAsciiRun(run: String, validPieces: Set<String>): Boolean {
        if (run.isEmpty() || validPieces.isEmpty()) return false
        val candidates = listOf(
            "\u2581" + run,
            "\u2581" + run.uppercase(Locale.ROOT),
            run,
            run.uppercase(Locale.ROOT)
        )
        for (target in candidates) {
            val n = target.length
            val dp = BooleanArray(n + 1)
            dp[0] = true
            for (i in 0 until n) {
                if (!dp[i]) continue
                for (j in i + 1..n) {
                    if (!dp[j] && validPieces.contains(target.substring(i, j))) {
                        dp[j] = true
                    }
                }
            }
            if (dp[n]) return true
        }
        return false
    }

    fun parseSherpaTokensSet(tokensText: String): Set<String> {
        if (tokensText.isBlank()) return emptySet()
        val set = HashSet<String>(4096)
        for (line in tokensText.lineSequence()) {
            val t = line.trim()
            if (t.isEmpty()) continue
            val sp = t.indexOfFirst { it == ' ' || it == '\t' }
            val sym = if (sp > 0) t.substring(0, sp) else t
            if (sym.isNotEmpty()) set.add(sym)
        }
        return set
    }

    private fun isCjkCodePoint(cp: Int): Boolean {
        return (cp in 0x4E00..0x9FFF) ||
            (cp in 0x3400..0x4DBF) ||
            (cp in 0xF900..0xFAFF)
    }

    /**
     * Fail-Closed gate before enabling Sherpa-ONNX `modified_beam_search` with a hotwords file.
     * Prevents native C++ `SHERPA_ONNX_EXIT(-1)` / `SIGABRT` process kills caused by:
     * - blank/unsupported `modeling_unit` (e.g. legacy pre-v1.2.0 `.installed.json`);
     * - `cjkchar+bpe` / `bpe` models lacking a verified full plain-text `bpe.vocab`;
     * - hotwords containing out-of-vocabulary CJK or BPE symbols not present in `tokens.txt`.
     */
    fun evaluateSherpaHotwordsSafety(
        modelingUnit: String,
        hasValidTextBpeVocab: Boolean,
        tokensSet: Set<String>,
        rawHotwordsContent: String,
        bpeVocabTokens: Set<String> = emptySet()
    ): SherpaHotwordsDecision {
        val unit = modelingUnit.trim().lowercase(Locale.ROOT)
        if (unit != "cjkchar" && unit != "cjkchar+bpe" && unit != "bpe") {
            return SherpaHotwordsDecision(enableBeamSearch = false, reason = "unsupported_modeling_unit:$unit")
        }
        val validBpeInTokens = if (unit.contains("bpe")) {
            if (!hasValidTextBpeVocab || bpeVocabTokens.isEmpty()) {
                return SherpaHotwordsDecision(enableBeamSearch = false, reason = "missing_text_bpe_vocab")
            }
            val inter = bpeVocabTokens.intersect(tokensSet)
            if (inter.isEmpty()) {
                return SherpaHotwordsDecision(enableBeamSearch = false, reason = "bpe_vocab_tokens_mismatch")
            }
            inter
        } else {
            emptySet()
        }
        if (tokensSet.isEmpty() || rawHotwordsContent.isBlank()) {
            return SherpaHotwordsDecision(enableBeamSearch = false, reason = "empty_tokens_or_hotwords")
        }

        val out = StringBuilder()
        var validCount = 0
        for (rawLine in rawHotwordsContent.lineSequence()) {
            val line = rawLine.trim()
            if (line.isEmpty()) continue
            var wordPart = line
            var scorePart = ""
            val colonIdx = line.lastIndexOf(':')
            if (colonIdx > 0) {
                val maybeScore = line.substring(colonIdx + 1).trim().toFloatOrNull()
                if (maybeScore != null) {
                    wordPart = line.substring(0, colonIdx).trim()
                    val safeScore = if (maybeScore.isFinite()) maybeScore.coerceIn(0.5f, 5.0f) else 1.5f
                    scorePart = " :" + String.format(Locale.US, "%.1f", safeScore)
                }
            }
            if (wordPart.isEmpty()) continue

            val formattedWord: String? = when (unit) {
                "cjkchar" -> {
                    val chars = mutableListOf<String>()
                    var ok = true
                    var i = 0
                    while (i < wordPart.length) {
                        val cp = wordPart.codePointAt(i)
                        val step = Character.charCount(cp)
                        i += step
                        if (Character.isWhitespace(cp)) continue
                        val sym = String(Character.toChars(cp))
                        if (!isCjkCodePoint(cp) || !tokensSet.contains(sym)) {
                            ok = false
                            break
                        }
                        chars.add(sym)
                    }
                    if (ok && chars.size >= 2) chars.joinToString(" ") else null
                }
                else -> {
                    // cjkchar+bpe / bpe: validate every CJK char is in tokensSet AND every ASCII/digit run
                    // can be fully segmented into pieces present in BOTH bpe.vocab and tokens.txt.
                    var ok = true
                    var validChars = 0
                    val asciiRun = StringBuilder()
                    fun flushAsciiRun(): Boolean {
                        if (asciiRun.isEmpty()) return true
                        val segOk = canSegmentAsciiRun(asciiRun.toString(), validBpeInTokens)
                        asciiRun.setLength(0)
                        return segOk
                    }
                    var i = 0
                    while (i < wordPart.length) {
                        val cp = wordPart.codePointAt(i)
                        val step = Character.charCount(cp)
                        i += step
                        if (Character.isWhitespace(cp)) {
                            if (!flushAsciiRun()) {
                                ok = false
                                break
                            }
                            continue
                        }
                        if (isCjkCodePoint(cp)) {
                            if (!flushAsciiRun() || !tokensSet.contains(String(Character.toChars(cp)))) {
                                ok = false
                                break
                            }
                            validChars++
                        } else if ((cp in 'a'.code..'z'.code) || (cp in 'A'.code..'Z'.code) || (cp in '0'.code..'9'.code)) {
                            asciiRun.append(cp.toChar())
                            validChars++
                        } else {
                            ok = false
                            break
                        }
                    }
                    if (ok && !flushAsciiRun()) ok = false
                    if (ok && validChars >= 2) wordPart else null
                }
            }

            if (!formattedWord.isNullOrEmpty()) {
                if (out.isNotEmpty()) out.append('\n')
                out.append(formattedWord).append(scorePart)
                validCount++
            }
        }

        if (validCount == 0) {
            return SherpaHotwordsDecision(enableBeamSearch = false, reason = "no_in_vocab_hotwords")
        }
        return SherpaHotwordsDecision(
            enableBeamSearch = true,
            modelingUnit = unit,
            formattedContent = out.toString(),
            validLineCount = validCount,
            reason = "ok"
        )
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

    /**
     * Plan A+ (UI spec REQ-085a-02): hide the low-frequency voice call button whenever the
     * composer has any non-blank draft text so the single-row toolbar immediately reclaims ~42dp
     * from the very first character (zero 9<->10 char flicker) and restores it once cleared/sent.
     */
    fun shouldShowVoiceCallButtonInComposer(
        isVoiceBeta: Boolean,
        isMainSession: Boolean,
        boundPid: Long,
        hasInstalledPack: Boolean,
        draftText: String
    ): Boolean {
        return isVoiceBeta && isMainSession && boundPid > 0L && hasInstalledPack && draftText.isBlank()
    }

    /**
     * Plan A+ compact fallback for extreme narrow screens / large font scales (e.g. 360dp @ 1.3x):
     * switches the polish pill label from "整理需求" to compact "整理" (while keeping full
     * contentDescription "AI 整理需求") whenever the full pill would exceed the available
     * single-row HorizontalScrollView width. Uses hysteresisPx to avoid boundary oscillation.
     */
    fun shouldUseCompactPolishLabel(
        availableWidthPx: Int,
        siblingToolsWidthPx: Int,
        fullLabelWidthPx: Int,
        polishMarginStartPx: Int,
        currentlyCompact: Boolean,
        hysteresisPx: Int = 0
    ): Boolean {
        if (availableWidthPx <= 0 || fullLabelWidthPx <= 0) {
            return currentlyCompact
        }
        val neededPx = siblingToolsWidthPx.coerceAtLeast(0) +
            polishMarginStartPx.coerceAtLeast(0) +
            fullLabelWidthPx
        return if (currentlyCompact) {
            neededPx + hysteresisPx.coerceAtLeast(0) > availableWidthPx
        } else {
            neededPx > availableWidthPx
        }
    }

    /**
     * Returns true when an active draft-undo banner should auto-dismiss because the composer
     * has been cleared (e.g. after sending or manually deleting all draft text) outside dictation.
     */
    fun shouldClearDraftUndoOnTextChange(
        isDictating: Boolean,
        currentText: String,
        hasLocalUndo: Boolean,
        hasServerUndoOrVisible: Boolean
    ): Boolean {
        if (isDictating) return false
        if (currentText.isNotBlank()) return false
        return hasLocalUndo || hasServerUndoOrVisible
    }
}
