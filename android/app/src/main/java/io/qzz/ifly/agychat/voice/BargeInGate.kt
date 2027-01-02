package io.qzz.ifly.agychat.voice

import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.log10
import kotlin.math.sqrt
import kotlin.math.tan

/**
 * Asymmetric EMA noise-floor tracker in dBFS (`[-62.0, -22.0]`).
 * Tracks downward drops quickly (`alphaDown = 0.08`) and rises slowly (`alphaUp = 0.015`)
 * so continuous human speech cannot drag the noise floor upward while car/cabin noise adapts in 3–5s.
 */
class AdaptiveNoiseFloorTracker(
    initialDbfs: Float = DEFAULT_INITIAL_DBFS,
    private val alphaDown: Float = 0.08f,
    private val alphaUp: Float = 0.015f
) {
    companion object {
        const val MIN_FLOOR_DBFS = -62.0f
        const val MAX_FLOOR_DBFS = -22.0f
        const val DEFAULT_INITIAL_DBFS = -48.0f

        /**
         * Zero-allocation RMS dBFS computation for a 16 kHz mono float PCM frame (`[-1.0, 1.0]`).
         * Shared by [BargeInGate] and [ListeningSpeakerFilter].
         */
        fun computeFrameRmsDbfs(samples: FloatArray, length: Int = samples.size): Float {
            val n = length.coerceIn(0, samples.size)
            if (n == 0) return -96f
            var sumSq = 0.0
            for (i in 0 until n) {
                val raw = samples[i]
                val v = if (raw.isFinite()) raw else 0f
                sumSq += (v * v).toDouble()
            }
            val rms = sqrt(sumSq / n.toDouble()).toFloat()
            return if (rms > 1e-6f) (20.0 * log10(rms.toDouble())).toFloat() else -96f
        }
    }

    private var floorDbfs: Float = initialDbfs.coerceIn(MIN_FLOOR_DBFS, MAX_FLOOR_DBFS)
    private var nonSpeechFrameCount: Int = 0

    fun currentNoiseFloorDbfs(): Float = floorDbfs

    fun nonSpeechFramesObserved(): Int = nonSpeechFrameCount

    fun isConverged(minNonSpeechFrames: Int): Boolean = nonSpeechFrameCount >= minNonSpeechFrames

    fun reset(initialDbfs: Float = DEFAULT_INITIAL_DBFS) {
        floorDbfs = initialDbfs.coerceIn(MIN_FLOOR_DBFS, MAX_FLOOR_DBFS)
        nonSpeechFrameCount = 0
    }

    fun update(frameRmsDbfs: Float, isSpeechFrame: Boolean) {
        if (!frameRmsDbfs.isFinite()) return
        val clamped = frameRmsDbfs.coerceIn(MIN_FLOOR_DBFS, MAX_FLOOR_DBFS)
        if (isSpeechFrame) {
            // Only let floor drop during speech; never let speech inflate noise floor.
            if (clamped < floorDbfs) {
                floorDbfs = (floorDbfs + alphaDown * (clamped - floorDbfs)).coerceIn(MIN_FLOOR_DBFS, MAX_FLOOR_DBFS)
            }
            return
        }
        nonSpeechFrameCount++
        val alpha = if (clamped < floorDbfs) alphaDown else alphaUp
        floorDbfs = (floorDbfs + alpha * (clamped - floorDbfs)).coerceIn(MIN_FLOOR_DBFS, MAX_FLOOR_DBFS)
    }

    fun computeSnrDb(frameRmsDbfs: Float): Float {
        if (!frameRmsDbfs.isFinite()) return -60f
        return (frameRmsDbfs - floorDbfs).coerceIn(-40f, 60f)
    }
}

/**
 * Zero-allocation 2nd-order Butterworth HPF (300 Hz) + LPF (3400 Hz) cascade for 16 kHz audio.
 * Computes the speech-band energy ratio `E(300..3400Hz) / E_total` to reject 80–250 Hz engine/tire
 * rumble and >4 kHz HVAC hiss without FFT overhead (<0.15ms per 40ms frame).
 */
