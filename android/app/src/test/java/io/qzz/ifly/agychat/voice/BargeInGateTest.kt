package io.qzz.ifly.agychat.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.math.PI
import kotlin.math.pow
import kotlin.math.sin
import kotlin.math.sqrt

class BargeInGateTest {

    private val sampleRate = VoiceBargeInConfig.SAMPLE_RATE_HZ
    private val frameSize = VoiceBargeInConfig.FRAME_SAMPLES // 640 (40ms)

    private fun sineFrame(freqHz: Double, amplitude: Float, phaseOffset: Double = 0.0): FloatArray {
        return FloatArray(frameSize) { i ->
            val t = i.toDouble() / sampleRate.toDouble()
            (amplitude * sin(2.0 * PI * freqHz * t + phaseOffset)).toFloat()
        }
    }

    /** Multi-harmonic human-like speech frame inside 300–3400Hz band (500 + 1100 + 2100 Hz). */
    private fun speechLikeFrame(rmsDbfs: Float, frameIdx: Int = 0): FloatArray {
        val targetRms = 10.0.pow(rmsDbfs / 20.0)
        val raw = DoubleArray(frameSize) { i ->
            val t = (frameIdx * frameSize + i).toDouble() / sampleRate.toDouble()
            0.55 * sin(2.0 * PI * 520.0 * t) +
                0.30 * sin(2.0 * PI * 1180.0 * t) +
                0.15 * sin(2.0 * PI * 2150.0 * t)
        }
        var sumSq = 0.0
        for (v in raw) sumSq += v * v
        val curRms = sqrt(sumSq / frameSize.toDouble())
        val scale = if (curRms > 1e-9) targetRms / curRms else 0.0
        return FloatArray(frameSize) { i -> (raw[i] * scale).toFloat().coerceIn(-0.95f, 0.95f) }
    }

    @Test
    fun totalSwitchOffShortCircuitsWithZeroVad() {
        val gate = BargeInGate(sampleRate)
        val loudSpeech = speechLikeFrame(-14f)
        val pre = gate.evaluateAcousticPreCheck(
            samples = loudSpeech,
            nowMs = 5_000L,
            playbackStartedAtMs = 1_000L,
            playbackLevel = 0.2f,
            route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE,
            autoBargeInEnabled = false,
            voiceprintActive = false
        )
        assertFalse(pre.shouldRunVad)
        assertEquals(GateRejectReason.DISABLED, pre.reason)
        assertEquals(0, gate.currentSpeechFrames())
    }

    @Test
    fun adaptiveNoiseFloorConvergesQuietAndCarCabinWithoutSpeechInflation() {
        val tracker = AdaptiveNoiseFloorTracker(initialDbfs = -45f)
        // Quiet room at -56 dBFS for 2.5s (62 frames) -> fast downward convergence
        repeat(62) {
            tracker.update(-56f, isSpeechFrame = false)
        }
        assertTrue("Expected quiet floor near -56dBFS, got ${tracker.currentNoiseFloorDbfs()}", tracker.currentNoiseFloorDbfs() < -53f)

        // Car cabin steady road noise at -32 dBFS for 5s (125 frames)
        repeat(125) {
            tracker.update(-32f, isSpeechFrame = false)
        }
        val cabinFloor = tracker.currentNoiseFloorDbfs()
        assertTrue("Expected cabin floor near -32dBFS, got $cabinFloor", cabinFloor in -36f..-30f)

        // Continuous human speech at -16 dBFS must NOT inflate the noise floor
        repeat(30) {
            tracker.update(-16f, isSpeechFrame = true)
        }
        assertEquals(cabinFloor, tracker.currentNoiseFloorDbfs(), 0.01f)
    }

