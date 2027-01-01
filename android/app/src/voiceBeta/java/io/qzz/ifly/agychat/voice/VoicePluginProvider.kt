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
import io.qzz.ifly.agychat.data.DiagLogStore

/**
 * voiceBeta flavor provider: lazily instantiates Sherpa-ONNX only when the user has installed
 * voice models and enters a voice session. Simply importing this class never loads the .so
 * until [SherpaVoicePluginEngine.initialize] touches OnlineRecognizer / Vad.
 */
object VoicePluginProvider {
    fun isSupportedInBuild(): Boolean = true
    fun createEngine(): VoicePluginEngine = SherpaVoicePluginEngine()
    fun createSpeakerVerifyEngine(): SpeakerVerifyEngine = SherpaSpeakerVerifyEngine()
}

private object SherpaHotwordsValidationCache {
    private data class FileStamp(val path: String, val length: Long, val lastModified: Long)
    private data class BpeEntry(val hasValidTextBpe: Boolean, val tokens: Set<String>)
    private data class DecisionKey(
        val modelingUnit: String,
        val tokensStamp: FileStamp,
        val bpeStamp: FileStamp?,
        val hotwordsStamp: FileStamp
    )
    private data class DecisionEntry(
        val decision: VoiceWave2Logic.SherpaHotwordsDecision,
        val validatedFile: java.io.File?
    )

    private val lock = Any()
    private val validatedWriteLock = Any()
    private val bpeCache = LinkedHashMap<FileStamp, BpeEntry>(4, 0.75f, true)
    private val tokensCache = LinkedHashMap<FileStamp, Set<String>>(4, 0.75f, true)
    private val decisionCache = LinkedHashMap<DecisionKey, DecisionEntry>(8, 0.75f, true)

    private fun stampOf(f: java.io.File): FileStamp =
        FileStamp(f.absolutePath, f.length(), f.lastModified())

    private fun <K, V> putBounded(map: LinkedHashMap<K, V>, key: K, value: V, maxSize: Int) {
        map[key] = value
        while (map.size > maxSize) {
            val oldest = map.entries.iterator().next().key
            map.remove(oldest)
        }
    }

    fun getOrLoadBpe(bpeFile: java.io.File?): Pair<Boolean, Set<String>> {
        if (bpeFile == null || !bpeFile.isFile || bpeFile.length() !in 1L..(4L * 1024L * 1024L)) {
            return false to emptySet()
        }
        val stamp = stampOf(bpeFile)
        synchronized(lock) {
            bpeCache[stamp]?.let { return it.hasValidTextBpe to it.tokens }
        }
        var hasValid = false
        var parsedTokens: Set<String> = emptySet()
        runCatching {
            val rawBytes = bpeFile.readBytes()
            val headLen = minOf(512, rawBytes.size)
            if (VoiceWave2Logic.isValidTextBpeVocab(bpeFile.name, rawBytes.copyOf(headLen))) {
                val parsed = VoiceWave2Logic.parseSherpaBpeVocabTokens(String(rawBytes, Charsets.UTF_8))
                if (parsed.isNotEmpty()) {
                    hasValid = true
                    parsedTokens = parsed
                }
            }
        }
        synchronized(lock) {
            putBounded(bpeCache, stamp, BpeEntry(hasValid, parsedTokens), maxSize = 4)
        }
        return hasValid to parsedTokens
    }

    fun getOrLoadTokens(tokensFile: java.io.File): Set<String> {
        val stamp = stampOf(tokensFile)
        synchronized(lock) {
            tokensCache[stamp]?.let { return it }
        }
        val parsed = runCatching {
            VoiceWave2Logic.parseSherpaTokensSet(tokensFile.readText(Charsets.UTF_8))
        }.getOrDefault(emptySet())
        synchronized(lock) {
            putBounded(tokensCache, stamp, parsed, maxSize = 4)
        }
        return parsed
    }

    fun getCachedDecision(
        files: VoicePluginEngine.InstalledModelFiles,
        hotwordsFile: java.io.File
    ): Pair<VoiceWave2Logic.SherpaHotwordsDecision, java.io.File?>? {
        val key = DecisionKey(
            modelingUnit = files.modelingUnit,
            tokensStamp = stampOf(files.tokensFile),
            bpeStamp = files.bpeVocabFile?.takeIf { it.isFile }?.let { stampOf(it) },
            hotwordsStamp = stampOf(hotwordsFile)
        )
        val entry = synchronized(lock) { decisionCache[key] } ?: return null
        if (entry.decision.enableBeamSearch) {
            val vf = entry.validatedFile
            if (vf == null || !vf.isFile || vf.length() <= 0L) return null
        }
        return entry.decision to entry.validatedFile
    }