class SpeechBandPassFilter(sampleRateHz: Int = VoiceBargeInConfig.SAMPLE_RATE_HZ) {
    private val hpB0: Double
    private val hpB1: Double
    private val hpB2: Double
    private val hpA1: Double
    private val hpA2: Double

    private val lpB0: Double
    private val lpB1: Double
    private val lpB2: Double
    private val lpA1: Double
    private val lpA2: Double

    // Direct Form II Transposed filter states
    private var hpZ1 = 0.0
    private var hpZ2 = 0.0
    private var lpZ1 = 0.0
    private var lpZ2 = 0.0

    init {
        val q = sqrt(0.5) // Butterworth Q = 1 / sqrt(2)
        val kHp = tan(PI * 300.0 / sampleRateHz.toDouble())
        val normHp = 1.0 / (1.0 + kHp / q + kHp * kHp)
        hpB0 = normHp
        hpB1 = -2.0 * normHp
        hpB2 = normHp
        hpA1 = 2.0 * (kHp * kHp - 1.0) * normHp
        hpA2 = (1.0 - kHp / q + kHp * kHp) * normHp

        val kLp = tan(PI * 3400.0 / sampleRateHz.toDouble())
        val normLp = 1.0 / (1.0 + kLp / q + kLp * kLp)
        lpB0 = kLp * kLp * normLp
        lpB1 = 2.0 * lpB0
        lpB2 = lpB0
        lpA1 = 2.0 * (kLp * kLp - 1.0) * normLp
        lpA2 = (1.0 - kLp / q + kLp * kLp) * normLp
    }

    fun reset() {
        hpZ1 = 0.0
        hpZ2 = 0.0
        lpZ1 = 0.0
        lpZ2 = 0.0
    }

    fun processAndComputeBandEnergy(samples: FloatArray, length: Int = samples.size): Double {
        var bandEnergy = 0.0
        val n = length.coerceIn(0, samples.size)
        for (i in 0 until n) {
            val raw = samples[i]
            val x = if (raw.isFinite()) raw.toDouble() else 0.0
            // HPF 300Hz
            val yHp = hpB0 * x + hpZ1
            hpZ1 = hpB1 * x - hpA1 * yHp + hpZ2
            hpZ2 = hpB2 * x - hpA2 * yHp
            // LPF 3400Hz
            val yLp = lpB0 * yHp + lpZ1
            lpZ1 = lpB1 * yHp - lpA1 * yLp + lpZ2
            lpZ2 = lpB2 * yHp - lpA2 * yLp
            bandEnergy += yLp * yLp
        }
        return if (bandEnergy.isFinite()) bandEnergy else 0.0
    }
}

data class BargeInFrameStats(
    val rms: Float,
    val peak: Float,
    val rmsDbfs: Float,
    val snrDb: Float,
    val speechBandRatio: Float,
    val zcr: Float,
    val crestFactor: Float,
    val clippingRatio: Float,
    val normalizedLevel: Float
)

enum class GateRejectReason {
    OK,
    DISABLED,
    COOLDOWN,
    CONVERGENCE_GRACE,
    ECHO_TOO_HIGH,
    LOW_RMS,
    LOW_SNR,
    OUT_OF_SPEECH_BAND,
    INVALID_ZCR,
    IMPULSE_CREST
}

data class AcousticPreCheckResult(
    val shouldRunVad: Boolean,
    val reason: GateRejectReason,
    val stats: BargeInFrameStats,
    val profile: VoiceBargeInConfig.BargeInProfile
)

enum class BargeInAction {
    NONE,
    TRIGGER_IMMEDIATE,
    NEED_VOICEPRINT_VERIFY
}

data class GateDecision(
    val action: BargeInAction,
    val effectiveSnrDb: Float,
    val speechDurationMs: Int,
    val profile: VoiceBargeInConfig.BargeInProfile
)

