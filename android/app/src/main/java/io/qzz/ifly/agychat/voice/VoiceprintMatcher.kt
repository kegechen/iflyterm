package io.qzz.ifly.agychat.voice

import java.util.Locale
import kotlin.math.sqrt

/**
 * Pure-JVM on-device speaker verification math, enrollment quality checks, noise-adaptive
 * scoring, and zero-dependency JSON serialization for 192-dim L2-normalized voiceprint profiles.
 *
 * Security & privacy invariant:
 * - Stores ONLY 192-dim L2-normalized speaker embeddings (never raw PCM/WAV audio).
 * - Fail-Closed on zero/NaN/Infinity vectors, dimension mismatch, or model_id mismatch.
 */
object VoiceprintMatcher {

    const val PROFILE_VERSION = 1
    const val DEFAULT_MODEL_ID = "3dspeaker_campplus_zh_v1"
    const val DEFAULT_EMBEDDING_DIM = 192

    const val MIN_ENROLL_SAMPLES = 3
    const val MAX_ENROLL_SAMPLES = 5
    const val MIN_SPEECH_DURATION_MS = 1000
    const val MAX_SPEECH_DURATION_MS = 6000
    const val OPTIMAL_CAPTURE_MS = 4000
    const val MIN_VAD_RATIO = 0.40f
    const val HARD_MIN_SNR_DB = 5.5f
    const val WARN_MIN_SNR_DB = 10.0f
    const val MAX_CLIPPING_RATIO = 0.02f
    const val MIN_INTER_SAMPLE_SIM = 0.55f
    const val MIN_FINAL_PAIRWISE_SIM = 0.50f
    const val MIN_FINAL_MEAN_SIM = 0.62f

    data class VoiceprintSample(
        val id: Int,
        val snrDb: Float,
        val durationMs: Int,
        val embedding: FloatArray
    )

    data class OwnerVoiceprintProfile(
        val version: Int = PROFILE_VERSION,
        val modelId: String = DEFAULT_MODEL_ID,
        val dim: Int = DEFAULT_EMBEDDING_DIM,
        val enrolledAtMs: Long,
        val centroid: FloatArray,
        val intraMeanSim: Float,
        val intraMinSim: Float,
        val samples: List<VoiceprintSample>
    )

    enum class MatchOutcome {
        MATCHED,
        NEED_SECOND_PASS,
        REJECTED_GRAY_ZONE,
        REJECTED_OTHER_SPEAKER,
        REJECTED_INVALID
    }

    data class MatchResult(
        val outcome: MatchOutcome,
        val score: Float,
        val effectiveThreshold: Float,
        val recommendedWindowMs: Int,
        val centroidSim: Float = 0f,
        val top1Sim: Float = 0f
    )

    enum class SampleCheckStatus {
        ACCEPT,
        ACCEPT_WITH_NOISE_WARNING,
        REJECT_TOO_SHORT,
        REJECT_LOW_VAD,
        REJECT_TOO_NOISY,
        REJECT_CLIPPING,
        REJECT_SPEAKER_MISMATCH,
        REJECT_INVALID_EMBEDDING
    }

    data class SampleCheckResult(
        val status: SampleCheckStatus,
        val message: String,
        val normalizedEmbedding: FloatArray? = null,
        val consistencySim: Float = 1f
    )

    data class ProfileBuildResult(
        val profile: OwnerVoiceprintProfile?,
        val errorMessage: String = ""
    )

    fun l2Normalize(vec: FloatArray?): FloatArray? {
        if (vec == null || vec.isEmpty()) return null
        var sumSq = 0.0
        for (v in vec) {
            if (!v.isFinite()) return null
            sumSq += (v * v).toDouble()
        }
        val norm = sqrt(sumSq)
        if (!norm.isFinite() || norm < 1e-8) return null
        val out = FloatArray(vec.size)
        for (i in vec.indices) {
            out[i] = (vec[i] / norm).toFloat()
        }
        return out
    }

