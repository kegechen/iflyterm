package io.qzz.ifly.agychat.voice

import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.Process
import android.speech.RecognitionListener
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import io.qzz.ifly.agychat.AgyChatApp
import io.qzz.ifly.agychat.HostTag
import io.qzz.ifly.agychat.data.VoiceSttFetchResult
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream
import java.util.Locale
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.abs
import kotlin.math.sqrt

/**
 * Tiered chat-composer dictation engine supporting both `voiceBeta` and `standard` flavors:
 * 1) On-device Sherpa-ONNX Zipformer (offline-first, 120s limit, cached warm engine + decoupled
 *    high-priority `THREAD_PRIORITY_AUDIO` capture thread + bounded PCM catch-up queue so
 *    first syllables during cold start are never lost and finger release flushes >=600ms tail).
 * 2) Android system SpeechRecognizer (`AndroidSpeechRecognizerEngine`, zero download).
 * 3) PC server `/api/voice/stt` proxy (in-memory 16kHz PCM16 -> WAV, 60s / 5MiB hard cap).
 */
class ComposerDictationEngine(
    private val context: Context,
    private val scope: CoroutineScope
) {
    interface Listener {
        fun onStarted(backend: VoiceWave2Logic.DictationBackend, maxSeconds: Int)
        fun onAudioCaptureReady() {}
        fun onPartial(text: String)
        fun onLevel(level01: Float)
        fun onElapsedSeconds(elapsedSec: Int, warnCountdownSec: Int)
        fun onTranscribing()
        fun onFinal(text: String, backend: VoiceWave2Logic.DictationBackend)
        fun onError(message: String, canRetry: Boolean)
        fun onCancelled()
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private val running = AtomicBoolean(false)
    private val runGen = AtomicLong(0L)
    private val captureReady = AtomicBoolean(false)

    @Volatile
    private var activeAudioRecord: AudioRecord? = null
    @Volatile
    private var activeCaptureThread: Thread? = null
    @Volatile
    private var activePcmQueue: VoiceWave2Logic.PcmBoundedChunkQueue? = null

    // Non-blocking coalesced UI dispatch state (never blocks capture/decode threads with withContext(Main))
    private val pendingLevelBits = AtomicInteger(java.lang.Float.floatToRawIntBits(-1f))
    private val levelPostScheduled = AtomicBoolean(false)
    private val pendingPartialRef = AtomicReference<String?>(null)
    private val partialPostScheduled = AtomicBoolean(false)
    private val lastPartialTextRef = AtomicReference<String>("")

    private var activeBackend: VoiceWave2Logic.DictationBackend = VoiceWave2Logic.DictationBackend.UNAVAILABLE
    private var recordJob: Job? = null
    private var timerJob: Job? = null
    private var speechRecognizer: SpeechRecognizer? = null
    private var lastRecordedWavBytes: ByteArray? = null
    private var lastFocusWtPid: Long = 0L
    private var lastHostTag: HostTag? = null
    @Volatile
    private var listener: Listener? = null

    fun isRunning(): Boolean = running.get()

    fun isAudioCaptureReady(): Boolean = captureReady.get()

    fun activeBackend(): VoiceWave2Logic.DictationBackend = activeBackend

    fun hasRetryableServerAudio(): Boolean = lastRecordedWavBytes != null

    fun isSherpaOfflineReady(): Boolean {
        return VoicePluginProvider.isSupportedInBuild() && VoiceModelPluginStore.hasAnyInstalledPack(context)
    }

    /**
     * Strictly on-device offline dictation (`SHERPA_LOCAL` only).
     * Hard invariant: NEVER silently falls back to cloud `/api/voice/stt` or online system speech.
     */
    fun startOfflineOnly(
        hostId: String,
        listener: Listener
    ): Boolean {
        if (!running.compareAndSet(false, true)) return false
        val gen = runGen.incrementAndGet()
        this.listener = listener
        this.captureReady.set(false)
        this.lastPartialTextRef.set("")
        this.pendingPartialRef.set(null)
        this.pendingLevelBits.set(java.lang.Float.floatToRawIntBits(-1f))
        this.lastFocusWtPid = 0L
        this.lastHostTag = null

        if (!isSherpaOfflineReady()) {
            activeBackend = VoiceWave2Logic.DictationBackend.UNAVAILABLE
            running.set(false)
            listener.onError("离线语音模型未就绪，请先下载离线语音模型", canRetry = false)
            return false
        }

        activeBackend = VoiceWave2Logic.DictationBackend.SHERPA_LOCAL
        val maxSec = VoiceWave2Logic.LOCAL_STT_MAX_SECONDS
        listener.onStarted(VoiceWave2Logic.DictationBackend.SHERPA_LOCAL, maxSec)
        startElapsedTimer(gen, VoiceWave2Logic.DictationBackend.SHERPA_LOCAL, maxSec)
        startSherpaLocal(gen, hostId)
        return true
    }

    fun resolveAvailableBackend(serverSttEnabled: Boolean): VoiceWave2Logic.DictationBackend {
        val sherpaReady = isSherpaOfflineReady()
        val systemReady = runCatching { SpeechRecognizer.isRecognitionAvailable(context) }.getOrDefault(false)
        return VoiceWave2Logic.resolveDictationBackend(
            hasSherpaInstalled = sherpaReady,
            hasSystemSpeechRecognizer = systemReady,
            serverSttEnabled = serverSttEnabled
        )
    }

    fun start(
        hostId: String,
        hostTag: HostTag,
        focusWtPid: Long,
        serverSttEnabled: Boolean,
        listener: Listener
    ): Boolean {
        if (!running.compareAndSet(false, true)) return false
        val gen = runGen.incrementAndGet()
        this.listener = listener
        this.captureReady.set(false)
        this.lastPartialTextRef.set("")
        this.pendingPartialRef.set(null)
        this.pendingLevelBits.set(java.lang.Float.floatToRawIntBits(-1f))
        this.lastFocusWtPid = focusWtPid
        this.lastHostTag = hostTag

        val backend = resolveAvailableBackend(serverSttEnabled)
        activeBackend = backend
        if (backend == VoiceWave2Logic.DictationBackend.UNAVAILABLE) {
            running.set(false)
            listener.onError("当前设备无可用语音识别服务，且电脑端未开启云端语音转写", canRetry = false)
            return false
        }

        val maxSec = if (backend == VoiceWave2Logic.DictationBackend.SHERPA_LOCAL) {
            VoiceWave2Logic.LOCAL_STT_MAX_SECONDS
        } else {
            VoiceWave2Logic.CLOUD_STT_MAX_SECONDS
        }
        listener.onStarted(backend, maxSec)
        startElapsedTimer(gen, backend, maxSec)

        when (backend) {
            VoiceWave2Logic.DictationBackend.SHERPA_LOCAL -> startSherpaLocal(gen, hostId)
            VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH -> startSystemSpeechRecognizer(gen)
            VoiceWave2Logic.DictationBackend.SERVER_STT -> startServerSttCapture(gen, focusWtPid, hostTag)
            VoiceWave2Logic.DictationBackend.UNAVAILABLE -> Unit
        }
        return true
    }

    fun finish() {
        if (!running.get()) return
        when (activeBackend) {
            VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH -> {
                mainHandler.post {
                    runCatching { speechRecognizer?.stopListening() }
                }
            }
            VoiceWave2Logic.DictationBackend.SHERPA_LOCAL -> {
                running.set(false)
                timerJob?.cancel()
                runCatching { activeAudioRecord?.stop() }
                // Capture thread will finish its current read, release AudioRecord, and markEndOfStream().
            }
            VoiceWave2Logic.DictationBackend.SERVER_STT -> {
                running.set(false)
                timerJob?.cancel()
                runCatching { activeAudioRecord?.stop() }
            }
            VoiceWave2Logic.DictationBackend.UNAVAILABLE -> Unit
        }
    }

    fun cancel() {
        runGen.incrementAndGet()
        val wasRunning = running.getAndSet(false)
        captureReady.set(false)
        timerJob?.cancel()
        timerJob = null
        activePcmQueue?.abort()
        activePcmQueue = null
        runCatching { activeAudioRecord?.stop() }
        activeAudioRecord = null
        recordJob?.cancel()
        recordJob = null
        mainHandler.post {
            runCatching { speechRecognizer?.cancel() }
            runCatching { speechRecognizer?.destroy() }
            speechRecognizer = null
        }
        if (wasRunning) {
            listener?.onCancelled()
        }
    }

    fun retryLastServerStt(listener: Listener) {
        val wav = lastRecordedWavBytes ?: return
        val tag = lastHostTag ?: AgyChatApp.instance.currentHostTag()
        val pid = lastFocusWtPid
        val gen = runGen.incrementAndGet()
        this.listener = listener
        listener.onTranscribing()
        recordJob?.cancel()
        recordJob = scope.launch {
            uploadWavToServer(gen, wav, pid, tag)
        }
    }

    fun release(releaseWarmEngine: Boolean = true) {
        cancel()
        lastRecordedWavBytes = null
        listener = null
        if (releaseWarmEngine) {
            releaseCachedEngine()
        }
    }

    private fun postCoalescedLevel(gen: Long, level: Float) {
        pendingLevelBits.set(java.lang.Float.floatToRawIntBits(level.coerceIn(0f, 1f)))
        if (levelPostScheduled.compareAndSet(false, true)) {
            mainHandler.post {
                levelPostScheduled.set(false)
                if (runGen.get() != gen) return@post
                val v = java.lang.Float.intBitsToFloat(pendingLevelBits.get())
                if (v >= 0f) {
                    listener?.onLevel(v)
                }
            }
        }
    }

    private fun postCoalescedPartial(gen: Long, partial: String) {
        if (partial.isEmpty()) return
        if (lastPartialTextRef.getAndSet(partial) == partial) return
        pendingPartialRef.set(partial)
        if (partialPostScheduled.compareAndSet(false, true)) {
            mainHandler.post {
                partialPostScheduled.set(false)
                if (runGen.get() != gen) return@post
                val latest = pendingPartialRef.getAndSet(null)
                if (!latest.isNullOrEmpty()) {
                    listener?.onPartial(latest)
                }
            }
        }
    }

    private fun postAudioCaptureReady(gen: Long) {
        if (!captureReady.compareAndSet(false, true)) return
        mainHandler.post {
            if (runGen.get() != gen) return@post
            listener?.onAudioCaptureReady()
        }
    }

    private fun postTranscribing(gen: Long) {
        mainHandler.post {
            if (runGen.get() != gen) return@post
            listener?.onTranscribing()
        }
    }

    private fun postFinal(gen: Long, text: String, backend: VoiceWave2Logic.DictationBackend) {
        mainHandler.post {
            if (runGen.get() != gen) return@post
            timerJob?.cancel()
            listener?.onFinal(text, backend)
        }
    }

    private fun postError(gen: Long, message: String, canRetry: Boolean = false) {
        mainHandler.post {
            if (runGen.get() != gen) return@post
            timerJob?.cancel()
            listener?.onError(message, canRetry)
        }
    }

    private fun startElapsedTimer(gen: Long, backend: VoiceWave2Logic.DictationBackend, maxSec: Int) {
        timerJob?.cancel()
        timerJob = scope.launch(Dispatchers.Main) {
            var sec = 0
            while (isActive && running.get() && runGen.get() == gen) {
                val warnRem = when (backend) {
                    VoiceWave2Logic.DictationBackend.SHERPA_LOCAL ->
                        VoiceWave2Logic.resolveLocalSttWarnRemainingSec(sec, maxSec)
                    VoiceWave2Logic.DictationBackend.SERVER_STT ->
                        if (sec >= VoiceWave2Logic.CLOUD_STT_WARN_AT_SECONDS) (maxSec - sec).coerceAtLeast(0) else 0
                    else -> 0
                }
                listener?.onElapsedSeconds(sec, warnRem)
                if (sec >= maxSec) {
                    finish()
                    break
                }
                delay(1000L)
                sec++
            }
        }
    }

    @SuppressLint("MissingPermission")
    private fun startSherpaLocal(gen: Long, hostId: String) {
        val prevCapture = activeCaptureThread
        activePcmQueue?.abort()
        val pcmQueue = VoiceWave2Logic.PcmBoundedChunkQueue(VoiceWave2Logic.DICTATION_PCM_QUEUE_MAX_CHUNKS)
        activePcmQueue = pcmQueue

        val captureErrorRef = AtomicReference<String?>(null)
        val firstFrameSeen = AtomicBoolean(false)

        // 1. High-priority capture thread starts IMMEDIATELY (in parallel with model init) so opening
        //    syllables during cold start are buffered in memory and never dropped!
        val capThread = Thread({
            runCatching { Process.setThreadPriority(Process.THREAD_PRIORITY_AUDIO) }
            // Wait briefly for any previous AudioRecord teardown on rapid back-to-back presses.
            if (prevCapture != null && prevCapture.isAlive) {
                runCatching { prevCapture.join(250L) }
            }
            var audioRecord: AudioRecord? = null
            var failed = false
            try {
                if (runGen.get() != gen || !running.get()) {
                    pcmQueue.markEndOfStream()
                    return@Thread
                }
                val sampleRate = 16000
                val minBuf = AudioRecord.getMinBufferSize(
                    sampleRate,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT
                ).coerceAtLeast(3200)
                val rec = AudioRecord(
                    MediaRecorder.AudioSource.VOICE_RECOGNITION,
                    sampleRate,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT,
                    maxOf(minBuf * 2, 6400)
                )
                audioRecord = rec
                activeAudioRecord = rec
                if (rec.state != AudioRecord.STATE_INITIALIZED) {
                    throw IllegalStateException("麦克风初始化失败")
                }
                if (runGen.get() != gen || !running.get()) {
                    pcmQueue.markEndOfStream()
                    return@Thread
                }
                rec.startRecording()
                val pcmBuf = ShortArray(VoiceWave2Logic.DICTATION_PCM_CHUNK_SAMPLES) // 40ms @ 16kHz (640 samples)
                while (running.get() && runGen.get() == gen && !pcmQueue.isClosed()) {
                    val n = rec.read(pcmBuf, 0, pcmBuf.size)
                    if (n <= 0) {
                        if (!running.get() || runGen.get() != gen) break
                        continue
                    }
                    val floatChunk = FloatArray(n)
                    var sumSq = 0.0
                    var peak = 0f
                    for (i in 0 until n) {
                        val f = pcmBuf[i] / 32768f
                        floatChunk[i] = f
                        sumSq += (f * f).toDouble()
                        val a = abs(f)
                        if (a > peak) peak = a
                    }
                    val rms = sqrt(sumSq / n).toFloat().coerceIn(0f, 1f)
                    val level = VoiceWave2Logic.normalizeAudioRmsPeak(rms, peak)
                    if (firstFrameSeen.compareAndSet(false, true)) {
                        postAudioCaptureReady(gen)
                    }
                    pcmQueue.offer(floatChunk)
                    postCoalescedLevel(gen, level)
                }
            } catch (t: Throwable) {
                failed = true
                if (runGen.get() == gen) {
                    running.set(false)
                    captureErrorRef.set(t.message ?: "麦克风采集失败")
                }
            } finally {
                if (activeAudioRecord === audioRecord) activeAudioRecord = null
                runCatching { audioRecord?.stop() }
                runCatching { audioRecord?.release() }
                if (failed || runGen.get() != gen) {
                    pcmQueue.abort()
                } else {
                    pcmQueue.markEndOfStream()
                }
                if (activeCaptureThread === Thread.currentThread()) {
                    activeCaptureThread = null
                }
            }
        }, "iflyterm-dictation-cap-$gen").apply {
            isDaemon = true
        }
        activeCaptureThread = capThread
        capThread.start()

        // 2. Parallel decode coroutine reuses cached warm VoicePluginEngine (enableVad = false) or
        //    cold-initializes while capture thread is already buffering opening PCM chunks.
        recordJob?.cancel()
        recordJob = scope.launch(Dispatchers.IO) {
            var lease: WarmEngineLease? = null
            var keepClean = false
            try {
                val packPair = VoiceModelPluginStore.resolveActiveOrFallbackInstalledPack(context)
                    ?: throw IllegalStateException("离线语音模型未就绪")
                val (packId, baseFiles) = packPair
                val cachedHw = VoiceModelPluginStore.getCachedHotwordsFile(context, hostId)
                val files = baseFiles.copy(hotwordsFile = cachedHw)
                val cacheKey = VoiceWave2Logic.buildDictationEngineCacheKey(
                    packId = packId,
                    encoderPath = files.encoderFile.absolutePath,
                    encoderLastModified = files.encoderFile.lastModified(),
                    hotwordsPath = cachedHw?.absolutePath,
                    hotwordsLength = cachedHw?.length() ?: 0L,
                    hotwordsLastModified = cachedHw?.lastModified() ?: 0L,
                    sampleRate = 16000,
                    enableVad = false,
                    bpeVocabLastModified = files.bpeVocabFile?.takeIf { it.isFile }?.lastModified() ?: 0L,
                    hotwordsScore = files.hotwordsScore
                )

                lease = warmPool.acquireWarmEngine(cacheKey, files, sampleRate = 16000) {
                    !isActive || runGen.get() != gen || captureErrorRef.get() != null
                }
                val engine = lease.engine
                var framesDecoded = 0

                loop@ while (isActive && runGen.get() == gen) {
                    when (val poll = pcmQueue.takeNext(timeoutMs = 100L)) {
                        is VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Chunk -> {
                            val res = engine.feedAudio(poll.samples, 16000)
                            framesDecoded++
                            if (res.partialText.isNotEmpty()) {
                                postCoalescedPartial(gen, res.partialText)
                            }
                        }
                        VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Timeout -> continue@loop
                        VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.Aborted -> {
                            runCatching { engine.resetUtterance() }
                            keepClean = true
                            val capErr = captureErrorRef.get()
                            if (capErr != null && runGen.get() == gen) {
                                postError(gen, capErr, canRetry = false)
                            }
                            break@loop
                        }
                        VoiceWave2Logic.PcmBoundedChunkQueue.PollResult.EndOfStream -> {
                            if (runGen.get() != gen) {
                                runCatching { engine.resetUtterance() }
                                keepClean = true
                                break@loop
                            }
                            if (framesDecoded == 0) {
                                runCatching { engine.resetUtterance() }
                                keepClean = true
                                postFinal(gen, "", VoiceWave2Logic.DictationBackend.SHERPA_LOCAL)
                                break@loop
                            }
                            postTranscribing(gen)
                            val finalText = engine.finishAndResetUtterance()
                                .ifBlank { lastPartialTextRef.get() }
                                .trim()
                            keepClean = true
                            postFinal(gen, finalText, VoiceWave2Logic.DictationBackend.SHERPA_LOCAL)
                            break@loop
                        }
                    }
                }
                if (!keepClean) {
                    runCatching { engine.resetUtterance() }
                    keepClean = true
                }
            } catch (e: CancellationException) {
                lease?.let { l ->
                    runCatching { l.engine.resetUtterance() }
                    keepClean = true
                }
                val capErr = captureErrorRef.get()
                if (capErr != null && runGen.get() == gen) {
                    postError(gen, capErr, canRetry = false)
                    return@launch
                }
                throw e
            } catch (t: Throwable) {
                if (runGen.get() == gen) {
                    running.set(false)
                    pcmQueue.abort()
                    runCatching { activeAudioRecord?.stop() }
                    postError(gen, t.message ?: "端侧听写失败", canRetry = false)
                }
            } finally {
                if (activePcmQueue === pcmQueue) activePcmQueue = null
                lease?.let { warmPool.returnWarmEngine(it, keepInCache = keepClean) }
            }
        }
    }

    private fun startSystemSpeechRecognizer(gen: Long) {
        mainHandler.post {
            if (runGen.get() != gen) return@post
            runCatching { speechRecognizer?.destroy() }
            val sr = runCatching { SpeechRecognizer.createSpeechRecognizer(context) }.getOrNull()
            if (sr == null) {
                running.set(false)
                timerJob?.cancel()
                listener?.onError("系统语音识别服务初始化失败", canRetry = false)
                return@post
            }
            speechRecognizer = sr
            sr.setRecognitionListener(object : RecognitionListener {
                override fun onReadyForSpeech(params: Bundle?) {
                    if (runGen.get() == gen) postAudioCaptureReady(gen)
                }
                override fun onBeginningOfSpeech() = Unit
                override fun onRmsChanged(rmsdB: Float) {
                    if (runGen.get() != gen) return
                    val norm = ((rmsdB + 2f) / 12f).coerceIn(0f, 1f)
                    listener?.onLevel(norm)
                }
                override fun onBufferReceived(buffer: ByteArray?) = Unit
                override fun onEndOfSpeech() {
                    if (running.get() && runGen.get() == gen) {
                        listener?.onTranscribing()
                    }
                }
                override fun onError(error: Int) {
                    val wasRunning = running.getAndSet(false)
                    timerJob?.cancel()
                    runCatching { sr.destroy() }
                    if (speechRecognizer === sr) speechRecognizer = null
                    if (!wasRunning || runGen.get() != gen) return
                    val fallback = lastPartialTextRef.get()
                    if (fallback.isNotBlank() &&
                        (error == SpeechRecognizer.ERROR_SPEECH_TIMEOUT || error == SpeechRecognizer.ERROR_NO_MATCH)
                    ) {
                        listener?.onFinal(fallback.trim(), VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH)
                        return
                    }
                    val msg = when (error) {
                        SpeechRecognizer.ERROR_NO_MATCH -> "未识别到清晰语音，请靠近麦克风重试"
                        SpeechRecognizer.ERROR_SPEECH_TIMEOUT -> "未检测到说话"
                        SpeechRecognizer.ERROR_INSUFFICIENT_PERMISSIONS -> "缺少麦克风权限"
                        SpeechRecognizer.ERROR_NETWORK, SpeechRecognizer.ERROR_NETWORK_TIMEOUT -> "系统语音服务网络异常"
                        else -> "系统语音识别失败（错误码 $error）"
                    }
                    listener?.onError(msg, canRetry = false)
                }

                override fun onResults(results: Bundle?) {
                    running.set(false)
                    timerJob?.cancel()
                    runCatching { sr.destroy() }
                    if (speechRecognizer === sr) speechRecognizer = null
                    if (runGen.get() != gen) return
                    val matches = results?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                    val best = matches?.firstOrNull()?.trim().orEmpty().ifBlank { lastPartialTextRef.get().trim() }
                    listener?.onFinal(best, VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH)
                }

                override fun onPartialResults(partialResults: Bundle?) {
                    if (runGen.get() != gen) return
                    val matches = partialResults?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                    val partial = matches?.firstOrNull()?.trim().orEmpty()
                    if (partial.isNotEmpty() && lastPartialTextRef.getAndSet(partial) != partial) {
                        listener?.onPartial(partial)
                    }
                }

                override fun onEvent(eventType: Int, params: Bundle?) = Unit
            })
            val intent = Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH).apply {
                putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
                putExtra(RecognizerIntent.EXTRA_LANGUAGE, Locale.CHINA.toLanguageTag())
                putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
                putExtra(RecognizerIntent.EXTRA_MAX_RESULTS, 1)
            }
            runCatching { sr.startListening(intent) }.onFailure { t ->
                if (runGen.get() == gen) {
                    running.set(false)
                    timerJob?.cancel()
                    listener?.onError(t.message ?: "无法启动系统语音识别", canRetry = false)
                }
            }
        }
    }

    @SuppressLint("MissingPermission")
    private fun startServerSttCapture(gen: Long, focusWtPid: Long, hostTag: HostTag) {
        lastRecordedWavBytes = null
        recordJob?.cancel()
        recordJob = scope.launch(Dispatchers.IO) {
            var audioRecord: AudioRecord? = null
            try {
                val sampleRate = 16000
                val minBuf = AudioRecord.getMinBufferSize(
                    sampleRate,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT
                ).coerceAtLeast(3200)
                val rec = AudioRecord(
                    MediaRecorder.AudioSource.VOICE_RECOGNITION,
                    sampleRate,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT,
                    maxOf(minBuf * 2, 6400)
                )
                audioRecord = rec
                activeAudioRecord = rec
                if (rec.state != AudioRecord.STATE_INITIALIZED) {
                    throw IllegalStateException("麦克风初始化失败")
                }
                val maxPcmBytes = VoiceWave2Logic.CLOUD_STT_MAX_BYTES - 1024 // leave headroom for WAV header
                val pcmOut = ByteArrayOutputStream(64 * 1024)
                val shortBuf = ShortArray(VoiceWave2Logic.DICTATION_PCM_CHUNK_SAMPLES)
                val byteBuf = ByteArray(shortBuf.size * 2)
                var firstFrame = false

                rec.startRecording()
                while (isActive && running.get() && runGen.get() == gen) {
                    val n = rec.read(shortBuf, 0, shortBuf.size)
                    if (n <= 0) continue
                    var sumSq = 0.0
                    var peak = 0f
                    for (i in 0 until n) {
                        val s = shortBuf[i].toInt()
                        byteBuf[i * 2] = (s and 0xFF).toByte()
                        byteBuf[i * 2 + 1] = ((s ushr 8) and 0xFF).toByte()
                        val f = s / 32768f
                        sumSq += (f * f).toDouble()
                        val a = abs(f)
                        if (a > peak) peak = a
                    }
                    if (!firstFrame) {
                        firstFrame = true
                        postAudioCaptureReady(gen)
                    }
                    val writeLen = n * 2
                    if (pcmOut.size() + writeLen > maxPcmBytes) {
                        running.set(false)
                        break
                    }
                    pcmOut.write(byteBuf, 0, writeLen)
                    val level = VoiceWave2Logic.normalizeAudioRmsPeak(
                        sqrt(sumSq / n).toFloat().coerceIn(0f, 1f),
                        peak
                    )
                    postCoalescedLevel(gen, level)
                }
                runCatching { rec.stop() }
                if (!isActive || runGen.get() != gen) return@launch
                val pcmBytes = pcmOut.toByteArray()
                if (pcmBytes.size < 3200) {
                    postError(gen, "说话时间太短，未采集到有效语音", canRetry = false)
                    return@launch
                }
                val wavBytes = encodePcm16MonoToWav(pcmBytes, sampleRate)
                lastRecordedWavBytes = wavBytes
                postTranscribing(gen)
                uploadWavToServer(gen, wavBytes, focusWtPid, hostTag)
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (runGen.get() == gen) {
                    running.set(false)
                    postError(gen, t.message ?: "录音采集失败", canRetry = false)
                }
            } finally {
                if (activeAudioRecord === audioRecord) activeAudioRecord = null
                runCatching { audioRecord?.stop() }
                runCatching { audioRecord?.release() }
            }
        }
    }

    private suspend fun uploadWavToServer(gen: Long, wavBytes: ByteArray, focusWtPid: Long, hostTag: HostTag) {
        val result = AgyChatApp.instance.api.transcribeAudioViaServer(
            audioBytes = wavBytes,
            fileName = "dictation.wav",
            mimeType = "audio/wav",
            language = "zh",
            focusWtPid = focusWtPid,
            hostTag = hostTag
        )
        withContext(Dispatchers.Main) {
            if (runGen.get() != gen) return@withContext
            when (result) {
                is VoiceSttFetchResult.Ok -> {
                    lastRecordedWavBytes = null
                    listener?.onFinal(result.text, VoiceWave2Logic.DictationBackend.SERVER_STT)
                }
                is VoiceSttFetchResult.Err -> {
                    val friendly = when {
                        result.code == "invalid_audio_format" || result.httpCode == 400 -> "音频格式不受支持，请重试"
                        result.httpCode == 429 -> "语音转写过于频繁，请稍后重试"
                        result.httpCode == 503 -> "电脑端未开启云端语音转写服务"
                        else -> result.message.ifBlank { "云端语音转写失败，请重试" }
                    }
                    listener?.onError(friendly, canRetry = result.httpCode != 503)
                }
            }
        }
    }

    companion object {
        private val warmPool = WarmDictationEnginePool()

        /**
         * Safely releases the warm cached dictation engine (called on background, entering voice call,
         * Activity destroy, or `onTrimMemory` low-memory callbacks).
         */
        fun releaseCachedEngine(awaitMs: Long = 0L) {
            warmPool.releaseCachedEngine(awaitMs)
        }

        fun encodePcm16MonoToWav(pcmData: ByteArray, sampleRate: Int = 16000): ByteArray {
            val totalDataLen = pcmData.size + 36
            val byteRate = sampleRate * 2
            val out = ByteArray(44 + pcmData.size)
            // RIFF header
            out[0] = 'R'.code.toByte(); out[1] = 'I'.code.toByte(); out[2] = 'F'.code.toByte(); out[3] = 'F'.code.toByte()
            writeIntLe(out, 4, totalDataLen)
            out[8] = 'W'.code.toByte(); out[9] = 'A'.code.toByte(); out[10] = 'V'.code.toByte(); out[11] = 'E'.code.toByte()
            // fmt chunk
            out[12] = 'f'.code.toByte(); out[13] = 'm'.code.toByte(); out[14] = 't'.code.toByte(); out[15] = ' '.code.toByte()
            writeIntLe(out, 16, 16)
            writeShortLe(out, 20, 1) // PCM
            writeShortLe(out, 22, 1) // Mono
            writeIntLe(out, 24, sampleRate)
            writeIntLe(out, 28, byteRate)
            writeShortLe(out, 32, 2) // Block align
            writeShortLe(out, 34, 16) // Bits per sample
            // data chunk
            out[36] = 'd'.code.toByte(); out[37] = 'a'.code.toByte(); out[38] = 't'.code.toByte(); out[39] = 'a'.code.toByte()
            writeIntLe(out, 40, pcmData.size)
            System.arraycopy(pcmData, 0, out, 44, pcmData.size)
            return out
        }

        private fun writeIntLe(buf: ByteArray, offset: Int, v: Int) {
            buf[offset] = (v and 0xFF).toByte()
            buf[offset + 1] = ((v ushr 8) and 0xFF).toByte()
            buf[offset + 2] = ((v ushr 16) and 0xFF).toByte()
            buf[offset + 3] = ((v ushr 24) and 0xFF).toByte()
        }

        private fun writeShortLe(buf: ByteArray, offset: Int, v: Int) {
            buf[offset] = (v and 0xFF).toByte()
            buf[offset + 1] = ((v ushr 8) and 0xFF).toByte()
        }
    }
}

