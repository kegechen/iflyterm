package io.qzz.ifly.agychat.voice

import com.k2fsa.sherpa.onnx.SpeakerEmbeddingExtractor
import com.k2fsa.sherpa.onnx.SpeakerEmbeddingExtractorConfig
import io.qzz.ifly.agychat.data.DiagLogStore
import java.io.File

/**
 * `voiceBeta` on-device speaker embedding extractor backed by bundled Sherpa-ONNX 1.13.8.
 *
 * Concurrency invariant:
 * - Owns a dedicated [svLock] strictly separate from `SherpaVoicePluginEngine.lock` so speaker
 *   verification NEVER contends with streaming ASR or VAD.
 */
class SherpaSpeakerVerifyEngine : SpeakerVerifyEngine {

    private val svLock = Any()
    private var extractor: SpeakerEmbeddingExtractor? = null
    private var dim: Int = VoiceprintMatcher.DEFAULT_EMBEDDING_DIM

    override fun isRuntimeAvailable(): Boolean = true

    override fun initialize(modelFile: File, numThreads: Int) {
        synchronized(svLock) {
            releaseLocked()
            if (!modelFile.isFile || modelFile.length() <= 0L) {
                throw IllegalArgumentException("声纹模型文件不存在或为空: ${modelFile.name}")
            }
            val cfg = SpeakerEmbeddingExtractorConfig(
                model = modelFile.absolutePath,
                numThreads = numThreads.coerceIn(1, 4),
                debug = false,
                provider = "cpu"
            )
            val created = SpeakerEmbeddingExtractor(assetManager = null, config = cfg)
            val createdDim = runCatching { created.dim() }.getOrDefault(VoiceprintMatcher.DEFAULT_EMBEDDING_DIM)
            if (createdDim <= 0) {
                runCatching { created.release() }
                throw IllegalStateException("声纹模型输出维度无效: $createdDim")
            }
            extractor = created
            dim = createdDim
            DiagLogStore.log("Voice", "sherpa speaker verifier initialized dim=$createdDim threads=${cfg.numThreads}")
        }
    }

    override fun embeddingDim(): Int = dim

    override fun extractEmbedding(samples: FloatArray, sampleRate: Int): FloatArray? {
        if (samples.isEmpty()) return null
        synchronized(svLock) {
            val ext = extractor ?: return null
            val stream = runCatching { ext.createStream() }.getOrNull() ?: return null
            return try {
                stream.acceptWaveform(samples, sampleRate)
                stream.inputFinished()
                if (!ext.isReady(stream)) {
                    null
                } else {
                    val raw = ext.compute(stream)
                    VoiceprintMatcher.l2Normalize(raw)
                }
            } catch (t: Throwable) {
                DiagLogStore.log("Voice", "speaker embedding compute failed: ${t.javaClass.simpleName}:${t.message?.take(80)}")
                null
            } finally {
                runCatching { stream.release() }
            }
        }
    }

    override fun release() {
        synchronized(svLock) {
            releaseLocked()
        }
    }

    private fun releaseLocked() {
        runCatching { extractor?.release() }
        extractor = null
    }
}
