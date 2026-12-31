package io.qzz.ifly.agychat.voice

import com.k2fsa.sherpa.onnx.EndpointConfig
import com.k2fsa.sherpa.onnx.EndpointRule
import com.k2fsa.sherpa.onnx.FeatureConfig
import com.k2fsa.sherpa.onnx.OnlineModelConfig
import com.k2fsa.sherpa.onnx.OnlineRecognizer
import com.k2fsa.sherpa.onnx.OnlineRecognizerConfig
import com.k2fsa.sherpa.onnx.OnlineStream
import com.k2fsa.sherpa.onnx.OnlineTransducerModelConfig
import com.k2fsa.sherpa.onnx.SileroVadModelConfig
import com.k2fsa.sherpa.onnx.Vad
import com.k2fsa.sherpa.onnx.VadModelConfig

/**
 * voiceBeta flavor provider: lazily instantiates Sherpa-ONNX only when the user has installed
 * voice models and enters a voice session. Simply importing this class never loads the .so
 * until [SherpaVoicePluginEngine.initialize] touches OnlineRecognizer / Vad.
 */
object VoicePluginProvider {
    fun isSupportedInBuild(): Boolean = true
    fun createEngine(): VoicePluginEngine = SherpaVoicePluginEngine()
}

private class SherpaVoicePluginEngine : VoicePluginEngine {

    private val lock = Any()
    private var vad: Vad? = null
    private var recognizer: OnlineRecognizer? = null
    private var stream: OnlineStream? = null
    private var lastFiles: VoicePluginEngine.InstalledModelFiles? = null
    private var lastSampleRate: Int = 16000
    private var vadWindowBuffer = FloatArray(0)
    private val vadWindowSize = 512

    override fun isRuntimeAvailable(): Boolean = true

    private fun buildRecognizer(
        files: VoicePluginEngine.InstalledModelFiles,
        sampleRate: Int,
        hotwordsFile: java.io.File?,
        hotwordsScore: Float
    ): OnlineRecognizer {
        val transducerCfg = OnlineTransducerModelConfig(
            encoder = files.encoderFile.absolutePath,
            decoder = files.decoderFile.absolutePath,
            joiner = files.joinerFile.absolutePath
        )
        val modelCfg = OnlineModelConfig(
            transducer = transducerCfg,
            tokens = files.tokensFile.absolutePath,
            numThreads = 2,
            debug = false,
            provider = "cpu",
            modelType = "zipformer2",
            modelingUnit = files.modelingUnit,
            bpeVocab = files.bpeVocabFile?.absolutePath.orEmpty()
        )
        val endpointCfg = EndpointConfig(
            rule1 = EndpointRule(mustContainNonSilence = false, minTrailingSilence = 4.5f, minUtteranceLength = 0.0f),
            rule2 = EndpointRule(mustContainNonSilence = true, minTrailingSilence = 2.8f, minUtteranceLength = 0.0f),
            rule3 = EndpointRule(mustContainNonSilence = false, minTrailingSilence = 0.0f, minUtteranceLength = 35.0f)
        )
        val validHotwords = hotwordsFile?.takeIf { it.isFile && it.length() > 0L }
        val canUseBeamSearch = validHotwords != null &&
            files.tokensFile.isFile && files.tokensFile.length() > 0L &&
            (!files.modelingUnit.contains("bpe", ignoreCase = true) || files.bpeVocabFile?.isFile == true)
        if (canUseBeamSearch && validHotwords != null) {
            val beamAttempt = runCatching {
                val recCfg = OnlineRecognizerConfig(
                    featConfig = FeatureConfig(sampleRate = sampleRate, featureDim = 80),
                    modelConfig = modelCfg,
                    endpointConfig = endpointCfg,
                    enableEndpoint = false,
                    decodingMethod = "modified_beam_search",
                    maxActivePaths = 4,
                    hotwordsFile = validHotwords.absolutePath,
                    hotwordsScore = hotwordsScore.coerceIn(0.5f, 5.0f)
                )
                OnlineRecognizer(assetManager = null, config = recCfg)
            }.getOrNull()
            if (beamAttempt != null) return beamAttempt
        }
        val fallbackCfg = OnlineRecognizerConfig(
            featConfig = FeatureConfig(sampleRate = sampleRate, featureDim = 80),
            modelConfig = modelCfg,
            endpointConfig = endpointCfg,
            enableEndpoint = false, // We control EOU with our 3-layer anti-early-send logic
            decodingMethod = "greedy_search"
        )
        return OnlineRecognizer(assetManager = null, config = fallbackCfg)
    }

