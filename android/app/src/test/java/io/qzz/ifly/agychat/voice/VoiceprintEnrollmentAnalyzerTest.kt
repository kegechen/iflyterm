package io.qzz.ifly.agychat.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.pow
import kotlin.math.sin
import kotlin.math.sqrt

/**
 * Pure-JVM unit tests for REQ-3e11-558 voiceprint enrollment DSP analyzer:
 * - True sample-based timing (zero 40ms/20ms mismatch)
 * - Low-gain -46 dBFS 120 Hz male vocal sine synthesis passes wide-band 85~4000 Hz filter & adaptive VAD
 * - All-zero silence & loud stationary broadband noise rejected
 * - Leading/trailing 1.5s silence trimmed so in-utterance VAD stays high
 * - Anti-clipping linear RMS normalization to -20 dBFS (0.10f) with peak <= 0.89f (no crash on loud peak)
 * - 50fps Gamma waveform, 300ms grace period, and `autoStopOnSilence` (speech>=1400ms & silence>=700ms)
 */
class VoiceprintEnrollmentAnalyzerTest {

    private val sr = VoiceprintEnrollmentAnalyzer.SAMPLE_RATE // 16000

    private fun synthSine(durationMs: Int, freqHz: Double, rmsDbfs: Double): FloatArray {
        val n = (sr * durationMs) / 1000
        val targetRms = 10.0.pow(rmsDbfs / 20.0)
        val amp = (targetRms * sqrt(2.0)).toFloat()
        return FloatArray(n) { i ->
            (amp * sin(2.0 * PI * freqHz * i / sr)).toFloat()
        }
    }

    private fun concat(vararg arrays: FloatArray): FloatArray {
        val total = arrays.sumOf { it.size }
        val out = FloatArray(total)
        var off = 0
        for (a in arrays) {
            System.arraycopy(a, 0, out, off, a.size)
            off += a.size
        }
        return out
    }

    @Test
    fun exactSampleTimingPreventsHalfDurationBug() {
        // 300ms silence + 2000ms voice + 300ms silence = 2600ms total
        val pcm = concat(
            FloatArray((sr * 300) / 1000),
            synthSine(2000, freqHz = 220.0, rmsDbfs = -26.0),
            FloatArray((sr * 300) / 1000)
        )
        val res = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(pcm)
        assertEquals(2600, res.totalMs)
        assertTrue("Expected true speechDurationMs near 2000ms, got ${res.speechDurationMs}", res.speechDurationMs in 1900..2040)
        assertTrue("Expected high in-utterance VAD ratio, got ${res.vadRatio}", res.vadRatio >= 0.90f)
    }

    @Test
    fun lowGainMale120HzAtMinus46DbfsPassesWideBandFilterAndAdaptiveVad() {
        // 120 Hz male fundamental at -46 dBFS (previously killed by 300 Hz HPF & -40 dBFS hard gate)
        val silence = FloatArray((sr * 400) / 1000)
        val maleVoice = synthSine(2000, freqHz = 120.0, rmsDbfs = -46.0)
        val pcm = concat(silence, maleVoice, silence)

        val res = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(pcm)
        assertTrue("Expected speechDurationMs >= 1800ms, got ${res.speechDurationMs}", res.speechDurationMs >= 1800)
        assertTrue("Expected vadRatio >= 0.85, got ${res.vadRatio}", res.vadRatio >= 0.85f)
        assertTrue("Expected snrDb >= 15, got ${res.snrDb}", res.snrDb >= 15f)
        assertTrue("Expected linear boost gain > 5x for -46dBFS, got ${res.appliedGain}", res.appliedGain >= 5.0f)

        // Verify normalized RMS boosted close to -20 dBFS (0.10f) without clipping
        var sumSq = 0.0
        var peak = 0f
        for (v in res.preparedPcm) {
            sumSq += (v * v).toDouble()
            val av = abs(v)
            if (av > peak) peak = av
        }
        val normRms = sqrt(sumSq / res.preparedPcm.size).toFloat()
        assertTrue("Expected normalized RMS near 0.05..0.11, got $normRms", normRms in 0.04f..0.12f)
        assertTrue("Expected peak <= 0.89f anti-clipping, got $peak", peak <= 0.895f)
    }

    @Test
    fun allZeroSilenceAndStationaryLoudNoiseAreRejected() {
        val zeros = FloatArray((sr * 2500) / 1000)
        val zeroRes = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(zeros)
        assertEquals(0, zeroRes.speechDurationMs)
        assertEquals(0f, zeroRes.vadRatio, 1e-5f)
        assertEquals(0, zeroRes.preparedPcm.size)

        // Stationary loud noise (-28 dBFS constant across entire clip) -> SNR ~ 0 dB < HARD_MIN_SNR_DB (5.5 dB)
        var seed = 0x12345678L
        val noise = FloatArray((sr * 2500) / 1000) {
            seed = (seed * 1664525L + 1013904223L) and 0xFFFFFFFFL
            val u = ((seed.toDouble() / 0xFFFFFFFFL.toDouble()) * 2.0 - 1.0)
            (u * 0.07).toFloat()
        }
        val noiseRes = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(noise)
        assertTrue("Expected stationary noise SNR < 5.5dB, got ${noiseRes.snrDb}", noiseRes.snrDb < VoiceprintMatcher.HARD_MIN_SNR_DB)
    }

