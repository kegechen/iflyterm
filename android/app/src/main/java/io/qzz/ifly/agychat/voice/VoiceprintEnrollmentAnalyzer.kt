package io.qzz.ifly.agychat.voice

import java.util.Arrays
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.cos
import kotlin.math.log10
import kotlin.math.pow
import kotlin.math.sin
import kotlin.math.sqrt

/**
 * Pure-JVM on-device voiceprint enrollment & verify-test DSP analyzer (REQ-3e11-558):
 * - 2nd-order Butterworth wide speech-band filter (85~4000 Hz, preserving 90~250 Hz male fundamentals)
 * - Exact sample-based timing (320 samples = 20ms @ 16kHz, 50fps waveform, zero 40ms/20ms mismatch)
 * - Two-pass offline adaptive VAD + silence trimming (`trimSilence` with ±120ms pad, <=40ms glitch
 *   removal, <=160ms inter-syllable bridge) so leading/trailing silence never poisons VAD or SNR
 * - Anti-clipping linear RMS normalization to -20 dBFS (0.10f) before embedding extraction
 * - Online 50fps Gamma waveform + `hasDetectedSpeech` + `autoStopOnSilence` (speech>=1400ms & trailing>=700ms)
 */
object VoiceprintEnrollmentAnalyzer {

    const val SAMPLE_RATE = VoiceBargeInConfig.SAMPLE_RATE_HZ // 16000
    const val FRAME_SAMPLES = 320 // strictly 20ms @ 16kHz (50fps)
    const val FRAME_MS = 20
    const val MAX_RECORD_MS = 6000

    const val SPEECH_BAND_RATIO_MIN = 0.30f
    const val FLOOR_MIN_DBFS = -72f
    const val FLOOR_MAX_DBFS = -20f
    const val ADAPTIVE_FLOOR_MIN_THRESH_DBFS = -54f
    const val ADAPTIVE_FLOOR_MARGIN_DB = 5.5f
    const val ADAPTIVE_P85_MARGIN_DB = 10.0f

    const val MIN_ISLAND_FRAMES = 2 // <= 40ms isolated transient noise removed
    const val MAX_BRIDGE_GAP_FRAMES = 8 // <= 160ms inter-word pause bridged
    const val TRIM_PAD_MS = 120

    const val TARGET_NORM_RMS = 0.10f // -20 dBFS
    const val MAX_NORM_GAIN = 12.0f
    const val NORM_PEAK_CEILING = 0.89f // ~-1 dBFS safety ceiling

    const val LIVE_GRACE_MS = 300
    const val LIVE_QUIET_HOLD_MS = 600
    const val LIVE_QUIET_DBFS = -56f
    const val AUTO_STOP_MIN_SPEECH_MS = 1400
    const val AUTO_STOP_TRAILING_SILENCE_MS = 700

    const val VERIFY_MIN_SPEECH_MS = 600
    const val VERIFY_MIN_VAD_RATIO = 0.25f

    /**
     * 2nd-order Butterworth wide speech-band filter: HPF 85 Hz cascaded with LPF 4000 Hz.
     * Preserves male vocal fundamentals (90~250 Hz) while suppressing sub-80 Hz rumble and >4 kHz hiss.
     */
    class EnrollmentSpeechBandFilter(sampleRateHz: Int = SAMPLE_RATE) {
        // High-pass biquad @ 85 Hz (Q = 1 / sqrt(2))
        private val hpB0: Double
        private val hpB1: Double
        private val hpB2: Double
        private val hpA1: Double
        private val hpA2: Double

        // Low-pass biquad @ 4000 Hz (Q = 1 / sqrt(2))
        private val lpB0: Double
        private val lpB1: Double
        private val lpB2: Double
        private val lpA1: Double
        private val lpA2: Double

        private var hpX1 = 0.0
        private var hpX2 = 0.0
        private var hpY1 = 0.0
        private var hpY2 = 0.0