    fun cosineSimilarity(a: FloatArray?, b: FloatArray?): Float {
        if (a == null || b == null || a.isEmpty() || a.size != b.size) return -1f
        var dot = 0.0
        var normA = 0.0
        var normB = 0.0
        for (i in a.indices) {
            val va = a[i]
            val vb = b[i]
            if (!va.isFinite() || !vb.isFinite()) return -1f
            dot += (va * vb).toDouble()
            normA += (va * va).toDouble()
            normB += (vb * vb).toDouble()
        }
        val denom = sqrt(normA) * sqrt(normB)
        if (!denom.isFinite() || denom < 1e-8) return -1f
        return (dot / denom).toFloat().coerceIn(-1f, 1f)
    }

    /**
     * Checks whether [profile] matches the expected schema version, speaker model ID, and
     * embedding dimension before running similarity math.
     */
    fun isProfileCompatible(
        profile: OwnerVoiceprintProfile?,
        expectedModelId: String = DEFAULT_MODEL_ID,
        expectedDim: Int = DEFAULT_EMBEDDING_DIM
    ): Boolean {
        return profile != null &&
            profile.version == PROFILE_VERSION &&
            profile.modelId == expectedModelId &&
            profile.dim > 0 &&
            (expectedDim <= 0 || profile.dim == expectedDim) &&
            profile.centroid.size == profile.dim &&
            profile.samples.isNotEmpty()
    }

    /**
     * Multi-template fused score (§2.6):
     * `score(e) = 0.60 * cos(e, centroid) + 0.40 * max_i cos(e, sample_i)`
     */
    fun fuseScore(probe: FloatArray?, profile: OwnerVoiceprintProfile?): Triple<Float, Float, Float>? {
        if (probe == null || profile == null || profile.samples.isEmpty()) return null
        val normProbe = l2Normalize(probe) ?: return null
        if (normProbe.size != profile.dim || profile.centroid.size != profile.dim) return null
        val cSim = cosineSimilarity(normProbe, profile.centroid)
        if (!cSim.isFinite()) return null
        var top1 = -1f
        for (s in profile.samples) {
            if (s.embedding.size != profile.dim) return null
            val sim = cosineSimilarity(normProbe, s.embedding)
            if (sim > top1) top1 = sim
        }
        val fused = (0.60f * cSim + 0.40f * top1).coerceIn(-1f, 1f)
        return Triple(fused, cSim, top1)
    }

    /**
     * Validates [profile] (`version == PROFILE_VERSION` and `modelId == expectedModelId`) before
     * computing [fuseScore]. Returns `null` on any mismatch or invalid vector so callers can
     * fail-open (listening filter) or fail-closed (barge-in) explicitly.
     */
    fun fuseScoreValidated(
        probe: FloatArray?,
        profile: OwnerVoiceprintProfile?,
        expectedModelId: String = DEFAULT_MODEL_ID
    ): Triple<Float, Float, Float>? {
        if (!isProfileCompatible(profile, expectedModelId = expectedModelId, expectedDim = 0)) {
            return null
        }
        return fuseScore(probe, profile)
    }