    @Test
    fun leadingAndTrailing1500msSilenceTrimmedCleanlyWithHighInSpanVad() {
        val silence1500 = FloatArray((sr * 1500) / 1000)
        val speech1600 = synthSine(1600, freqHz = 260.0, rmsDbfs = -28.0)
        val pcm = concat(silence1500, speech1600, silence1500)

        val res = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(pcm)
        assertEquals(4600, res.totalMs)
        // Trimmed span should be ~1600ms + 2*120ms pad (~1840ms), NOT 4600ms!
        assertTrue("Expected trimmedMs near 1840ms, got ${res.trimmedMs}", res.trimmedMs in 1700..2000)
        assertTrue("Expected speechDurationMs >= 1500ms, got ${res.speechDurationMs}", res.speechDurationMs >= 1500)
        assertTrue("Expected in-utterance vadRatio >= 0.90 (not diluted by 3s silence), got ${res.vadRatio}", res.vadRatio >= 0.90f)
    }

    @Test
    fun linearRmsNormalizationPreventsClippingAndHandlesAlreadyLoudSignal() {
        // Spiky quiet signal: high peak (0.30) with low RMS (0.02) -> gain capped at 0.89 / 0.30 ~= 2.96
        val spiky = FloatArray(3200) { i ->
            when {
                i == 100 -> 0.30f
                i % 10 == 0 -> 0.02f
                else -> 0.005f
            }
        }
        val (normSpiky, gainSpiky) = VoiceprintEnrollmentAnalyzer.normalizeRmsLinear(spiky)
        val maxPeak = normSpiky.maxOf { abs(it) }
        assertTrue("Peak must stay <= 0.89f, got $maxPeak", maxPeak <= 0.891f)
        assertTrue("Gain must be clamped safely, got $gainSpiky", gainSpiky in 1.0f..3.0f)

        // Already clipping signal (peak 0.96 > 0.89): MUST NOT throw IllegalArgumentException, gain == 1.0f
        val loud = FloatArray(1600) { i -> if (i % 2 == 0) 0.96f else -0.96f }
        val (_, gainLoud) = VoiceprintEnrollmentAnalyzer.normalizeRmsLinear(loud)
        assertEquals(1.0f, gainLoud, 1e-5f)
    }

    @Test
    fun liveCaptureTrackerTriggersAutoStopAndHonors300msGraceAndGammaCurve() {
        assertEquals(0f, VoiceprintEnrollmentAnalyzer.computeGammaWaveLevel(-65f), 1e-5f)
        assertTrue(VoiceprintEnrollmentAnalyzer.computeGammaWaveLevel(-46f) > 0.40f)
        assertEquals(1f, VoiceprintEnrollmentAnalyzer.computeGammaWaveLevel(-16f), 1e-5f)

        val tracker = VoiceprintEnrollmentAnalyzer.LiveCaptureTracker(autoStopOnSilence = true)
        val silentFrame = FloatArray(VoiceprintEnrollmentAnalyzer.FRAME_SAMPLES)
        val speechFrame = synthSine(20, freqHz = 200.0, rmsDbfs = -30.0)

        // First 260ms silence (13 frames): must stay IDLE (300ms grace period, never warn TOO_QUIET!)
        for (i in 0 until 13) {
            val fb = tracker.processFrame(silentFrame)
            assertEquals("Grace period frame $i must stay IDLE", VoiceprintEnrollmentAnalyzer.LiveLevel.IDLE, fb.levelState)
            assertFalse(fb.hasDetectedSpeech)
            assertFalse(fb.shouldAutoStop)
        }

        // Feed 1500ms of speech (75 frames of 20ms) -> hasDetectedSpeech=true, liveSpeechMs>=1400, no autoStop yet
        var lastFb: VoiceprintEnrollmentAnalyzer.LiveFrameResult? = null
        for (i in 0 until 75) {
            lastFb = tracker.processFrame(speechFrame)
            assertFalse("Must not auto-stop while still speaking", lastFb.shouldAutoStop)
        }
        assertTrue(lastFb!!.hasDetectedSpeech)
        assertTrue(lastFb.liveSpeechMs >= 1400)

        // Feed 660ms trailing silence (33 frames) -> not yet 700ms
        for (i in 0 until 33) {
            lastFb = tracker.processFrame(silentFrame)
            assertFalse("Should not auto-stop before 700ms silence (frame $i)", lastFb.shouldAutoStop)
        }
        // Feed 2 more frames (40ms -> total 700ms trailing silence) -> MUST trigger autoStop!
        tracker.processFrame(silentFrame)
        lastFb = tracker.processFrame(silentFrame)
        assertTrue("Expected autoStopOnSilence at >=700ms trailing silence", lastFb.shouldAutoStop)
    }

    @Test
    fun mediumLowSnr8dBNoisyRoomStillTrimsLeadingAndTrailingNoise() {
        // P1-2 regression: floorDb ~ -38 dBFS, speech p85Db ~ -30 dBFS (SNR ~ 8 dB).
        // adaptiveThresh MUST stay strictly above floorDb (+3 dB margin) so leading/trailing noise is trimmed!
        val leadNoise = synthSine(1000, freqHz = 350.0, rmsDbfs = -38.0)
        val speech = synthSine(1600, freqHz = 220.0, rmsDbfs = -30.0)
        val trailNoise = synthSine(1000, freqHz = 350.0, rmsDbfs = -38.0)
        val pcm = concat(leadNoise, speech, trailNoise)

        val res = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(pcm)
        assertEquals(3600, res.totalMs)
        assertTrue("Expected SNR in 6..11 dB range, got ${res.snrDb}", res.snrDb in 6.0f..11.0f)
        assertTrue(
            "Expected leading/trailing noise trimmed (trimmedMs ~ 1840ms, NOT 3600ms), got ${res.trimmedMs}",
            res.trimmedMs in 1700..2100
        )
        assertTrue("Expected speechDurationMs near 1600ms, got ${res.speechDurationMs}", res.speechDurationMs in 1500..1700)
        assertTrue("Expected high in-span vadRatio >= 0.90, got ${res.vadRatio}", res.vadRatio >= 0.90f)
    }
}