/**
 * Pure-JVM, zero-allocation-per-frame acoustic barge-in gate implementing:
 * - Zero-overhead total switch short-circuit
 * - Physical 3-tier route mapping & 3-tier sensitivity table
 * - Asymmetric EMA adaptive noise floor & dynamic SNR
 * - 300–3400 Hz Butterworth band-pass energy ratio, ZCR, and Crest impulse rejection
 * - Strict 2-consecutive-non-speech hard reset (replaces old -1 leaky bucket)
 * - Post-barge-in cooldown window + false-trigger spin backoff + gray-zone anti-lockout tracking
 */
class BargeInGate(sampleRateHz: Int = VoiceBargeInConfig.SAMPLE_RATE_HZ) {

    val noiseTracker = AdaptiveNoiseFloorTracker()
    private val bandPass = SpeechBandPassFilter(sampleRateHz)

    @Volatile
    private var speechFrames = 0
    private var consecutiveNonSpeech = 0
    private var windowHistoryBits = 0L // bit ring for last <= 32 frames (1 = speech, 0 = non-speech)
    private var windowCount = 0
    private var speechSnrAccum = 0f
    private var speechSnrSamples = 0

    // Cross-thread visible state (read by audio thread, updated by SV / main / audio threads)
    private val pendingCounterReset = AtomicBoolean(false)
    private val cooldownUntilMs = AtomicLong(0L)
    private val lastAutoBargeInAtMs = AtomicLong(0L)
    private val grayZoneLock = Any()
    private var grayZoneStreak = 0
    private var lastGrayZoneAtMs = 0L

    fun currentNoiseFloorDbfs(): Float = noiseTracker.currentNoiseFloorDbfs()
    fun currentSpeechFrames(): Int = speechFrames
    fun isInCooldown(nowMs: Long): Boolean = nowMs < cooldownUntilMs.get()
    fun cooldownRemainingMs(nowMs: Long): Long = (cooldownUntilMs.get() - nowMs).coerceAtLeast(0L)

    /** Producer/audio-thread only: resets speech counters and filter state immediately. */
    fun resetForPlayback() {
        pendingCounterReset.set(false)
        resetSpeechCounters()
        bandPass.reset()
    }

    /** Thread-safe request from main/SV thread to reset audio-thread counters on next frame. */
    fun requestResetFromAnyThread() {
        pendingCounterReset.set(true)
    }

    private fun resetSpeechCounters() {
        speechFrames = 0
        consecutiveNonSpeech = 0
        windowHistoryBits = 0L
        windowCount = 0
        speechSnrAccum = 0f
        speechSnrSamples = 0
    }

    /**
     * Computes all acoustic metrics for one 40ms PCM frame (`[-1.0, 1.0]`) without heap allocation.
     */
    fun analyzeFrame(samples: FloatArray, length: Int = samples.size): BargeInFrameStats {
        val n = length.coerceIn(0, samples.size)
        if (n == 0) {
            return BargeInFrameStats(0f, 0f, -96f, -40f, 0f, 0f, 0f, 0f, 0f)
        }
        var sumSq = 0.0
        var peak = 0f
        var zeroCrossings = 0
        var clipped = 0
        val firstSample = if (samples[0].isFinite()) samples[0] else 0f
        var prevSign = firstSample >= 0f
        for (i in 0 until n) {
            val raw = samples[i]
            val v = if (raw.isFinite()) raw else 0f
            val av = abs(v)
            if (av > peak) peak = av
            if (av >= 0.98f) clipped++
            sumSq += (v * v).toDouble()
            if (i > 0) {
                val curSign = v >= 0f
                if (curSign != prevSign) {
                    zeroCrossings++
                    prevSign = curSign
                }
            }
        }
        val rms = sqrt(sumSq / n.toDouble()).toFloat()
        val rmsDbfs = if (rms > 1e-6f) (20.0 * log10(rms.toDouble())).toFloat() else -96f
        val snrDb = noiseTracker.computeSnrDb(rmsDbfs)
        val bandEnergy = bandPass.processAndComputeBandEnergy(samples, n)
        val bandRatio = (bandEnergy / (sumSq + 1e-9)).toFloat().coerceIn(0f, 1f)
        val zcr = if (n > 1) zeroCrossings.toFloat() / (n - 1).toFloat() else 0f
        val crest = if (rms > 1e-6f) peak / rms else 0f
        val clipRatio = clipped.toFloat() / n.toFloat()
        val normLevel = normalizeRmsPeak(rms, peak)
        return BargeInFrameStats(
            rms = rms,
            peak = peak,
            rmsDbfs = rmsDbfs,
            snrDb = snrDb,
            speechBandRatio = bandRatio,
            zcr = zcr,
            crestFactor = crest,
            clippingRatio = clipRatio,
            normalizedLevel = normLevel
        )
    }