    @Test
    fun lowFrequencyEngineRumble150HzRejectedByBandPass() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-56f)
        // Prime filter with 2 frames of 150 Hz engine rumble at -20 dBFS (~0.14 amplitude)
        var lastPre: AcousticPreCheckResult? = null
        repeat(4) {
            val rumble = sineFrame(150.0, 0.14f)
            lastPre = gate.evaluateAcousticPreCheck(
                samples = rumble,
                nowMs = 5_000L + it * 40L,
                playbackStartedAtMs = 1_000L,
                playbackLevel = 0.0f,
                route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
                sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
                autoBargeInEnabled = true,
                voiceprintActive = true
            )
        }
        assertFalse(lastPre!!.shouldRunVad)
        assertEquals(GateRejectReason.OUT_OF_SPEECH_BAND, lastPre!!.reason)
        assertTrue(lastPre!!.stats.speechBandRatio < 0.35f)
    }

    @Test
    fun highFrequencyHvacHiss6kHzRejected() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-56f)
        var lastPre: AcousticPreCheckResult? = null
        repeat(4) {
            val hiss = sineFrame(6000.0, 0.14f)
            lastPre = gate.evaluateAcousticPreCheck(
                samples = hiss,
                nowMs = 5_000L + it * 40L,
                playbackStartedAtMs = 1_000L,
                playbackLevel = 0.0f,
                route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
                sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
                autoBargeInEnabled = true,
                voiceprintActive = true
            )
        }
        assertFalse(lastPre!!.shouldRunVad)
        assertTrue(
            "Expected OUT_OF_SPEECH_BAND or INVALID_ZCR, got ${lastPre!!.reason}",
            lastPre!!.reason == GateRejectReason.OUT_OF_SPEECH_BAND ||
                lastPre!!.reason == GateRejectReason.INVALID_ZCR
        )
    }

    @Test
    fun highCrestFactorDoorSlamImpulseRejected() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-58f)
        // Build a sharp impulse: 2 samples at 0.90, rest near-zero -> crest factor > 15
        val slam = FloatArray(frameSize) { 0.0005f }
        slam[100] = 0.90f
        slam[101] = -0.88f
        val pre = gate.evaluateAcousticPreCheck(
            samples = slam,
            nowMs = 5_000L,
            playbackStartedAtMs = 1_000L,
            playbackLevel = 0.0f,
            route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE,
            autoBargeInEnabled = true,
            voiceprintActive = true
        )
        assertFalse(pre.shouldRunVad)
        assertEquals(GateRejectReason.IMPULSE_CREST, pre.reason)
        assertTrue(pre.stats.crestFactor > VoiceBargeInConfig.MAX_CREST_FACTOR)
    }

    @Test
    fun resolveAudioRouteMapsCarBtA2dpAndNonAecSpeakerToOpenNoAec() {
        // Car Bluetooth (A2DP decoupled) must NEVER fall into private earphone tier
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_OPEN_NO_AEC,
            VoiceBargeInConfig.resolveAudioRoute(
                outputRouteName = "BLUETOOTH",
                btA2dpDecoupled = true,
                drivingMode = false,
                hardwareAecActive = true,
                speakerOn = false
            )
        )
        // Driving blind mode always upgrades to OPEN_NO_AEC
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_OPEN_NO_AEC,
            VoiceBargeInConfig.resolveAudioRoute(
                outputRouteName = "SPEAKER",
                btA2dpDecoupled = false,
                drivingMode = true,
                hardwareAecActive = true,
                speakerOn = true
            )
        )
        // Speaker without hardware AEC -> OPEN_NO_AEC; with AEC -> SPEAKER_AEC
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_OPEN_NO_AEC,
            VoiceBargeInConfig.resolveAudioRoute("SPEAKER", false, false, hardwareAecActive = false, speakerOn = true)
        )
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC,
            VoiceBargeInConfig.resolveAudioRoute("SPEAKER", false, false, hardwareAecActive = true, speakerOn = true)
        )
        // Non-SCO Bluetooth (car head-unit / A2DP media) MUST map to OPEN_NO_AEC
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_OPEN_NO_AEC,
            VoiceBargeInConfig.resolveAudioRoute(
                outputRouteName = "BLUETOOTH",
                btA2dpDecoupled = false,
                drivingMode = false,
                hardwareAecActive = true,
                speakerOn = false,
                bluetoothScoActive = false
            )
        )
        // Negative case: WIRED headset stays PRIVATE_EARPHONE even if btA2dpDecoupled preference flag is true
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            VoiceBargeInConfig.resolveAudioRoute(
                outputRouteName = "WIRED",
                btA2dpDecoupled = true,
                drivingMode = false,
                hardwareAecActive = false,
                speakerOn = false,
                bluetoothScoActive = false
            )
        )
        // Wired / Bluetooth HFP (SCO active, non-A2DP, non-driving) -> PRIVATE_EARPHONE
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            VoiceBargeInConfig.resolveAudioRoute(
                outputRouteName = "BLUETOOTH",
                btA2dpDecoupled = false,
                drivingMode = false,
                hardwareAecActive = false,
                speakerOn = false,
                bluetoothScoActive = true
            )
        )
        assertEquals(
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            VoiceBargeInConfig.resolveAudioRoute("WIRED", false, false, hardwareAecActive = false, speakerOn = false)
        )

        // Verify exact OPEN_NO_AEC deltas (+4dB RMS, +3dB SNR, +120ms duration, 500ms grace, allowPreRoll=false)
        val aecProf = VoiceBargeInConfig.profileFor(
            VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC,
            voiceprintActive = true
        )
        val openProf = VoiceBargeInConfig.profileFor(
            VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_OPEN_NO_AEC,
            voiceprintActive = true
        )
        assertEquals(aecProf.minRmsDbfs + 4f, openProf.minRmsDbfs, 0.01f)
        assertEquals(aecProf.minSnrDb + 3f, openProf.minSnrDb, 0.01f)
        assertEquals(aecProf.minSpeechDurationMs + 120, openProf.minSpeechDurationMs)
        assertEquals(500L, openProf.convergenceGraceMs)
        assertTrue(aecProf.allowPreRoll)
        assertFalse(openProf.allowPreRoll)
    }

    @Test
    fun threeTierSensitivityProfilesStrictlyMonotonicAndLegacyMigrates() {
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC
        val cons = VoiceBargeInConfig.profileFor(VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE, route, true)
        val def = VoiceBargeInConfig.profileFor(VoiceBargeInConfig.BargeInSensitivity.DEFAULT, route, true)
        val flex = VoiceBargeInConfig.profileFor(VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE, route, true)

        assertTrue(cons.minRmsDbfs > def.minRmsDbfs && def.minRmsDbfs > flex.minRmsDbfs)
        assertTrue(cons.minSnrDb > def.minSnrDb && def.minSnrDb > flex.minSnrDb)
        assertTrue(cons.minSpeechDurationMs > def.minSpeechDurationMs && def.minSpeechDurationMs > flex.minSpeechDurationMs)
        assertTrue(cons.voiceprintBaseThreshold > def.voiceprintBaseThreshold && def.voiceprintBaseThreshold > flex.voiceprintBaseThreshold)
        assertTrue(cons.voiceprintFloorThreshold > def.voiceprintFloorThreshold && def.voiceprintFloorThreshold > flex.voiceprintFloorThreshold)
        assertTrue(cons.cooldownMs > def.cooldownMs && def.cooldownMs > flex.cooldownMs)
        assertTrue(cons.echoGuardAfterBargeInMs > def.echoGuardAfterBargeInMs && def.echoGuardAfterBargeInMs > flex.echoGuardAfterBargeInMs)

        // Legacy 4-way migration
        assertEquals(false to VoiceBargeInConfig.BargeInSensitivity.DEFAULT, VoiceBargeInConfig.migrateLegacySetting(false, "balanced"))
        assertEquals(true to VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE, VoiceBargeInConfig.migrateLegacySetting(true, "conservative"))
        assertEquals(true to VoiceBargeInConfig.BargeInSensitivity.DEFAULT, VoiceBargeInConfig.migrateLegacySetting(true, "balanced"))
        assertEquals(true to VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE, VoiceBargeInConfig.migrateLegacySetting(true, "sensitive"))
    }

    @Test
    fun twoConsecutiveNonSpeechFramesHardResetSpeechCounter() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-56f)
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
        val sens = VoiceBargeInConfig.BargeInSensitivity.DEFAULT
        val profile = VoiceBargeInConfig.profileFor(sens, route, voiceprintActive = true)

        // Feed 4 valid speech frames
        for (i in 0 until 4) {
            val frame = speechLikeFrame(-18f, i)
            val pre = gate.evaluateAcousticPreCheck(frame, nowMs = 5_000L + i * 40L, playbackStartedAtMs = 1_000L, playbackLevel = 0f, route = route, sensitivity = sens, autoBargeInEnabled = true, voiceprintActive = true)
            assertTrue(pre.shouldRunVad)
            gate.onVadFrameResult(vadSpeech = true, stats = pre.stats, profile = profile)
        }
        assertEquals(4, gate.currentSpeechFrames())

        // 1 non-speech frame (short consonant dip): tolerated, NOT hard reset
        val dummyStats = gate.analyzeFrame(FloatArray(frameSize))
        gate.onVadFrameResult(vadSpeech = false, stats = dummyStats, profile = profile)
        assertEquals(4, gate.currentSpeechFrames())

        // 2nd consecutive non-speech frame -> strict hard reset to 0 (no -1 leaky bucket!)
        gate.onVadFrameResult(vadSpeech = false, stats = dummyStats, profile = profile)
        assertEquals(0, gate.currentSpeechFrames())
    }

    @Test
    fun postAutoBargeInCooldownBlocksRetriggerAndReturnsNonZeroEchoGuard() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-56f)
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC
        val profile = VoiceBargeInConfig.profileFor(VoiceBargeInConfig.BargeInSensitivity.DEFAULT, route, voiceprintActive = true)

        val echoGuardMs = gate.onAutoBargeInFired(nowMs = 10_000L, profile = profile)
        assertEquals(200L, echoGuardMs)
        assertTrue(gate.isInCooldown(10_500L))
        assertEquals(1300L, gate.cooldownRemainingMs(10_500L))

        // Strong speech during cooldown is blocked immediately
        val loud = speechLikeFrame(-15f)
        val blocked = gate.evaluateAcousticPreCheck(
            samples = loud,
            nowMs = 11_000L,
            playbackStartedAtMs = 10_100L,
            playbackLevel = 0.1f,
            route = route,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            autoBargeInEnabled = true,
            voiceprintActive = true
        )
        assertFalse(blocked.shouldRunVad)
        assertEquals(GateRejectReason.COOLDOWN, blocked.reason)

        // After cooldown (10_000 + 1_800 = 11_800) and convergence grace (400ms), speech passes Stage 1
        assertFalse(gate.isInCooldown(12_000L))
        val passed = gate.evaluateAcousticPreCheck(
            samples = loud,
            nowMs = 12_000L,
            playbackStartedAtMs = 10_100L,
            playbackLevel = 0.1f,
            route = route,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            autoBargeInEnabled = true,
            voiceprintActive = true
        )
        assertTrue(passed.shouldRunVad)
        assertEquals(GateRejectReason.OK, passed.reason)
    }

    @Test
    fun suspectedFalseTriggerBackoffExtendsCooldownAndManualBargeInClearsState() {
        val gate = BargeInGate(sampleRate)
        val profile = VoiceBargeInConfig.profileFor(
            VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE,
            VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE,
            voiceprintActive = true
        )
        gate.onAutoBargeInFired(nowMs = 1_000L, profile = profile) // cooldown until 2_000L
        assertEquals(1000L, gate.cooldownRemainingMs(1_000L))

        // Empty / nav-rejected utterance at 1_800ms -> +1500ms backoff -> cooldown until 3_500L
        assertTrue(gate.onSuspectedFalseTriggerBackoff(nowMs = 1_800L))
        assertTrue(gate.isInCooldown(3_400L))
        assertFalse(gate.isInCooldown(3_501L))

        // Duplicate backoff without a new auto barge-in returns false
        assertFalse(gate.onSuspectedFalseTriggerBackoff(nowMs = 1_900L))

        // Idle false-trigger backoff: fires once >= 1500ms elapses without valid utterance
        gate.onAutoBargeInFired(nowMs = 10_000L, profile = profile) // cooldown until 11_000L
        assertFalse(gate.checkIdleFalseTriggerBackoff(nowMs = 11_200L)) // only 1200ms elapsed
        assertTrue(gate.checkIdleFalseTriggerBackoff(nowMs = 11_600L)) // 1600ms elapsed -> +1500ms -> 13_100L
        assertTrue(gate.isInCooldown(13_000L))
        assertFalse(gate.isInCooldown(13_101L))

        // Valid utterance clears pending false-trigger watch
        gate.onAutoBargeInFired(nowMs = 20_000L, profile = profile)
        gate.clearPendingFalseTriggerWindow()
        assertFalse(gate.checkIdleFalseTriggerBackoff(nowMs = 21_700L))

        // Manual barge-in clears gray-zone streak and counters
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 5_000L))
        gate.onManualBargeIn()
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 6_000L))
    }

    @Test
    fun grayZoneStreakWithin15sTriggersAntiLockoutHint() {
        val gate = BargeInGate(sampleRate)
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 10_000L))
        // Rapid 2nd hit within 1.6s (same utterance burst) must NOT double-count
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 10_800L))
        // 2nd distinct hit >= 1.6s and <= 15s -> triggers anti-lockout hint!
        assertTrue(gate.recordVoiceprintGrayZoneRejection(nowMs = 18_000L))

        // Streak resets after triggering hint, and expires if gap > 15s
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 20_000L))
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 40_000L)) // 20s gap -> reset to 1
        assertTrue(gate.recordVoiceprintGrayZoneRejection(nowMs = 45_000L))

        // Explicit clear (e.g. REJECTED_OTHER_SPEAKER) resets streak
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 60_000L))
        gate.clearVoiceprintGrayZone()
        assertFalse(gate.recordVoiceprintGrayZoneRejection(nowMs = 63_000L))
    }

    @Test
    fun echoTooHighAndConvergenceGraceRejectBeforeVad() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-58f)
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC
        val sens = VoiceBargeInConfig.BargeInSensitivity.DEFAULT
        val speech = speechLikeFrame(-24f)

        // Within 400ms convergence grace of playbackStart -> CONVERGENCE_GRACE
        val inGrace = gate.evaluateAcousticPreCheck(
            samples = speech,
            nowMs = 1_200L,
            playbackStartedAtMs = 1_000L,
            playbackLevel = 0.2f,
            route = route,
            sensitivity = sens,
            autoBargeInEnabled = true,
            voiceprintActive = true
        )
        assertFalse(inGrace.shouldRunVad)
        assertEquals(GateRejectReason.CONVERGENCE_GRACE, inGrace.reason)

        // After grace, high playbackLevel makes moderate mic speech fail ECHO_TOO_HIGH
        val echoRej = gate.evaluateAcousticPreCheck(
            samples = speechLikeFrame(-30f),
            nowMs = 2_000L,
            playbackStartedAtMs = 1_000L,
            playbackLevel = 0.95f,
            route = route,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE,
            autoBargeInEnabled = true,
            voiceprintActive = true
        )
        assertFalse(echoRej.shouldRunVad)
        assertEquals(GateRejectReason.ECHO_TOO_HIGH, echoRej.reason)
    }

    @Test
    fun minSpeechFrameRatioBlocksIntermittentNoiseAndHandlesNaNSamples() {
        val gate = BargeInGate(sampleRate)
        gate.noiseTracker.reset(-58f)
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
        val sens = VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE
        val profile = VoiceBargeInConfig.profileFor(sens, route, voiceprintActive = true) // minSpeechFrames=12, minRatio=0.80

        // Alternate 2 speech frames + 1 non-speech frame (never hits 2 consecutive non-speech reset,
        // yet speech ratio in sliding window stays ~67% < 80%) -> must NOT fire even after 12 speech frames.
        val dummyStats = gate.analyzeFrame(FloatArray(frameSize))
        var fired = false
        for (cycle in 0 until 7) {
            repeat(2) { k ->
                val frame = speechLikeFrame(-16f, cycle * 3 + k)
                val pre = gate.evaluateAcousticPreCheck(frame, nowMs = 5_000L + (cycle * 3 + k) * 40L, playbackStartedAtMs = 1_000L, playbackLevel = 0f, route = route, sensitivity = sens, autoBargeInEnabled = true, voiceprintActive = true)
                val dec = gate.onVadFrameResult(true, pre.stats, profile)
                if (dec.action != BargeInAction.NONE) fired = true
            }
            gate.onVadFrameResult(false, dummyStats, profile)
        }
        assertTrue(gate.currentSpeechFrames() >= profile.minSpeechFrames)
        assertFalse("Intermittent <80% ratio speech must not trigger CONSERVATIVE gate", fired)

        // NaN / Infinity samples must never poison stats or IIR filter state
        val badFrame = FloatArray(frameSize) { if (it % 7 == 0) Float.NaN else Float.POSITIVE_INFINITY }
        val nanStats = gate.analyzeFrame(badFrame)
        assertTrue(nanStats.rms.isFinite())
        assertTrue(nanStats.rmsDbfs.isFinite())
        assertTrue(nanStats.speechBandRatio.isFinite())
    }

    @Test
    fun voiceprintActiveReturnsNeedVerifyWhileStandardDegradesToStrictImmediate() {
        // 1) With voiceprint active: DEFAULT / PRIVATE_EARPHONE requires 360ms (9 frames) -> NEED_VOICEPRINT_VERIFY
        val gateVp = BargeInGate(sampleRate)
        gateVp.noiseTracker.reset(-58f)
        val route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_PRIVATE_EARPHONE
        val sens = VoiceBargeInConfig.BargeInSensitivity.DEFAULT
        var lastVpDecision: GateDecision? = null
        for (i in 0 until 9) {
            val frame = speechLikeFrame(-18f, i)
            val pre = gateVp.evaluateAcousticPreCheck(frame, nowMs = 5_000L + i * 40L, playbackStartedAtMs = 1_000L, playbackLevel = 0f, route = route, sensitivity = sens, autoBargeInEnabled = true, voiceprintActive = true)
            assertTrue(pre.shouldRunVad)
            lastVpDecision = gateVp.onVadFrameResult(true, pre.stats, pre.profile)
        }
        assertEquals(BargeInAction.NEED_VOICEPRINT_VERIFY, lastVpDecision!!.action)

        // 2) Without voiceprint (Standard or unenrolled): requires +160ms (520ms = 13 frames) & +2dB SNR -> TRIGGER_IMMEDIATE
        val gateStd = BargeInGate(sampleRate)
        gateStd.noiseTracker.reset(-58f)
        val stdProfile = VoiceBargeInConfig.profileFor(sens, route, voiceprintActive = false)
        assertEquals(520, stdProfile.minSpeechDurationMs)
        assertEquals(13, stdProfile.minSpeechFrames)
        assertEquals(12f, stdProfile.minSnrDb, 0.01f)

        var lastStdDecision: GateDecision? = null
        for (i in 0 until 13) {
            val frame = speechLikeFrame(-18f, i)
            val pre = gateStd.evaluateAcousticPreCheck(frame, nowMs = 5_000L + i * 40L, playbackStartedAtMs = 1_000L, playbackLevel = 0f, route = route, sensitivity = sens, autoBargeInEnabled = true, voiceprintActive = false)
            assertTrue(pre.shouldRunVad)
            lastStdDecision = gateStd.onVadFrameResult(true, pre.stats, pre.profile)
            if (i < 12) {
                assertEquals(BargeInAction.NONE, lastStdDecision.action)
            }
        }
        assertEquals(BargeInAction.TRIGGER_IMMEDIATE, lastStdDecision!!.action)
    }
}