    /**
     * Evaluates a live probe embedding against the enrolled owner profile with dynamic SNR
     * compensation, strict lower threshold floor, and extreme-noise double-pass protection.
     */
    fun evaluateMatch(
        probe: FloatArray?,
        profile: OwnerVoiceprintProfile?,
        snrDb: Float,
        sensitivity: VoiceBargeInConfig.BargeInSensitivity,
        consecutiveLowSnrHits: Int = 0,
        expectedModelId: String = DEFAULT_MODEL_ID
    ): MatchResult {
        val baseProfile = VoiceBargeInConfig.profileFor(
            sensitivity = sensitivity,
            route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC,
            voiceprintActive = true
        )
        val tBase = baseProfile.voiceprintBaseThreshold
        val tFloor = baseProfile.voiceprintFloorThreshold

        if (profile == null ||
            profile.version != PROFILE_VERSION ||
            profile.modelId != expectedModelId ||
            profile.dim <= 0 ||
            profile.samples.isEmpty()
        ) {
            return MatchResult(MatchOutcome.REJECTED_INVALID, -1f, tBase, baseProfile.voiceprintWindowMs)
        }

        val scores = fuseScore(probe, profile)
            ?: return MatchResult(MatchOutcome.REJECTED_INVALID, -1f, tBase, baseProfile.voiceprintWindowMs)
        val (fused, cSim, top1) = scores

        val effThreshold: Float
        val recWindowMs: Int
        val requiresDoublePass: Boolean
        when {
            snrDb >= 15.0f -> {
                effThreshold = tBase
                recWindowMs = baseProfile.voiceprintWindowMs
                requiresDoublePass = false
            }
            snrDb >= 8.0f -> {
                effThreshold = maxOf(tFloor, tBase - 0.04f)
                recWindowMs = 1200
                requiresDoublePass = false
            }
            else -> {
                // Extreme noise (<8dB): never drop below floor, require 2 consecutive 200ms-stepped passes.
                effThreshold = maxOf(tFloor, tBase - 0.02f)
                recWindowMs = 1200
                requiresDoublePass = true
            }
        }

        val outcome = when {
            fused >= effThreshold -> {
                if (requiresDoublePass && consecutiveLowSnrHits < 1) {
                    MatchOutcome.NEED_SECOND_PASS
                } else {
                    MatchOutcome.MATCHED
                }
            }
            fused >= effThreshold - 0.08f -> MatchOutcome.REJECTED_GRAY_ZONE
            else -> MatchOutcome.REJECTED_OTHER_SPEAKER
        }

        return MatchResult(
            outcome = outcome,
            score = fused,
            effectiveThreshold = effThreshold,
            recommendedWindowMs = recWindowMs,
            centroidSim = cSim,
            top1Sim = top1
        )
    }

    /**
     * Validates a single enrollment utterance (duration, VAD ratio, SNR, clipping, and
     * cross-sentence speaker consistency >= 0.55).
     */
    fun validateEnrollmentSample(
        speechDurationMs: Int,
        vadRatio: Float,
        snrDb: Float,
        clippingRatio: Float,
        rawEmbedding: FloatArray?,
        existingSamples: List<VoiceprintSample>,
        expectedDim: Int = DEFAULT_EMBEDDING_DIM
    ): SampleCheckResult {
        if (speechDurationMs < MIN_SPEECH_DURATION_MS) {
            return SampleCheckResult(
                SampleCheckStatus.REJECT_TOO_SHORT,
                "未听清完整句子，请自然读完上方整句话"
            )
        }
        if (!vadRatio.isFinite() || vadRatio < MIN_VAD_RATIO) {
            return SampleCheckResult(
                SampleCheckStatus.REJECT_LOW_VAD,
                "未检测到清晰人声，请靠近麦克风再读一遍"
            )
        }
        if (!clippingRatio.isFinite() || clippingRatio >= MAX_CLIPPING_RATIO) {
            return SampleCheckResult(
                SampleCheckStatus.REJECT_CLIPPING,
                "声音过近导致失真，请略微拿远手机再读一遍"
            )
        }
        if (!snrDb.isFinite() || snrDb < HARD_MIN_SNR_DB) {
            return SampleCheckResult(
                SampleCheckStatus.REJECT_TOO_NOISY,
                "环境噪音偏大，请靠近麦克风或换安静处再读一遍"
            )
        }
        val normEmb = l2Normalize(rawEmbedding)
        if (normEmb == null || normEmb.size != expectedDim) {
            return SampleCheckResult(
                SampleCheckStatus.REJECT_INVALID_EMBEDDING,
                "声纹特征提取异常，请重试本句"
            )
        }

        var consistency = 1f
        if (existingSamples.isNotEmpty()) {
            val meanCentroid = computeCentroid(existingSamples.map { it.embedding }, expectedDim)
            if (meanCentroid != null) {
                consistency = cosineSimilarity(normEmb, meanCentroid)
                if (consistency < MIN_INTER_SAMPLE_SIM) {
                    return SampleCheckResult(
                        SampleCheckStatus.REJECT_SPEAKER_MISMATCH,
                        "与前几句声纹差异较大，请保持本人自然说话声线重录",
                        consistencySim = consistency
                    )
                }
            }
        }

        return if (snrDb < WARN_MIN_SNR_DB) {
            SampleCheckResult(
                SampleCheckStatus.ACCEPT_WITH_NOISE_WARNING,
                "本句环境略吵，已保留，建议后续在更安静处朗读",
                normalizedEmbedding = normEmb,
                consistencySim = consistency
            )
        } else {
            SampleCheckResult(
                SampleCheckStatus.ACCEPT,
                "清晰有效",
                normalizedEmbedding = normEmb,
                consistencySim = consistency
            )
        }
    }

