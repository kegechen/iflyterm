package io.qzz.ifly.agychat.voice

import io.qzz.ifly.agychat.data.SecureFileStore
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import javax.crypto.spec.SecretKeySpec
import kotlin.math.cos
import kotlin.math.sin
import kotlin.math.sqrt

class VoiceprintMatcherTest {

    private val dim = VoiceprintMatcher.DEFAULT_EMBEDDING_DIM

    /** Creates a deterministic 192-dim L2-normalized vector rotated by `angleRad` in plane (0, 1). */
    private fun unitVecAtAngle(angleRad: Double): FloatArray {
        val v = FloatArray(dim)
        v[0] = cos(angleRad).toFloat()
        v[1] = sin(angleRad).toFloat()
        return VoiceprintMatcher.l2Normalize(v)!!
    }

    private fun buildOwnerProfile(angles: DoubleArray = doubleArrayOf(0.0, 0.08, -0.06, 0.04)): VoiceprintMatcher.OwnerVoiceprintProfile {
        val samples = angles.mapIndexed { idx, a ->
            VoiceprintMatcher.VoiceprintSample(
                id = idx + 1,
                snrDb = 18.5f,
                durationMs = 2400,
                embedding = unitVecAtAngle(a)
            )
        }
        val built = VoiceprintMatcher.buildProfile(samples, enrolledAtMs = 1_700_000_000_000L)
        assertNotNull("Expected valid owner profile: ${built.errorMessage}", built.profile)
        return built.profile!!
    }

    @Test
    fun l2NormalizeAndCosineSimilarityFailClosedOnInvalidVectors() {
        assertNull(VoiceprintMatcher.l2Normalize(null))
        assertNull(VoiceprintMatcher.l2Normalize(FloatArray(0)))
        assertNull(VoiceprintMatcher.l2Normalize(FloatArray(dim))) // all zeros
        assertNull(VoiceprintMatcher.l2Normalize(FloatArray(dim) { if (it == 3) Float.NaN else 1f }))
        assertNull(VoiceprintMatcher.l2Normalize(FloatArray(dim) { if (it == 5) Float.POSITIVE_INFINITY else 1f }))

        val a = unitVecAtAngle(0.0)
        assertEquals(1.0f, VoiceprintMatcher.cosineSimilarity(a, a), 1e-5f)
        assertEquals(-1.0f, VoiceprintMatcher.cosineSimilarity(a, FloatArray(dim - 1)), 1e-5f)
        assertEquals(-1.0f, VoiceprintMatcher.cosineSimilarity(a, FloatArray(dim)), 1e-5f)
        assertEquals(-1.0f, VoiceprintMatcher.cosineSimilarity(a, FloatArray(dim) { Float.NaN }), 1e-5f)
    }

    @Test
    fun fuseScoreExactSixtyFortyCentroidAndTop1Weighting() {
        // Two sample directions: angle 0 and angle 0.6 rad -> centroid at 0.3 rad
        val s1 = VoiceprintMatcher.VoiceprintSample(1, 20f, 2000, unitVecAtAngle(0.0))
        val s2 = VoiceprintMatcher.VoiceprintSample(2, 20f, 2000, unitVecAtAngle(0.6))
        val s3 = VoiceprintMatcher.VoiceprintSample(3, 20f, 2000, unitVecAtAngle(0.3))
        val profile = VoiceprintMatcher.buildProfile(listOf(s1, s2, s3)).profile!!

        val probe = unitVecAtAngle(0.05)
        val fused = VoiceprintMatcher.fuseScore(probe, profile)
        assertNotNull(fused)
        val (score, cSim, top1) = fused!!
        val expected = 0.60f * cSim + 0.40f * top1
        assertEquals(expected, score, 1e-5f)
        assertTrue(top1 > cSim)
    }