        private var lpX1 = 0.0
        private var lpX2 = 0.0
        private var lpY1 = 0.0
        private var lpY2 = 0.0

        init {
            val sr = sampleRateHz.coerceAtLeast(8000).toDouble()
            val q = 0.7071067811865476

            val wHp = 2.0 * PI * 85.0 / sr
            val cosHp = cos(wHp)
            val alphaHp = sin(wHp) / (2.0 * q)
            val hpA0 = 1.0 + alphaHp
            hpB0 = ((1.0 + cosHp) * 0.5) / hpA0
            hpB1 = (-(1.0 + cosHp)) / hpA0
            hpB2 = ((1.0 + cosHp) * 0.5) / hpA0
            hpA1 = (-2.0 * cosHp) / hpA0
            hpA2 = (1.0 - alphaHp) / hpA0

            val wLp = 2.0 * PI * minOf(4000.0, sr * 0.45) / sr
            val cosLp = cos(wLp)
            val alphaLp = sin(wLp) / (2.0 * q)
            val lpA0 = 1.0 + alphaLp
            lpB0 = ((1.0 - cosLp) * 0.5) / lpA0
            lpB1 = (1.0 - cosLp) / lpA0
            lpB2 = ((1.0 - cosLp) * 0.5) / lpA0
            lpA1 = (-2.0 * cosLp) / lpA0
            lpA2 = (1.0 - alphaLp) / lpA0
        }

        fun reset() {
            hpX1 = 0.0; hpX2 = 0.0; hpY1 = 0.0; hpY2 = 0.0
            lpX1 = 0.0; lpX2 = 0.0; lpY1 = 0.0; lpY2 = 0.0
        }

        fun processAndComputeBandEnergy(samples: FloatArray, offset: Int = 0, length: Int = samples.size - offset): Double {
            var energy = 0.0
            val end = (offset + length).coerceAtMost(samples.size)
            for (i in offset until end) {
                val x = samples[i].toDouble()
                val hpY = hpB0 * x + hpB1 * hpX1 + hpB2 * hpX2 - hpA1 * hpY1 - hpA2 * hpY2
                hpX2 = hpX1; hpX1 = x
                hpY2 = hpY1; hpY1 = hpY

                val lpY = lpB0 * hpY + lpB1 * lpX1 + lpB2 * lpX2 - lpA1 * lpY1 - lpA2 * lpY2
                lpX2 = lpX1; lpX1 = hpY
                lpY2 = lpY1; lpY1 = lpY

                energy += lpY * lpY
            }
            return energy
        }
    }

    /**
     * Wide-dynamic Gamma waveform mapping (50fps):
     * `raw = ((db + 62) / 44).coerceIn(0, 1)`, `norm = if (raw <= 0.02) 0 else raw^0.75`.
     */
    fun computeGammaWaveLevel(rmsDbfs: Float): Float {
        if (!rmsDbfs.isFinite()) return 0f
        val raw = ((rmsDbfs + 62f) / 44f).coerceIn(0f, 1f)
        return if (raw <= 0.02f) 0f else raw.toDouble().pow(0.75).toFloat().coerceIn(0f, 1f)
    }

    enum class LiveLevel {
        IDLE,
        NORMAL,
        TOO_QUIET,
        TOO_NOISY,
        CLIPPING
    }

    data class LiveFrameResult(
        val elapsedMs: Int,
        val normalizedLevel: Float,
        val levelState: LiveLevel,
        val hasDetectedSpeech: Boolean,
        val liveSpeechMs: Int,
        val trailingSilenceMs: Int,
        val shouldAutoStop: Boolean
    )