    /**
     * Validates all 3–5 collected enrollment samples as a whole and builds the final profile.
     */
    fun buildProfile(
        samples: List<VoiceprintSample>,
        modelId: String = DEFAULT_MODEL_ID,
        dim: Int = DEFAULT_EMBEDDING_DIM,
        enrolledAtMs: Long = System.currentTimeMillis()
    ): ProfileBuildResult {
        if (samples.size < MIN_ENROLL_SAMPLES || samples.size > MAX_ENROLL_SAMPLES) {
            return ProfileBuildResult(null, "请至少完成 $MIN_ENROLL_SAMPLES 句本人声纹录入")
        }
        val normalized = ArrayList<VoiceprintSample>(samples.size)
        for ((idx, s) in samples.withIndex()) {
            val e = l2Normalize(s.embedding)
            if (e == null || e.size != dim) {
                return ProfileBuildResult(null, "第 ${idx + 1} 句声纹向量维度或数值无效")
            }
            normalized.add(s.copy(id = idx + 1, embedding = e))
        }

        var minPair = 1f
        var pairSum = 0.0
        var pairCount = 0
        for (i in normalized.indices) {
            for (j in i + 1 until normalized.size) {
                val sim = cosineSimilarity(normalized[i].embedding, normalized[j].embedding)
                if (sim < minPair) minPair = sim
                pairSum += sim.toDouble()
                pairCount++
            }
        }
        val meanPair = if (pairCount > 0) (pairSum / pairCount.toDouble()).toFloat() else 1f
        if (minPair < MIN_FINAL_PAIRWISE_SIM || meanPair < MIN_FINAL_MEAN_SIM) {
            return ProfileBuildResult(
                null,
                "多句声纹一致性偏低（可能混入了旁人或强噪），请在安静环境下重新录入"
            )
        }

        val centroid = computeCentroid(normalized.map { it.embedding }, dim)
            ?: return ProfileBuildResult(null, "声纹生成失败，请重新录入")

        return ProfileBuildResult(
            OwnerVoiceprintProfile(
                version = PROFILE_VERSION,
                modelId = modelId,
                dim = dim,
                enrolledAtMs = enrolledAtMs,
                centroid = centroid,
                intraMeanSim = meanPair,
                intraMinSim = minPair,
                samples = normalized
            )
        )
    }

    fun computeCentroid(vectors: List<FloatArray>, dim: Int): FloatArray? {
        if (vectors.isEmpty() || dim <= 0) return null
        val acc = DoubleArray(dim)
        for (v in vectors) {
            if (v.size != dim) return null
            for (i in 0 until dim) {
                val f = v[i]
                if (!f.isFinite()) return null
                acc[i] += f.toDouble()
            }
        }
        val raw = FloatArray(dim) { i -> (acc[i] / vectors.size.toDouble()).toFloat() }
        return l2Normalize(raw)
    }

    /**
     * Converts cosine score into intuitive 0–100% UI percentage for the verify gauge.
     */
    fun scoreToDisplayPercent(score: Float): Int {
        if (!score.isFinite()) return 0
        return (score.coerceIn(0f, 1f) * 100f).toInt()
    }

    // -------------------------------------------------------------------------
    // Pure-JVM zero-dependency JSON codec (avoids Android org.json stub issues)
    // -------------------------------------------------------------------------