    fun putCachedDecision(
        files: VoicePluginEngine.InstalledModelFiles,
        hotwordsFile: java.io.File,
        decision: VoiceWave2Logic.SherpaHotwordsDecision,
        validatedFile: java.io.File?
    ) {
        val key = DecisionKey(
            modelingUnit = files.modelingUnit,
            tokensStamp = stampOf(files.tokensFile),
            bpeStamp = files.bpeVocabFile?.takeIf { it.isFile }?.let { stampOf(it) },
            hotwordsStamp = stampOf(hotwordsFile)
        )
        synchronized(lock) {
            putBounded(decisionCache, key, DecisionEntry(decision, validatedFile), maxSize = 8)
        }
    }
    fun writeValidatedHotwordsAtomic(src: java.io.File, formattedContent: String): java.io.File? =
        synchronized(validatedWriteLock) {
            runCatching {
                val dst = java.io.File(src.parentFile, "${src.nameWithoutExtension}.validated.txt")
                val tmp = java.io.File(src.parentFile, "${src.nameWithoutExtension}.${System.nanoTime()}.validated.tmp")
                tmp.writeText(formattedContent, Charsets.UTF_8)
                if (!tmp.renameTo(dst)) {
                    dst.writeText(formattedContent, Charsets.UTF_8)
                    tmp.delete()
                }
                dst
            }.getOrNull()
        }
}

private class SherpaVoicePluginEngine : VoicePluginEngine {

    private val lock = Any()
    private val reloadLock = Any()
    @Volatile
    private var engineGen: Long = 0L
    private var vad: Vad? = null
    private var recognizer: OnlineRecognizer? = null
    private var stream: OnlineStream? = null
    private var lastFiles: VoicePluginEngine.InstalledModelFiles? = null
    private var lastSampleRate: Int = 16000
    private var lastLoadedHotwordsKey: String = ""
    private var vadWindowBuffer = FloatArray(0)
    private val vadWindowSize = 512

    override fun isRuntimeAvailable(): Boolean = true

    private fun prepareSafeHotwordsFile(
        files: VoicePluginEngine.InstalledModelFiles,
        hotwordsFile: java.io.File?
    ): Pair<VoiceWave2Logic.SherpaHotwordsDecision, java.io.File?> {
        val src = hotwordsFile?.takeIf { it.isFile && it.length() > 0L }
            ?: return VoiceWave2Logic.SherpaHotwordsDecision(false, reason = "no_hotwords_file") to null
        if (!files.tokensFile.isFile || files.tokensFile.length() <= 0L) {
            return VoiceWave2Logic.SherpaHotwordsDecision(false, reason = "missing_tokens") to null
        }

        SherpaHotwordsValidationCache.getCachedDecision(files, src)?.let { return it }

        val (hasValidTextBpe, bpeVocabTokens) = SherpaHotwordsValidationCache.getOrLoadBpe(files.bpeVocabFile)
        val tokensSet = SherpaHotwordsValidationCache.getOrLoadTokens(files.tokensFile)
        val rawHotwords = runCatching { src.readText(Charsets.UTF_8) }.getOrDefault("")

        val decision = VoiceWave2Logic.evaluateSherpaHotwordsSafety(
            modelingUnit = files.modelingUnit,
            hasValidTextBpeVocab = hasValidTextBpe,
            tokensSet = tokensSet,
            rawHotwordsContent = rawHotwords,
            bpeVocabTokens = bpeVocabTokens
        )
        if (!decision.enableBeamSearch || decision.formattedContent.isBlank()) {
            SherpaHotwordsValidationCache.putCachedDecision(files, src, decision, null)
            return decision to null
        }

        val validatedFile = SherpaHotwordsValidationCache.writeValidatedHotwordsAtomic(src, decision.formattedContent)
            ?: return VoiceWave2Logic.SherpaHotwordsDecision(false, reason = "write_validated_failed") to null

        SherpaHotwordsValidationCache.putCachedDecision(files, src, decision, validatedFile)
        return decision to validatedFile
    }

    private fun defaultEndpointConfig(): EndpointConfig = EndpointConfig(
        rule1 = EndpointRule(mustContainNonSilence = false, minTrailingSilence = 4.5f, minUtteranceLength = 0.0f),
        rule2 = EndpointRule(mustContainNonSilence = true, minTrailingSilence = 2.8f, minUtteranceLength = 0.0f),
        rule3 = EndpointRule(mustContainNonSilence = false, minTrailingSilence = 0.0f, minUtteranceLength = 35.0f)
    )