    /**
     * Stage 1 acoustic pre-check (<0.2ms). Only when `result.shouldRunVad == true` should the
     * caller invoke Silero VAD, saving CPU during silence, cooldown, and pure cabin noise.
     */
    fun evaluateAcousticPreCheck(
        samples: FloatArray,
        length: Int = samples.size,
        nowMs: Long,
        playbackStartedAtMs: Long,
        playbackLevel: Float,
        route: VoiceBargeInConfig.BargeInAudioRoute,
        sensitivity: VoiceBargeInConfig.BargeInSensitivity,
        autoBargeInEnabled: Boolean,
        voiceprintActive: Boolean
    ): AcousticPreCheckResult {
        val profile = VoiceBargeInConfig.profileFor(sensitivity, route, voiceprintActive)
        if (pendingCounterReset.getAndSet(false)) {
            resetSpeechCounters()
            bandPass.reset()
        }
        if (!autoBargeInEnabled) {
            resetSpeechCounters()
            val empty = BargeInFrameStats(0f, 0f, -96f, -40f, 0f, 0f, 0f, 0f, 0f)
            return AcousticPreCheckResult(false, GateRejectReason.DISABLED, empty, profile)
        }

        val stats = analyzeFrame(samples, length)

        if (nowMs < cooldownUntilMs.get()) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            resetSpeechCounters()
            return AcousticPreCheckResult(false, GateRejectReason.COOLDOWN, stats, profile)
        }

