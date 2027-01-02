package io.qzz.ifly.agychat.voice

import java.util.Arrays
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

/**
 * Pure-JVM state machine and concurrency primitives for on-device listening-phase speaker
 * verification ("仅本人可语音对话" / Owner Speaker Filter).
 *
 * Strictly aligns 1:1 with `voiceprint_speaker_filter_arch.md` v2.0 &
 * `voiceprint_speaker_filter_ui_design.md` v1.1:
 * - Zero Android runtime / `org.json.*` dependencies (100% pure-JVM testable across flavors).
 * - SPSC single-producer ring clear protocol: ONLY the audio capture thread calls
 *   [onListeningAudioFrame], [SpscFloatRingBuffer.write], and [SpscFloatRingBuffer.clearAndZero].
 * - 6-frame (240ms) pre-VAD lookback ring + 10ms (160-sample) linear fade-in on spliced speech.
 * - Independent [listeningNoiseTracker] (`alphaDown = 0.14f, alphaUp = 0.02f`, 15 non-speech
 *   frames cold-start convergence) completely isolated from [BargeInGate.noiseTracker].
 * - Per-epoch [UtteranceSvSlot] with bounded <= 80ms commit wait and leak-proof latch release.
 * - 3-zone SNR-adaptive scoring + 6 hard Fail-Open rules + 4s single-utterance grace after
 *   `auto_voiceprint` barge-in + 45s anti-lockout sliding window (>= 3 consecutive ignores).
 * - Anti-echo ignore-tone guard (`280ms` echo guard + `2500ms` cooldown).
 */