    private fun buildBeamRecognizer(
        files: VoicePluginEngine.InstalledModelFiles,
        sampleRate: Int,
        decision: VoiceWave2Logic.SherpaHotwordsDecision,
        validatedFile: java.io.File,
        hotwordsScore: Float
    ): OnlineRecognizer? {
        val transducerCfg = OnlineTransducerModelConfig(
            encoder = files.encoderFile.absolutePath,
            decoder = files.decoderFile.absolutePath,
            joiner = files.joinerFile.absolutePath
        )
        val safeScore = if (hotwordsScore.isFinite()) hotwordsScore.coerceIn(0.5f, 5.0f) else 1.5f
        val beamModelCfg = OnlineModelConfig(
            transducer = transducerCfg,
            tokens = files.tokensFile.absolutePath,
            numThreads = 2,
            debug = false,
            provider = "cpu",
            modelType = "zipformer2",
            modelingUnit = decision.modelingUnit,
            bpeVocab = if (decision.modelingUnit.contains("bpe")) files.bpeVocabFile?.absolutePath.orEmpty() else ""
        )
        return runCatching {
            val recCfg = OnlineRecognizerConfig(
                featConfig = FeatureConfig(sampleRate = sampleRate, featureDim = 80),
                modelConfig = beamModelCfg,
                endpointConfig = defaultEndpointConfig(),
                enableEndpoint = false,
                decodingMethod = "modified_beam_search",
                maxActivePaths = 4,
                hotwordsFile = validatedFile.absolutePath,
                hotwordsScore = safeScore
            )
            OnlineRecognizer(assetManager = null, config = recCfg)
        }.getOrNull()
    }

    private fun buildGreedyRecognizer(
        files: VoicePluginEngine.InstalledModelFiles,
        sampleRate: Int
    ): OnlineRecognizer {
        // Rock-solid baseline greedy_search (empty modelingUnit & bpeVocab — never invokes native hotword parser).
        val transducerCfg = OnlineTransducerModelConfig(
            encoder = files.encoderFile.absolutePath,
            decoder = files.decoderFile.absolutePath,
            joiner = files.joinerFile.absolutePath
        )
        val greedyModelCfg = OnlineModelConfig(
            transducer = transducerCfg,
            tokens = files.tokensFile.absolutePath,
            numThreads = 2,
            debug = false,
            provider = "cpu",
            modelType = "zipformer2",
            modelingUnit = "",
            bpeVocab = ""
        )
        val fallbackCfg = OnlineRecognizerConfig(
            featConfig = FeatureConfig(sampleRate = sampleRate, featureDim = 80),
            modelConfig = greedyModelCfg,
            endpointConfig = defaultEndpointConfig(),
            enableEndpoint = false, // We control EOU with our 3-layer anti-early-send logic
            decodingMethod = "greedy_search"
        )
        return OnlineRecognizer(assetManager = null, config = fallbackCfg)
    }

    private fun buildRecognizer(
        files: VoicePluginEngine.InstalledModelFiles,
        sampleRate: Int,
        hotwordsFile: java.io.File?,
        hotwordsScore: Float
    ): Pair<OnlineRecognizer, String> {
        val (decision, validatedFile) = prepareSafeHotwordsFile(files, hotwordsFile)
        if (decision.enableBeamSearch && validatedFile != null) {
            val beamAttempt = buildBeamRecognizer(files, sampleRate, decision, validatedFile, hotwordsScore)
            if (beamAttempt != null) {
                DiagLogStore.log(
                    "Voice",
                    "sherpa recognizer initialized decoding=modified_beam_search unit=${decision.modelingUnit} hotwords=${decision.validLineCount}"
                )
                return beamAttempt to "${decision.modelingUnit}\n${decision.formattedContent}"
            }
            DiagLogStore.log(
                "Voice",
                "sherpa beam init threw -> falling back to greedy_search (unit=${decision.modelingUnit})"
            )
        } else if (hotwordsFile != null) {
            DiagLogStore.log(
                "Voice",
                "sherpa hotwords skipped -> greedy_search (reason=${decision.reason})"
            )
        }
        return buildGreedyRecognizer(files, sampleRate) to ""
    }

    override fun initialize(files: VoicePluginEngine.InstalledModelFiles, sampleRate: Int, enableVad: Boolean) {
        synchronized(lock) {
            releaseLocked()

            var createdVad: Vad? = null
            var createdRec: OnlineRecognizer? = null
            try {
                if (enableVad) {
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
                    createdVad = Vad(assetManager = null, config = vadCfg)
                }
                val (rec, loadedKey) = buildRecognizer(files, sampleRate, files.hotwordsFile, files.hotwordsScore)
                createdRec = rec
                val createdStream = createdRec.createStream()

                vad = createdVad
                recognizer = createdRec
                stream = createdStream
                lastFiles = files
                lastSampleRate = sampleRate
                lastLoadedHotwordsKey = loadedKey
                vadWindowBuffer = FloatArray(0)
            } catch (t: Throwable) {
                runCatching { createdRec?.release() }
                runCatching { createdVad?.release() }
                throw t
            }
        }
    }

