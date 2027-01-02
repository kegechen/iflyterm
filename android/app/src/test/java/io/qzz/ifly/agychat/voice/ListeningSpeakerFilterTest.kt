package io.qzz.ifly.agychat.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.pow
import kotlin.math.sin
import kotlin.math.sqrt

/**
 * 14-group pure-JVM red-team & regression unit test matrix for [ListeningSpeakerFilter]
 * (strictly 1:1 aligned with `voiceprint_speaker_filter_arch.md` v2.0 §6.2).
 *
 * Invariants:
 * - Zero `org.json.*`, zero Android runtime dependencies, zero `Thread.sleep` flakiness.
 * - Deterministic clocks and latches throughout.
 */
class ListeningSpeakerFilterTest {

    private val dim = VoiceprintMatcher.DEFAULT_EMBEDDING_DIM
    private val sampleRate = ListeningSpeakerFilter.SAMPLE_RATE_HZ
    private val frameSize = ListeningSpeakerFilter.FRAME_SAMPLES // 640 (40ms)

    private fun unitVecAtAngle(angleRad: Double): FloatArray {
        val v = FloatArray(dim)
        v[0] = cos(angleRad).toFloat()
        v[1] = sin(angleRad).toFloat()
        return VoiceprintMatcher.l2Normalize(v)!!
    }

    /** Creates a probe vector whose exact cosine similarity to `(1, 0, ...)` is `targetCos`. */
    private fun unitVecWithCosine(targetCos: Double): FloatArray {
        val c = targetCos.coerceIn(-1.0, 1.0)
        val s = sqrt((1.0 - c * c).coerceAtLeast(0.0))
        val v = FloatArray(dim)
        v[0] = c.toFloat()
        v[1] = s.toFloat()
        return VoiceprintMatcher.l2Normalize(v)!!
    }

    private fun buildOwnerProfile(
        modelId: String = VoiceprintMatcher.DEFAULT_MODEL_ID
    ): VoiceprintMatcher.OwnerVoiceprintProfile {
        val samples = listOf(
            VoiceprintMatcher.VoiceprintSample(1, 20f, 2200, unitVecAtAngle(0.0)),
            VoiceprintMatcher.VoiceprintSample(2, 20f, 2200, unitVecAtAngle(0.0)),
            VoiceprintMatcher.VoiceprintSample(3, 20f, 2200, unitVecAtAngle(0.0))
        )
        return VoiceprintMatcher.buildProfile(samples, modelId = modelId, enrolledAtMs = 1_700_000_000_000L).profile!!
    }

    private fun constantRmsFrame(rmsDbfs: Float, seedIdx: Int = 0): FloatArray {
        val targetRms = 10.0.pow(rmsDbfs / 20.0)
        val raw = DoubleArray(frameSize) { i ->
            val t = (seedIdx * frameSize + i).toDouble() / sampleRate.toDouble()
            0.6 * sin(2.0 * PI * 520.0 * t) + 0.4 * sin(2.0 * PI * 1240.0 * t)
        }
        var sumSq = 0.0
        for (v in raw) sumSq += v * v
        val curRms = sqrt(sumSq / frameSize.toDouble())
        val scale = if (curRms > 1e-9) targetRms / curRms else 0.0
        return FloatArray(frameSize) { i -> (raw[i] * scale).toFloat().coerceIn(-0.98f, 0.98f) }
    }

    /** Converges [ListeningSpeakerFilter.listeningNoiseTracker] with 15 non-speech frames at [noiseDbfs]. */
    private fun convergeNoiseFloor(
        filter: ListeningSpeakerFilter,
        ring: SpscFloatRingBuffer,
        epoch: Long,
        noiseDbfs: Float = -54f,
        startMs: Long = 1_000L
    ): Long {
        var now = startMs
        val quietFrame = constantRmsFrame(noiseDbfs)
        repeat(ListeningSpeakerFilter.NOISE_CONVERGENCE_MIN_NON_SPEECH_FRAMES + 5) {
            filter.onListeningAudioFrame(
                epoch = epoch,
                forceReset = false,
                samples = quietFrame,
                speechDetected = false,
                partialTextBlank = true,
                inBufferingSend = false,
                nowMs = now,
                echoGuardUntilMs = 0L,
                svRingBuffer = ring,
                filterActive = true
            )
            now += 40L
        }
        assertTrue(filter.isNoiseTrackerConverged())
        return now
    }

    /** Feeds [speechFrames] of speech at [speechDbfs] and returns the last dispatched [ListeningSpeakerFilter.ListeningSvRequest]. */
    private fun feedSpeechUtterance(
        filter: ListeningSpeakerFilter,
        ring: SpscFloatRingBuffer,
        epoch: Long,
        speechFrames: Int,
        speechDbfs: Float,
        startMs: Long,
        partialTextBlank: Boolean = false,
        inBufferingSend: Boolean = false
    ): Pair<ListeningSpeakerFilter.ListeningSvRequest?, Long> {
        var now = startMs
        var lastReq: ListeningSpeakerFilter.ListeningSvRequest? = null
        for (i in 0 until speechFrames) {
            val frame = constantRmsFrame(speechDbfs, i)
            val res = filter.onListeningAudioFrame(
                epoch = epoch,
                forceReset = false,
                samples = frame,
                speechDetected = true,
                partialTextBlank = partialTextBlank,
                inBufferingSend = inBufferingSend,
                nowMs = now,
                echoGuardUntilMs = 0L,
                svRingBuffer = ring,
                filterActive = true
            )
            if (res.dispatchRequest != null) {
                lastReq = res.dispatchRequest
            }
            now += 40L
        }
        return lastReq to now
    }