    @Test
    fun evaluateMatchHighSnrUsesBaseThreshold() {
        val profile = buildOwnerProfile(doubleArrayOf(0.0, 0.0, 0.0))
        // cos(0.95 rad) ~= 0.5816 -> above DEFAULT base (0.56), below CONSERVATIVE base (0.62)
        val probe = unitVecAtAngle(0.95)
        val resDef = VoiceprintMatcher.evaluateMatch(
            probe = probe,
            profile = profile,
            snrDb = 18.0f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.MATCHED, resDef.outcome)
        assertEquals(0.56f, resDef.effectiveThreshold, 1e-5f)
        assertEquals(960, resDef.recommendedWindowMs)

        val resCons = VoiceprintMatcher.evaluateMatch(
            probe = probe,
            profile = profile,
            snrDb = 18.0f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.CONSERVATIVE
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.REJECTED_GRAY_ZONE, resCons.outcome)
        assertEquals(0.62f, resCons.effectiveThreshold, 1e-5f)
    }

    @Test
    fun evaluateMatchMediumSnrCompensatesClampedToFloor() {
        val profile = buildOwnerProfile(doubleArrayOf(0.0, 0.0, 0.0))
        // DEFAULT: tBase=0.56, tFloor=0.50 -> at SNR=10dB, effThreshold = max(0.50, 0.56 - 0.04) = 0.52
        // cos(1.01 rad) ~= 0.5318 -> rejected at high SNR (0.56), accepted at medium SNR (0.52)
        val probe = unitVecAtAngle(1.01)
        val highSnr = VoiceprintMatcher.evaluateMatch(probe, profile, snrDb = 18f, sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT)
        assertEquals(VoiceprintMatcher.MatchOutcome.REJECTED_GRAY_ZONE, highSnr.outcome)

        val medSnr = VoiceprintMatcher.evaluateMatch(probe, profile, snrDb = 10f, sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT)
        assertEquals(VoiceprintMatcher.MatchOutcome.MATCHED, medSnr.outcome)
        assertEquals(0.52f, medSnr.effectiveThreshold, 1e-5f)
        assertEquals(1200, medSnr.recommendedWindowMs)

        // Verify FLEXIBLE floor clamp: tBase=0.50, tFloor=0.46 -> max(0.46, 0.50 - 0.04) = 0.46 (never below 0.46)
        val flexMed = VoiceprintMatcher.evaluateMatch(unitVecAtAngle(1.12), profile, snrDb = 9f, sensitivity = VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE)
        assertEquals(0.46f, flexMed.effectiveThreshold, 1e-5f)
    }

    @Test
    fun evaluateMatchExtremeLowSnrRequiresDoublePassAndNeverBelowFloor() {
        val profile = buildOwnerProfile(doubleArrayOf(0.0, 0.0, 0.0))
        // SNR = 5dB (<8dB): DEFAULT effThreshold = max(0.50, 0.56 - 0.02) = 0.54, requires 2 consecutive passes
        val probe = unitVecAtAngle(0.5) // cos(0.5) ~= 0.877 -> well above 0.54
        val firstPass = VoiceprintMatcher.evaluateMatch(
            probe = probe,
            profile = profile,
            snrDb = 5.0f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            consecutiveLowSnrHits = 0
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.NEED_SECOND_PASS, firstPass.outcome)
        assertEquals(0.54f, firstPass.effectiveThreshold, 1e-5f)
        assertEquals(1200, firstPass.recommendedWindowMs)

        val secondPass = VoiceprintMatcher.evaluateMatch(
            probe = probe,
            profile = profile,
            snrDb = 5.0f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            consecutiveLowSnrHits = 1
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.MATCHED, secondPass.outcome)
    }

    @Test
    fun evaluateMatchDistinguishesGrayZoneAndOtherSpeakerNavigation() {
        val profile = buildOwnerProfile(doubleArrayOf(0.0, 0.0, 0.0))
        // Navigation / bystander speaker orthogonal to owner (cos(1.4) ~= 0.17 << 0.48)
        val navBroadcast = unitVecAtAngle(1.4)
        val navRes = VoiceprintMatcher.evaluateMatch(
            probe = navBroadcast,
            profile = profile,
            snrDb = 20f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.FLEXIBLE
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.REJECTED_OTHER_SPEAKER, navRes.outcome)
        assertTrue(navRes.score < 0.25f)

        // Gray zone: DEFAULT eff=0.56, gray zone is [0.48, 0.56) -> cos(1.03) ~= 0.514
        val grayRes = VoiceprintMatcher.evaluateMatch(
            probe = unitVecAtAngle(1.03),
            profile = profile,
            snrDb = 18f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.REJECTED_GRAY_ZONE, grayRes.outcome)
    }