    fun toJson(profile: OwnerVoiceprintProfile): String {
        val sb = StringBuilder(profile.dim * (profile.samples.size + 1) * 10 + 256)
        sb.append('{')
        sb.append("\"version\":").append(profile.version).append(',')
        sb.append("\"model_id\":\"").append(escapeJsonString(profile.modelId)).append("\",")
        sb.append("\"dim\":").append(profile.dim).append(',')
        sb.append("\"enrolled_at_ms\":").append(profile.enrolledAtMs).append(',')
        sb.append("\"intra_mean_sim\":").append(fmtFloat(profile.intraMeanSim)).append(',')
        sb.append("\"intra_min_sim\":").append(fmtFloat(profile.intraMinSim)).append(',')
        sb.append("\"centroid\":")
        appendFloatArray(sb, profile.centroid)
        sb.append(",\"samples\":[")
        for ((idx, s) in profile.samples.withIndex()) {
            if (idx > 0) sb.append(',')
            sb.append("{\"id\":").append(s.id)
            sb.append(",\"snr_db\":").append(fmtFloat(s.snrDb))
            sb.append(",\"duration_ms\":").append(s.durationMs)
            sb.append(",\"embedding\":")
            appendFloatArray(sb, s.embedding)
            sb.append('}')
        }
        sb.append("]}")
        return sb.toString()
    }

    fun fromJson(
        rawJson: String?,
        expectedModelId: String = DEFAULT_MODEL_ID,
        expectedDim: Int = DEFAULT_EMBEDDING_DIM
    ): OwnerVoiceprintProfile? {
        if (rawJson.isNullOrBlank()) return null
        return runCatching {
            val parser = MiniJsonParser(rawJson)
            val root = parser.parseObject() ?: return null
            val version = (root["version"] as? Number)?.toInt() ?: return null
            val modelId = root["model_id"] as? String ?: return null
            val dim = (root["dim"] as? Number)?.toInt() ?: return null
            val enrolledAtMs = (root["enrolled_at_ms"] as? Number)?.toLong() ?: 0L
            val intraMean = (root["intra_mean_sim"] as? Number)?.toFloat() ?: 0f
            val intraMin = (root["intra_min_sim"] as? Number)?.toFloat() ?: 0f
            if (version != PROFILE_VERSION || modelId != expectedModelId || dim != expectedDim || dim <= 0) {
                return null
            }
            val centroidRaw = toFloatArray(root["centroid"]) ?: return null
            val centroid = l2Normalize(centroidRaw) ?: return null
            if (centroid.size != dim) return null

            val rawSamples = root["samples"] as? List<*> ?: return null
            if (rawSamples.size < MIN_ENROLL_SAMPLES || rawSamples.size > MAX_ENROLL_SAMPLES) return null
            val samples = ArrayList<VoiceprintSample>(rawSamples.size)
            for (item in rawSamples) {
                @Suppress("UNCHECKED_CAST")
                val obj = item as? Map<String, Any?> ?: return null
                val id = (obj["id"] as? Number)?.toInt() ?: return null
                val snr = (obj["snr_db"] as? Number)?.toFloat() ?: 0f
                val dur = (obj["duration_ms"] as? Number)?.toInt() ?: 0
                val embRaw = toFloatArray(obj["embedding"]) ?: return null
                val emb = l2Normalize(embRaw) ?: return null
                if (emb.size != dim) return null
                samples.add(VoiceprintSample(id = id, snrDb = snr, durationMs = dur, embedding = emb))
            }
            OwnerVoiceprintProfile(
                version = version,
                modelId = modelId,
                dim = dim,
                enrolledAtMs = enrolledAtMs,
                centroid = centroid,
                intraMeanSim = intraMean,
                intraMinSim = intraMin,
                samples = samples
            )
        }.getOrNull()
    }

    private fun fmtFloat(v: Float): String {
        val safe = if (v.isFinite()) v else 0f
        return String.format(Locale.US, "%.6f", safe)
    }

    private fun appendFloatArray(sb: StringBuilder, arr: FloatArray) {
        sb.append('[')
        for (i in arr.indices) {
            if (i > 0) sb.append(',')
            sb.append(fmtFloat(arr[i]))
        }
        sb.append(']')
    }

