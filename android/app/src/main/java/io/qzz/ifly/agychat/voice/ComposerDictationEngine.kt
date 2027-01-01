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
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import kotlin.math.sqrt

/**
 * Tiered chat-composer dictation engine supporting both `voiceBeta` and `standard` flavors:
 * 1) On-device Sherpa-ONNX Zipformer (offline-first, 120s limit, cached project hotwords)
 * 2) Android system SpeechRecognizer (`AndroidSpeechRecognizerEngine`, zero download)
 * 3) PC server `/api/voice/stt` proxy (in-memory 16kHz PCM16 -> WAV, 60s / 5MiB hard cap, 50s amber warning)
 */
class ComposerDictationEngine(
    private val context: Context,
    private val scope: CoroutineScope
) {
    interface Listener {
        fun onStarted(backend: VoiceWave2Logic.DictationBackend, maxSeconds: Int)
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
    @Volatile
    private var activeAudioRecord: AudioRecord? = null
    private var activeBackend: VoiceWave2Logic.DictationBackend = VoiceWave2Logic.DictationBackend.UNAVAILABLE
    private var recordJob: Job? = null
    private var timerJob: Job? = null
    private var speechRecognizer: SpeechRecognizer? = null
    private var lastPartialText: String = ""
    private var lastRecordedWavBytes: ByteArray? = null
    private var lastFocusWtPid: Long = 0L
    private var lastHostTag: HostTag? = null
    private var listener: Listener? = null

    fun isRunning(): Boolean = running.get()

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
        this.lastPartialText = ""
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
        this.lastPartialText = ""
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
        timerJob?.cancel()
        timerJob = null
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

    fun release() {
        cancel()
        lastRecordedWavBytes = null
        listener = null
    }

    private fun startElapsedTimer(gen: Long, backend: VoiceWave2Logic.DictationBackend, maxSec: Int) {
        timerJob?.cancel()
        timerJob = scope.launch(Dispatchers.Main) {
            var sec = 0
            while (isActive && running.get() && runGen.get() == gen) {
                val warnRem = if (backend == VoiceWave2Logic.DictationBackend.SERVER_STT &&
                    sec >= VoiceWave2Logic.CLOUD_STT_WARN_AT_SECONDS
                ) {
                    (maxSec - sec).coerceAtLeast(0)
                } else 0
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
        recordJob?.cancel()
        recordJob = scope.launch(Dispatchers.IO) {
            val engine = VoicePluginProvider.createEngine()
            var audioRecord: AudioRecord? = null
            try {
                val packId = VoiceModelPluginStore.getActivePackId(context)
                val baseFiles = VoiceModelPluginStore.resolveInstalledFiles(context, packId)
                    ?: throw IllegalStateException("离线语音模型未就绪")
                val cachedHw = VoiceModelPluginStore.getCachedHotwordsFile(context, hostId)
                engine.initialize(baseFiles.copy(hotwordsFile = cachedHw), 16000)

                // If user released before model finished loading, skip opening AudioRecord (prevents flashing mic dot).
                if (!isActive || runGen.get() != gen) return@launch
                if (!running.get()) {
                    withContext(Dispatchers.Main) {
                        if (runGen.get() == gen) {
                            timerJob?.cancel()
                            listener?.onFinal("", VoiceWave2Logic.DictationBackend.SHERPA_LOCAL)
                        }
                    }
                    return@launch
                }

                val minBuf = AudioRecord.getMinBufferSize(
                    16000,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT
                ).coerceAtLeast(3200)
                val rec = AudioRecord(
                    MediaRecorder.AudioSource.VOICE_RECOGNITION,
                    16000,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT,
                    minBuf * 2
                )
                audioRecord = rec
                activeAudioRecord = rec
                if (rec.state != AudioRecord.STATE_INITIALIZED) {
                    throw IllegalStateException("麦克风初始化失败")
                }
                rec.startRecording()
                val pcmBuf = ShortArray(1600) // 100ms chunks
                val floatBuf = FloatArray(pcmBuf.size)
                while (isActive && running.get() && runGen.get() == gen) {
                    val n = rec.read(pcmBuf, 0, pcmBuf.size)
                    if (n <= 0) continue
                    var sumSq = 0.0
                    for (i in 0 until n) {
                        val f = pcmBuf[i] / 32768f
                        floatBuf[i] = f
                        sumSq += (f * f).toDouble()
                    }
                    val rms = sqrt(sumSq / n).toFloat().coerceIn(0f, 1f)
                    val level = (rms * 5.5f).coerceIn(0f, 1f)
                    val feedSamples = if (n == floatBuf.size) floatBuf else floatBuf.copyOf(n)
                    val res = engine.feedAudio(feedSamples, 16000)
                    val partial = res.partialText
                    withContext(Dispatchers.Main) {
                        if (runGen.get() != gen) return@withContext
                        listener?.onLevel(level)
                        if (partial.isNotEmpty() && partial != lastPartialText) {
                            lastPartialText = partial
                            listener?.onPartial(partial)
                        }
                    }
                }
                runCatching { rec.stop() }
                if (!isActive || runGen.get() != gen) return@launch
                withContext(Dispatchers.Main) {
                    if (runGen.get() == gen) listener?.onTranscribing()
                }
                val finalText = engine.finishAndResetUtterance().ifBlank { lastPartialText }.trim()
                withContext(Dispatchers.Main) {
                    if (runGen.get() != gen) return@withContext
                    timerJob?.cancel()
                    listener?.onFinal(finalText, VoiceWave2Logic.DictationBackend.SHERPA_LOCAL)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (runGen.get() == gen) {
                    running.set(false)
                    withContext(Dispatchers.Main) {
                        if (runGen.get() != gen) return@withContext
                        timerJob?.cancel()
                        listener?.onError(t.message ?: "端侧听写失败", canRetry = false)
                    }
                }
            } finally {
                if (activeAudioRecord === audioRecord) activeAudioRecord = null
                runCatching { audioRecord?.stop() }
                runCatching { audioRecord?.release() }
                runCatching { engine.release() }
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
                override fun onReadyForSpeech(params: Bundle?) = Unit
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
                    if (lastPartialText.isNotBlank() &&
                        (error == SpeechRecognizer.ERROR_SPEECH_TIMEOUT || error == SpeechRecognizer.ERROR_NO_MATCH)
                    ) {
                        listener?.onFinal(lastPartialText.trim(), VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH)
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
                    val best = matches?.firstOrNull()?.trim().orEmpty().ifBlank { lastPartialText.trim() }
                    listener?.onFinal(best, VoiceWave2Logic.DictationBackend.SYSTEM_SPEECH)
                }

                override fun onPartialResults(partialResults: Bundle?) {
                    if (runGen.get() != gen) return
                    val matches = partialResults?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                    val partial = matches?.firstOrNull()?.trim().orEmpty()
                    if (partial.isNotEmpty() && partial != lastPartialText) {
                        lastPartialText = partial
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
                    minBuf * 2
                )
                audioRecord = rec
                activeAudioRecord = rec
                if (rec.state != AudioRecord.STATE_INITIALIZED) {
                    throw IllegalStateException("麦克风初始化失败")
                }
                val maxPcmBytes = VoiceWave2Logic.CLOUD_STT_MAX_BYTES - 1024 // leave headroom for WAV header
                val pcmOut = ByteArrayOutputStream(64 * 1024)
                val shortBuf = ShortArray(1600)
                val byteBuf = ByteArray(shortBuf.size * 2)

                rec.startRecording()
                while (isActive && running.get() && runGen.get() == gen) {
                    val n = rec.read(shortBuf, 0, shortBuf.size)
                    if (n <= 0) continue
                    var sumSq = 0.0
                    for (i in 0 until n) {
                        val s = shortBuf[i].toInt()
                        byteBuf[i * 2] = (s and 0xFF).toByte()
                        byteBuf[i * 2 + 1] = ((s ushr 8) and 0xFF).toByte()
                        val f = s / 32768.0
                        sumSq += f * f
                    }
                    val writeLen = n * 2
                    if (pcmOut.size() + writeLen > maxPcmBytes) {
                        running.set(false)
                        break
                    }
                    pcmOut.write(byteBuf, 0, writeLen)
                    val level = (sqrt(sumSq / n).toFloat() * 5.5f).coerceIn(0f, 1f)
                    withContext(Dispatchers.Main) {
                        if (runGen.get() == gen) listener?.onLevel(level)
                    }
                }
                runCatching { rec.stop() }
                if (!isActive || runGen.get() != gen) return@launch
                val pcmBytes = pcmOut.toByteArray()
                if (pcmBytes.size < 3200) {
                    withContext(Dispatchers.Main) {
                        if (runGen.get() != gen) return@withContext
                        timerJob?.cancel()
                        listener?.onError("说话时间太短，未采集到有效语音", canRetry = false)
                    }
                    return@launch
                }
                val wavBytes = encodePcm16MonoToWav(pcmBytes, sampleRate)
                lastRecordedWavBytes = wavBytes
                withContext(Dispatchers.Main) {
                    if (runGen.get() != gen) return@withContext
                    timerJob?.cancel()
                    listener?.onTranscribing()
                }
                uploadWavToServer(gen, wavBytes, focusWtPid, hostTag)
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (runGen.get() == gen) {
                    running.set(false)
                    withContext(Dispatchers.Main) {
                        if (runGen.get() != gen) return@withContext
                        timerJob?.cancel()
                        listener?.onError(t.message ?: "录音采集失败", canRetry = false)
                    }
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