class ListeningSpeakerFilter(
    private val expectedModelId: String = VoiceprintMatcher.DEFAULT_MODEL_ID
) {

    companion object {
        const val SAMPLE_RATE_HZ = VoiceBargeInConfig.SAMPLE_RATE_HZ
        const val FRAME_DURATION_MS = VoiceBargeInConfig.FRAME_DURATION_MS
        const val FRAME_SAMPLES = VoiceBargeInConfig.FRAME_SAMPLES // 640 (40ms @ 16kHz)

        // Pre-VAD lookback + splice fade-in + empty-ASR idle reset
        const val PRE_VAD_RING_FRAMES = 6 // 6 * 40ms = 240ms
        const val SPLICE_FADE_IN_SAMPLES = 160 // 10ms @ 16kHz
        const val EMPTY_ASR_SILENCE_RESET_MS = 1_500L

        // Listening verification window & schedule
        const val MIN_VERIFY_SAMPLES = 12_800 // 800ms @ 16kHz (distinct from SPEAKING 6_400)
        const val WANT_SAMPLES_NORMAL_SNR = 16_000 // 1000ms @ 16kHz
        const val WANT_SAMPLES_MED_SNR = 19_200 // 1200ms @ 16kHz
        const val FIRST_VERIFY_SPEECH_MS = 960
        const val REPEAT_VERIFY_INTERVAL_MS = 1_000
        const val BUFFERING_SEND_MIN_SPEECH_MS = 800
        const val COMMIT_WAIT_TIMEOUT_MS = 80L

        // 3-zone decision thresholds (§4.1)
        const val NORMAL_SNR_THRESHOLD_DB = 12.0f
        const val NORMAL_OWNER_SCORE = 0.48f
        const val NORMAL_REJECT_SCORE = 0.38f
        const val MED_SNR_THRESHOLD_DB = 6.0f
        const val MED_OWNER_SCORE = 0.44f
        const val MED_REJECT_SCORE = 0.34f
        const val SHORT_UTTERANCE_MIN_SPEECH_MS = 800
        const val MED_SNR_MIN_SPEECH_MS = 1_000

        // Independent listening noise tracker (§1.3)
        const val LISTENING_NOISE_ALPHA_DOWN = 0.14f
        const val LISTENING_NOISE_ALPHA_UP = 0.02f
        const val NOISE_CONVERGENCE_MIN_NON_SPEECH_FRAMES = 15 // 600ms @ 40ms

        // Post-owner-barge-in single-utterance grace (§4.1)
        const val OWNER_BARGE_IN_GRACE_WINDOW_MS = 4_000L
        const val OWNER_BARGE_IN_GRACE_EXTREME_SPEECH_MS = 1_200
        const val OWNER_BARGE_IN_GRACE_EXTREME_REJECT_SCORE = 0.28f

        // Anti-lockout 45s sliding window (§4.3)
        const val ANTI_LOCKOUT_WINDOW_MS = 45_000L
        const val ANTI_LOCKOUT_THRESHOLD = 3

        // Anti-echo ignore tone guard (§2.1 / §5.3)
        const val IGNORE_TONE_DURATION_MS = 75
        const val IGNORE_TONE_GAIN = 0.12f
        const val IGNORE_TONE_ECHO_GUARD_MS = 280L
        const val IGNORE_TONE_COOLDOWN_MS = 2_500L

        // Circuit breaker (§2.1 / §4.2)
        const val SV_TIMEOUT_THRESHOLD_MS = 180L
        const val SV_CIRCUIT_BREAKER_STREAK = 3

        /**
         * Orthogonal activation matrix for barge-in voiceprint guard vs. listening speaker filter.
         * Keeps `svEngine` alive whenever EITHER mode is wanted, even if `autoBargeInEnabled == false`.
         */
        fun computeActivationState(
            supportedInBuild: Boolean,
            autoBargeInEnabled: Boolean,
            voiceprintBargeInEnabled: Boolean,
            voiceprintSpeakerFilterEnabled: Boolean,
            hasEnrolledProfile: Boolean,
            svEngineReady: Boolean,
            speakerFilterSessionBypassed: Boolean,
            circuitBroken: Boolean
        ): VoiceprintActivationState {
            val bargeInVpWanted = supportedInBuild &&
                autoBargeInEnabled &&
                voiceprintBargeInEnabled &&
                hasEnrolledProfile
            val listeningVpWanted = supportedInBuild &&
                voiceprintSpeakerFilterEnabled &&
                hasEnrolledProfile
            val svEngineWanted = bargeInVpWanted || listeningVpWanted
            val bargeInVoiceprintActive = bargeInVpWanted && svEngineReady && !circuitBroken
            val speakerFilterActive = listeningVpWanted &&
                svEngineReady &&
                !speakerFilterSessionBypassed &&
                !circuitBroken
            return VoiceprintActivationState(
                bargeInVpWanted = bargeInVpWanted,
                listeningVpWanted = listeningVpWanted,
                svEngineWanted = svEngineWanted,
                bargeInVoiceprintActive = bargeInVoiceprintActive,
                speakerFilterActive = speakerFilterActive
            )
        }

        /**
         * Validates whether an in-flight LISTENING verification request still corresponds to either
         * the live `utteranceEpoch` or the pre-increment `pendingCommitEpoch` snapshot.
         */
        fun isListeningEpochStillValid(
            requestEpoch: Long,
            currentUtteranceEpoch: Long,
            pendingCommitEpoch: Long
        ): Boolean {
            if (requestEpoch < 0L) return false
            return requestEpoch == currentUtteranceEpoch ||
                (pendingCommitEpoch >= 0L && requestEpoch == pendingCommitEpoch)
        }

        /**
         * Consumer-side safe window read for LISTENING verification:
         * checks `availableSamples() >= 12_800` first, clamps `copyLen = min(avail, want, scratchBuf.size)`,
         * and copies via [SpscFloatRingBuffer.copyLatestWindow].
         */
        fun readWindowForListening(
            svRingBuffer: SpscFloatRingBuffer,
            scratchBuf: FloatArray,
            avgSnrDb: Float
        ): Int {
            val avail = svRingBuffer.availableSamples()
            if (avail < MIN_VERIFY_SAMPLES) return 0
            val wantSamples = if (avgSnrDb.isFinite() && avgSnrDb < NORMAL_SNR_THRESHOLD_DB) {
                WANT_SAMPLES_MED_SNR
            } else {
                WANT_SAMPLES_NORMAL_SNR
            }
            val copyLen = minOf(avail, wantSamples, scratchBuf.size)
            if (copyLen < MIN_VERIFY_SAMPLES) return 0
            val copied = svRingBuffer.copyLatestWindow(scratchBuf, copyLen)
            if (copied < MIN_VERIFY_SAMPLES) {
                if (copied > 0) {
                    Arrays.fill(scratchBuf, 0, copied, 0f)
                }
                return 0
            }
            return copied
        }

        /**
         * Reads the listening PCM window, invokes [SpeakerVerifyEngine.extractEmbedding], and
         * unconditionally scrubs [scratchBuf] (and any temporary slice) in `finally`.
         */
        fun extractListeningEmbeddingAndZero(
            engine: SpeakerVerifyEngine,
            svRingBuffer: SpscFloatRingBuffer,
            scratchBuf: FloatArray,
            avgSnrDb: Float
        ): FloatArray? {
            val copied = readWindowForListening(svRingBuffer, scratchBuf, avgSnrDb)
            if (copied < MIN_VERIFY_SAMPLES) return null
            val windowSlice = if (copied == scratchBuf.size) scratchBuf else scratchBuf.copyOf(copied)
            return try {
                runCatching {
                    engine.extractEmbedding(windowSlice, SAMPLE_RATE_HZ)
                }.getOrNull()
            } finally {
                if (windowSlice !== scratchBuf) {
                    Arrays.fill(windowSlice, 0f)
                }
                Arrays.fill(scratchBuf, 0, copied, 0f)
            }
        }
    }

    enum class Verdict {
        OWNER_CONFIRMED,
        GRAY_ZONE_PASS,
        REJECT_OTHER_SPEAKER,
        FAIL_OPEN
    }

    enum class FailOpenReason {
        NONE,
        FILTER_INACTIVE,
        CIRCUIT_BROKEN,
        SESSION_BYPASSED,
        MANUAL_BYPASS,
        SAFETY_COMMAND,
        SHORT_UTTERANCE,
        HIGH_NOISE_OR_UNCONVERGED,
        OWNER_BARGE_IN_GRACE,
        INFERENCE_UNAVAILABLE_OR_TIMEOUT
    }

    data class VoiceprintActivationState(
        val bargeInVpWanted: Boolean,
        val listeningVpWanted: Boolean,
        val svEngineWanted: Boolean,
        val bargeInVoiceprintActive: Boolean,
        val speakerFilterActive: Boolean
    )

    data class UtteranceSvVerdict(
        val epoch: Long,
        val verdict: Verdict,
        val score: Float = Float.NaN,
        val centroidSim: Float = Float.NaN,
        val top1Sim: Float = Float.NaN,
        val avgSnrDb: Float = Float.NaN,
        val speechMs: Int = 0,
        val reason: FailOpenReason = FailOpenReason.NONE
    )

    /**
     * Per-epoch verification slot holding the bounded-wait [inFlightLatch] and atomic [verdictRef].
     */
    class UtteranceSvSlot(
        val epoch: Long,
        val inFlightLatch: CountDownLatch = CountDownLatch(1),
        val verdictRef: AtomicReference<UtteranceSvVerdict?> = AtomicReference(null)
    ) {
        fun completeInFlight() {
            inFlightLatch.countDown()
        }

        /**
         * Waits up to `min(timeoutMs, 80ms)` for an in-flight verification to settle.
         * Never throws; restores interrupt status and returns `false` on timeout/interrupt.
         */
        fun awaitInFlight(timeoutMs: Long = COMMIT_WAIT_TIMEOUT_MS): Boolean {
            val clamped = timeoutMs.coerceIn(0L, COMMIT_WAIT_TIMEOUT_MS)
            if (inFlightLatch.count == 0L) return true
            if (clamped == 0L) return false
            return try {
                inFlightLatch.await(clamped, TimeUnit.MILLISECONDS)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                false
            }
        }
    }

    /**
     * Dispatched by the audio thread (`iflyterm-voice-audio`) to the background SV worker
     * (`iflyterm-voice-sv`). Callers MUST invoke [complete] in `finally`, on early-exit, on queue
     * replacement, and on worker shutdown so [UtteranceSvSlot.awaitInFlight] never leaks.
     */
    data class ListeningSvRequest(
        val epoch: Long,
        val avgSnrDb: Float,
        val speechMs: Int,
        val wantSamples: Int,
        val slot: UtteranceSvSlot,
        val completionLatch: CountDownLatch = slot.inFlightLatch
    ) {
        fun complete() {
            completionLatch.countDown()
        }
    }

    /**
     * Leak-proof single-slot atomic request holder shared between producer and SV worker.
     * Replacing an unconsumed request or clearing on shutdown automatically releases the displaced
     * request's latch via [onReleased].
     */
    class SingleSlotSvRequestQueue<T>(
        private val onReleased: (T) -> Unit
    ) {
        private val ref = AtomicReference<T?>(null)

        fun offerReplacing(request: T) {
            val displaced = ref.getAndSet(request)
            if (displaced != null) {
                onReleased(displaced)
            }
        }

        fun poll(): T? = ref.getAndSet(null)

        fun clearAndRelease() {
            val pending = ref.getAndSet(null)
            if (pending != null) {
                onReleased(pending)
            }
        }

        fun peekForTest(): T? = ref.get()
    }

    /**
     * Zero-allocation-per-frame 6-frame (240ms) pre-VAD PCM lookback ring owned exclusively by the
     * audio capture thread (`iflyterm-voice-audio`).
     */
    class PreVadPcmRing(
        val maxFrames: Int = PRE_VAD_RING_FRAMES,
        val frameSamples: Int = FRAME_SAMPLES
    ) {
        private val frames = Array(maxFrames) { FloatArray(frameSamples) }
        private val lengths = IntArray(maxFrames)
        private val fadeScratch = FloatArray(frameSamples)
        private var writeIndex = 0
        private var count = 0

        fun bufferedFrameCount(): Int = count

        fun pushFrame(samples: FloatArray, length: Int = samples.size) {
            val n = length.coerceIn(0, minOf(samples.size, frameSamples))
            if (n == 0) return
            val dst = frames[writeIndex]
            System.arraycopy(samples, 0, dst, 0, n)
            if (n < frameSamples) {
                Arrays.fill(dst, n, frameSamples, 0f)
            }
            lengths[writeIndex] = n
            writeIndex = (writeIndex + 1) % maxFrames
            if (count < maxFrames) count++
        }

        /**
         * Drains buffered lookback frames oldest-first into [svRingBuffer], applying a linear
         * fade-in over the first [fadeInSamples] samples when [applyFadeIn] is true (spliced speech
         * segment after pause). Always scrubs internal buffers afterwards.
         *
         * Returns the total number of samples drained into [svRingBuffer].
         */
        fun drainTo(
            svRingBuffer: SpscFloatRingBuffer,
            applyFadeIn: Boolean,
            fadeInSamples: Int = SPLICE_FADE_IN_SAMPLES
        ): Int {
            if (count == 0) return 0
            val startIdx = if (count == maxFrames) writeIndex else 0
            var totalDrained = 0
            val effectiveFade = if (applyFadeIn) fadeInSamples.coerceAtLeast(0) else 0
            for (i in 0 until count) {
                val idx = (startIdx + i) % maxFrames
                val len = lengths[idx]
                if (len <= 0) continue
                val src = frames[idx]
                if (effectiveFade > 0 && totalDrained < effectiveFade) {
                    writeWithFadeIn(svRingBuffer, src, len, totalDrained, effectiveFade)
                } else {
                    svRingBuffer.write(src, len)
                }
                totalDrained += len
            }
            clearAndZero()
            return totalDrained
        }

        /**
         * Writes a single live frame into [svRingBuffer] with a linear fade-in over its first
         * [fadeInSamples] samples (used when splicing with an empty pre-VAD ring).
         */
        fun writeSingleFrameWithFadeIn(
            svRingBuffer: SpscFloatRingBuffer,
            samples: FloatArray,
            length: Int,
            fadeInSamples: Int = SPLICE_FADE_IN_SAMPLES
        ) {
            val n = length.coerceIn(0, minOf(samples.size, frameSamples))
            if (n == 0) return
            writeWithFadeIn(svRingBuffer, samples, n, alreadyFaded = 0, totalFadeSamples = fadeInSamples)
        }

        private fun writeWithFadeIn(
            svRingBuffer: SpscFloatRingBuffer,
            src: FloatArray,
            len: Int,
            alreadyFaded: Int,
            totalFadeSamples: Int
        ) {
            try {
                for (j in 0 until len) {
                    val sampleIdx = alreadyFaded + j
                    val gain = if (sampleIdx < totalFadeSamples && totalFadeSamples > 0) {
                        (sampleIdx + 1).toFloat() / totalFadeSamples.toFloat()
                    } else {
                        1.0f
                    }
                    fadeScratch[j] = src[j] * gain
                }
                svRingBuffer.write(fadeScratch, len)
            } finally {
                Arrays.fill(fadeScratch, 0, len, 0f)
            }
        }

        fun clearAndZero() {
            for (f in frames) {
                Arrays.fill(f, 0f)
            }
            Arrays.fill(lengths, 0)
            Arrays.fill(fadeScratch, 0f)
            writeIndex = 0
            count = 0
        }
    }

    data class FrameProcessResult(
        val clearedRing: Boolean = false,
        val emptyAsrResetTriggered: Boolean = false,
        val dispatchRequest: ListeningSvRequest? = null,
        val frameRmsDbfs: Float = -96f,
        val frameSnrDb: Float = -40f,
        val utteranceSpeechMs: Int = 0
    )

    data class CommitGateDecision(
        val verdict: Verdict,
        val score: Float = Float.NaN,
        val avgSnrDb: Float = Float.NaN,
        val speechMs: Int = 0,
        val failOpenReason: FailOpenReason = FailOpenReason.NONE,
        val consecutiveIgnoreCount: Int = 0,
        val shouldTriggerAntiLockout: Boolean = false
    ) {
        val shouldReject: Boolean get() = verdict == Verdict.REJECT_OTHER_SPEAKER
        val shouldAccept: Boolean get() = !shouldReject
    }

    /**
     * Anti-echo guard for the optional soft low-pitched ignore tone (`USAGE_VOICE_COMMUNICATION`).
     * Enforces >= 2500ms cooldown, 280ms echo guard refresh, and suppression during mute / focus loss.
     */
    class IgnoreToneGuard {
        private val lock = Any()
        private var lastPlayedAtMs: Long = 0L

        data class Decision(
            val shouldPlay: Boolean,
            val nextEchoGuardUntilMs: Long
        )

        fun tryAcquirePlay(
            nowMs: Long,
            ignoreToneEnabled: Boolean,
            audioFocusLost: Boolean,
            micMuted: Boolean,
            isListeningPhase: Boolean,
            currentEchoGuardUntilMs: Long
        ): Decision {
            if (!ignoreToneEnabled || audioFocusLost || micMuted || !isListeningPhase) {
                return Decision(shouldPlay = false, nextEchoGuardUntilMs = currentEchoGuardUntilMs)
            }
            synchronized(lock) {
                if (lastPlayedAtMs > 0L && (nowMs - lastPlayedAtMs) < IGNORE_TONE_COOLDOWN_MS) {
                    return Decision(shouldPlay = false, nextEchoGuardUntilMs = currentEchoGuardUntilMs)
                }
                lastPlayedAtMs = nowMs
                val nextGuard = maxOf(currentEchoGuardUntilMs, nowMs + IGNORE_TONE_ECHO_GUARD_MS)
                return Decision(shouldPlay = true, nextEchoGuardUntilMs = nextGuard)
            }
        }

        fun reset() {
            synchronized(lock) {
                lastPlayedAtMs = 0L
            }
        }
    }

    /**
     * Tracks consecutive slow/failed SV inferences (`emb == null || costMs > 180ms` for 3 streak)
     * and trips the voiceprint circuit breaker across both barge-in and listening filter modes.
     */
    class SvCircuitBreaker(
        private val timeoutThresholdMs: Long = SV_TIMEOUT_THRESHOLD_MS,
        private val maxConsecutiveFailures: Int = SV_CIRCUIT_BREAKER_STREAK
    ) {
        private val lock = Any()
        private var consecutiveFailures: Int = 0
        @Volatile
        private var broken: Boolean = false

        fun isBroken(): Boolean = broken

        fun consecutiveFailureStreak(): Int = synchronized(lock) { consecutiveFailures }

        /**
         * Records one inference outcome. Returns `true` if this call caused or keeps the breaker tripped.
         */
        fun record(embeddingPresent: Boolean, costMs: Long): Boolean {
            synchronized(lock) {
                if (!embeddingPresent || costMs > timeoutThresholdMs) {
                    consecutiveFailures++
                    if (consecutiveFailures >= maxConsecutiveFailures) {
                        broken = true
                    }
                } else {
                    consecutiveFailures = 0
                }
                return broken
            }
        }

        fun reset() {
            synchronized(lock) {
                consecutiveFailures = 0
                broken = false
            }
        }
    }

    // Independent noise tracker strictly isolated from BargeInGate.noiseTracker (§1.3)
    val listeningNoiseTracker = AdaptiveNoiseFloorTracker(
        initialDbfs = AdaptiveNoiseFloorTracker.DEFAULT_INITIAL_DBFS,
        alphaDown = LISTENING_NOISE_ALPHA_DOWN,
        alphaUp = LISTENING_NOISE_ALPHA_UP
    )

    val ignoreToneGuard = IgnoreToneGuard()
    val circuitBreaker = SvCircuitBreaker()

    // Producer-only (iflyterm-voice-audio thread) utterance state
    private val preVadRing = PreVadPcmRing(PRE_VAD_RING_FRAMES, FRAME_SAMPLES)
    private var observedUtteranceEpoch: Long = -1L
    private var prevSpeechDetected: Boolean = false
    private var utteranceHasWrittenSpeech: Boolean = false
    private var emptyAsrSilentSinceMs: Long = 0L
    private var lastVerifyTriggeredSpeechMs: Int = -1
    private var verifyTriggerCountForEpoch: Int = 0

    // Snapshot of current utterance acoustic stats (written by audio thread, read by commit gate)
    private val utteranceMetaLock = Any()
    private var utteranceEpochForMeta: Long = -1L
    private var utteranceVadSpeechMs: Int = 0
    private var speechSnrAccum: Float = 0f
    private var speechSnrSamples: Int = 0
    private var lastNonSpeechObservedSnapshot: Int = 0

    // Active per-epoch verification slot (published by audio thread, read by SV & commit threads)
    val activeUtteranceSvSlot = AtomicReference<UtteranceSvSlot?>(null)

    // Session-level bypass flag (cleared on hangup and ACTION_REFRESH_PREFS)
    private val sessionBypassedFlag = AtomicBoolean(false)

    // Post-owner-barge-in single-utterance grace (§4.1)
    private val graceLock = Any()
    private var recentOwnerBargeInAtMs: Long = 0L
    private var ownerBargeInGraceConsumed: Boolean = true

    // 45s sliding window for consecutive non-owner ignores (§4.3)
    private val ignoreWindowLock = Any()
    private val recentIgnoreTimestamps = ArrayDeque<Long>()

    // Cross-call monotonic event sequence helper (service companion also maintains its own AtomicLong)
    private val monotonicIgnoreSeq = AtomicLong(0L)

    fun nextSpeakerIgnoredEventSeq(): Long = monotonicIgnoreSeq.incrementAndGet()

    fun currentSpeakerIgnoredEventSeq(): Long = monotonicIgnoreSeq.get()

    fun isSessionBypassed(): Boolean = sessionBypassedFlag.get()

    fun setSessionBypassed(bypassed: Boolean) {
        sessionBypassedFlag.set(bypassed)
    }

    /**
     * Records a confirmed `auto_voiceprint` barge-in transition to LISTENING, arming the 4s
     * single-utterance grace window for the immediately following utterance only.
     */
    fun onOwnerBargeInConfirmed(nowMs: Long) {
        synchronized(graceLock) {
            recentOwnerBargeInAtMs = nowMs
            ownerBargeInGraceConsumed = false
        }
    }

    /**
     * Resets session-scoped bypass & anti-lockout counters when user refreshes preferences
     * (e.g., toggles filter/sensitivity or returns from re-enrollment).
     */
    fun onPrefsRefreshed() {
        sessionBypassedFlag.set(false)
        clearConsecutiveIgnores()
    }

    /**
     * Resets per-call state on call end/restart. Preserves [monotonicIgnoreSeq] so cross-call
     * UI surfaces never miss early events on subsequent calls.
     */
    fun onCallEnded() {
        sessionBypassedFlag.set(false)
        clearConsecutiveIgnores()
        ignoreToneGuard.reset()
        circuitBreaker.reset()
        synchronized(graceLock) {
            recentOwnerBargeInAtMs = 0L
            ownerBargeInGraceConsumed = true
        }
        activeUtteranceSvSlot.getAndSet(null)?.completeInFlight()
        observedUtteranceEpoch = -1L
        listeningNoiseTracker.reset()
        preVadRing.clearAndZero()
        synchronized(utteranceMetaLock) {
            utteranceEpochForMeta = -1L
            utteranceVadSpeechMs = 0
            speechSnrAccum = 0f
            speechSnrSamples = 0
            lastNonSpeechObservedSnapshot = 0
        }
    }

    fun clearConsecutiveIgnores() {
        synchronized(ignoreWindowLock) {
            recentIgnoreTimestamps.clear()
        }
    }

    fun consecutiveIgnoreCount(nowMs: Long): Int {
        synchronized(ignoreWindowLock) {
            pruneIgnoreWindowLocked(nowMs)
            return recentIgnoreTimestamps.size
        }
    }

    /**
     * Producer-only (`iflyterm-voice-audio` thread): resets per-utterance counters and releases
     * any superseded slot latch when switching to [newEpoch].
     */
    fun resetUtteranceState(newEpoch: Long) {
        preVadRing.clearAndZero()
        prevSpeechDetected = false
        utteranceHasWrittenSpeech = false
        emptyAsrSilentSinceMs = 0L
        lastVerifyTriggeredSpeechMs = -1
        verifyTriggerCountForEpoch = 0
        val prev = activeUtteranceSvSlot.get()
        if (prev != null && prev.epoch != newEpoch) {
            if (activeUtteranceSvSlot.compareAndSet(prev, null)) {
                prev.completeInFlight()
            }
        }
        synchronized(utteranceMetaLock) {
            utteranceEpochForMeta = newEpoch
            utteranceVadSpeechMs = 0
            speechSnrAccum = 0f
            speechSnrSamples = 0
        }
    }

    /**
     * Producer-only (`iflyterm-voice-audio` thread): processes one 40ms PCM frame during
     * `LISTENING` / `BUFFERING_SEND`.
     *
     * Guarantees:
     * - SPSC single-producer ownership: ONLY this method writes or clears [svRingBuffer].
     * - Updates independent [listeningNoiseTracker] only after [echoGuardUntilMs].
     * - Buffers up to 6 frames (240ms) pre-VAD lookback and drains on speech rising edge with
     *   10ms linear fade-in when splicing after a pause.
     * - Auto-clears [svRingBuffer] when `partialTextBlank && !speechDetected` persists >= 1500ms.
     * - Schedules verification at >= 960ms, every +1000ms until OWNER_CONFIRMED, or upon entering
     *   `BUFFERING_SEND` with >= 800ms speech.
     */
    fun onListeningAudioFrame(
        epoch: Long,
        forceReset: Boolean,
        samples: FloatArray,
        length: Int = samples.size,
        speechDetected: Boolean,
        partialTextBlank: Boolean,
        inBufferingSend: Boolean,
        nowMs: Long,
        echoGuardUntilMs: Long,
        svRingBuffer: SpscFloatRingBuffer,
        filterActive: Boolean
    ): FrameProcessResult {
        var clearedRing = false
        var emptyAsrReset = false

        // 1. SPSC single-producer epoch / external reset sync
        if (epoch != observedUtteranceEpoch || forceReset) {
            svRingBuffer.clearAndZero()
            resetUtteranceState(epoch)
            observedUtteranceEpoch = epoch
            clearedRing = true
        }

        // 2. Echo guard window: never pollute listeningNoiseTracker or feed PCM
        if (nowMs < echoGuardUntilMs) {
            return FrameProcessResult(
                clearedRing = clearedRing,
                utteranceSpeechMs = currentUtteranceSpeechMs(epoch)
            )
        }

        // 3. Independent listening noise floor update (strictly separate from BargeInGate.noiseTracker)
        val n = length.coerceIn(0, samples.size)
        val rmsDbfs = AdaptiveNoiseFloorTracker.computeFrameRmsDbfs(samples, n)
        val frameSnrDb = listeningNoiseTracker.computeSnrDb(rmsDbfs)
        listeningNoiseTracker.update(rmsDbfs, isSpeechFrame = speechDetected)
        val nonSpeechNow = listeningNoiseTracker.nonSpeechFramesObserved()
        synchronized(utteranceMetaLock) {
            lastNonSpeechObservedSnapshot = nonSpeechNow
        }

        if (!filterActive) {
            return FrameProcessResult(
                clearedRing = clearedRing,
                frameRmsDbfs = rmsDbfs,
                frameSnrDb = frameSnrDb,
                utteranceSpeechMs = currentUtteranceSpeechMs(epoch)
            )
        }

        // 4. Empty-ASR silence >= 1500ms auto-clear (prevents bystander cough + owner short-word splicing)
        if (partialTextBlank && !speechDetected) {
            if (utteranceHasWrittenSpeech || svRingBuffer.availableSamples() > 0) {
                if (emptyAsrSilentSinceMs == 0L) {
                    emptyAsrSilentSinceMs = nowMs
                } else if ((nowMs - emptyAsrSilentSinceMs) >= EMPTY_ASR_SILENCE_RESET_MS) {
                    svRingBuffer.clearAndZero()
                    resetUtteranceState(epoch)
                    activeUtteranceSvSlot.getAndSet(null)?.completeInFlight()
                    clearedRing = true
                    emptyAsrReset = true
                }
            } else {
                emptyAsrSilentSinceMs = 0L
            }
        } else {
            emptyAsrSilentSinceMs = 0L
        }

        // 5. Pre-VAD lookback & speech writing (no tail bridge added)
        if (speechDetected) {
            val risingEdge = !prevSpeechDetected
            if (risingEdge) {
                val isSplicedSegment = utteranceHasWrittenSpeech
                val drained = preVadRing.drainTo(
                    svRingBuffer = svRingBuffer,
                    applyFadeIn = isSplicedSegment,
                    fadeInSamples = SPLICE_FADE_IN_SAMPLES
                )
                if (drained == 0 && isSplicedSegment) {
                    preVadRing.writeSingleFrameWithFadeIn(
                        svRingBuffer = svRingBuffer,
                        samples = samples,
                        length = n,
                        fadeInSamples = SPLICE_FADE_IN_SAMPLES
                    )
                } else {
                    svRingBuffer.write(samples, n)
                }
            } else {
                svRingBuffer.write(samples, n)
            }
            utteranceHasWrittenSpeech = true
            synchronized(utteranceMetaLock) {
                if (utteranceEpochForMeta != epoch) {
                    utteranceEpochForMeta = epoch
                    utteranceVadSpeechMs = 0
                    speechSnrAccum = 0f
                    speechSnrSamples = 0
                }
                utteranceVadSpeechMs += FRAME_DURATION_MS
                if (frameSnrDb.isFinite()) {
                    speechSnrAccum += frameSnrDb
                    speechSnrSamples++
                }
            }
        } else if (!emptyAsrReset) {
            preVadRing.pushFrame(samples, n)
        }
        prevSpeechDetected = speechDetected

        // 6. Decide whether to dispatch async SV verification
        val speechMs: Int
        val avgSnrDb: Float
        synchronized(utteranceMetaLock) {
            speechMs = utteranceVadSpeechMs
            avgSnrDb = if (speechSnrSamples > 0) {
                speechSnrAccum / speechSnrSamples.toFloat()
            } else {
                frameSnrDb
            }
        }

        val currentSlot = activeUtteranceSvSlot.get()
        val alreadyLockedOwner = currentSlot != null &&
            currentSlot.epoch == epoch &&
            currentSlot.verdictRef.get()?.verdict == Verdict.OWNER_CONFIRMED
        if (alreadyLockedOwner) {
            return FrameProcessResult(
                clearedRing = clearedRing,
                emptyAsrResetTriggered = emptyAsrReset,
                frameRmsDbfs = rmsDbfs,
                frameSnrDb = frameSnrDb,
                utteranceSpeechMs = speechMs
            )
        }

        val canVerifyByNoise = isNoiseTrackerConverged() &&
            avgSnrDb.isFinite() &&
            avgSnrDb >= MED_SNR_THRESHOLD_DB
        val isMedSnr = avgSnrDb.isFinite() && avgSnrDb < NORMAL_SNR_THRESHOLD_DB
        val firstVerifyMinMs = if (isMedSnr) MED_SNR_MIN_SPEECH_MS else FIRST_VERIFY_SPEECH_MS
        val bufferingVerifyMinMs = if (isMedSnr) MED_SNR_MIN_SPEECH_MS else BUFFERING_SEND_MIN_SPEECH_MS
        val avail = svRingBuffer.availableSamples()
        val shouldDispatch = canVerifyByNoise && avail >= MIN_VERIFY_SAMPLES && when {
            verifyTriggerCountForEpoch == 0 && speechMs >= firstVerifyMinMs -> true
            verifyTriggerCountForEpoch == 0 && inBufferingSend && speechMs >= bufferingVerifyMinMs -> true
            verifyTriggerCountForEpoch > 0 &&
                lastVerifyTriggeredSpeechMs >= 0 &&
                (speechMs - lastVerifyTriggeredSpeechMs) >= REPEAT_VERIFY_INTERVAL_MS -> true
            else -> false
        }

        var request: ListeningSvRequest? = null
        if (shouldDispatch) {
            val wantSamples = if (avgSnrDb.isFinite() && avgSnrDb < NORMAL_SNR_THRESHOLD_DB) {
                WANT_SAMPLES_MED_SNR
            } else {
                WANT_SAMPLES_NORMAL_SNR
            }
            val sharedVerdictRef: AtomicReference<UtteranceSvVerdict?> = if (currentSlot != null && currentSlot.epoch == epoch) {
                currentSlot.verdictRef
            } else {
                AtomicReference<UtteranceSvVerdict?>(null)
            }
            val newSlot = UtteranceSvSlot(
                epoch = epoch,
                inFlightLatch = CountDownLatch(1),
                verdictRef = sharedVerdictRef
            )
            val prevSlot = activeUtteranceSvSlot.getAndSet(newSlot)
            if (prevSlot != null && prevSlot !== newSlot) {
                // Release any superseded in-flight latch so commit gate never stalls on stale latch.
                prevSlot.completeInFlight()
            }
            lastVerifyTriggeredSpeechMs = speechMs
            verifyTriggerCountForEpoch++
            request = ListeningSvRequest(
                epoch = epoch,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                wantSamples = wantSamples,
                slot = newSlot
            )
        }

        return FrameProcessResult(
            clearedRing = clearedRing,
            emptyAsrResetTriggered = emptyAsrReset,
            dispatchRequest = request,
            frameRmsDbfs = rmsDbfs,
            frameSnrDb = frameSnrDb,
            utteranceSpeechMs = speechMs
        )
    }

    /**
     * Background SV worker (`iflyterm-voice-sv` thread): scores [probeEmbedding] against [profile]
     * using [VoiceprintMatcher.fuseScoreValidated] and publishes the result into `request.slot`
     * while enforcing single-utterance Owner Sticky locking.
     */
    fun evaluateListeningEmbedding(
        request: ListeningSvRequest,
        probeEmbedding: FloatArray?,
        profile: VoiceprintMatcher.OwnerVoiceprintProfile?,
        noiseConverged: Boolean = isNoiseTrackerConverged()
    ): UtteranceSvVerdict {
        val existing = request.slot.verdictRef.get()
        if (existing != null && existing.verdict == Verdict.OWNER_CONFIRMED) {
            return existing
        }

        val computed = scoreEmbeddingThreeZone(
            epoch = request.epoch,
            probeEmbedding = probeEmbedding,
            profile = profile,
            avgSnrDb = request.avgSnrDb,
            speechMs = request.speechMs,
            noiseConverged = noiseConverged
        )

        // Atomic publish preserving OWNER_CONFIRMED sticky invariant
        while (true) {
            val cur = request.slot.verdictRef.get()
            if (cur != null && cur.verdict == Verdict.OWNER_CONFIRMED) {
                return cur
            }
            if (request.slot.verdictRef.compareAndSet(cur, computed)) {
                return computed
            }
        }
    }

    /**
     * Pure 3-zone mathematical classifier (§4.1) using [VoiceprintMatcher.fuseScoreValidated].
     */
    fun scoreEmbeddingThreeZone(
        epoch: Long,
        probeEmbedding: FloatArray?,
        profile: VoiceprintMatcher.OwnerVoiceprintProfile?,
        avgSnrDb: Float,
        speechMs: Int,
        noiseConverged: Boolean
    ): UtteranceSvVerdict {
        if (!VoiceprintMatcher.isProfileCompatible(profile, expectedModelId = expectedModelId, expectedDim = 0)) {
            return UtteranceSvVerdict(
                epoch = epoch,
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                reason = FailOpenReason.FILTER_INACTIVE
            )
        }
        if (!noiseConverged || !avgSnrDb.isFinite() || avgSnrDb < MED_SNR_THRESHOLD_DB) {
            return UtteranceSvVerdict(
                epoch = epoch,
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                reason = FailOpenReason.HIGH_NOISE_OR_UNCONVERGED
            )
        }
        val minSpeechMs = if (avgSnrDb >= NORMAL_SNR_THRESHOLD_DB) {
            SHORT_UTTERANCE_MIN_SPEECH_MS
        } else {
            MED_SNR_MIN_SPEECH_MS
        }
        if (speechMs < minSpeechMs) {
            return UtteranceSvVerdict(
                epoch = epoch,
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                reason = FailOpenReason.SHORT_UTTERANCE
            )
        }
        val fused = VoiceprintMatcher.fuseScoreValidated(probeEmbedding, profile, expectedModelId = expectedModelId)
            ?: return UtteranceSvVerdict(
                epoch = epoch,
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                reason = FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT
            )
        val (score, cSim, top1) = fused
        val ownerThreshold: Float
        val rejectThreshold: Float
        if (avgSnrDb >= NORMAL_SNR_THRESHOLD_DB) {
            ownerThreshold = NORMAL_OWNER_SCORE
            rejectThreshold = NORMAL_REJECT_SCORE
        } else {
            ownerThreshold = MED_OWNER_SCORE
            rejectThreshold = MED_REJECT_SCORE
        }
        val verdict = when {
            score >= ownerThreshold -> Verdict.OWNER_CONFIRMED
            score >= rejectThreshold -> Verdict.GRAY_ZONE_PASS
            else -> Verdict.REJECT_OTHER_SPEAKER
        }
        return UtteranceSvVerdict(
            epoch = epoch,
            verdict = verdict,
            score = score,
            centroidSim = cSim,
            top1Sim = top1,
            avgSnrDb = avgSnrDb,
            speechMs = speechMs,
            reason = FailOpenReason.NONE
        )
    }

    /**
     * Commit-time gate invoked inside `commitCurrentUtterance` AFTER non-empty check and safety
     * control commands (hangup / stop-broadcast), using the pre-increment [committedEpoch].
     *
     * Waits at most `<= 80ms` for an already in-flight verification of [committedEpoch]; never
     * dispatches a fresh request at commit time. All exceptions/timeouts/short-words/high-noise
     * Fail-Open silently.
     */
    fun evaluateCommitGate(
        committedEpoch: Long,
        nowMs: Long,
        filterActive: Boolean,
        sessionBypassed: Boolean = sessionBypassedFlag.get(),
        bypassSpeakerFilter: Boolean = false,
        isSafetyControlCommand: Boolean = false,
        circuitBroken: Boolean = circuitBreaker.isBroken(),
        waitTimeoutMs: Long = COMMIT_WAIT_TIMEOUT_MS
    ): CommitGateDecision {
        // F4: local high-priority safety control words always pass
        if (isSafetyControlCommand) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                failOpenReason = FailOpenReason.SAFETY_COMMAND,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }
        // F6: explicit manual send (PTT release / manual send button) bypasses speaker filter
        if (bypassSpeakerFilter) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                failOpenReason = FailOpenReason.MANUAL_BYPASS,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }
        // F6: current-call temporary bypass
        if (sessionBypassed) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                failOpenReason = FailOpenReason.SESSION_BYPASSED,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }
        // F1: circuit breaker or inactive filter
        if (circuitBroken) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                failOpenReason = FailOpenReason.CIRCUIT_BROKEN,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }
        if (!filterActive) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                failOpenReason = FailOpenReason.FILTER_INACTIVE,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        // Consume single-utterance post-owner-barge-in grace on this first real utterance
        val graceEligible = consumeOwnerBargeInGraceIfActive(nowMs)

        val speechMs: Int
        val avgSnrDb: Float
        val noiseConverged: Boolean
        synchronized(utteranceMetaLock) {
            if (utteranceEpochForMeta == committedEpoch) {
                speechMs = utteranceVadSpeechMs
                avgSnrDb = if (speechSnrSamples > 0) {
                    speechSnrAccum / speechSnrSamples.toFloat()
                } else {
                    Float.NaN
                }
            } else {
                speechMs = 0
                avgSnrDb = Float.NaN
            }
            noiseConverged = lastNonSpeechObservedSnapshot >= NOISE_CONVERGENCE_MIN_NON_SPEECH_FRAMES
        }

        // F3: short utterance protection (<800ms) -> 0ms wait, immediate Fail-Open
        if (speechMs < SHORT_UTTERANCE_MIN_SPEECH_MS) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                failOpenReason = FailOpenReason.SHORT_UTTERANCE,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        // F5: heavy noise (<6dB) or cold-start noise floor unconverged (<15 non-speech frames)
        if (!noiseConverged || !avgSnrDb.isFinite() || avgSnrDb < MED_SNR_THRESHOLD_DB) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                failOpenReason = FailOpenReason.HIGH_NOISE_OR_UNCONVERGED,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        // Medium noise (6..12dB) requires >= 1000ms before rejecting
        if (avgSnrDb < NORMAL_SNR_THRESHOLD_DB && speechMs < MED_SNR_MIN_SPEECH_MS) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                failOpenReason = FailOpenReason.SHORT_UTTERANCE,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        // Look up in-flight slot bound strictly to committedEpoch
        val slot = activeUtteranceSvSlot.get()
        if (slot == null || slot.epoch != committedEpoch) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                failOpenReason = FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        var v = slot.verdictRef.get()
        if (v == null || v.verdict != Verdict.OWNER_CONFIRMED) {
            val settled = slot.awaitInFlight(waitTimeoutMs)
            v = slot.verdictRef.get()
            if (!settled && v == null) {
                return CommitGateDecision(
                    verdict = Verdict.FAIL_OPEN,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT,
                    consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
                )
            }
        }

        if (v == null) {
            return CommitGateDecision(
                verdict = Verdict.FAIL_OPEN,
                avgSnrDb = avgSnrDb,
                speechMs = speechMs,
                failOpenReason = FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT,
                consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
            )
        }

        // Apply post-owner-barge-in single-utterance grace unless extreme takeover (>=1200ms && score < 0.28)
        if (v.verdict == Verdict.REJECT_OTHER_SPEAKER && graceEligible) {
            val extremeTakeover = speechMs >= OWNER_BARGE_IN_GRACE_EXTREME_SPEECH_MS &&
                v.score.isFinite() &&
                v.score < OWNER_BARGE_IN_GRACE_EXTREME_REJECT_SCORE
            if (!extremeTakeover) {
                return CommitGateDecision(
                    verdict = Verdict.FAIL_OPEN,
                    score = v.score,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = FailOpenReason.OWNER_BARGE_IN_GRACE,
                    consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs)
                )
            }
        }

        return when (v.verdict) {
            Verdict.OWNER_CONFIRMED -> {
                clearConsecutiveIgnores()
                CommitGateDecision(
                    verdict = Verdict.OWNER_CONFIRMED,
                    score = v.score,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = FailOpenReason.NONE,
                    consecutiveIgnoreCount = 0,
                    shouldTriggerAntiLockout = false
                )
            }
            Verdict.GRAY_ZONE_PASS -> {
                CommitGateDecision(
                    verdict = Verdict.GRAY_ZONE_PASS,
                    score = v.score,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = FailOpenReason.NONE,
                    consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs),
                    shouldTriggerAntiLockout = false
                )
            }
            Verdict.FAIL_OPEN -> {
                CommitGateDecision(
                    verdict = Verdict.FAIL_OPEN,
                    score = v.score,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = v.reason,
                    consecutiveIgnoreCount = consecutiveIgnoreCount(nowMs),
                    shouldTriggerAntiLockout = false
                )
            }
            Verdict.REJECT_OTHER_SPEAKER -> {
                val count = recordIgnoreAndCount(nowMs)
                CommitGateDecision(
                    verdict = Verdict.REJECT_OTHER_SPEAKER,
                    score = v.score,
                    avgSnrDb = avgSnrDb,
                    speechMs = speechMs,
                    failOpenReason = FailOpenReason.NONE,
                    consecutiveIgnoreCount = count,
                    shouldTriggerAntiLockout = count >= ANTI_LOCKOUT_THRESHOLD
                )
            }
        }
    }

    /**
     * Used during `stopSessionAndSelf` hangup draft handoff (§4.2) to prevent a bystander's
     * rejected live partial from being saved into `ChatSessionStore`.
     */
    fun isEpochRejectedOtherSpeaker(epoch: Long): Boolean {
        val slot = activeUtteranceSvSlot.get() ?: return false
        return slot.epoch == epoch && slot.verdictRef.get()?.verdict == Verdict.REJECT_OTHER_SPEAKER
    }

    fun isNoiseTrackerConverged(): Boolean =
        listeningNoiseTracker.isConverged(NOISE_CONVERGENCE_MIN_NON_SPEECH_FRAMES)

    fun currentUtteranceSpeechMs(epoch: Long): Int = synchronized(utteranceMetaLock) {
        if (utteranceEpochForMeta == epoch) utteranceVadSpeechMs else 0
    }

    fun preVadBufferedFrames(): Int = preVadRing.bufferedFrameCount()

    private fun consumeOwnerBargeInGraceIfActive(nowMs: Long): Boolean {
        synchronized(graceLock) {
            if (ownerBargeInGraceConsumed || recentOwnerBargeInAtMs <= 0L) {
                return false
            }
            ownerBargeInGraceConsumed = true
            val delta = nowMs - recentOwnerBargeInAtMs
            return delta in 0L..OWNER_BARGE_IN_GRACE_WINDOW_MS
        }
    }

    private fun recordIgnoreAndCount(nowMs: Long): Int {
        synchronized(ignoreWindowLock) {
            pruneIgnoreWindowLocked(nowMs)
            recentIgnoreTimestamps.addLast(nowMs)
            return recentIgnoreTimestamps.size
        }
    }

    private fun pruneIgnoreWindowLocked(nowMs: Long) {
        while (recentIgnoreTimestamps.isNotEmpty()) {
            val oldest = recentIgnoreTimestamps.first()
            if (nowMs - oldest > ANTI_LOCKOUT_WINDOW_MS) {
                recentIgnoreTimestamps.removeFirst()
            } else {
                break
            }
        }
    }
}