    override fun updateHotwords(hotwordsFile: java.io.File?, hotwordsScore: Float): Boolean {
        synchronized(reloadLock) {
            val gen: Long
            val files: VoicePluginEngine.InstalledModelFiles
            val sampleRate: Int
            val prevKey: String
            synchronized(lock) {
                val f = lastFiles ?: return false
                if (recognizer == null) return false
                gen = engineGen
                files = f
                sampleRate = lastSampleRate
                prevKey = lastLoadedHotwordsKey
            }

            // Disk I/O & full vocab validation run OUTSIDE audio lock so audioThread never stalls.
            val (decision, validatedFile) = prepareSafeHotwordsFile(files, hotwordsFile)
            if (!decision.enableBeamSearch || validatedFile == null) {
                DiagLogStore.log(
                    "Voice",
                    "sherpa hotwords reload skipped (reason=${decision.reason}); keeping active recognizer"
                )
                return false
            }
            val nextKey = "${decision.modelingUnit}\n${decision.formattedContent}"
            if (nextKey == prevKey) {
                return false
            }

            // Release the old native recognizer FIRST (drops 60~128MB weights before allocating new model
            // to prevent 2x native RAM OOM spikes, and detaches quickly so feedAudio never blocks 1~3s).
            val oldStream: OnlineStream?
            val oldRec: OnlineRecognizer?
            synchronized(lock) {
                if (engineGen != gen || recognizer == null) return false
                oldStream = stream
                oldRec = recognizer
                stream = null
                recognizer = null
            }
            runCatching { oldStream?.release() }
            runCatching { oldRec?.release() }

            var newRec = buildBeamRecognizer(files, sampleRate, decision, validatedFile, hotwordsScore)
            val usedBeam = newRec != null
            if (newRec == null) {
                DiagLogStore.log(
                    "Voice",
                    "sherpa hotwords reload beam init failed; restoring greedy_search"
                )
                newRec = runCatching { buildGreedyRecognizer(files, sampleRate) }.getOrNull() ?: return false
            }
            val newStream = runCatching { newRec.createStream() }.getOrElse {
                runCatching { newRec.release() }
                return false
            }

            synchronized(lock) {
                if (engineGen != gen) {
                    runCatching { newStream.release() }
                    runCatching { newRec.release() }
                    return false
                }
                recognizer = newRec
                stream = newStream
                lastFiles = files.copy(hotwordsFile = hotwordsFile, hotwordsScore = hotwordsScore)
                lastLoadedHotwordsKey = if (usedBeam) nextKey else ""
            }
            if (usedBeam) {
                DiagLogStore.log(
                    "Voice",
                    "sherpa hotwords reloaded unit=${decision.modelingUnit} hotwords=${decision.validLineCount}"
                )
            }
            return usedBeam
        }
    }

    override fun feedAudio(samples: FloatArray, sampleRate: Int): VoicePluginEngine.FeedResult {
        synchronized(lock) {
            val rec = recognizer ?: return VoicePluginEngine.FeedResult(false, "", false)
            val st = stream ?: return VoicePluginEngine.FeedResult(false, "", false)

            val speech = vad?.let { runVadLocked(it, samples) } ?: false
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
            // Pad >=500ms trailing silence (600ms = 9600 samples @ 16kHz > 480ms Zipformer chunk)
            // and signal inputFinished() so final syllables flush cleanly on finger release.
            val sr = lastSampleRate.coerceAtLeast(8000)
            val tailSamples = VoiceWave2Logic.tailSilenceSampleCount(sr)
            st.acceptWaveform(FloatArray(tailSamples), sr)
            st.inputFinished()
            while (rec.isReady(st)) {
                rec.decode(st)
            }
            val text = rec.getResult(st).text.trim()
            // Recreate a pristine OnlineStream after inputFinished() while keeping warm OnlineRecognizer weights.
            val nextStream = runCatching { rec.createStream() }.getOrNull()
            if (nextStream != null) {
                stream = nextStream
                runCatching { st.release() }
            } else {
                rec.reset(st)
            }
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
        engineGen++
        lastLoadedHotwordsKey = ""
        runCatching { stream?.release() }
        runCatching { recognizer?.release() }
        runCatching { vad?.release() }
        stream = null
        recognizer = null
        vad = null
        vadWindowBuffer = FloatArray(0)
    }
}