    // -------------------------------------------------------------------------
    // T1: 3-zone SNR thresholds + heavy noise (<6dB) + cold-start unconverged Fail-Open
    // -------------------------------------------------------------------------
    @Test
    fun t1_threeZoneThresholdsHeavyNoiseAndColdStartFailOpen() {
        val filter = ListeningSpeakerFilter()
        val profile = buildOwnerProfile()

        // Normal SNR (>= 12 dB): >= 0.48 OWNER, [0.38, 0.48) GRAY_ZONE, < 0.38 REJECT
        assertEquals(
            ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED,
            filter.scoreEmbeddingThreeZone(1L, unitVecWithCosine(0.49), profile, avgSnrDb = 16f, speechMs = 960, noiseConverged = true).verdict
        )
        assertEquals(
            ListeningSpeakerFilter.Verdict.GRAY_ZONE_PASS,
            filter.scoreEmbeddingThreeZone(1L, unitVecWithCosine(0.42), profile, avgSnrDb = 16f, speechMs = 960, noiseConverged = true).verdict
        )
        assertEquals(
            ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER,
            filter.scoreEmbeddingThreeZone(1L, unitVecWithCosine(0.35), profile, avgSnrDb = 16f, speechMs = 960, noiseConverged = true).verdict
        )

        // Medium SNR (6..12 dB): requires >= 1000ms; >= 0.44 OWNER, [0.34, 0.44) GRAY_ZONE, < 0.34 REJECT
        val medTooShort = filter.scoreEmbeddingThreeZone(2L, unitVecWithCosine(0.20), profile, avgSnrDb = 9f, speechMs = 960, noiseConverged = true)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, medTooShort.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.SHORT_UTTERANCE, medTooShort.reason)

        assertEquals(
            ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED,
            filter.scoreEmbeddingThreeZone(2L, unitVecWithCosine(0.45), profile, avgSnrDb = 9f, speechMs = 1040, noiseConverged = true).verdict
        )
        assertEquals(
            ListeningSpeakerFilter.Verdict.GRAY_ZONE_PASS,
            filter.scoreEmbeddingThreeZone(2L, unitVecWithCosine(0.36), profile, avgSnrDb = 9f, speechMs = 1040, noiseConverged = true).verdict
        )
        assertEquals(
            ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER,
            filter.scoreEmbeddingThreeZone(2L, unitVecWithCosine(0.31), profile, avgSnrDb = 9f, speechMs = 1040, noiseConverged = true).verdict
        )