    /**
     * Online 20ms frame tracker for live UI feedback, `hasDetectedSpeech`, and `autoStopOnSilence`.
     */
    class LiveCaptureTracker(
        private val autoStopOnSilence: Boolean = true,
        private val minSpeechMsForAutoStop: Int = AUTO_STOP_MIN_SPEECH_MS,
        private val trailingSilenceMsForAutoStop: Int = AUTO_STOP_TRAILING_SILENCE_MS,
        private val sampleRateHz: Int = SAMPLE_RATE
    ) {
        private val filter = EnrollmentSpeechBandFilter(sampleRateHz)
        private var totalSamples: Long = 0L
        private var liveSpeechSamples: Long = 0L
        private var consecutiveSpeechFrames: Int = 0
        private var quietStreakMs: Int = 0
        private var trailingSilenceMs: Int = 0
        private var hasDetectedSpeech: Boolean = false
        private var onlineFloorDb: Float = -64f
        private var floorInitialized: Boolean = false

        fun processFrame(frame: FloatArray, length: Int = frame.size): LiveFrameResult {
            val n = length.coerceIn(0, frame.size)
            if (n <= 0) {
                val elapsed = samplesToMs(totalSamples)
                return LiveFrameResult(elapsed, 0f, LiveLevel.IDLE, hasDetectedSpeech, samplesToMs(liveSpeechSamples), trailingSilenceMs, false)
            }
            var sumSq = 0.0
            var peak = 0f
            for (i in 0 until n) {
                val v = frame[i]
                val av = abs(v)
                if (av > peak) peak = av
                sumSq += (v * v).toDouble()
            }
            val rms = sqrt(sumSq / n.toDouble()).toFloat()
            val rmsDbfs = if (rms > 1e-6f) (20.0 * log10(rms.toDouble())).toFloat() else -96f
            val bandEnergy = filter.processAndComputeBandEnergy(frame, 0, n)
            val bandRatio = (bandEnergy / (sumSq + 1e-9)).toFloat().coerceIn(0f, 1f)

            totalSamples += n
            val elapsedMs = samplesToMs(totalSamples)
            val frameMs = ((n * 1000L) / sampleRateHz).toInt().coerceAtLeast(1)

            // Conservative online noise floor estimator (tracks quiet floor downwards quickly, upwards slowly only below -40dBFS)
            val clampedDb = rmsDbfs.coerceIn(FLOOR_MIN_DBFS, -20f)
            if (!floorInitialized) {
                onlineFloorDb = clampedDb.coerceAtMost(-44f)
                floorInitialized = true
            } else if (clampedDb < onlineFloorDb) {
                onlineFloorDb = onlineFloorDb * 0.75f + clampedDb * 0.25f
            } else if (clampedDb < -42f && clampedDb < onlineFloorDb + 4f) {
                onlineFloorDb = onlineFloorDb * 0.96f + clampedDb * 0.04f
            }

            val speechThresh = maxOf(ADAPTIVE_FLOOR_MIN_THRESH_DBFS, onlineFloorDb + ADAPTIVE_FLOOR_MARGIN_DB)
            val isSpeech = rmsDbfs >= speechThresh && bandRatio >= SPEECH_BAND_RATIO_MIN
            if (isSpeech) {
                consecutiveSpeechFrames++
                liveSpeechSamples += n
                trailingSilenceMs = 0
                if (consecutiveSpeechFrames >= 3) { // 60ms continuous voice confirms speech started
                    hasDetectedSpeech = true
                }
            } else {
                consecutiveSpeechFrames = 0
                if (hasDetectedSpeech) {
                    trailingSilenceMs += frameMs
                }
            }

            if (rmsDbfs < LIVE_QUIET_DBFS) {
                quietStreakMs += frameMs
            } else {
                quietStreakMs = 0
            }

            val normLevel = computeGammaWaveLevel(rmsDbfs)
            val liveState = when {
                elapsedMs < LIVE_GRACE_MS -> LiveLevel.IDLE
                peak >= 0.97f -> LiveLevel.CLIPPING
                bandRatio < 0.26f && rmsDbfs > -32f -> LiveLevel.TOO_NOISY
                isSpeech -> LiveLevel.NORMAL
                quietStreakMs >= LIVE_QUIET_HOLD_MS -> LiveLevel.TOO_QUIET
                else -> LiveLevel.IDLE
            }

            val liveSpeechMs = samplesToMs(liveSpeechSamples)
            val shouldAutoStop = autoStopOnSilence &&
                hasDetectedSpeech &&
                liveSpeechMs >= minSpeechMsForAutoStop &&
                trailingSilenceMs >= trailingSilenceMsForAutoStop

            return LiveFrameResult(
                elapsedMs = elapsedMs,
                normalizedLevel = normLevel,
                levelState = liveState,
                hasDetectedSpeech = hasDetectedSpeech,
                liveSpeechMs = liveSpeechMs,
                trailingSilenceMs = trailingSilenceMs,
                shouldAutoStop = shouldAutoStop
            )
        }

        private fun samplesToMs(samples: Long): Int = ((samples * 1000L) / sampleRateHz).toInt()
    }

