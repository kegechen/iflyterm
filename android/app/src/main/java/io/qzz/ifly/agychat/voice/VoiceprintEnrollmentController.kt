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
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean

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
            "你好，帮我看一下当前任务的最新进展",
            "先暂停一下，我想补充一个修改要求",
            "确认没有问题，可以按这个方案继续执行",
            "把刚才的报错日志整理一下发给我",
            "现在不要改动代码，先帮我分析原因"
        )
        private const val SAMPLE_RATE = VoiceprintEnrollmentAnalyzer.SAMPLE_RATE
        private const val MAX_RECORD_MS = VoiceprintEnrollmentAnalyzer.MAX_RECORD_MS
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
        val levelState: LiveLevelState,
        val hasDetectedSpeech: Boolean = false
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

    private val inFlight = AtomicBoolean(false)
    private val recording = AtomicBoolean(false)
    private val recordLock = Any()
    private val releaseLock = Any()
    @Volatile
    private var released: Boolean = false
    private var activeRecord: AudioRecord? = null
    private var captureJob: Job? = null
    @Volatile
    private var svEngine: SpeakerVerifyEngine? = null
    private val samples = mutableListOf<VoiceprintMatcher.VoiceprintSample>()

    fun enrolledCount(): Int = synchronized(samples) { samples.size }

    fun canFinishNow(): Boolean = enrolledCount() >= VoiceprintMatcher.MIN_ENROLL_SAMPLES

    /**
     * Loads previously saved owner voiceprint samples into the active session so the user can
     * append 2 optional noise-hardening sentences (4 & 5) without re-recording 1–3.
     */
    fun loadExistingSamplesIntoSession(): Int {
        val existing = VoiceprintStore.load(context) ?: return 0
        synchronized(samples) {
            for (s in samples) {
                Arrays.fill(s.embedding, 0f)
            }
            samples.clear()
            for (s in existing.samples.take(VoiceprintMatcher.MAX_ENROLL_SAMPLES)) {
                samples.add(s.copy(embedding = s.embedding.copyOf()))
            }
            return samples.size
        }
    }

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

    fun isBusy(): Boolean = inFlight.get()

    fun stopRecordingEarly() {
        recording.set(false)
        synchronized(recordLock) {
            runCatching { activeRecord?.stop() }
        }
    }

    /** Called from Lifecycle.onStop / dismiss: cancels pending IO init and stops active capture cleanly. */
    fun cancelActiveCapture() {
        recording.set(false)
        captureJob?.cancel()
        captureJob = null
        synchronized(recordLock) {
            runCatching { activeRecord?.stop() }
        }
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
     * Records a single enrollment utterance (auto-stopping on speech>=1.4s + silence>=0.7s or
     * manual finish, max 6.0s), trims silence, linearly normalizes RMS, validates quality & speaker
     * consistency, and appends the normalized 192-dim vector if accepted.
     */
    @SuppressLint("MissingPermission")
    fun startEnrollCapture(
        autoStopOnSilence: Boolean = true,
        onLiveFeedback: (LiveCaptureFeedback) -> Unit,
        onAnalyzing: () -> Unit,
        onFinished: (EnrollAttemptOutcome) -> Unit
    ) {
        if (released || !inFlight.compareAndSet(false, true)) return
        recording.set(true)
        captureJob = scope.launch(Dispatchers.IO) {
            var rawPcm: FloatArray? = null
            var preparedPcm: FloatArray? = null
            try {
                val captured = captureUtteranceBlocking(autoStopOnSilence, onLiveFeedback)
                rawPcm = captured.pcm
                withContext(Dispatchers.Main) { onAnalyzing() }

                val analysis = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(
                    pcm = captured.pcm,
                    maxOutputMs = VoiceprintMatcher.OPTIMAL_CAPTURE_MS,
                    sampleRateHz = SAMPLE_RATE
                )
                preparedPcm = analysis.preparedPcm

                val eng = ensureEngineLoaded()
                val rawEmb = if (analysis.preparedPcm.isNotEmpty() &&
                    analysis.speechDurationMs >= VoiceprintMatcher.MIN_SPEECH_DURATION_MS &&
                    analysis.vadRatio >= VoiceprintMatcher.MIN_VAD_RATIO
                ) {
                    eng.extractEmbedding(analysis.preparedPcm, SAMPLE_RATE)
                } else {
                    null
                }

                val existingSnapshot = synchronized(samples) { samples.toList() }
                val check = VoiceprintMatcher.validateEnrollmentSample(
                    speechDurationMs = analysis.speechDurationMs,
                    vadRatio = analysis.vadRatio,
                    snrDb = analysis.snrDb,
                    clippingRatio = analysis.clippingRatio,
                    rawEmbedding = rawEmb,
                    existingSamples = existingSnapshot,
                    expectedDim = eng.embeddingDim()
                )
                logSanitizedDiag(
                    tag = "vp_enroll",
                    audioSourceLabel = captured.audioSourceLabel,
                    analysis = analysis,
                    sim = check.consistencySim,
                    status = check.status.name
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
                                snrDb = analysis.snrDb,
                                durationMs = analysis.speechDurationMs,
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
                DiagLogStore.log("Voice", "vp_enroll err=${t.javaClass.simpleName}:${t.message?.take(80)}")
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
                recording.set(false)
                inFlight.set(false)
                rawPcm?.let { Arrays.fill(it, 0f) }
                preparedPcm?.let { Arrays.fill(it, 0f) }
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
     * Records a live test sentence (auto-stopping on silence or manual tap) and compares it
     * against the stored encrypted owner voiceprint using the user's current sensitivity tier.
     */
    @SuppressLint("MissingPermission")
    fun startVerifyTestCapture(
        autoStopOnSilence: Boolean = true,
        onLiveFeedback: (LiveCaptureFeedback) -> Unit,
        onAnalyzing: () -> Unit,
        onFinished: (VerifyTestOutcome) -> Unit
    ) {
        if (released || !inFlight.compareAndSet(false, true)) return
        recording.set(true)
        captureJob = scope.launch(Dispatchers.IO) {
            var rawPcm: FloatArray? = null
            var preparedPcm: FloatArray? = null
            try {
                val profile = VoiceprintStore.load(context)
                    ?: throw IllegalStateException("尚未录入本人声纹")
                val captured = captureUtteranceBlocking(autoStopOnSilence, onLiveFeedback)
                rawPcm = captured.pcm
                withContext(Dispatchers.Main) { onAnalyzing() }

                val analysis = VoiceprintEnrollmentAnalyzer.analyzeAndPrepare(
                    pcm = captured.pcm,
                    maxOutputMs = 2400,
                    sampleRateHz = SAMPLE_RATE
                )
                preparedPcm = analysis.preparedPcm

                val sens = VoiceModelPluginStore.getBargeInSensitivityEnum(context)
                val baseThreshPct = VoiceprintMatcher.scoreToDisplayPercent(
                    VoiceBargeInConfig.profileFor(
                        sensitivity = sens,
                        route = VoiceBargeInConfig.BargeInAudioRoute.ROUTE_SPEAKER_AEC,
                        voiceprintActive = true
                    ).voiceprintBaseThreshold
                )

                if (analysis.speechDurationMs < VoiceprintEnrollmentAnalyzer.VERIFY_MIN_SPEECH_MS ||
                    analysis.vadRatio < VoiceprintEnrollmentAnalyzer.VERIFY_MIN_VAD_RATIO ||
                    analysis.preparedPcm.isEmpty()
                ) {
                    logSanitizedDiag(
                        tag = "vp_verify",
                        audioSourceLabel = captured.audioSourceLabel,
                        analysis = analysis,
                        sim = 0f,
                        status = "REJECT_INSUFFICIENT_SPEECH"
                    )
                    withContext(Dispatchers.Main) {
                        onFinished(
                            VerifyTestOutcome(
                                ok = false,
                                matched = false,
                                scorePercent = 0,
                                thresholdPercent = baseThreshPct,
                                message = "未听清完整句子，请用平时语速自然说一句再试"
                            )
                        )
                    }
                    return@launch
                }

                val eng = ensureEngineLoaded()
                val rawEmb = eng.extractEmbedding(analysis.preparedPcm, SAMPLE_RATE)
                val match = VoiceprintMatcher.evaluateMatch(
                    probe = rawEmb,
                    profile = profile,
                    snrDb = analysis.snrDb,
                    sensitivity = sens,
                    consecutiveLowSnrHits = 1
                )
                logSanitizedDiag(
                    tag = "vp_verify",
                    audioSourceLabel = captured.audioSourceLabel,
                    analysis = analysis,
                    sim = match.score,
                    status = match.outcome.name
                )
                val scorePct = VoiceprintMatcher.scoreToDisplayPercent(match.score)
                val threshPct = VoiceprintMatcher.scoreToDisplayPercent(match.effectiveThreshold)
                val matched = match.outcome == VoiceprintMatcher.MatchOutcome.MATCHED
                val msg = if (matched) {
                    "识别为本人（匹配度 $scorePct% · 允许语音打断）"
                } else {
                    "识别为非本人（匹配度 $scorePct% · 已自动拦截）"
                }
                withContext(Dispatchers.Main) {
                    onFinished(VerifyTestOutcome(true, matched, scorePct, threshPct, msg))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (t: Throwable) {
                DiagLogStore.log("Voice", "vp_verify err=${t.javaClass.simpleName}:${t.message?.take(80)}")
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
                recording.set(false)
                inFlight.set(false)
                rawPcm?.let { Arrays.fill(it, 0f) }
                preparedPcm?.let { Arrays.fill(it, 0f) }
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
        if (engToRelease != null) {
            Thread({ runCatching { engToRelease.release() } }, "iflyterm-sv-enroll-rel").apply {
                isDaemon = true
                start()
            }
        }
    }

    private fun logSanitizedDiag(
        tag: String,
        audioSourceLabel: String,
        analysis: VoiceprintEnrollmentAnalyzer.AnalysisResult,
        sim: Float,
        status: String
    ) {
        DiagLogStore.log(
            "Voice",
            String.format(
                Locale.US,
                "%s src=%s totalMs=%d trimMs=%d speechMs=%d vad=%.2f peakDb=%.1f p85Db=%.1f floorDb=%.1f snr=%.1f clip=%.4f gain=%.2f sim=%.3f status=%s",
                tag,
                audioSourceLabel,
                analysis.totalMs,
                analysis.trimmedMs,
                analysis.speechDurationMs,
                analysis.vadRatio,
                analysis.peakDb,
                analysis.p85Db,
                analysis.floorDb,
                analysis.snrDb,
                analysis.clippingRatio,
                analysis.appliedGain,
                sim,
                status
            )
        )
    }

    private data class RawCaptureResult(
        val pcm: FloatArray,
        val audioSourceLabel: String
    )

    @SuppressLint("MissingPermission")
    private fun createAudioRecordPreferMic(): Pair<AudioRecord, String> {
        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)
        val bufSize = minBuf * 2

        val micRec = runCatching {
            AudioRecord(
                MediaRecorder.AudioSource.MIC,
                SAMPLE_RATE,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                bufSize
            )
        }.getOrNull()
        if (micRec != null && micRec.state == AudioRecord.STATE_INITIALIZED) {
            return micRec to "MIC"
        }
        runCatching { micRec?.release() }

        val vrRec = AudioRecord(
            MediaRecorder.AudioSource.VOICE_RECOGNITION,
            SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
            bufSize
        )
        if (vrRec.state != AudioRecord.STATE_INITIALIZED) {
            vrRec.release()
            throw IllegalStateException("麦克风初始化失败，请确认未被其他应用占用")
        }
        return vrRec to "VOICE_RECOGNITION"
    }

    @SuppressLint("MissingPermission")
    private suspend fun captureUtteranceBlocking(
        autoStopOnSilence: Boolean,
        onLiveFeedback: (LiveCaptureFeedback) -> Unit
    ): RawCaptureResult {
        val (rec, srcLabel) = createAudioRecordPreferMic()
        val ctx = currentCoroutineContext()
        synchronized(recordLock) {
            if (!ctx.isActive || !recording.get()) {
                runCatching { rec.release() }
                throw CancellationException("recording cancelled before start")
            }
            activeRecord = rec
        }
        val maxSamples = (SAMPLE_RATE * MAX_RECORD_MS) / 1000
        val collected = FloatArray(maxSamples)
        var written = 0
        val shortBuf = ShortArray(VoiceprintEnrollmentAnalyzer.FRAME_SAMPLES) // 320 samples = 20ms @ 16kHz
        val frameFloats = FloatArray(VoiceprintEnrollmentAnalyzer.FRAME_SAMPLES)
        val tracker = VoiceprintEnrollmentAnalyzer.LiveCaptureTracker(autoStopOnSilence = autoStopOnSilence)

        var pcm = FloatArray(0)
        try {
            rec.startRecording()
            while (currentCoroutineContext().isActive && recording.get() && written < maxSamples) {
                val n = try {
                    rec.read(shortBuf, 0, minOf(shortBuf.size, maxSamples - written))
                } catch (_: Throwable) {
                    -1
                }
                if (n <= 0) break
                for (i in 0 until n) {
                    val v = shortBuf[i] / 32768f
                    frameFloats[i] = v
                    collected[written + i] = v
                }
                written += n

                val fb = tracker.processFrame(frameFloats, n)
                val mappedState = when (fb.levelState) {
                    VoiceprintEnrollmentAnalyzer.LiveLevel.IDLE -> LiveLevelState.IDLE
                    VoiceprintEnrollmentAnalyzer.LiveLevel.NORMAL -> LiveLevelState.NORMAL
                    VoiceprintEnrollmentAnalyzer.LiveLevel.TOO_QUIET -> LiveLevelState.TOO_QUIET
                    VoiceprintEnrollmentAnalyzer.LiveLevel.TOO_NOISY -> LiveLevelState.TOO_NOISY
                    VoiceprintEnrollmentAnalyzer.LiveLevel.CLIPPING -> LiveLevelState.CLIPPING
                }
                withContext(Dispatchers.Main) {
                    onLiveFeedback(
                        LiveCaptureFeedback(
                            elapsedMs = fb.elapsedMs,
                            normalizedLevel = fb.normalizedLevel,
                            levelState = mappedState,
                            hasDetectedSpeech = fb.hasDetectedSpeech
                        )
                    )
                }
                if (fb.shouldAutoStop) {
                    recording.set(false)
                    break
                }
            }
            pcm = collected.copyOf(written)
        } finally {
            recording.set(false)
            synchronized(recordLock) {
                if (activeRecord === rec) activeRecord = null
                runCatching { rec.stop() }
                runCatching { rec.release() }
            }
            Arrays.fill(collected, 0f)
            Arrays.fill(frameFloats, 0f)
            Arrays.fill(shortBuf, 0)
        }

        return RawCaptureResult(pcm = pcm, audioSourceLabel = srcLabel)
    }
}