    @Test
    fun validateEnrollmentSampleRejectsShortLowVadLowSnrClippingAndMismatch() {
        val ownerVec = unitVecAtAngle(0.0)
        val existing = listOf(VoiceprintMatcher.VoiceprintSample(1, 18f, 2200, ownerVec))

        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.REJECT_TOO_SHORT,
            VoiceprintMatcher.validateEnrollmentSample(900, 0.8f, 18f, 0f, ownerVec, emptyList()).status
        )
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.REJECT_LOW_VAD,
            VoiceprintMatcher.validateEnrollmentSample(2000, 0.35f, 18f, 0f, ownerVec, emptyList()).status
        )
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.REJECT_CLIPPING,
            VoiceprintMatcher.validateEnrollmentSample(2000, 0.85f, 18f, 0.03f, ownerVec, emptyList()).status
        )
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.REJECT_TOO_NOISY,
            VoiceprintMatcher.validateEnrollmentSample(2000, 0.85f, 4.5f, 0f, ownerVec, emptyList()).status
        )
        // Updated REQ-3e11-558 thresholds: 1000ms + 0.40 VAD + 5.5dB SNR passes with noise warning
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.ACCEPT_WITH_NOISE_WARNING,
            VoiceprintMatcher.validateEnrollmentSample(1000, 0.40f, 5.5f, 0f, ownerVec, existing).status
        )
        // Mildly noisy (5.5..10dB): accepted with warning
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.ACCEPT_WITH_NOISE_WARNING,
            VoiceprintMatcher.validateEnrollmentSample(2000, 0.85f, 8.0f, 0f, ownerVec, existing).status
        )
        // Different speaker (cos(1.3) ~= 0.27 < 0.55): rejected
        assertEquals(
            VoiceprintMatcher.SampleCheckStatus.REJECT_SPEAKER_MISMATCH,
            VoiceprintMatcher.validateEnrollmentSample(2000, 0.85f, 18f, 0f, unitVecAtAngle(1.3), existing).status
        )
        // Clean same speaker: accepted
        val ok = VoiceprintMatcher.validateEnrollmentSample(2400, 0.85f, 16f, 0f, unitVecAtAngle(0.05), existing)
        assertEquals(VoiceprintMatcher.SampleCheckStatus.ACCEPT, ok.status)
        assertNotNull(ok.normalizedEmbedding)
    }

    @Test
    fun buildProfileValidatesSampleCountConsistencyAndComputesUnitCentroid() {
        // Fewer than 3 samples rejected
        val two = listOf(
            VoiceprintMatcher.VoiceprintSample(1, 18f, 2000, unitVecAtAngle(0.0)),
            VoiceprintMatcher.VoiceprintSample(2, 18f, 2000, unitVecAtAngle(0.05))
        )
        assertNull(VoiceprintMatcher.buildProfile(two).profile)

        // Low inter-sample consistency rejected
        val mixedSpeakers = listOf(
            VoiceprintMatcher.VoiceprintSample(1, 18f, 2000, unitVecAtAngle(0.0)),
            VoiceprintMatcher.VoiceprintSample(2, 18f, 2000, unitVecAtAngle(1.2)),
            VoiceprintMatcher.VoiceprintSample(3, 18f, 2000, unitVecAtAngle(2.3))
        )
        assertNull(VoiceprintMatcher.buildProfile(mixedSpeakers).profile)

        // Valid 4 samples -> unit-norm centroid
        val profile = buildOwnerProfile()
        var normSq = 0.0
        for (v in profile.centroid) normSq += (v * v).toDouble()
        assertEquals(1.0, sqrt(normSq), 1e-4)
        assertEquals(4, profile.samples.size)
        assertTrue(profile.intraMeanSim >= VoiceprintMatcher.MIN_FINAL_MEAN_SIM)
    }

    @Test
    fun modelIdAndDimensionMismatchFailClosed() {
        val profile = buildOwnerProfile()
        val res = VoiceprintMatcher.evaluateMatch(
            probe = unitVecAtAngle(0.0),
            profile = profile,
            snrDb = 20f,
            sensitivity = VoiceBargeInConfig.BargeInSensitivity.DEFAULT,
            expectedModelId = "different_model_v2"
        )
        assertEquals(VoiceprintMatcher.MatchOutcome.REJECTED_INVALID, res.outcome)

        val json = VoiceprintMatcher.toJson(profile)
        assertNull(VoiceprintMatcher.fromJson(json, expectedModelId = "different_model_v2"))
        assertNull(VoiceprintMatcher.fromJson(json, expectedDim = 256))
    }

    @Test
    fun pureJvmJsonRoundTripPreservesProfileAndRejectsMalformedJson() {
        val profile = buildOwnerProfile()
        val json = VoiceprintMatcher.toJson(profile)
        val parsed = VoiceprintMatcher.fromJson(json)
        assertNotNull(parsed)
        assertEquals(profile.version, parsed!!.version)
        assertEquals(profile.modelId, parsed.modelId)
        assertEquals(profile.dim, parsed.dim)
        assertEquals(profile.enrolledAtMs, parsed.enrolledAtMs)
        assertEquals(profile.samples.size, parsed.samples.size)
        assertEquals(1.0f, VoiceprintMatcher.cosineSimilarity(profile.centroid, parsed.centroid), 1e-4f)

        assertNull(VoiceprintMatcher.fromJson(""))
        assertNull(VoiceprintMatcher.fromJson("{broken json"))
        assertNull(VoiceprintMatcher.fromJson("{\"version\":99,\"model_id\":\"x\",\"dim\":192}"))
    }

    @Test
    fun voiceprintStoreEncryptedEnvelopeRoundTripTamperRejectionAndClear() {
        val tmpDir = File(System.getProperty("java.io.tmpdir"), "iflyterm_vp_test_${System.nanoTime()}")
        tmpDir.mkdirs()
        val encFile = File(tmpDir, "owner_voiceprint_v1.enc")
        val kek = SecretKeySpec(ByteArray(32) { (it * 7 + 13).toByte() }, "AES")
        try {
            val profile = buildOwnerProfile()
            assertTrue(VoiceprintStore.saveToFile(encFile, profile, kekOverride = kek))
            assertTrue(encFile.isFile)

            // Verify disk file is an encrypted IFTENC1 envelope (zero cleartext JSON on disk)
            val rawBytes = encFile.readBytes()
            assertTrue(SecureFileStore.isEncryptedEnvelope(rawBytes))
            val rawStr = String(rawBytes, Charsets.UTF_8)
            assertFalse(rawStr.contains("centroid"))
            assertFalse(rawStr.contains(VoiceprintMatcher.DEFAULT_MODEL_ID))

            // Decrypt and verify round-trip
            val loaded = VoiceprintStore.loadFromFile(encFile, kekOverride = kek)
            assertNotNull(loaded)
            assertEquals(profile.samples.size, loaded!!.samples.size)
            assertEquals(1.0f, VoiceprintMatcher.cosineSimilarity(profile.centroid, loaded.centroid), 1e-4f)

            // Tamper with ciphertext -> must fail-closed (return null)
            val tampered = rawBytes.copyOf()
            tampered[tampered.size - 5] = (tampered[tampered.size - 5].toInt() xor 0x3A).toByte()
            encFile.writeBytes(tampered)
            assertNull(VoiceprintStore.loadFromFile(encFile, kekOverride = kek))

            // Clear deletes disk file cleanly
            assertTrue(VoiceprintStore.clearFile(encFile))
            assertFalse(encFile.exists())
        } finally {
            tmpDir.deleteRecursively()
        }
    }

    @Test
    fun spscFloatRingBufferWrapAroundAndClearAndZero() {
        val ring = SpscFloatRingBuffer(capacity = 16)
        val out = FloatArray(10)

        // Insufficient samples -> returns 0
        ring.write(FloatArray(6) { (it + 1).toFloat() })
        assertEquals(6, ring.availableSamples())
        assertEquals(0, ring.copyLatestWindow(out, 10))

        // Write 18 more samples (total 24 > capacity 16) -> wraps around cleanly
        ring.write(FloatArray(18) { (it + 7).toFloat() })
        assertEquals(16, ring.availableSamples())
        val copied = ring.copyLatestWindow(out, 10)
        assertEquals(10, copied)
        // Latest 10 samples should be 15..24
        for (i in 0 until 10) {
            assertEquals((15 + i).toFloat(), out[i], 1e-5f)
        }

        // clearAndZero resets count and scrubs memory
        ring.clearAndZero()
        assertEquals(0, ring.availableSamples())
        assertEquals(0, ring.copyLatestWindow(out, 4))

        // After clearAndZero, fresh writes resume cleanly with new clearEpoch
        ring.write(FloatArray(12) { (it + 100).toFloat() })
        assertEquals(12, ring.availableSamples())
        assertEquals(8, ring.copyLatestWindow(out, 8))
        for (i in 0 until 8) {
            assertEquals((104 + i).toFloat(), out[i], 1e-5f)
        }
    }

    @Test
    fun voiceprintStoreRejectsPlaintextDowngradeFailClosed() {
        val tmpDir = File(System.getProperty("java.io.tmpdir"), "iflyterm_vp_plain_${System.nanoTime()}")
        tmpDir.mkdirs()
        val plainFile = File(tmpDir, "owner_voiceprint_v1.enc")
        val kek = SecretKeySpec(ByteArray(32) { (it * 3 + 5).toByte() }, "AES")
        try {
            val profile = buildOwnerProfile()
            plainFile.writeText(VoiceprintMatcher.toJson(profile), Charsets.UTF_8)
            // Plaintext JSON without IFTENC1\n envelope MUST be rejected fail-closed
            assertNull(VoiceprintStore.loadFromFile(plainFile, kekOverride = kek))
        } finally {
            tmpDir.deleteRecursively()
        }
    }

    @Test
    fun spscFloatRingBufferConcurrentSeqlockStressZeroTornReads() {
        val ring = SpscFloatRingBuffer(capacity = 512)
        val stop = java.util.concurrent.atomic.AtomicBoolean(false)
        val tornCount = java.util.concurrent.atomic.AtomicInteger(0)
        val validReads = java.util.concurrent.atomic.AtomicInteger(0)

        val producer = Thread({
            val chunk = FloatArray(64)
            var seq = 1L
            var iter = 0
            while (!stop.get()) {
                if (iter > 0 && iter % 250 == 0) {
                    ring.clearAndZero()
                    seq = 1L
                }
                for (i in chunk.indices) {
                    chunk[i] = seq.toFloat()
                    seq++
                }
                ring.write(chunk, chunk.size)
                iter++
            }
        }, "spsc-stress-producer")

        val consumer = Thread({
            val snap = FloatArray(192)
            while (!stop.get()) {
                val n = ring.copyLatestWindow(snap, snap.size)
                if (n > 0) {
                    var ok = true
                    for (i in 1 until n) {
                        if (snap[i] != snap[i - 1] + 1f) {
                            ok = false
                            break
                        }
                    }
                    if (ok) {
                        validReads.incrementAndGet()
                    } else {
                        tornCount.incrementAndGet()
                    }
                }
            }
        }, "spsc-stress-consumer")

        producer.start()
        consumer.start()
        Thread.sleep(350L)
        stop.set(true)
        producer.join(2000L)
        consumer.join(2000L)

        assertEquals("Dual-sequence Seqlock must produce ZERO torn reads", 0, tornCount.get())
        assertTrue("Expected positive valid snapshots during stress test, got ${validReads.get()}", validReads.get() > 0)
    }
}