    override fun initialize(files: VoicePluginEngine.InstalledModelFiles, sampleRate: Int) {
        synchronized(lock) {
            releaseLocked()

            val sileroCfg = SileroVadModelConfig(
                model = files.vadModelFile.absolutePath,
                threshold = 0.50f,
                minSilenceDuration = 0.35f,
                minSpeechDuration = 0.20f,
                windowSize = vadWindowSize,
                maxSpeechDuration = 30.0f
            )
            val vadCfg = VadModelConfig(
                sileroVadModelConfig = sileroCfg,
                sampleRate = sampleRate,
                numThreads = 1,
                provider = "cpu",
                debug = false
            )
            val createdVad = Vad(assetManager = null, config = vadCfg)
            val createdRec = buildRecognizer(files, sampleRate, files.hotwordsFile, files.hotwordsScore)
            val createdStream = createdRec.createStream()

            vad = createdVad
            recognizer = createdRec
            stream = createdStream
            lastFiles = files
            lastSampleRate = sampleRate
            vadWindowBuffer = FloatArray(0)
        }
    }

    override fun updateHotwords(hotwordsFile: java.io.File?, hotwordsScore: Float): Boolean {
        synchronized(lock) {
            val files = lastFiles ?: return false
            if (recognizer == null) return false
            val newRec = runCatching {
                buildRecognizer(files, lastSampleRate, hotwordsFile, hotwordsScore)
            }.getOrNull() ?: return false
            val newStream = runCatching { newRec.createStream() }.getOrElse {
                runCatching { newRec.release() }
                return false
            }
            val oldStream = stream
            val oldRec = recognizer
            recognizer = newRec
            stream = newStream
            lastFiles = files.copy(hotwordsFile = hotwordsFile, hotwordsScore = hotwordsScore)
            runCatching { oldStream?.release() }
            runCatching { oldRec?.release() }
            return true
        }
    }

    override fun feedAudio(samples: FloatArray, sampleRate: Int): VoicePluginEngine.FeedResult {
        synchronized(lock) {
            val v = vad ?: return VoicePluginEngine.FeedResult(false, "", false)
            val rec = recognizer ?: return VoicePluginEngine.FeedResult(false, "", false)
            val st = stream ?: return VoicePluginEngine.FeedResult(false, "", false)

            val speech = runVadLocked(v, samples)
            st.acceptWaveform(samples, sampleRate)
            while (rec.isReady(st)) {
                rec.decode(st)
            }
            val text = rec.getResult(st).text.trim()
            val endpoint = rec.isEndpoint(st)
            return VoicePluginEngine.FeedResult(
                speechDetected = speech,
                partialText = text,
                endpointTriggered = endpoint
            )
        }
    }

    override fun detectSpeechOnly(samples: FloatArray): Boolean {
        synchronized(lock) {
            val v = vad ?: return false
            return runVadLocked(v, samples)
        }
    }

    private fun runVadLocked(v: Vad, samples: FloatArray): Boolean {
        if (samples.isEmpty()) return v.isSpeechDetected()
        val combined = FloatArray(vadWindowBuffer.size + samples.size)
        if (vadWindowBuffer.isNotEmpty()) {
            System.arraycopy(vadWindowBuffer, 0, combined, 0, vadWindowBuffer.size)
        }
        System.arraycopy(samples, 0, combined, vadWindowBuffer.size, samples.size)

        var offset = 0
        var detected = v.isSpeechDetected()
        while (offset + vadWindowSize <= combined.size) {
            val chunk = combined.copyOfRange(offset, offset + vadWindowSize)
            v.acceptWaveform(chunk)
            if (v.isSpeechDetected()) detected = true
            while (!v.empty()) {
                v.pop()
            }
            offset += vadWindowSize
        }
        vadWindowBuffer = if (offset < combined.size) {
            combined.copyOfRange(offset, combined.size)
        } else {
            FloatArray(0)
        }
        return detected || v.isSpeechDetected()
    }

    override fun finishAndResetUtterance(): String {
        synchronized(lock) {
            val rec = recognizer ?: return ""
            val st = stream ?: return ""
            // Append short trailing silence so transducer flushes final tokens cleanly.
            st.acceptWaveform(FloatArray(3200), 16000)
            while (rec.isReady(st)) {
                rec.decode(st)
            }
            val text = rec.getResult(st).text.trim()
            rec.reset(st)
            vad?.reset()
            vadWindowBuffer = FloatArray(0)
            return text
        }
    }

    override fun resetUtterance() {
        synchronized(lock) {
            val rec = recognizer
            val st = stream
            if (rec != null && st != null) {
                rec.reset(st)
            }
            vad?.reset()
            vadWindowBuffer = FloatArray(0)
        }
    }

    override fun release() {
        synchronized(lock) {
            releaseLocked()
        }
    }

    private fun releaseLocked() {
        runCatching { stream?.release() }
        runCatching { recognizer?.release() }
        runCatching { vad?.release() }
        stream = null
        recognizer = null
        vad = null
        vadWindowBuffer = FloatArray(0)
    }
}