        // Heavy noise (< 6 dB): MUST Fail-Open even on very low score
        val heavyNoise = filter.scoreEmbeddingThreeZone(3L, unitVecWithCosine(0.05), profile, avgSnrDb = 5.5f, speechMs = 1600, noiseConverged = true)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, heavyNoise.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.HIGH_NOISE_OR_UNCONVERGED, heavyNoise.reason)

        // Cold-start unconverged (< 15 non-speech frames): MUST Fail-Open even on very low score
        val unconverged = filter.scoreEmbeddingThreeZone(4L, unitVecWithCosine(0.05), profile, avgSnrDb = 18f, speechMs = 1600, noiseConverged = false)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, unconverged.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.HIGH_NOISE_OR_UNCONVERGED, unconverged.reason)

        // Verify live tracker transitions from unconverged (14 frames) to converged (15 frames)
        val fresh = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val quiet = constantRmsFrame(-54f)
        repeat(ListeningSpeakerFilter.NOISE_CONVERGENCE_MIN_NON_SPEECH_FRAMES - 1) { i ->
            fresh.onListeningAudioFrame(1L, false, quiet, quiet.size, false, true, false, 1000L + i * 40L, 0L, ring, true)
        }
        assertFalse(fresh.isNoiseTrackerConverged())
        fresh.onListeningAudioFrame(1L, false, quiet, quiet.size, false, true, false, 2000L, 0L, ring, true)
        assertTrue(fresh.isNoiseTrackerConverged())
    }

    // -------------------------------------------------------------------------
    // T2: Short utterance (< 800ms) 100% Fail-Open; >= 800ms allowed to reject
    // -------------------------------------------------------------------------
    @Test
    fun t2_shortUtteranceAlwaysFailOpenAndLongUtteranceCanReject() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        var now = convergeNoiseFloor(filter, ring, epoch = 10L)
        // 19 frames = 760ms (< 800ms): must Fail-Open immediately without rejecting
        val (shortReq, afterShortMs) = feedSpeechUtterance(filter, ring, epoch = 10L, speechFrames = 19, speechDbfs = -18f, startMs = now)
        assertNull("Should not dispatch below 800ms", shortReq)
        val shortDecision = filter.evaluateCommitGate(committedEpoch = 10L, nowMs = afterShortMs, filterActive = true)
        assertTrue(shortDecision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, shortDecision.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.SHORT_UTTERANCE, shortDecision.failOpenReason)

        // Epoch 11: 20 frames = 800ms in BUFFERING_SEND -> dispatches and rejects bystander
        now = afterShortMs + 100L
        val (longReq, afterLongMs) = feedSpeechUtterance(
            filter,
            ring,
            epoch = 11L,
            speechFrames = 20,
            speechDbfs = -18f,
            startMs = now,
            inBufferingSend = true
        )
        assertNotNull("Expected dispatch at 800ms in BUFFERING_SEND", longReq)
        filter.evaluateListeningEmbedding(longReq!!, unitVecWithCosine(0.15), profile)
        longReq.complete()
        val longDecision = filter.evaluateCommitGate(committedEpoch = 11L, nowMs = afterLongMs, filterActive = true)
        assertTrue(longDecision.shouldReject)
        assertEquals(ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER, longDecision.verdict)
    }

    // -------------------------------------------------------------------------
    // T3: Null/exception/model-mismatch/timeout/circuit-breaker Fail-Open
    // -------------------------------------------------------------------------
    @Test
    fun t3_exceptionTimeoutModelMismatchAndCircuitBreakerFailOpen() {
        val filter = ListeningSpeakerFilter(expectedModelId = VoiceprintMatcher.DEFAULT_MODEL_ID)
        val ring = SpscFloatRingBuffer(32_000)
        val ownerProfile = buildOwnerProfile()
        val wrongModelProfile = buildOwnerProfile(modelId = "other_model_v9")

        // Model ID mismatch -> Fail-Open
        val mismatch = filter.scoreEmbeddingThreeZone(1L, unitVecWithCosine(0.05), wrongModelProfile, 18f, 1200, true)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, mismatch.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.FILTER_INACTIVE, mismatch.reason)

        // Null embedding -> Fail-Open
        val nullEmb = filter.scoreEmbeddingThreeZone(1L, null, ownerProfile, 18f, 1200, true)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, nullEmb.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT, nullEmb.reason)

        // In-flight latch timeout (bounded <= 80ms; use 10ms in test to keep suite fast and deterministic)
        val now = convergeNoiseFloor(filter, ring, epoch = 20L)
        val (req, afterMs) = feedSpeechUtterance(filter, ring, epoch = 20L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        assertNotNull(req)
        // Do NOT complete req.slot.inFlightLatch -> evaluateCommitGate must time out cleanly and Fail-Open
        val startNs = System.nanoTime()
        val timeoutDecision = filter.evaluateCommitGate(
            committedEpoch = 20L,
            nowMs = afterMs,
            filterActive = true,
            waitTimeoutMs = 10L
        )
        val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
        assertTrue(timeoutDecision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, timeoutDecision.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.INFERENCE_UNAVAILABLE_OR_TIMEOUT, timeoutDecision.failOpenReason)
        assertTrue("Expected bounded wait, got ${elapsedMs}ms", elapsedMs < 500L)
        req!!.complete()

        // Circuit breaker: 3 consecutive slow (>180ms) or null failures trip breaker and sync speakerFilterActive=false
        assertFalse(filter.circuitBreaker.record(embeddingPresent = true, costMs = 181L))
        assertFalse(filter.circuitBreaker.record(embeddingPresent = false, costMs = 40L))
        assertTrue(filter.circuitBreaker.record(embeddingPresent = true, costMs = 200L))
        assertTrue(filter.circuitBreaker.isBroken())

        val act = ListeningSpeakerFilter.computeActivationState(
            supportedInBuild = true,
            autoBargeInEnabled = true,
            voiceprintBargeInEnabled = true,
            voiceprintSpeakerFilterEnabled = true,
            hasEnrolledProfile = true,
            svEngineReady = true,
            speakerFilterSessionBypassed = false,
            circuitBroken = filter.circuitBreaker.isBroken()
        )
        assertFalse(act.speakerFilterActive)
        assertFalse(act.bargeInVoiceprintActive)

        val brokenDecision = filter.evaluateCommitGate(committedEpoch = 20L, nowMs = afterMs + 50L, filterActive = true)
        assertTrue(brokenDecision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.CIRCUIT_BROKEN, brokenDecision.failOpenReason)
    }

    // -------------------------------------------------------------------------
    // T4: Local safety commands (hangup / stop speaking / 3s revoke) always pass
    // -------------------------------------------------------------------------
    @Test
    fun t4_safetyControlCommandsAlwaysBypassSpeakerFilter() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        val now = convergeNoiseFloor(filter, ring, epoch = 30L)
        val (req, afterMs) = feedSpeechUtterance(filter, ring, epoch = 30L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        assertNotNull(req)
        filter.evaluateListeningEmbedding(req!!, unitVecWithCosine(0.05), profile)
        req.complete()

        // Even though the slot says REJECT_OTHER_SPEAKER, safety control command MUST pass and not increment ignore counter
        val decision = filter.evaluateCommitGate(
            committedEpoch = 30L,
            nowMs = afterMs,
            filterActive = true,
            isSafetyControlCommand = true
        )
        assertTrue(decision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, decision.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.SAFETY_COMMAND, decision.failOpenReason)
        assertEquals(0, filter.consecutiveIgnoreCount(afterMs))
    }

    // -------------------------------------------------------------------------
    // T5: Owner Sticky within utterance (locks OWNER_CONFIRMED, never flips)
    // -------------------------------------------------------------------------
    @Test
    fun t5_ownerStickyWithinUtteranceNeverFlipsOrRedispatches() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        val now = convergeNoiseFloor(filter, ring, epoch = 40L)
        val (firstReq, afterFirstMs) = feedSpeechUtterance(filter, ring, epoch = 40L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        assertNotNull(firstReq)

        val v1 = filter.evaluateListeningEmbedding(firstReq!!, unitVecWithCosine(0.85), profile)
        firstReq.complete()
        assertEquals(ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED, v1.verdict)

        // Late low-score evaluation against the same slot MUST NOT overwrite OWNER_CONFIRMED
        val vLate = filter.evaluateListeningEmbedding(firstReq, unitVecWithCosine(0.05), profile)
        assertEquals(ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED, vLate.verdict)

        // Subsequent 1200ms (30 frames) of speech in the same epoch MUST NOT dispatch any further SV request
        val (secondReq, afterSecondMs) = feedSpeechUtterance(filter, ring, epoch = 40L, speechFrames = 30, speechDbfs = -18f, startMs = afterFirstMs)
        assertNull("Owner-locked utterance must not dispatch additional SV inference", secondReq)

        val decision = filter.evaluateCommitGate(committedEpoch = 40L, nowMs = afterSecondMs, filterActive = true)
        assertEquals(ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED, decision.verdict)
    }

    // -------------------------------------------------------------------------
    // T6: 45s sliding window anti-lockout (>=3 triggers, >45s decays, OWNER resets)
    // -------------------------------------------------------------------------
    @Test
    fun t6_antiLockout45sSlidingWindowAndOwnerReset() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        fun runUtterance(epoch: Long, startMs: Long, cosSim: Double): ListeningSpeakerFilter.CommitGateDecision {
            val (req, endMs) = feedSpeechUtterance(filter, ring, epoch = epoch, speechFrames = 24, speechDbfs = -18f, startMs = startMs)
            assertNotNull(req)
            filter.evaluateListeningEmbedding(req!!, unitVecWithCosine(cosSim), profile)
            req.complete()
            return filter.evaluateCommitGate(committedEpoch = epoch, nowMs = endMs, filterActive = true)
        }

        convergeNoiseFloor(filter, ring, epoch = 50L, startMs = 1_000L)

        // 1st ignore at ~10s, 2nd at ~25s, 3rd at ~40s -> all within 45s -> triggers anti-lockout
        val d1 = runUtterance(51L, 10_000L, 0.15)
        assertEquals(1, d1.consecutiveIgnoreCount)
        assertFalse(d1.shouldTriggerAntiLockout)

        val d2 = runUtterance(52L, 25_000L, 0.15)
        assertEquals(2, d2.consecutiveIgnoreCount)
        assertFalse(d2.shouldTriggerAntiLockout)

        val d3 = runUtterance(53L, 40_000L, 0.15)
        assertEquals(3, d3.consecutiveIgnoreCount)
        assertTrue(d3.shouldTriggerAntiLockout)

        // 1 OWNER_CONFIRMED immediately resets counter to 0
        val ownerHit = runUtterance(54L, 45_000L, 0.85)
        assertEquals(ListeningSpeakerFilter.Verdict.OWNER_CONFIRMED, ownerHit.verdict)
        assertEquals(0, ownerHit.consecutiveIgnoreCount)
        assertEquals(0, filter.consecutiveIgnoreCount(46_000L))

        // Decay beyond 45s window: ignores at t=100s, t=120s, t=147s -> t=100s evicted -> count == 2
        assertEquals(1, runUtterance(55L, 100_000L, 0.15).consecutiveIgnoreCount)
        assertEquals(2, runUtterance(56L, 120_000L, 0.15).consecutiveIgnoreCount)
        val afterDecay = runUtterance(57L, 147_000L, 0.15)
        assertEquals(2, afterDecay.consecutiveIgnoreCount)
        assertFalse(afterDecay.shouldTriggerAntiLockout)
    }

    // -------------------------------------------------------------------------
    // T7: Session bypass + hangup/refresh reset + monotonic cross-call event seq + anti-echo tone guard
    // -------------------------------------------------------------------------
    @Test
    fun t7_sessionBypassResetMonotonicSeqAndIgnoreToneGuard() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        val now = convergeNoiseFloor(filter, ring, epoch = 60L)
        val (req, endMs) = feedSpeechUtterance(filter, ring, epoch = 60L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        filter.evaluateListeningEmbedding(req!!, unitVecWithCosine(0.10), profile)
        req.complete()

        // Enable temporary session bypass -> passes as SESSION_BYPASSED
        filter.setSessionBypassed(true)
        assertTrue(filter.isSessionBypassed())
        val bypassed = filter.evaluateCommitGate(committedEpoch = 60L, nowMs = endMs, filterActive = true)
        assertTrue(bypassed.shouldAccept)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.SESSION_BYPASSED, bypassed.failOpenReason)

        // ACTION_REFRESH_PREFS resets sessionBypassed=false
        filter.onPrefsRefreshed()
        assertFalse(filter.isSessionBypassed())

        // Cross-call monotonic speakerIgnoredEventSeq never resets across onCallEnded()
        val seq1 = filter.nextSpeakerIgnoredEventSeq()
        val seq2 = filter.nextSpeakerIgnoredEventSeq()
        assertEquals(1L, seq1)
        assertEquals(2L, seq2)

        filter.setSessionBypassed(true)
        filter.onCallEnded()
        assertFalse(filter.isSessionBypassed())
        assertEquals(2L, filter.currentSpeakerIgnoredEventSeq())
        assertEquals(3L, filter.nextSpeakerIgnoredEventSeq())

        // Anti-echo ignore tone guard: 280ms echoGuard refresh + 2500ms cooldown + mute/focus suppression
        val suppressed = filter.ignoreToneGuard.tryAcquirePlay(
            nowMs = 5_000L,
            ignoreToneEnabled = true,
            audioFocusLost = true,
            micMuted = false,
            isListeningPhase = true,
            currentEchoGuardUntilMs = 0L
        )
        assertFalse(suppressed.shouldPlay)

        val played1 = filter.ignoreToneGuard.tryAcquirePlay(
            nowMs = 5_000L,
            ignoreToneEnabled = true,
            audioFocusLost = false,
            micMuted = false,
            isListeningPhase = true,
            currentEchoGuardUntilMs = 4_900L
        )
        assertTrue(played1.shouldPlay)
        assertEquals(5_280L, played1.nextEchoGuardUntilMs)

        // Within 2500ms cooldown -> blocked
        val blockedByCooldown = filter.ignoreToneGuard.tryAcquirePlay(
            nowMs = 7_499L,
            ignoreToneEnabled = true,
            audioFocusLost = false,
            micMuted = false,
            isListeningPhase = true,
            currentEchoGuardUntilMs = 5_280L
        )
        assertFalse(blockedByCooldown.shouldPlay)

        // At >= 2500ms cooldown -> allowed again and refreshes 280ms echo guard
        val played2 = filter.ignoreToneGuard.tryAcquirePlay(
            nowMs = 7_500L,
            ignoreToneEnabled = true,
            audioFocusLost = false,
            micMuted = false,
            isListeningPhase = true,
            currentEchoGuardUntilMs = 5_280L
        )
        assertTrue(played2.shouldPlay)
        assertEquals(7_780L, played2.nextEchoGuardUntilMs)
    }

    // -------------------------------------------------------------------------
    // T8: Dual-mode orthogonal decoupling (autoBargeInEnabled=false && speakerFilter=true)
    // -------------------------------------------------------------------------
    @Test
    fun t8_orthogonalDecouplingKeepsSvEngineAliveWithoutAutoBargeIn() {
        // Barge-in OFF, Listening Speaker Filter ON -> svEngine MUST stay loaded and filter active
        val filterOnly = ListeningSpeakerFilter.computeActivationState(
            supportedInBuild = true,
            autoBargeInEnabled = false,
            voiceprintBargeInEnabled = true,
            voiceprintSpeakerFilterEnabled = true,
            hasEnrolledProfile = true,
            svEngineReady = true,
            speakerFilterSessionBypassed = false,
            circuitBroken = false
        )
        assertFalse(filterOnly.bargeInVpWanted)
        assertTrue(filterOnly.listeningVpWanted)
        assertTrue(filterOnly.svEngineWanted)
        assertFalse(filterOnly.bargeInVoiceprintActive)
        assertTrue(filterOnly.speakerFilterActive)

        // Barge-in ON, Listening Speaker Filter OFF -> svEngine loaded for barge-in only
        val bargeInOnly = ListeningSpeakerFilter.computeActivationState(
            supportedInBuild = true,
            autoBargeInEnabled = true,
            voiceprintBargeInEnabled = true,
            voiceprintSpeakerFilterEnabled = false,
            hasEnrolledProfile = true,
            svEngineReady = true,
            speakerFilterSessionBypassed = false,
            circuitBroken = false
        )
        assertTrue(bargeInOnly.bargeInVpWanted)
        assertFalse(bargeInOnly.listeningVpWanted)
        assertTrue(bargeInOnly.svEngineWanted)
        assertTrue(bargeInOnly.bargeInVoiceprintActive)
        assertFalse(bargeInOnly.speakerFilterActive)

        // Standard flavor (supportedInBuild=false) -> everything strictly false
        val standardFlavor = ListeningSpeakerFilter.computeActivationState(
            supportedInBuild = false,
            autoBargeInEnabled = true,
            voiceprintBargeInEnabled = true,
            voiceprintSpeakerFilterEnabled = true,
            hasEnrolledProfile = true,
            svEngineReady = false,
            speakerFilterSessionBypassed = false,
            circuitBroken = false
        )
        assertFalse(standardFlavor.svEngineWanted)
        assertFalse(standardFlavor.bargeInVoiceprintActive)
        assertFalse(standardFlavor.speakerFilterActive)

        // Verify preference key constants match architecture & UI spec
        assertEquals("voiceprint_speaker_filter_enabled", VoiceModelPluginStore.KEY_VOICEPRINT_SPEAKER_FILTER_ENABLED)
        assertEquals("voiceprint_ignore_tone_enabled", VoiceModelPluginStore.KEY_VOICEPRINT_IGNORE_TONE_ENABLED)
    }

    // -------------------------------------------------------------------------
    // T9: 6-frame 240ms pre-VAD lookback + 10ms fade-in + min(avail,want)>=12800 + PCM scrubbing
    // -------------------------------------------------------------------------
    @Test
    fun t9_preVadLookbackFadeInSafeWindowReadAndPcmZeroing() {
        val ring = SpscFloatRingBuffer(32_000)
        val preVad = ListeningSpeakerFilter.PreVadPcmRing(maxFrames = 6, frameSamples = frameSize)

        // Push 8 tagged non-speech frames (1..8) -> only latest 6 frames (3..8) must survive (3840 samples)
        for (tag in 1..8) {
            preVad.pushFrame(FloatArray(frameSize) { tag.toFloat() / 100f })
        }
        assertEquals(6, preVad.bufferedFrameCount())

        // First onset: drain WITHOUT fade-in
        val drained1 = preVad.drainTo(ring, applyFadeIn = false)
        assertEquals(6 * frameSize, drained1)
        assertEquals(0, preVad.bufferedFrameCount())
        val snap1 = FloatArray(drained1)
        assertEquals(drained1, ring.copyLatestWindow(snap1, drained1))
        // Frame 0 in snap1 must be tag=3 (0.03f), last frame must be tag=8 (0.08f)
        assertEquals(0.03f, snap1[0], 1e-5f)
        assertEquals(0.08f, snap1[drained1 - 1], 1e-5f)

        // Spliced onset after pause: drain WITH 10ms (160-sample) linear fade-in
        ring.clearAndZero()
        preVad.pushFrame(FloatArray(frameSize) { 0.80f })
        val drained2 = preVad.drainTo(ring, applyFadeIn = true, fadeInSamples = 160)
        assertEquals(frameSize, drained2)
        val snap2 = FloatArray(frameSize)
        assertEquals(frameSize, ring.copyLatestWindow(snap2, frameSize))
        assertEquals(0.80f * (1f / 160f), snap2[0], 1e-5f)
        assertEquals(0.80f * (80f / 160f), snap2[79], 1e-5f)
        assertEquals(0.80f, snap2[159], 1e-5f)
        assertEquals(0.80f, snap2[200], 1e-5f)

        // readWindowForListening: avail < 12800 returns 0; avail == 12800 returns 12800 even when want=16000
        ring.clearAndZero()
        ring.write(FloatArray(12_799) { 0.25f })
        val scratch = FloatArray(24_000)
        assertEquals(0, ListeningSpeakerFilter.readWindowForListening(ring, scratch, avgSnrDb = 18f))

        ring.write(FloatArray(1) { 0.25f }) // avail is now exactly 12_800
        assertEquals(12_800, ListeningSpeakerFilter.readWindowForListening(ring, scratch, avgSnrDb = 18f))

        // extractListeningEmbeddingAndZero MUST scrub scratchBuf to all zeros on both success and failure
        val fakeEngine = object : SpeakerVerifyEngine {
            override fun isRuntimeAvailable(): Boolean = true
            override fun initialize(modelFile: File, numThreads: Int) = Unit
            override fun embeddingDim(): Int = dim
            override fun extractEmbedding(samples: FloatArray, sampleRate: Int): FloatArray {
                assertEquals(12_800, samples.size)
                return unitVecAtAngle(0.0)
            }
            override fun release() = Unit
        }
        val emb = ListeningSpeakerFilter.extractListeningEmbeddingAndZero(fakeEngine, ring, scratch, avgSnrDb = 18f)
        assertNotNull(emb)
        assertTrue("scratchBuf must be zeroed after extraction", scratch.all { it == 0f })

        val throwingEngine = object : SpeakerVerifyEngine {
            override fun isRuntimeAvailable(): Boolean = true
            override fun initialize(modelFile: File, numThreads: Int) = Unit
            override fun embeddingDim(): Int = dim
            override fun extractEmbedding(samples: FloatArray, sampleRate: Int): FloatArray? {
                throw IllegalStateException("simulated native error")
            }
            override fun release() = Unit
        }
        assertNull(ListeningSpeakerFilter.extractListeningEmbeddingAndZero(throwingEngine, ring, scratch, avgSnrDb = 18f))
        assertTrue("scratchBuf must be zeroed even on exception", scratch.all { it == 0f })
    }

    // -------------------------------------------------------------------------
    // T10: Independent listeningNoiseTracker isolated from BargeInGate.noiseTracker
    // -------------------------------------------------------------------------
    @Test
    fun t10_independentListeningNoiseTrackerIsolatedFromBargeInGate() {
        val gate = BargeInGate(sampleRate)
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)

        // Pollute BargeInGate.noiseTracker during SPEAKING ECHO_TOO_HIGH up toward -22 dBFS
        repeat(250) {
            gate.noiseTracker.update(-22f, isSpeechFrame = false)
        }
        assertTrue("BargeInGate floor should be heavily inflated", gate.currentNoiseFloorDbfs() > -26f)

        // Echo guard window MUST NOT pollute listeningNoiseTracker
        val loudEcho = constantRmsFrame(-18f)
        repeat(20) { i ->
            filter.onListeningAudioFrame(
                epoch = 1L,
                forceReset = false,
                samples = loudEcho,
                speechDetected = false,
                partialTextBlank = true,
                inBufferingSend = false,
                nowMs = 1_000L + i * 40L,
                echoGuardUntilMs = 2_000L,
                svRingBuffer = ring,
                filterActive = true
            )
        }
        assertEquals(0, filter.listeningNoiseTracker.nonSpeechFramesObserved())

        // After echo guard expires, quiet room frames (-56 dBFS) rapidly converge listeningNoiseTracker (alphaDown=0.14)
        convergeNoiseFloor(filter, ring, epoch = 1L, noiseDbfs = -56f, startMs = 2_100L)
        assertTrue(
            "listeningNoiseTracker should converge near -56 dBFS independently, got ${filter.listeningNoiseTracker.currentNoiseFloorDbfs()}",
            filter.listeningNoiseTracker.currentNoiseFloorDbfs() < -53f
        )
        // BargeInGate.noiseTracker remains completely untouched
        assertTrue(gate.currentNoiseFloorDbfs() > -26f)
    }

    // -------------------------------------------------------------------------
    // T11: Empty-ASR silence >= 1500ms auto-clears svRingBuffer (prevents bystander+owner splicing)
    // -------------------------------------------------------------------------
    @Test
    fun t11_emptyAsrSilence1500msAutoClearsRingPreventsSplicing() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)

        var now = convergeNoiseFloor(filter, ring, epoch = 70L, startMs = 1_000L)

        // Bystander cough/mumble: 13 frames = 520ms with empty ASR partial
        val (_, afterCoughMs) = feedSpeechUtterance(
            filter,
            ring,
            epoch = 70L,
            speechFrames = 13,
            speechDbfs = -18f,
            startMs = now,
            partialTextBlank = true
        )
        assertEquals(520, filter.currentUtteranceSpeechMs(70L))
        assertTrue(ring.availableSamples() >= 13 * frameSize)

        // Continuous empty-ASR silence for 1520ms (39 frames @ 40ms) -> triggers auto-clear
        now = afterCoughMs
        val quiet = constantRmsFrame(-54f)
        var resetSeen = false
        for (i in 0 until 40) {
            val res = filter.onListeningAudioFrame(
                epoch = 70L,
                forceReset = false,
                samples = quiet,
                speechDetected = false,
                partialTextBlank = true,
                inBufferingSend = false,
                nowMs = now,
                echoGuardUntilMs = 0L,
                svRingBuffer = ring,
                filterActive = true
            )
            if (res.emptyAsrResetTriggered) {
                resetSeen = true
                assertTrue(res.clearedRing)
                assertEquals(0, ring.availableSamples())
                assertEquals(0, filter.currentUtteranceSpeechMs(70L))
                break
            }
            now += 40L
        }
        assertTrue("Expected empty-ASR 1500ms auto-reset", resetSeen)

        // Owner now says a 520ms short command ("发吧") -> total speech is 520ms (< 800ms), protected by F3
        val (_, afterOwnerMs) = feedSpeechUtterance(
            filter,
            ring,
            epoch = 70L,
            speechFrames = 13,
            speechDbfs = -18f,
            startMs = now + 40L,
            partialTextBlank = false
        )
        assertEquals(520, filter.currentUtteranceSpeechMs(70L))
        val decision = filter.evaluateCommitGate(committedEpoch = 70L, nowMs = afterOwnerMs, filterActive = true)
        assertTrue(decision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.SHORT_UTTERANCE, decision.failOpenReason)
    }

    // -------------------------------------------------------------------------
    // T12: Post auto_voiceprint barge-in 4s single-utterance grace & immediate consumption
    // -------------------------------------------------------------------------
    @Test
    fun t12_ownerBargeInGraceAppliesOnlyToFirstUtteranceAndBlocksExtremeTakeover() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        convergeNoiseFloor(filter, ring, epoch = 80L, startMs = 1_000L)

        // Arm grace on confirmed auto_voiceprint barge-in at t=10_000
        filter.onOwnerBargeInConfirmed(nowMs = 10_000L)

        // 1st utterance within 4s (t=11_000..11_960), low score 0.30 (not extreme takeover) -> grace PASS
        val (req1, end1) = feedSpeechUtterance(filter, ring, epoch = 81L, speechFrames = 24, speechDbfs = -18f, startMs = 11_000L)
        filter.evaluateListeningEmbedding(req1!!, unitVecWithCosine(0.30), profile)
        req1.complete()
        val d1 = filter.evaluateCommitGate(committedEpoch = 81L, nowMs = end1, filterActive = true)
        assertTrue(d1.shouldAccept)
        assertEquals(ListeningSpeakerFilter.Verdict.FAIL_OPEN, d1.verdict)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.OWNER_BARGE_IN_GRACE, d1.failOpenReason)

        // 2nd utterance STILL within 4s (t=12_100..13_060) -> grace already consumed -> bystander REJECTED!
        val (req2, end2) = feedSpeechUtterance(filter, ring, epoch = 82L, speechFrames = 24, speechDbfs = -18f, startMs = 12_100L)
        filter.evaluateListeningEmbedding(req2!!, unitVecWithCosine(0.30), profile)
        req2.complete()
        val d2 = filter.evaluateCommitGate(committedEpoch = 82L, nowMs = end2, filterActive = true)
        assertTrue(d2.shouldReject)
        assertEquals(ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER, d2.verdict)

        // Extreme bystander takeover on 1st utterance (>= 1200ms && score < 0.28) -> MUST REJECT even with grace
        filter.onOwnerBargeInConfirmed(nowMs = 20_000L)
        val (req3, end3) = feedSpeechUtterance(filter, ring, epoch = 83L, speechFrames = 32, speechDbfs = -18f, startMs = 20_500L)
        filter.evaluateListeningEmbedding(req3!!, unitVecWithCosine(0.20), profile)
        req3.complete()
        val d3 = filter.evaluateCommitGate(committedEpoch = 83L, nowMs = end3, filterActive = true)
        assertTrue(d3.shouldReject)

        // Beyond 4s window -> grace expired -> MUST REJECT
        filter.onOwnerBargeInConfirmed(nowMs = 30_000L)
        val (req4, end4) = feedSpeechUtterance(filter, ring, epoch = 84L, speechFrames = 24, speechDbfs = -18f, startMs = 33_500L)
        filter.evaluateListeningEmbedding(req4!!, unitVecWithCosine(0.30), profile)
        req4.complete()
        val d4 = filter.evaluateCommitGate(committedEpoch = 84L, nowMs = end4, filterActive = true) // end4 = 34_460 (> 34_000)
        assertTrue(d4.shouldReject)
    }

    // -------------------------------------------------------------------------
    // T13: Manual PTT/send bypasses filter; voice manualTail ("发吧") still gated + hangup draft guard
    // -------------------------------------------------------------------------
    @Test
    fun t13_manualBypassVsVoiceTailAndHangupDraftPollutionGuard() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        val now = convergeNoiseFloor(filter, ring, epoch = 90L)
        val (req, endMs) = feedSpeechUtterance(filter, ring, epoch = 90L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        filter.evaluateListeningEmbedding(req!!, unitVecWithCosine(0.12), profile)
        req.complete()

        // Hangup draft guard detects rejected bystander partial on current epoch
        assertTrue(filter.isEpochRejectedOtherSpeaker(90L))
        assertFalse(filter.isEpochRejectedOtherSpeaker(91L))

        // PTT release / manual send button -> bypassSpeakerFilter = true -> MUST pass
        val manualDecision = filter.evaluateCommitGate(
            committedEpoch = 90L,
            nowMs = endMs,
            filterActive = true,
            bypassSpeakerFilter = true
        )
        assertTrue(manualDecision.shouldAccept)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.MANUAL_BYPASS, manualDecision.failOpenReason)

        // Voice tail word ("发吧" / manualTail) -> bypassSpeakerFilter = false -> MUST reject bystander
        val voiceTailDecision = filter.evaluateCommitGate(
            committedEpoch = 90L,
            nowMs = endMs,
            filterActive = true,
            bypassSpeakerFilter = false
        )
        assertTrue(voiceTailDecision.shouldReject)
        assertEquals(ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER, voiceTailDecision.verdict)
    }

    // -------------------------------------------------------------------------
    // T14: committedEpoch snapshot concurrency + stopSvWorker latch release + SPSC producer-only reset
    // -------------------------------------------------------------------------
    @Test
    fun t14_committedEpochConcurrencyLatchReleaseAndSpscProducerOnlyReset() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()
        val utteranceEpoch = AtomicLong(100L)
        val pendingCommitEpoch = AtomicLong(-1L)
        val svResetPending = AtomicBoolean(false)

        val now = convergeNoiseFloor(filter, ring, epoch = 100L)
        val (req, endMs) = feedSpeechUtterance(filter, ring, epoch = 100L, speechFrames = 24, speechDbfs = -18f, startMs = now)
        assertNotNull(req)

        val queue = ListeningSpeakerFilter.SingleSlotSvRequestQueue<ListeningSpeakerFilter.ListeningSvRequest> { it.complete() }
        queue.offerReplacing(req!!)

        // Simulate commitCurrentUtterance snapshotting committedEpoch BEFORE incrementing utteranceEpoch
        val committedEpoch = utteranceEpoch.get()
        pendingCommitEpoch.set(committedEpoch)
        utteranceEpoch.incrementAndGet() // now 101L
        svResetPending.set(true) // non-audio thread schedules producer-only clear

        val workerEntered = CountDownLatch(1)
        val allowFinish = CountDownLatch(1)
        val workerAcceptedEpoch = AtomicBoolean(false)

        val svWorker = Thread({
            val polled = queue.poll()
            workerEntered.countDown()
            if (polled != null) {
                try {
                    allowFinish.await(1L, TimeUnit.SECONDS)
                    if (ListeningSpeakerFilter.isListeningEpochStillValid(
                            requestEpoch = polled.epoch,
                            currentUtteranceEpoch = utteranceEpoch.get(),
                            pendingCommitEpoch = pendingCommitEpoch.get()
                        )
                    ) {
                        workerAcceptedEpoch.set(true)
                        filter.evaluateListeningEmbedding(polled, unitVecWithCosine(0.10), profile)
                    }
                } finally {
                    polled.complete()
                }
            }
        }, "t14-sv-worker")
        svWorker.start()
        assertTrue(workerEntered.await(1L, TimeUnit.SECONDS))
        allowFinish.countDown()

        val commitDecision = try {
            filter.evaluateCommitGate(committedEpoch = committedEpoch, nowMs = endMs, filterActive = true, waitTimeoutMs = 80L)
        } finally {
            pendingCommitEpoch.compareAndSet(committedEpoch, -1L)
        }
        svWorker.join(1_000L)
        assertTrue("Worker must honor pendingCommitEpoch even after utteranceEpoch++", workerAcceptedEpoch.get())
        assertTrue("Commit gate must receive worker verdict without losing latch", commitDecision.shouldReject)

        // Single-producer SPSC clear: audio thread consumes svResetPending on next frame and clears ring
        assertTrue(ring.availableSamples() > 0)
        val nextRes = filter.onListeningAudioFrame(
            epoch = utteranceEpoch.get(),
            forceReset = svResetPending.getAndSet(false),
            samples = constantRmsFrame(-54f),
            speechDetected = false,
            partialTextBlank = true,
            inBufferingSend = false,
            nowMs = endMs + 40L,
            echoGuardUntilMs = 0L,
            svRingBuffer = ring,
            filterActive = true
        )
        assertTrue(nextRes.clearedRing)
        assertEquals(0, ring.availableSamples())

        // Queue replacement & stopSvWorkerAndReleaseEngine clear MUST immediately release pending latches (zero leak)
        val slotA = ListeningSpeakerFilter.UtteranceSvSlot(epoch = 200L)
        val reqA = ListeningSpeakerFilter.ListeningSvRequest(200L, 18f, 960, 16_000, slotA)
        val slotB = ListeningSpeakerFilter.UtteranceSvSlot(epoch = 201L)
        val reqB = ListeningSpeakerFilter.ListeningSvRequest(201L, 18f, 960, 16_000, slotB)

        queue.offerReplacing(reqA)
        assertEquals(1L, slotA.inFlightLatch.count)
        queue.offerReplacing(reqB)
        assertEquals("Displaced request latch must be released immediately", 0L, slotA.inFlightLatch.count)
        assertEquals(1L, slotB.inFlightLatch.count)

        // Simulate stopSvWorkerAndReleaseEngine() clearing pending queue while commit thread awaits slotB
        val waiterDecision = AtomicReference<Boolean?>(null)
        val waiterReady = CountDownLatch(1)
        val waiter = Thread({
            waiterReady.countDown()
            waiterDecision.set(slotB.awaitInFlight(80L))
        }, "t14-stop-waiter")
        waiter.start()
        assertTrue(waiterReady.await(1L, TimeUnit.SECONDS))
        queue.clearAndRelease()
        waiter.join(1_000L)
        assertEquals(0L, slotB.inFlightLatch.count)
        assertEquals(true, waiterDecision.get())
    }

    // -------------------------------------------------------------------------
    // T15: Med-SNR (~9 dB) 1000ms dispatch alignment, heavy-noise (<6 dB) suppression,
    //      and resetUtteranceState() immediate pre-VAD ring scrubbing
    // -------------------------------------------------------------------------
    @Test
    fun t15_medSnrDispatchAlignmentHeavyNoiseSuppressionAndResetPreVadScrub() {
        val filter = ListeningSpeakerFilter()
        val ring = SpscFloatRingBuffer(32_000)
        val profile = buildOwnerProfile()

        // Converge noise floor at -48 dBFS so -39 dBFS speech ~= 9 dB SNR (medium noise)
        // and -44 dBFS speech ~= 4 dB SNR (heavy noise < 6 dB).
        var now = convergeNoiseFloor(filter, ring, epoch = 110L, noiseDbfs = -48f, startMs = 1_000L)

        // 1) Medium noise (~9 dB): first 24 frames (960ms) MUST NOT dispatch even in BUFFERING_SEND,
        //    so first-trigger quota is preserved for 1000ms.
        val (reqAt960Ms, after960Ms) = feedSpeechUtterance(
            filter = filter,
            ring = ring,
            epoch = 110L,
            speechFrames = 24,
            speechDbfs = -39f,
            startMs = now,
            inBufferingSend = true
        )
        assertNull("Medium noise (~9 dB) must not dispatch early at 960ms", reqAt960Ms)

        // Frame 25 reaches 1000ms (MED_SNR_MIN_SPEECH_MS) -> dispatches cleanly with WANT_SAMPLES_MED_SNR
        val frame25Res = filter.onListeningAudioFrame(
            epoch = 110L,
            forceReset = false,
            samples = constantRmsFrame(-39f, seedIdx = 24),
            speechDetected = true,
            partialTextBlank = false,
            inBufferingSend = false,
            nowMs = after960Ms,
            echoGuardUntilMs = 0L,
            svRingBuffer = ring,
            filterActive = true
        )
        val reqAt1000Ms = frame25Res.dispatchRequest
        assertNotNull("Medium noise (~9 dB) must dispatch at 1000ms", reqAt1000Ms)
        assertEquals(ListeningSpeakerFilter.MED_SNR_MIN_SPEECH_MS, reqAt1000Ms!!.speechMs)
        assertEquals(ListeningSpeakerFilter.WANT_SAMPLES_MED_SNR, reqAt1000Ms.wantSamples)
        assertTrue(
            "Expected medium SNR in [6, 12) dB, got ${reqAt1000Ms.avgSnrDb}",
            reqAt1000Ms.avgSnrDb >= ListeningSpeakerFilter.MED_SNR_THRESHOLD_DB &&
                reqAt1000Ms.avgSnrDb < ListeningSpeakerFilter.NORMAL_SNR_THRESHOLD_DB
        )

        // Continue bystander speech to 1200ms (5 more frames) and settle bystander embedding -> REJECT
        val (_, after1200Ms) = feedSpeechUtterance(
            filter = filter,
            ring = ring,
            epoch = 110L,
            speechFrames = 5,
            speechDbfs = -39f,
            startMs = after960Ms + 40L
        )
        assertEquals(1_200, filter.currentUtteranceSpeechMs(110L))
        val medVerdict = filter.evaluateListeningEmbedding(reqAt1000Ms, unitVecWithCosine(0.15), profile)
        reqAt1000Ms.complete()
        assertEquals(ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER, medVerdict.verdict)

        val medCommit = filter.evaluateCommitGate(committedEpoch = 110L, nowMs = after1200Ms, filterActive = true)
        assertTrue("Bystander 1200ms utterance in ~9 dB medium noise must be rejected", medCommit.shouldReject)
        assertEquals(ListeningSpeakerFilter.Verdict.REJECT_OTHER_SPEAKER, medCommit.verdict)

        // 2) Heavy noise (<6 dB, ~4 dB): 30 frames (1200ms) MUST NEVER dispatch ONNX inference
        val (heavyReq, afterHeavyMs) = feedSpeechUtterance(
            filter = filter,
            ring = ring,
            epoch = 111L,
            speechFrames = 30,
            speechDbfs = -44f,
            startMs = after1200Ms + 100L,
            inBufferingSend = true
        )
        assertNull("Heavy noise (<6 dB) must not dispatch SV inference through 1200ms", heavyReq)
        val heavyCommit = filter.evaluateCommitGate(committedEpoch = 111L, nowMs = afterHeavyMs, filterActive = true)
        assertTrue(heavyCommit.shouldAccept)
        assertEquals(ListeningSpeakerFilter.FailOpenReason.HIGH_NOISE_OR_UNCONVERGED, heavyCommit.failOpenReason)

        // 3) resetUtteranceState(...) MUST immediately clear and scrub preVadRing so leaving
        //    LISTENING (PAUSED/micMuted/SPEAKING/THINKING) never leaks residual PCM into next speech.
        ring.clearAndZero()
        val stalePreVadFrame = FloatArray(frameSize) { 0.42f }
        now = afterHeavyMs + 100L
        repeat(4) { i ->
            filter.onListeningAudioFrame(
                epoch = 111L,
                forceReset = false,
                samples = stalePreVadFrame,
                speechDetected = false,
                partialTextBlank = true,
                inBufferingSend = false,
                nowMs = now + i * 40L,
                echoGuardUntilMs = 0L,
                svRingBuffer = ring,
                filterActive = true
            )
        }
        assertEquals(4, filter.preVadBufferedFrames())

        ring.clearAndZero()
        filter.resetUtteranceState(-1L)
        assertEquals("resetUtteranceState must clear preVadRing immediately", 0, filter.preVadBufferedFrames())

        // Feed one speech frame on the SAME observed epoch (forceReset=false) to prove preVadRing
        // was already scrubbed by resetUtteranceState rather than epoch-mismatch reset.
        val freshSpeechFrame = FloatArray(frameSize) { 0.15f }
        filter.onListeningAudioFrame(
            epoch = 111L,
            forceReset = false,
            samples = freshSpeechFrame,
            speechDetected = true,
            partialTextBlank = false,
            inBufferingSend = false,
            nowMs = now + 200L,
            echoGuardUntilMs = 0L,
            svRingBuffer = ring,
            filterActive = true
        )
        assertEquals("No residual pre-VAD frames may be spliced after resetUtteranceState", frameSize, ring.availableSamples())
        val copied = FloatArray(frameSize)
        assertEquals(frameSize, ring.copyLatestWindow(copied, frameSize))
        assertTrue("All samples must come solely from fresh speech frame", copied.all { kotlin.math.abs(it - 0.15f) < 1e-5f })
    }
}