    private fun escapeJsonString(s: String): String {
        val sb = StringBuilder(s.length)
        for (ch in s) {
            when (ch) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                else -> sb.append(ch)
            }
        }
        return sb.toString()
    }

    private fun toFloatArray(v: Any?): FloatArray? {
        val list = v as? List<*> ?: return null
        val out = FloatArray(list.size)
        for (i in list.indices) {
            val f = (list[i] as? Number)?.toFloat() ?: return null
            if (!f.isFinite()) return null
            out[i] = f
        }
        return out
    }

    private class MiniJsonParser(private val s: String) {
        private var pos = 0

        fun parseObject(): Map<String, Any?>? {
            skipWs()
            if (pos >= s.length || s[pos] != '{') return null
            pos++
            val map = LinkedHashMap<String, Any?>()
            skipWs()
            if (pos < s.length && s[pos] == '}') {
                pos++
                return map
            }
            while (pos < s.length) {
                skipWs()
                val key = parseString() ?: return null
                skipWs()
                if (pos >= s.length || s[pos] != ':') return null
                pos++
                val value = parseValue()
                map[key] = value
                skipWs()
                if (pos >= s.length) return null
                when (s[pos]) {
                    ',' -> pos++
                    '}' -> {
                        pos++
                        return map
                    }
                    else -> return null
                }
            }
            return null
        }

        private fun parseArray(): List<Any?>? {
            skipWs()
            if (pos >= s.length || s[pos] != '[') return null
            pos++
            val list = ArrayList<Any?>()
            skipWs()
            if (pos < s.length && s[pos] == ']') {
                pos++
                return list
            }
            while (pos < s.length) {
                list.add(parseValue())
                skipWs()
                if (pos >= s.length) return null
                when (s[pos]) {
                    ',' -> pos++
                    ']' -> {
                        pos++
                        return list
                    }
                    else -> return null
                }
            }
            return null
        }

        private fun parseValue(): Any? {
            skipWs()
            if (pos >= s.length) throw IllegalArgumentException("unexpected EOF")
            return when (s[pos]) {
                '{' -> parseObject() ?: throw IllegalArgumentException("bad object")
                '[' -> parseArray() ?: throw IllegalArgumentException("bad array")
                '"' -> parseString() ?: throw IllegalArgumentException("bad string")
                't' -> {
                    if (!s.startsWith("true", pos)) throw IllegalArgumentException("bad bool")
                    pos += 4
                    true
                }
                'f' -> {
                    if (!s.startsWith("false", pos)) throw IllegalArgumentException("bad bool")
                    pos += 5
                    false
                }
                'n' -> {
                    if (!s.startsWith("null", pos)) throw IllegalArgumentException("bad null")
                    pos += 4
                    null
                }
                else -> parseNumber()
            }
        }

        private fun parseString(): String? {
            if (pos >= s.length || s[pos] != '"') return null
            pos++
            val sb = StringBuilder()
            while (pos < s.length) {
                val ch = s[pos++]
                when (ch) {
                    '"' -> return sb.toString()
                    '\\' -> {
                        if (pos >= s.length) return null
                        when (val esc = s[pos++]) {
                            '"', '\\', '/' -> sb.append(esc)
                            'n' -> sb.append('\n')
                            'r' -> sb.append('\r')
                            't' -> sb.append('\t')
                            'u' -> {
                                if (pos + 4 > s.length) return null
                                val code = s.substring(pos, pos + 4).toIntOrNull(16) ?: return null
                                pos += 4
                                sb.append(code.toChar())
                            }
                            else -> return null
                        }
                    }
                    else -> sb.append(ch)
                }
            }
            return null
        }

        private fun parseNumber(): Number {
            val start = pos
            while (pos < s.length && (s[pos] in '0'..'9' || s[pos] == '-' || s[pos] == '+' || s[pos] == '.' || s[pos] == 'e' || s[pos] == 'E')) {
                pos++
            }
            val token = s.substring(start, pos)
            if (token.isEmpty()) throw IllegalArgumentException("empty number")
            return if (token.contains('.') || token.contains('e') || token.contains('E')) {
                token.toDouble()
            } else {
                token.toLong()
            }
        }

        private fun skipWs() {
            while (pos < s.length && s[pos].isWhitespace()) pos++
        }
    }
}
