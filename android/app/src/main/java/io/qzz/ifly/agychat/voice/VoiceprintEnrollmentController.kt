package io.qzz.ifly.agychat.voice

import android.annotation.SuppressLint
import android.content.Context
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import io.qzz.ifly.agychat.data.DiagLogStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Arrays
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.abs
import kotlin.math.log10
import kotlin.math.sqrt

/**
 * Self-contained controller for 3–5 sentence on-device voiceprint enrollment and instant
 * verification test. Strictly keeps all PCM audio ephemeral in RAM and scrubs every buffer
 * immediately after embedding extraction (zero WAV/PCM disk persistence, zero upload).
 */
class VoiceprintEnrollmentController(
    private val context: Context,
    private val scope: CoroutineScope
) {
    companion object {
        val PROMPTS: List<String> = listOf(
            "帮我看一下刚才的构建日志",
            "先停一下，我补充一个需求",
            "把这段代码改小一点再测一遍",
            "今天先整理重点，稍后统一提交",
            "声音清晰平稳，现在开始录音"
        )
        private const val SAMPLE_RATE = VoiceBargeInConfig.SAMPLE_RATE_HZ
        private const val MAX_RECORD_MS = 6000
    }

    enum class LiveLevelState {
        IDLE,
        NORMAL,
        TOO_QUIET,
        TOO_NOISY,
        CLIPPING
    }

    data class LiveCaptureFeedback(
        val elapsedMs: Int,
        val normalizedLevel: Float,
        val levelState: LiveLevelState
    )

    data class EnrollAttemptOutcome(
        val accepted: Boolean,
        val warning: Boolean,
        val message: String,
        val enrolledCount: Int
    )

    data class VerifyTestOutcome(
        val ok: Boolean,
        val matched: Boolean,
        val scorePercent: Int,
        val thresholdPercent: Int,
        val message: String
    )

    private val recording = AtomicBoolean(false)
    private val releaseLock = Any()
    @Volatile
    private var released: Boolean = false
    @Volatile
    private var activeRecord: AudioRecord? = null
    private var captureJob: Job? = null
    @Volatile
    private var svEngine: SpeakerVerifyEngine? = null
    private val samples = mutableListOf<VoiceprintMatcher.VoiceprintSample>()

    fun enrolledCount(): Int = synchronized(samples) { samples.size }

    fun canFinishNow(): Boolean = enrolledCount() >= VoiceprintMatcher.MIN_ENROLL_SAMPLES

    fun resetSamples() {
        synchronized(samples) {
            for (s in samples) {
                Arrays.fill(s.embedding, 0f)
            }
            samples.clear()
        }
    }

    fun removeLastSample() {
        synchronized(samples) {
            if (samples.isNotEmpty()) {
                val removed = samples.removeAt(samples.lastIndex)
                Arrays.fill(removed.embedding, 0f)
            }
        }
    }

    fun isRecording(): Boolean = recording.get()

    fun stopRecordingEarly() {
        recording.set(false)
        runCatching { activeRecord?.stop() }
    }

    /** Called from Lifecycle.onStop / dismiss: cancels pending IO init and stops active capture cleanly. */
    fun cancelActiveCapture() {
        recording.set(false)
        captureJob?.cancel()
        captureJob = null
        runCatching { activeRecord?.stop() }
    }

    private fun ensureEngineLoaded(): SpeakerVerifyEngine {
        synchronized(releaseLock) {
            if (released) throw CancellationException("enrollment controller released")
            svEngine?.let { return it }
        }
        if (!VoicePluginProvider.isSupportedInBuild()) {
            throw IllegalStateException("当前版本不含端侧声纹引擎")
        }
        val modelFile = VoiceModelPluginStore.resolveSpeakerModelFile(context, verifyDiskSha256 = true)
            ?: throw IllegalStateException("声纹模型未下载或 SHA-256 校验未通过")
        val eng = VoicePluginProvider.createSpeakerVerifyEngine()
        eng.initialize(modelFile, numThreads = 2)
        synchronized(releaseLock) {
            if (released) {
                runCatching { eng.release() }
                throw CancellationException("enrollment controller released during init")
            }
            val existing = svEngine
            if (existing != null) {
                runCatching { eng.release() }
                return existing
            }
            svEngine = eng
            return eng
        }
    }

    /**
     * Records a single enrollment utterance (1.2s–6.0s), validates duration/VAD/SNR/clipping/speaker
     * consistency, and appends the normalized 192-dim vector if accepted.
     */
    @SuppressLint("MissingPermission")
    fun startEnrollCapture(
        onLiveFeedback: (LiveCaptureFeedback) -> Unit,
        onAnalyzing: () -> Unit,
        onFinished: (EnrollAttemptOutcome) -> Unit
    ) {
        if (recording.get()) return
        captureJob?.cancel()
        captureJob = scope.launch(Dispatchers.IO) {
            var pcm: FloatArray? = null
            try {
                val captured = captureUtteranceBlocking(onLiveFeedback)
                pcm = captured.pcm
                withContext(Dispatchers.Main) { onAnalyzing() }
                val eng = ensureEngineLoaded()
                val trimWindow = extractEnergyDenseWindow(captured.pcm, VoiceprintMatcher.OPTIMAL_CAPTURE_MS)
                val rawEmb = try {
                    eng.extractEmbedding(trimWindow, SAMPLE_RATE)
                } finally {
                    Arrays.fill(trimWindow, 0f)
                }
                val existingSnapshot = synchronized(samples) { samples.toList() }
                val check = VoiceprintMatcher.validateEnrollmentSample(
                    speechDurationMs = captured.speechDurationMs,
                    vadRatio = captured.vadRatio,
                    snrDb = captured.snrDb,
                    clippingRatio = captured.clippingRatio,
                    rawEmbedding = rawEmb,
                    existingSamples = existingSnapshot,
                    expectedDim = eng.embeddingDim()
                )
                val accepted = check.status == VoiceprintMatcher.SampleCheckStatus.ACCEPT ||
                    check.status == VoiceprintMatcher.SampleCheckStatus.ACCEPT_WITH_NOISE_WARNING
                val warning = check.status == VoiceprintMatcher.SampleCheckStatus.ACCEPT_WITH_NOISE_WARNING
                val newCount = if (accepted && check.normalizedEmbedding != null) {
                    synchronized(samples) {
                        val nextId = samples.size + 1
                        samples.add(
                            VoiceprintMatcher.VoiceprintSample(
                                id = nextId,
                                snrDb = captured.snrDb,
                                durationMs = captured.speechDurationMs,
                                embedding = check.normalizedEmbedding
                            )
                        )
                        samples.size
                    }
                } else {
                    enrolledCount()
                }
                withContext(Dispatchers.Main) {
                    onFinished(EnrollAttemptOutcome(accepted, warning, check.message, newCount))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                DiagLogStore.log("Voice", "voiceprint enroll capture err: ${t.javaClass.simpleName}:${t.message?.take(80)}")
                withContext(Dispatchers.Main) {
                    onFinished(
                        EnrollAttemptOutcome(
                            accepted = false,
                            warning = false,
                            message = t.message?.take(80) ?: "录音或声纹分析失败，请重试",
                            enrolledCount = enrolledCount()
                        )
                    )
                }
            } finally {
                pcm?.let { Arrays.fill(it, 0f) }
            }
        }
    }

    /**
     * Atomically validates all 3–5 collected samples and persists the encrypted profile.
     * Existing saved voiceprints are NEVER overwritten if validation fails.
     */
    fun commitEnrolledProfile(): VoiceprintMatcher.ProfileBuildResult {
        val snapshot = synchronized(samples) { samples.toList() }
        val res = VoiceprintMatcher.buildProfile(
            samples = snapshot,
            modelId = VoiceprintMatcher.DEFAULT_MODEL_ID,
            dim = svEngine?.embeddingDim() ?: VoiceprintMatcher.DEFAULT_EMBEDDING_DIM
        )
        val profile = res.profile ?: return res
        val saved = VoiceprintStore.save(context, profile)
        if (!saved) {
            return VoiceprintMatcher.ProfileBuildResult(null, "本地加密存储失败，请检查系统锁屏/密钥库状态后重试")
        }
        VoiceModelPluginStore.setVoiceprintEnabled(context, true)
        return res
    }

    /**
     * Records a live test sentence and compares it against the stored encrypted owner voiceprint
     * using the user's currently selected sensitivity tier.
     */
    @SuppressLint("MissingPermission")
    fun startVerifyTestCapture(
        onLiveFeedback: (LiveCaptureFeedback) -> Unit,
        onAnalyzing: () -> Unit,
        onFinished: (VerifyTestOutcome) -> Unit
    ) {
        if (recording.get()) return
        captureJob?.cancel()
        captureJob = scope.launch(Dispatchers.IO) {
            var pcm: FloatArray? = null
            try {
                val profile = VoiceprintStore.load(context)
                    ?: throw IllegalStateException("尚未录入本人声纹")
                val captured = captureUtteranceBlocking(onLiveFeedback)
                pcm = captured.pcm
                withContext(Dispatchers.Main) { onAnalyzing() }
                val eng = ensureEngineLoaded()
                val trimWindow = extractEnergyDenseWindow(captured.pcm, 2400)
                val rawEmb = try {
                    eng.extractEmbedding(trimWindow, SAMPLE_RATE)
                } finally {
                    Arrays.fill(trimWindow, 0f)
                }
                val sens = VoiceModelPluginStore.getBargeInSensitivityEnum(context)
                val match = VoiceprintMatcher.evaluateMatch(
                    probe = rawEmb,
                    profile = profile,
                    snrDb = captured.snrDb,
                    sensitivity = sens,
                    consecutiveLowSnrHits = 1 // single-sentence manual verify test
                )
                val scorePct = VoiceprintMatcher.scoreToDisplayPercent(match.score)
                val threshPct = VoiceprintMatcher.scoreToDisplayPercent(match.effectiveThreshold)
                val matched = match.outcome == VoiceprintMatcher.MatchOutcome.MATCHED
                val msg = if (matched) {
                    "匹配度 $scorePct% · 识别为本人，可正常打断播报"
                } else {
                    "匹配度 $scorePct% · 未达阈值（$threshPct%），已自动拦截（不会误打断）"
                }
                withContext(Dispatchers.Main) {
                    onFinished(VerifyTestOutcome(true, matched, scorePct, threshPct, msg))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                withContext(Dispatchers.Main) {
                    onFinished(
                        VerifyTestOutcome(
                            ok = false,
                            matched = false,
                            scorePercent = 0,
                            thresholdPercent = 56,
                            message = t.message?.take(80) ?: "试测失败，请重试"
                        )
                    )
                }
            } finally {
                pcm?.let { Arrays.fill(it, 0f) }
            }
        }
    }

    fun release() {
        val engToRelease: SpeakerVerifyEngine?
        synchronized(releaseLock) {
            released = true
            engToRelease = svEngine
            svEngine = null
        }
        cancelActiveCapture()
        resetSamples()
        // AudioRecord release is strictly owned by captureUtteranceBlocking's finally block;
        // release native Sherpa SpeakerEmbeddingExtractor off the main thread so svLock never janks UI.
        if (engToRelease != null) {
            Thread({ runCatching { engToRelease.release() } }, "iflyterm-sv-enroll-rel").apply {
                isDaemon = true
                start()
            }
        }
    }

    private data class CapturedUtterance(
        val pcm: FloatArray,
        val speechDurationMs: Int,
        val vadRatio: Float,
        val snrDb: Float,
        val clippingRatio: Float
    )

    @SuppressLint("MissingPermission")
    private suspend fun captureUtteranceBlocking(
        onLiveFeedback: (LiveCaptureFeedback) -> Unit
    ): CapturedUtterance {
        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)
        val rec = AudioRecord(
            MediaRecorder.AudioSource.VOICE_RECOGNITION,
            SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
            minBuf * 2
        )
        if (rec.state != AudioRecord.STATE_INITIALIZED) {
            rec.release()
            throw IllegalStateException("麦克风初始化失败，请确认未被其他应用占用")
        }
        activeRecord = rec
        recording.set(true)
        val maxSamples = (SAMPLE_RATE * MAX_RECORD_MS) / 1000
        val collected = FloatArray(maxSamples)
        var written = 0
        val shortBuf = ShortArray(640) // 40ms
        val frameDbfsList = ArrayList<Float>(160)
        val nonSpeechDbfsList = ArrayList<Float>(80)
        var speechFrames = 0
        var totalFrames = 0
        var speechBandRatioSum = 0.0
        var clippedSamples = 0
        var totalSamples = 0
        val bp = SpeechBandPassFilter(SAMPLE_RATE)

        var pcm = FloatArray(0)
        try {
            if (!currentCoroutineContext().isActive || !recording.get()) {
                throw CancellationException("recording cancelled before start")
            }
            rec.startRecording()
            while (currentCoroutineContext().isActive && recording.get() && written < maxSamples) {
                val n = try {
                    rec.read(shortBuf, 0, minOf(shortBuf.size, maxSamples - written))
                } catch (_: Throwable) {
                    -1
                }
                if (n <= 0) break
                var sumSq = 0.0
                var peak = 0f
                val frameFloats = FloatArray(n)
                for (i in 0 until n) {
                    val v = shortBuf[i] / 32768f
                    frameFloats[i] = v
                    collected[written + i] = v
                    val av = abs(v)
                    if (av > peak) peak = av
                    if (av >= 0.98f) clippedSamples++
                    sumSq += (v * v).toDouble()
                }
                written += n
                totalSamples += n
                totalFrames++
                val rms = sqrt(sumSq / n.toDouble()).toFloat()
                val rmsDbfs = if (rms > 1e-6f) (20.0 * log10(rms.toDouble())).toFloat() else -96f
                frameDbfsList.add(rmsDbfs)
                val bandEnergy = bp.processAndComputeBandEnergy(frameFloats, n)
                val bandRatio = (bandEnergy / (sumSq + 1e-9)).toFloat()
                val isVoiceFrame = rmsDbfs >= -40f && bandRatio >= 0.42f
                if (isVoiceFrame) {
                    speechFrames++
                    speechBandRatioSum += bandRatio.toDouble()
                } else {
                    nonSpeechDbfsList.add(rmsDbfs)
                }

                val normLevel = run {
                    val blended = rms * 0.55f + peak * 0.45f
                    if (blended <= 1e-5f) 0f else (((20.0 * log10(blended.toDouble())).toFloat() + 50f) / 36f).coerceIn(0f, 1f)
                }
                val liveState = when {
                    peak >= 0.97f -> LiveLevelState.CLIPPING
                    rmsDbfs < -44f -> LiveLevelState.TOO_QUIET
                    bandRatio < 0.35f && rmsDbfs > -32f -> LiveLevelState.TOO_NOISY
                    else -> LiveLevelState.NORMAL
                }
                val elapsedMs = (written * 1000) / SAMPLE_RATE
                withContext(Dispatchers.Main) {
                    onLiveFeedback(LiveCaptureFeedback(elapsedMs, normLevel, liveState))
                }
            }
            pcm = collected.copyOf(written)
        } finally {
            recording.set(false)
            runCatching { rec.stop() }
            runCatching { rec.release() }
            if (activeRecord === rec) activeRecord = null
            Arrays.fill(collected, 0f)
            Arrays.fill(shortBuf, 0)
        }

        val vadRatio = if (totalFrames > 0) speechFrames.toFloat() / totalFrames.toFloat() else 0f
        val speechDurMs = speechFrames * VoiceBargeInConfig.FRAME_DURATION_MS
        val clipRatio = if (totalSamples > 0) clippedSamples.toFloat() / totalSamples.toFloat() else 0f

        // Estimate SNR honestly without any synthetic floor clamp that could mask noisy cabins:
        // prefer non-speech frame median; if continuous speech leaves < 3 non-speech frames, use actual P05.
        val snrDb = if (frameDbfsList.size >= 4) {
            val sorted = frameDbfsList.sorted()
            val speechP80 = sorted[(sorted.size * 0.80f).toInt().coerceIn(0, sorted.lastIndex)]
            val noiseEst = if (nonSpeechDbfsList.size >= 3) {
                val ns = nonSpeechDbfsList.sorted()
                ns[ns.size / 2]
            } else {
                sorted[(sorted.size * 0.05f).toInt().coerceIn(0, sorted.lastIndex)]
            }
            (speechP80 - noiseEst).coerceIn(0f, 45f)
        } else {
            0f
        }
        return CapturedUtterance(
            pcm = pcm,
            speechDurationMs = speechDurMs,
            vadRatio = vadRatio,
            snrDb = snrDb,
            clippingRatio = clipRatio
        )
    }

    private fun extractEnergyDenseWindow(pcm: FloatArray, maxMs: Int): FloatArray {
        val maxSamples = (SAMPLE_RATE * maxMs) / 1000
        if (pcm.size <= maxSamples) return pcm.copyOf()
        // Sliding energy sum in 100ms steps to pick the most speech-dense <= 4.0s segment.
        val step = SAMPLE_RATE / 10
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