    data class AnalysisResult(
        val preparedPcm: FloatArray,
        val totalMs: Int,
        val trimmedMs: Int,
        val speechDurationMs: Int,
        val vadRatio: Float,
        val peakDb: Float,
        val p85Db: Float,
        val floorDb: Float,
        val snrDb: Float,
        val clippingRatio: Float,
        val appliedGain: Float
    )

    /**
     * Two-pass offline adaptive VAD + silence trimming + linear anti-clipping RMS normalization.
     * Caller MUST zero out `preparedPcm` after embedding extraction.
     */
    fun analyzeAndPrepare(
        pcm: FloatArray,
        maxOutputMs: Int = VoiceprintMatcher.OPTIMAL_CAPTURE_MS,
        sampleRateHz: Int = SAMPLE_RATE
    ): AnalysisResult {
        val totalSamples = pcm.size
        val totalMs = ((totalSamples.toLong() * 1000L) / sampleRateHz).toInt()
        if (totalSamples < FRAME_SAMPLES) {
            return AnalysisResult(
                preparedPcm = FloatArray(0),
                totalMs = totalMs,
                trimmedMs = 0,
                speechDurationMs = 0,
                vadRatio = 0f,
                peakDb = -96f,
                p85Db = -96f,
                floorDb = FLOOR_MIN_DBFS,
                snrDb = 0f,
                clippingRatio = 0f,
                appliedGain = 1.0f
            )
        }

        val frameCount = (totalSamples + FRAME_SAMPLES - 1) / FRAME_SAMPLES
        val frameOffsets = IntArray(frameCount)
        val frameLengths = IntArray(frameCount)
        val frameDbfs = FloatArray(frameCount)
        val frameBandRatio = FloatArray(frameCount)
        val filter = EnrollmentSpeechBandFilter(sampleRateHz)

        var globalPeak = 0f
        var clippedSamples = 0
        for (f in 0 until frameCount) {
            val off = f * FRAME_SAMPLES
            val len = minOf(FRAME_SAMPLES, totalSamples - off)
            frameOffsets[f] = off
            frameLengths[f] = len
            var sumSq = 0.0
            for (i in off until off + len) {
                val v = pcm[i]
                val av = abs(v)
                if (av > globalPeak) globalPeak = av
                if (av >= 0.98f) clippedSamples++
                sumSq += (v * v).toDouble()
            }
            val rms = sqrt(sumSq / len.toDouble()).toFloat()
            frameDbfs[f] = if (rms > 1e-6f) (20.0 * log10(rms.toDouble())).toFloat() else -96f
            val bandE = filter.processAndComputeBandEnergy(pcm, off, len)
            frameBandRatio[f] = (bandE / (sumSq + 1e-9)).toFloat().coerceIn(0f, 1f)
        }

        val peakDb = if (globalPeak > 1e-6f) (20.0 * log10(globalPeak.toDouble())).toFloat() else -96f
        val clipRatio = clippedSamples.toFloat() / totalSamples.toFloat()

        // Pass 1: honest floor & P85 & SNR statistics
        val sortedDb = frameDbfs.sortedArray()
        val p15Db = sortedDb[((sortedDb.size * 0.15f).toInt()).coerceIn(0, sortedDb.lastIndex)]
        val quietestCount = minOf(3, sortedDb.size)
        var quietSum = 0.0
        for (i in 0 until quietestCount) quietSum += sortedDb[i]
        val quietest3Mean = (quietSum / quietestCount).toFloat()
        val floorDb = minOf(p15Db, quietest3Mean).coerceIn(FLOOR_MIN_DBFS, FLOOR_MAX_DBFS)
        val p85Db = sortedDb[((sortedDb.size * 0.85f).toInt()).coerceIn(0, sortedDb.lastIndex)]
        val snrDb = (p85Db - floorDb).coerceIn(0f, 45f)

        val minAboveFloor = floorDb + 3.0f
        val upperBoundThresh = maxOf(ADAPTIVE_FLOOR_MIN_THRESH_DBFS, p85Db - ADAPTIVE_P85_MARGIN_DB)
        val adaptiveThresh = maxOf(
            ADAPTIVE_FLOOR_MIN_THRESH_DBFS,
            minAboveFloor,
            minOf(floorDb + ADAPTIVE_FLOOR_MARGIN_DB, upperBoundThresh)
        )

        // Pass 2: per-frame voice mask + morphological de-glitching & gap bridging
        val rawVoice = BooleanArray(frameCount) { f ->
            frameDbfs[f] >= adaptiveThresh && frameBandRatio[f] >= SPEECH_BAND_RATIO_MIN
        }
        // Remove isolated transient noise islands <= 40ms (<= 2 frames)
        val cleanVoice = rawVoice.copyOf()
        var idx = 0
        while (idx < frameCount) {
            if (!cleanVoice[idx]) {
                idx++
                continue
            }
            var end = idx
            while (end < frameCount && cleanVoice[end]) end++
            if ((end - idx) <= MIN_ISLAND_FRAMES) {
                for (k in idx until end) cleanVoice[k] = false
            }
            idx = end
        }
        // Bridge inter-syllable silent gaps <= 160ms (<= 8 frames) strictly between voiced islands
        val bridged = cleanVoice.copyOf()
        var firstVoiceFrame = -1
        var lastVoiceFrame = -1
        for (f in 0 until frameCount) {
            if (cleanVoice[f]) {
                if (firstVoiceFrame < 0) firstVoiceFrame = f
                lastVoiceFrame = f
            }
        }
        if (firstVoiceFrame >= 0 && lastVoiceFrame > firstVoiceFrame) {
            var g = firstVoiceFrame
            while (g <= lastVoiceFrame) {
                if (bridged[g]) {
                    g++
                    continue
                }
                var gEnd = g
                while (gEnd <= lastVoiceFrame && !bridged[gEnd]) gEnd++
                if ((gEnd - g) <= MAX_BRIDGE_GAP_FRAMES) {
                    for (k in g until gEnd) bridged[k] = true
                }
                g = gEnd
            }
        }

        if (firstVoiceFrame < 0) {
            return AnalysisResult(
                preparedPcm = FloatArray(0),
                totalMs = totalMs,
                trimmedMs = 0,
                speechDurationMs = 0,
                vadRatio = 0f,
                peakDb = peakDb,
                p85Db = p85Db,
                floorDb = floorDb,
                snrDb = snrDb,
                clippingRatio = clipRatio,
                appliedGain = 1.0f
            )
        }

        var speechSamples = 0L
        var spanSamples = 0L
        for (f in firstVoiceFrame..lastVoiceFrame) {
            spanSamples += frameLengths[f]
            if (bridged[f]) {
                speechSamples += frameLengths[f]
            }
        }
        val speechDurationMs = ((speechSamples * 1000L) / sampleRateHz).toInt()
        val vadRatio = if (spanSamples > 0L) {
            (speechSamples.toFloat() / spanSamples.toFloat()).coerceIn(0f, 1f)
        } else 0f

        // Trim silence with ±120ms pad around [firstVoiceFrame..lastVoiceFrame]
        val padSamples = (sampleRateHz * TRIM_PAD_MS) / 1000
        val startSample = (frameOffsets[firstVoiceFrame] - padSamples).coerceAtLeast(0)
        val endSample = (frameOffsets[lastVoiceFrame] + frameLengths[lastVoiceFrame] + padSamples)
            .coerceAtMost(totalSamples)
        val trimmedRaw = pcm.copyOfRange(startSample, endSample)
        val windowed = extractEnergyDenseWindow(trimmedRaw, maxOutputMs, sampleRateHz)
        val trimmedMs = ((windowed.size.toLong() * 1000L) / sampleRateHz).toInt()

        // Linear anti-clipping RMS normalization to -20 dBFS (0.10f) and scrub intermediate PCM copies.
        val (normalized, gain) = try {
            normalizeRmsLinear(windowed)
        } finally {
            Arrays.fill(trimmedRaw, 0f)
            Arrays.fill(windowed, 0f)
        }
        return AnalysisResult(
            preparedPcm = normalized,
            totalMs = totalMs,
            trimmedMs = trimmedMs,
            speechDurationMs = speechDurationMs,
            vadRatio = vadRatio,
            peakDb = peakDb,
            p85Db = p85Db,
            floorDb = floorDb,
            snrDb = snrDb,
            clippingRatio = clipRatio,
            appliedGain = gain
        )
    }