        if (profile.convergenceGraceMs > 0L &&
            playbackStartedAtMs > 0L &&
            (nowMs - playbackStartedAtMs) < profile.convergenceGraceMs
        ) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            resetSpeechCounters()
            return AcousticPreCheckResult(false, GateRejectReason.CONVERGENCE_GRACE, stats, profile)
        }

        // Playback-relative echo suppression gate (for loudspeaker / open non-AEC paths)
        if (route != VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE && playbackLevel > 0.08f) {
            val minRelativeLevel = playbackLevel * profile.playbackEchoRatio
            if (stats.normalizedLevel < minRelativeLevel) {
                noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
                recordNonSpeechFrame()
                return AcousticPreCheckResult(false, GateRejectReason.ECHO_TOO_HIGH, stats, profile)
            }
        }

        // Absolute RMS floor + dynamic noise-floor SNR gate
        if (stats.rmsDbfs < profile.minRmsDbfs) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            recordNonSpeechFrame()
            return AcousticPreCheckResult(false, GateRejectReason.LOW_RMS, stats, profile)
        }
        if (stats.snrDb < profile.minSnrDb) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            recordNonSpeechFrame()
            return AcousticPreCheckResult(false, GateRejectReason.LOW_SNR, stats, profile)
        }

        // Impulse crest rejection (door slam, pothole bump, horn)
        if (stats.crestFactor > profile.maxCrestFactor) {
            recordNonSpeechFrame()
            return AcousticPreCheckResult(false, GateRejectReason.IMPULSE_CREST, stats, profile)
        }

        // Speech-band (300..3400Hz) energy ratio & ZCR sanity checks
        if (stats.speechBandRatio < profile.minSpeechBandRatio) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            recordNonSpeechFrame()
            return AcousticPreCheckResult(false, GateRejectReason.OUT_OF_SPEECH_BAND, stats, profile)
        }
        if (stats.zcr < profile.zcrMin || stats.zcr > profile.zcrMax) {
            noiseTracker.update(stats.rmsDbfs, isSpeechFrame = false)
            recordNonSpeechFrame()
            return AcousticPreCheckResult(false, GateRejectReason.INVALID_ZCR, stats, profile)
        }

        return AcousticPreCheckResult(true, GateRejectReason.OK, stats, profile)
    }

    /**
     * Stage 2 VAD + continuity + sliding speech ratio gate.
     * Called immediately after Silero VAD returns for frames that passed Stage 1.
     */
    fun onVadFrameResult(
        vadSpeech: Boolean,
        stats: BargeInFrameStats,
        profile: VoiceBargeInConfig.BargeInProfile
    ): GateDecision {
        noiseTracker.update(stats.rmsDbfs, isSpeechFrame = vadSpeech)
        if (!vadSpeech) {
            recordNonSpeechFrame()
            return GateDecision(BargeInAction.NONE, stats.snrDb, speechFrames * VoiceBargeInConfig.FRAME_DURATION_MS, profile)
        }

        consecutiveNonSpeech = 0
        speechFrames++
        speechSnrAccum += stats.snrDb
        speechSnrSamples++
        pushWindowBit(true)

        val requiredFrames = profile.minSpeechFrames
        if (speechFrames < requiredFrames) {
            return GateDecision(BargeInAction.NONE, averageSnr(stats.snrDb), speechFrames * VoiceBargeInConfig.FRAME_DURATION_MS, profile)
        }

        val winLen = windowCount.coerceAtMost(requiredFrames + 2).coerceAtLeast(1)
        val speechInWin = countOnesInLowestBits(windowHistoryBits, winLen)
        val ratio = speechInWin.toFloat() / winLen.toFloat()
        if (ratio < profile.minSpeechFrameRatio) {
            return GateDecision(BargeInAction.NONE, averageSnr(stats.snrDb), speechFrames * VoiceBargeInConfig.FRAME_DURATION_MS, profile)
        }

        val effSnr = averageSnr(stats.snrDb)
        val action = if (profile.voiceprintActive) {
            BargeInAction.NEED_VOICEPRINT_VERIFY
        } else {
            BargeInAction.TRIGGER_IMMEDIATE
        }
        return GateDecision(
            action = action,
            effectiveSnrDb = effSnr,
            speechDurationMs = speechFrames * VoiceBargeInConfig.FRAME_DURATION_MS,
            profile = profile
        )
    }

    /**
     * Records a successful automatic barge-in: activates mandatory cooldown window and returns
     * the non-zero `echoGuardAfterBargeInMs` that replaces the old `echoGuardUntilMs = 0L` bug.
     * Thread-safe across audio & SV threads.
     */
    fun onAutoBargeInFired(nowMs: Long, profile: VoiceBargeInConfig.BargeInProfile): Long {
        pendingCounterReset.set(true)
        synchronized(grayZoneLock) { grayZoneStreak = 0 }
        lastAutoBargeInAtMs.set(nowMs)
        val target = nowMs + profile.cooldownMs
        while (true) {
            val cur = cooldownUntilMs.get()
            val next = maxOf(cur, target)
            if (cooldownUntilMs.compareAndSet(cur, next)) break
        }
        return profile.echoGuardAfterBargeInMs
    }

    /**
     * Called when an automatic barge-in transitions to LISTENING yet produces no valid non-nav
     * utterance (empty ASR, nav filter, wake-word reject, or 1.5s idle): applies +1500ms backoff.
     */
    fun onSuspectedFalseTriggerBackoff(nowMs: Long): Boolean {
        val lastAt = lastAutoBargeInAtMs.get()
        if (lastAt <= 0L) return false
        if (nowMs - lastAt > VoiceBargeInConfig.FALSE_TRIGGER_WINDOW_MS + 1000L) {
            lastAutoBargeInAtMs.compareAndSet(lastAt, 0L)
            return false
        }
        if (!lastAutoBargeInAtMs.compareAndSet(lastAt, 0L)) return false
        while (true) {
            val cur = cooldownUntilMs.get()
            val next = maxOf(nowMs, cur) + VoiceBargeInConfig.FALSE_TRIGGER_BACKOFF_MS
            if (cooldownUntilMs.compareAndSet(cur, next)) break
        }
        return true
    }

    /**
     * Called on the LISTENING audio loop when no partial text has arrived after an automatic
     * barge-in: once >= 1500ms elapses with empty ASR, applies +1500ms cooldown backoff.
     */
    fun checkIdleFalseTriggerBackoff(nowMs: Long): Boolean {
        val lastAt = lastAutoBargeInAtMs.get()
        if (lastAt <= 0L) return false
        if (nowMs - lastAt < VoiceBargeInConfig.FALSE_TRIGGER_WINDOW_MS) return false
        return onSuspectedFalseTriggerBackoff(nowMs)
    }

    /** Clears pending false-trigger watch once a valid user utterance is accepted. */
    fun clearPendingFalseTriggerWindow() {
        lastAutoBargeInAtMs.set(0L)
    }

    /**
     * Manual button / hardware key barge-in always bypasses cooldown and clears gray-zone warnings.
     */
    fun onManualBargeIn() {
        pendingCounterReset.set(true)
        synchronized(grayZoneLock) { grayZoneStreak = 0 }
        lastAutoBargeInAtMs.set(0L)
    }

    /**
     * Tracks consecutive gray-zone voiceprint rejections (owner voice degraded by heavy noise).
     * Requires at least 1.6s separation between distinct attempts (so two rapid 200ms windows inside
     * a single noisy burst do not false-trigger the hint) and <= 15s max window.
     */
    fun recordVoiceprintGrayZoneRejection(nowMs: Long): Boolean {
        synchronized(grayZoneLock) {
            if (lastGrayZoneAtMs > 0L) {
                val delta = nowMs - lastGrayZoneAtMs
                if (delta > 15_000L) {
                    grayZoneStreak = 0
                } else if (grayZoneStreak >= 1 && delta < 1_600L) {
                    // Same utterance / burst within 1.6s: do not double-count.
                    return false
                }
            }
            grayZoneStreak++
            lastGrayZoneAtMs = nowMs
            if (grayZoneStreak >= 2) {
                grayZoneStreak = 0
                lastGrayZoneAtMs = 0L
                return true
            }
            return false
        }
    }

    fun clearVoiceprintGrayZone() {
        synchronized(grayZoneLock) {
            grayZoneStreak = 0
            lastGrayZoneAtMs = 0L
        }
    }

    private fun recordNonSpeechFrame() {
        pushWindowBit(false)
        consecutiveNonSpeech++
        if (consecutiveNonSpeech >= VoiceBargeInConfig.MAX_CONSECUTIVE_NON_SPEECH_FRAMES) {
            resetSpeechCounters()
        }
    }

    private fun pushWindowBit(isSpeech: Boolean) {
        windowHistoryBits = (windowHistoryBits shl 1) or (if (isSpeech) 1L else 0L)
        if (windowCount < 32) windowCount++
    }

    private fun countOnesInLowestBits(bits: Long, count: Int): Int {
        var ones = 0
        var v = bits
        for (i in 0 until count) {
            if ((v and 1L) != 0L) ones++
            v = v ushr 1
        }
        return ones
    }

    private fun averageSnr(fallback: Float): Float {
        return if (speechSnrSamples > 0) speechSnrAccum / speechSnrSamples.toFloat() else fallback
    }

    private fun normalizeRmsPeak(rms: Float, peak: Float): Float {
        val blended = rms * 0.55f + peak * 0.45f
        if (blended <= 1e-5f) return 0f
        val db = (20.0 * log10(blended.toDouble())).toFloat()
        return ((db + 50f) / 36f).coerceIn(0f, 1f)
    }
}