internal data class WarmEngineLease(
    val key: VoiceWave2Logic.DictationEngineCacheKey,
    val engine: VoicePluginEngine,
    val cachedSlot: Boolean
)

/**
 * Pure-JVM thread-safe warm dictation engine pool (zero `android.*` references so concurrency
 * invariants can be exhaustively verified in unit tests).
 *
 * Concurrency & 2x-RAM invariants:
 * 1) Never releases `poolInUse` while a newly initialized engine is still leased to an active turn,
 *    even if `pendingPoolRelease` arrived mid-init (`onTrimMemory` / entering voice call).
 * 2) If the turn is already cancelled when cold `initialize()` returns, releases `fresh`
 *    synchronously OUTSIDE `poolLock` before clearing pool state and notifying waiters.
 * 3) `returnWarmEngine()` enqueues `toRelease.release()` onto the single-threaded FIFO
 *    `releaseExecutor` strictly BEFORE `poolInUse = false; poolLock.notifyAll()` so any waiter in
 *    `releaseCachedEngine(awaitMs > 0)` draining `releaseExecutor.submit{}.get()` is guaranteed
 *    to run strictly AFTER `toRelease.release()` completes.
 */
internal class WarmDictationEnginePool(
    private val engineFactory: () -> VoicePluginEngine = { VoicePluginProvider.createEngine() }
) {
    private val poolLock = Object()
    private var cachedKey: VoiceWave2Logic.DictationEngineCacheKey? = null
    private var cachedEngine: VoicePluginEngine? = null
    private var poolInUse: Boolean = false
    private var pendingPoolRelease: Boolean = false

    private val releaseExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "iflyterm-dictation-release").apply { isDaemon = true }
    }

    fun acquireWarmEngine(
        key: VoiceWave2Logic.DictationEngineCacheKey,
        files: VoicePluginEngine.InstalledModelFiles,
        sampleRate: Int,
        isCancelled: () -> Boolean
    ): WarmEngineLease {
        var oldToRelease: VoicePluginEngine? = null
        var reused: VoicePluginEngine? = null

        synchronized(poolLock) {
            val deadline = System.currentTimeMillis() + 3_500L
            while (poolInUse && !isCancelled()) {
                val rem = deadline - System.currentTimeMillis()
                if (rem <= 0L) break
                runCatching { poolLock.wait(minOf(rem, 50L)) }
            }
            if (isCancelled()) {
                throw CancellationException("dictation cancelled before acquiring engine")
            }
            if (poolInUse) {
                throw IllegalStateException("语音识别引擎正忙，请稍后重试")
            }
            if (cachedEngine != null && cachedKey == key && !pendingPoolRelease) {
                reused = cachedEngine
                poolInUse = true
            } else {
                oldToRelease = cachedEngine
                cachedEngine = null
                cachedKey = key
                poolInUse = true
                pendingPoolRelease = false
            }
        }

        if (reused != null) {
            runCatching { reused!!.resetUtterance() }
            return WarmEngineLease(key, reused!!, cachedSlot = true)
        }

        var fresh: VoicePluginEngine? = null
        try {
            // Release superseded weights BEFORE allocating the new 60-128MB recognizer to avoid 2x RAM spike.
            if (oldToRelease != null) {
                runCatching { oldToRelease!!.release() }
            }
            if (isCancelled()) {
                throw CancellationException("dictation cancelled before cold engine init")
            }
            fresh = engineFactory()
            fresh.initialize(files, sampleRate, enableVad = false)
        } catch (t: Throwable) {
            runCatching { fresh?.release() }
            synchronized(poolLock) {
                if (cachedKey == key && cachedEngine == null) {
                    cachedKey = null
                }
                poolInUse = false
                pendingPoolRelease = false
                poolLock.notifyAll()
            }
            throw t
        }

        if (isCancelled()) {
            runCatching { fresh.release() }
            synchronized(poolLock) {
                cachedEngine = null
                cachedKey = null
                poolInUse = false
                pendingPoolRelease = false
                poolLock.notifyAll()
            }
            throw CancellationException("dictation cancelled after cold engine init")
        }

        synchronized(poolLock) {
            // Preserve poolInUse = true and any pendingPoolRelease set mid-init; returnWarmEngine()
            // will atomically detach, enqueue release, and wake waiters when this turn finishes.
            cachedEngine = fresh
            cachedKey = key
        }
        return WarmEngineLease(key, fresh, cachedSlot = true)
    }

    fun returnWarmEngine(lease: WarmEngineLease, keepInCache: Boolean) {
        if (!lease.cachedSlot) {
            releaseExecutor.execute { runCatching { lease.engine.release() } }
            return
        }
        synchronized(poolLock) {
            val shouldDrop = !keepInCache || pendingPoolRelease || cachedKey != lease.key || cachedEngine !== lease.engine
            val toRelease: VoicePluginEngine? = if (shouldDrop) {
                if (cachedEngine === lease.engine) {
                    cachedEngine = null
                    cachedKey = null
                }
                pendingPoolRelease = false
                lease.engine
            } else {
                null
            }
            // Non-blocking FIFO enqueue strictly BEFORE poolInUse = false & notifyAll() so any
            // awakened releaseCachedEngine(awaitMs > 0) drains strictly AFTER release() finishes.
            if (toRelease != null) {
                releaseExecutor.execute { runCatching { toRelease.release() } }
            }
            poolInUse = false
            poolLock.notifyAll()
        }
    }

    fun releaseCachedEngine(awaitMs: Long = 0L) {
        var toRelease: VoicePluginEngine? = null
        val startMs = if (awaitMs > 0L) System.currentTimeMillis() else 0L
        synchronized(poolLock) {
            if (poolInUse) {
                pendingPoolRelease = true
                if (awaitMs > 0L) {
                    val deadline = startMs + awaitMs
                    while (poolInUse) {
                        val rem = deadline - System.currentTimeMillis()
                        if (rem <= 0L) break
                        runCatching { poolLock.wait(minOf(rem, 50L)) }
                    }
                }
            }
            if (!poolInUse) {
                toRelease = cachedEngine
                cachedEngine = null
                cachedKey = null
                pendingPoolRelease = false
            }
        }
        if (awaitMs > 0L) {
            if (toRelease != null) {
                runCatching { toRelease!!.release() }
            }
            val remMs = (awaitMs - (System.currentTimeMillis() - startMs)).coerceAtLeast(100L)
            runCatching {
                releaseExecutor.submit { }.get(remMs, java.util.concurrent.TimeUnit.MILLISECONDS)
            }
        } else if (toRelease != null) {
            releaseExecutor.execute { runCatching { toRelease!!.release() } }
        }
    }

    internal fun isPoolInUseForTest(): Boolean = synchronized(poolLock) { poolInUse }
    internal fun hasCachedEngineForTest(): Boolean = synchronized(poolLock) { cachedEngine != null }
}