    /**
     * Linearly normalizes [samples] toward `-20 dBFS` (`0.10f`) RMS with anti-clipping ceiling `0.89f`
     * and gain clamp `[1.0, min(12.0, 0.89 / peak)]` (never attenuates below 1.0f, never throws on high peak).
     */
    fun normalizeRmsLinear(samples: FloatArray): Pair<FloatArray, Float> {
        if (samples.isEmpty()) return FloatArray(0) to 1.0f
        var sumSq = 0.0
        var peak = 0f
        for (v in samples) {
            val av = abs(v)
            if (av > peak) peak = av
            sumSq += (v * v).toDouble()
        }
        val rms = sqrt(sumSq / samples.size.toDouble()).toFloat()
        if (rms <= 1e-6f || peak <= 1e-6f) {
            return samples.copyOf() to 1.0f
        }
        val maxSafeGain = minOf(MAX_NORM_GAIN, NORM_PEAK_CEILING / maxOf(peak, 1e-6f))
        val gain = if (maxSafeGain <= 1.0f) {
            1.0f
        } else {
            (TARGET_NORM_RMS / rms).coerceIn(1.0f, maxSafeGain)
        }
        val out = FloatArray(samples.size)
        if (gain == 1.0f) {
            System.arraycopy(samples, 0, out, 0, samples.size)
        } else {
            for (i in samples.indices) {
                out[i] = (samples[i] * gain).coerceIn(-1f, 1f)
            }
        }
        return out to gain
    }

    fun extractEnergyDenseWindow(
        pcm: FloatArray,
        maxMs: Int,
        sampleRateHz: Int = SAMPLE_RATE
    ): FloatArray {
        val maxSamples = ((sampleRateHz.toLong() * maxMs) / 1000L).toInt().coerceAtLeast(1)
        if (pcm.size <= maxSamples) return pcm.copyOf()
        val step = (sampleRateHz / 10).coerceAtLeast(1)
        var bestStart = 0
        var bestEnergy = -1.0
        var start = 0
        while (start + maxSamples <= pcm.size) {
            var e = 0.0
            var i = start
            val end = start + maxSamples
            while (i < end) {
                val v = pcm[i]
                e += (v * v).toDouble()
                i += 4
            }
            if (e > bestEnergy) {
                bestEnergy = e
                bestStart = start
            }
            start += step
        }
        return pcm.copyOfRange(bestStart, bestStart + maxSamples)
    }
}
